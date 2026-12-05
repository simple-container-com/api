// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// PeerDispatcher is the host-side route from one plugin's PeerInvoke call
// to another plugin's regular SCCloudPlugin RPC. SC core implements this
// against its loaded-plugins registry (`preEnginePluginBundle.clients`
// in pkg/clouds/pulumi/plugin_preengine.go).
//
// `pluginName` is the plugin's advertised name — the key SC core stores
// in its registry on load. `rpcName` is the SCCloudPlugin method name,
// case-sensitive (e.g. "Provision", "NewDnsRecord"). The payload is
// proto wire bytes; the dispatcher unmarshals into the right request
// type, calls the stub, and marshals the response.
//
// D8 of 06-decisions.md: a direct plugin-to-plugin connection was
// rejected in favour of this broker pattern. SC core is the only entity
// that knows every plugin's identity and credentials.
type PeerDispatcher interface {
	DispatchPeer(ctx context.Context, pluginName, rpcName string, payload []byte) ([]byte, error)
}

// SecretResolver serves ResolveSecret for one plugin. Core's implementation
// is SecretGrants.ResolverFor (secret_resolver.go).
type SecretResolver interface {
	ResolveSecret(ctx context.Context, req *scpluginv1.ResolveSecretRequest) (*scpluginv1.ResolveSecretResponse, error)
}

// CredentialResolver has no core-side implementation yet; ResolveCredential
// answers Unimplemented.
type CredentialResolver interface {
	ResolveCredential(ctx context.Context, req *scpluginv1.ResolveCredentialRequest) (*scpluginv1.ResolveCredentialResponse, error)
}

// CallbackServer implements SCCoreServer. SC core registers one of
// these per spawned plugin, exposed over the hashicorp/go-plugin broker
// at the stream id passed in RequestHeader.sccore_broker_stream.
//
// Fields are set per-plugin by NewCallbackServer, so the server instance
// identifies the calling plugin. Nil fields answer Unimplemented.
type CallbackServer struct {
	scpluginv1.UnimplementedSCCoreServer

	// Peer dispatches a PeerInvoke to another plugin via SC core's
	// loaded-plugins registry. Nil → PeerInvoke returns Unimplemented.
	Peer PeerDispatcher

	// Secret is bound to this plugin's identity. Nil → ResolveSecret
	// returns Unimplemented.
	Secret SecretResolver
	// Credential is not wired yet.
	Credential CredentialResolver
}

// NewCallbackServer builds the SCCore impl SC core serves per-plugin.
func NewCallbackServer(peer PeerDispatcher, secret SecretResolver) *CallbackServer {
	return &CallbackServer{Peer: peer, Secret: secret}
}

// PeerInvoke is the composite-plugin broker. Looks the target plugin
// up by name and dispatches rpc_name against its client stub.
func (s *CallbackServer) PeerInvoke(ctx context.Context, req *scpluginv1.PeerInvokeRequest) (*scpluginv1.PeerInvokeResponse, error) {
	if s.Peer == nil {
		return &scpluginv1.PeerInvokeResponse{
			Error: "PeerInvoke is not wired on this SC core — Phase 1e PR 3 is the first release that supports composite plugins",
		}, nil
	}
	if req.GetPluginName() == "" {
		return &scpluginv1.PeerInvokeResponse{Error: "PeerInvoke requires plugin_name"}, nil
	}
	if req.GetRpcName() == "" {
		return &scpluginv1.PeerInvokeResponse{Error: "PeerInvoke requires rpc_name"}, nil
	}
	// TODO Phase 1e+ : validate req.GetRunToken() against the token the
	// calling plugin was issued, so a rogue plugin cannot impersonate a
	// peer. Today SC core trusts the calling plugin because it spawned
	// it, which is a weaker guarantee than the token check promises.
	out, err := s.Peer.DispatchPeer(ctx, req.GetPluginName(), req.GetRpcName(), req.GetPayload())
	if err != nil {
		return &scpluginv1.PeerInvokeResponse{Error: err.Error()}, nil
	}
	return &scpluginv1.PeerInvokeResponse{Payload: out}, nil
}

// ResolveSecret answers PermissionDenied for a name outside the plugin's
// grant and NotFound for a granted name the deploy cannot open. run_token
// is not checked: core does not mint one, and the server instance already
// identifies the plugin.
func (s *CallbackServer) ResolveSecret(ctx context.Context, req *scpluginv1.ResolveSecretRequest) (*scpluginv1.ResolveSecretResponse, error) {
	if s.Secret == nil {
		return nil, status.Error(codes.Unimplemented, "ResolveSecret is not wired for this plugin")
	}
	return s.Secret.ResolveSecret(ctx, req)
}

// ResolveCredential is not implemented by core yet.
func (s *CallbackServer) ResolveCredential(ctx context.Context, req *scpluginv1.ResolveCredentialRequest) (*scpluginv1.ResolveCredentialResponse, error) {
	if s.Credential == nil {
		return nil, status.Error(codes.Unimplemented, "ResolveCredential is not implemented by this SC core")
	}
	return s.Credential.ResolveCredential(ctx, req)
}

// MarshalPeerPayload is a convenience for a PeerDispatcher implementation:
// marshal a response message into the bytes PeerInvokeResponse expects.
func MarshalPeerPayload(resp proto.Message) ([]byte, error) {
	if resp == nil {
		return nil, nil
	}
	return proto.Marshal(resp)
}

// UnmarshalPeerPayload is the matching convenience for a PeerDispatcher:
// unmarshal the request payload into a typed message chosen by rpc_name.
func UnmarshalPeerPayload(payload []byte, into proto.Message) error {
	return proto.Unmarshal(payload, into)
}
