// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"context"
	"net"
	"os/exec"

	"google.golang.org/grpc"

	hclog "github.com/hashicorp/go-hclog"
	hplugin "github.com/hashicorp/go-plugin"
	"github.com/pkg/errors"

	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// ClientConfig describes how SC core spawns a cloud plugin and makes RPCs
// against it. Discovery (lock file, user cache, auto-fetch) lives in a
// separate file; this type assumes the Path on disk is already resolved.
type ClientConfig struct {
	// Path to the plugin binary on disk. The caller is responsible for
	// having verified its SHA256 (see 06-decisions.md D10) and for having
	// made it executable.
	Path string

	// Managed makes the hashicorp/go-plugin runtime track the client so
	// plugin.CleanupClients() tears it down on SC core exit — important to
	// avoid zombie child processes if SC core itself is killed with SIGKILL.
	// Default: true. Only set to false in tests that want to retain a
	// crash-dump of the plugin's output.
	Managed bool

	// Logger passed to the plugin via stdout/stderr capture (hashicorp/go-plugin
	// prefixes every captured line with the plugin's binary path). Required.
	Logger hclog.Logger

	// Peer, if set, is the dispatcher SC core's SCCore endpoint uses to
	// route this plugin's PeerInvoke calls to another loaded plugin's
	// SCCloudPlugin RPC. Nil means PeerInvoke answers Unimplemented —
	// safe for every non-composite plugin and for test harnesses.
	Peer PeerDispatcher

	// Secret serves this plugin's ResolveSecret calls. It must be bound to
	// this plugin (SecretGrants.ResolverFor). Nil → Unimplemented.
	Secret SecretResolver
}

// Client is a connected handle to a running cloud plugin. The caller SHOULD
// defer Close() on it; Close is idempotent.
type Client struct {
	gpClient *hplugin.Client
	stub     scpluginv1.SCCloudPluginClient
	// sccoreBrokerStream is the go-plugin broker stream id SC core
	// serves its SCCore endpoint on for THIS plugin. The sidecar passes
	// it in RequestHeader.sccore_broker_stream so the plugin knows what
	// to dial for PeerInvoke / ResolveSecret / ResolveCredential.
	sccoreBrokerStream uint32
	// sccoreAddress is the TCP endpoint (host:port, loopback) SC core
	// serves this plugin's SCCore RPCs on. Preferred over the broker
	// stream because the broker's ConnInfo delivery races the plugin's
	// first Dial.
	sccoreAddress string
	sccoreStop    func()
}

// NewClient spawns a plugin binary and dials its gRPC server. It validates
// the handshake (magic cookie + protocol version) and returns a Client that
// speaks the SCCloudPlugin service. The caller is expected to Close() when
// done.
func NewClient(cfg ClientConfig) (*Client, error) {
	if cfg.Path == "" {
		return nil, errors.New("plugin path is empty")
	}
	if cfg.Logger == nil {
		return nil, errors.New("plugin logger is nil (hashicorp/go-plugin requires it)")
	}

	managed := true
	if !cfg.Managed { //nolint:gosimple // explicit for the comment
		managed = false
	}

	gp := hplugin.NewClient(&hplugin.ClientConfig{
		HandshakeConfig:  Handshake,
		Plugins:          hostPluginSet(cfg.Peer, cfg.Secret),
		Cmd:              exec.Command(cfg.Path),
		AllowedProtocols: []hplugin.Protocol{hplugin.ProtocolGRPC},
		Managed:          managed,
		Logger:           cfg.Logger,
		AutoMTLS:         true,
	})

	rpcClient, err := gp.Client()
	if err != nil {
		gp.Kill()
		return nil, errors.Wrap(err, "failed to establish plugin RPC client")
	}

	raw, err := rpcClient.Dispense(PluginName)
	if err != nil {
		gp.Kill()
		return nil, errors.Wrapf(err, "failed to dispense plugin %q", PluginName)
	}

	// The host-side GRPCClient wraps the stub in scCloudPluginClient so
	// we can carry the SCCore broker stream id out to the Client.
	wrapper, ok := raw.(*scCloudPluginClient)
	if !ok {
		gp.Kill()
		return nil, errors.Errorf("dispensed plugin is of type %T, not *scCloudPluginClient", raw)
	}

	// Start a loopback TCP listener for SCCore (PeerInvoke / ResolveSecret /
	// ResolveCredential). The broker-stream path (sccore_broker_stream)
	// races the plugin's first Dial even with a sync Accept — this TCP
	// endpoint is deterministic. One listener per plugin.
	sccoreAddr, sccoreStop, err := startSCCoreListener(NewCallbackServer(cfg.Peer, cfg.Secret))
	if err != nil {
		gp.Kill()
		return nil, errors.Wrap(err, "start SCCore TCP endpoint for plugin")
	}

	return &Client{
		gpClient:           gp,
		stub:               wrapper.stub,
		sccoreBrokerStream: wrapper.brokerID,
		sccoreAddress:      sccoreAddr,
		sccoreStop:         sccoreStop,
	}, nil
}

// startSCCoreListener binds a loopback TCP port and serves the SCCore
// gRPC service on it. The returned address is passed to the plugin
// via RequestHeader.sccore_address.
func startSCCoreListener(cb *CallbackServer) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	// Plaintext on 127.0.0.1 only (ephemeral port, never exposed off-host):
	// the plugin subprocess dials this address on the same machine.
	s := grpc.NewServer()
	scpluginv1.RegisterSCCoreServer(s, cb)
	go func() { _ = s.Serve(ln) }()
	return ln.Addr().String(), func() {
		s.GracefulStop()
	}, nil
}

// NewClientWithStub wraps an already-connected (or fake) gRPC stub, without
// spawning a plugin binary. It exists so callers outside this package can
// exercise the SC-core-side dispatch wrappers — the pluginRegistrar sidecars in
// particular — against a stub, which is otherwise impossible because `stub` is
// unexported. Close() on such a Client is a no-op: there is no subprocess.
func NewClientWithStub(stub scpluginv1.SCCloudPluginClient) *Client {
	return &Client{stub: stub}
}

// SccoreBrokerStream is the go-plugin broker stream id SC core serves
// its SCCore endpoint on for this plugin. Zero if the Client was built
// from a stub (test harnesses) rather than from a real plugin spawn.
// Sidecars include this in RequestHeader.sccore_broker_stream so the
// plugin knows what to dial for PeerInvoke / ResolveSecret /
// ResolveCredential.
func (c *Client) SccoreBrokerStream() uint32 {
	return c.sccoreBrokerStream
}

// stampHeader fills in fields SC core always knows but each sidecar
// otherwise has to remember to populate — specifically SccoreBrokerStream,
// so a plugin can dial back for PeerInvoke / ResolveSecret /
// ResolveCredential. Called at the top of every RPC wrapper below.
// No-op when h is nil (defensive — every real caller passes a header).
func (c *Client) stampHeader(h *scpluginv1.RequestHeader) {
	if h == nil {
		return
	}
	if h.SccoreAddress == "" {
		h.SccoreAddress = c.sccoreAddress
	}
	if h.SccoreBrokerStream == 0 {
		h.SccoreBrokerStream = c.sccoreBrokerStream
	}
}

// Schema returns the plugin's advertised schema. Called once at SC core startup
// after a plugin is spawned, before any dispatch to that plugin.
func (c *Client) Schema(ctx context.Context, header *scpluginv1.RequestHeader) (*scpluginv1.SchemaResponse, error) {
	c.stampHeader(header)
	return c.stub.Schema(ctx, &scpluginv1.SchemaRequest{Header: header})
}

// Provider calls through to the plugin's Provider RPC — registers the explicit
// pulumi:providers:<pkg> resource against the shared Pulumi monitor.
func (c *Client) Provider(ctx context.Context, req *scpluginv1.ProviderRequest) (*scpluginv1.ProviderResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.Provider(ctx, req)
}

// Provision calls through to the plugin's Provision RPC — the main workhorse.
func (c *Client) Provision(ctx context.Context, req *scpluginv1.ProvisionRequest) (*scpluginv1.ProvisionResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.Provision(ctx, req)
}

// InitStateStore calls through to the plugin's InitStateStore RPC.
func (c *Client) InitStateStore(ctx context.Context, req *scpluginv1.InitStateStoreRequest) (*scpluginv1.InitStateStoreResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.InitStateStore(ctx, req)
}

// InitSecretsProvider calls through to the plugin's InitSecretsProvider RPC.
func (c *Client) InitSecretsProvider(ctx context.Context, req *scpluginv1.InitSecretsProviderRequest) (*scpluginv1.InitSecretsProviderResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.InitSecretsProvider(ctx, req)
}

// ComputeProcess calls through to the plugin's ComputeProcess RPC.
func (c *Client) ComputeProcess(ctx context.Context, req *scpluginv1.ComputeProcessRequest) (*scpluginv1.ComputeProcessResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.ComputeProcess(ctx, req)
}

// PreProvision calls through to the plugin's PreProvision RPC — fired
// by SC core's component dispatch when the plugin advertises
// `SchemaResponse.supports_pre_provision = true` and the resource is
// a Component (`IsComponentResourceType`). The plugin runs cloud-SDK
// lookups in its own Pulumi context and returns tpl extensions +
// env vars SC core registers on the shared ComputeContextCollector.
func (c *Client) PreProvision(ctx context.Context, req *scpluginv1.PreProvisionRequest) (*scpluginv1.PreProvisionResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.PreProvision(ctx, req)
}

// ConvertStackConfig asks the plugin to turn a merged StackConfig*
// into its typed Input. SC core dials this when
// api.IsPluginOwnedType(templateType) returns a binding whose
// PluginName matches this Client's plugin — see pkg/api/client.go's
// Prepare*ForDeploy branches.
func (c *Client) ConvertStackConfig(ctx context.Context, req *scpluginv1.ConvertStackConfigRequest) (*scpluginv1.ConvertStackConfigResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.ConvertStackConfig(ctx, req)
}

// ProvisionRegistrar calls through to the plugin's ProvisionRegistrar RPC.
func (c *Client) ProvisionRegistrar(ctx context.Context, req *scpluginv1.ProvisionRegistrarRequest) (*scpluginv1.ProvisionRegistrarResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.ProvisionRegistrar(ctx, req)
}

// PreDestroy calls through to the plugin's PreDestroy RPC.
func (c *Client) PreDestroy(ctx context.Context, req *scpluginv1.PreDestroyRequest) (*scpluginv1.PreDestroyResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.PreDestroy(ctx, req)
}

// NewDnsRecord calls through to the plugin's NewDnsRecord RPC (Phase 1b).
func (c *Client) NewDnsRecord(ctx context.Context, req *scpluginv1.NewDnsRecordRequest) (*scpluginv1.NewDnsRecordResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.NewDnsRecord(ctx, req)
}

// NewOverrideHeaderRule calls through to the plugin's NewOverrideHeaderRule RPC (Phase 1b).
func (c *Client) NewOverrideHeaderRule(ctx context.Context, req *scpluginv1.NewOverrideHeaderRuleRequest) (*scpluginv1.NewOverrideHeaderRuleResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.NewOverrideHeaderRule(ctx, req)
}

// ProvisionDomainForEndpoint calls through to the plugin's ProvisionDomainForEndpoint RPC (Phase 1b).
func (c *Client) ProvisionDomainForEndpoint(ctx context.Context, req *scpluginv1.ProvisionDomainForEndpointRequest) (*scpluginv1.ProvisionDomainForEndpointResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.ProvisionDomainForEndpoint(ctx, req)
}

// VmHosts calls through to the plugin's VmHosts RPC (Phase 1d) — the plugin
// creates the machines of one `type: vm` resource and returns reachable hosts.
//
// The returned facts carry URN references rather than values for anything the
// plugin does not know yet; pkg/clouds/pulumi/vm turns them back into Outputs with
// pkg/plugin/outputref.go.
func (c *Client) VmHosts(ctx context.Context, req *scpluginv1.VmHostsRequest) (*scpluginv1.VmHostsResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.VmHosts(ctx, req)
}

// LogStream opens the plugin's progress-event stream. SC core calls this
// once per plugin after Schema() returns, then forwards each event to its
// logger. The stream naturally ends when the plugin exits OR when the
// caller cancels ctx. Caller is responsible for draining in a goroutine.
func (c *Client) LogStream(ctx context.Context, req *scpluginv1.LogStreamRequest) (scpluginv1.SCCloudPlugin_LogStreamClient, error) {
	return c.stub.LogStream(ctx, req)
}

// PluginInvoke calls through to the plugin's PluginInvoke RPC — the
// capability dispatcher (sc-components-plugin-peer-invoke slice). SC
// core's peer broker invokes this when forwarding a cross-plugin
// capability call; the broker enforces capability advertisement
// before the call is made, so a plugin receiving this RPC can trust
// that its SchemaResponse.peer_capabilities list the capability.
func (c *Client) PluginInvoke(ctx context.Context, req *scpluginv1.PluginInvokeRequest) (*scpluginv1.PluginInvokeResponse, error) {
	c.stampHeader(req.GetHeader())
	return c.stub.PluginInvoke(ctx, req)
}

// Close terminates the plugin subprocess. Safe to call more than once.
func (c *Client) Close() {
	if c.sccoreStop != nil {
		c.sccoreStop()
	}
	if c.gpClient != nil {
		c.gpClient.Kill()
	}
}
