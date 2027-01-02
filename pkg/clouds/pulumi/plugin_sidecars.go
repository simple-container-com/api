// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	pulumiVm "github.com/simple-container-com/api/pkg/clouds/pulumi/vm"
	scPlugin "github.com/simple-container-com/api/pkg/plugin"
	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
	"github.com/simple-container-com/api/pkg/util/gitid"
)

// sidecar factories, one per pApi surface. Each produces a function with the
// correct in-tree signature; the function closures over the plugin client +
// a type token, and at call time dispatches to the plugin via gRPC.
//
// In-engine sidecars (Provision, Provider, Registrar, ComputeProcess) require
// the pluginSession's MonitorProxy address — read from the package-level
// activeSession at call time. If activeSession is nil (sidecar called outside
// the inline RunFunc), the sidecar returns a clear error rather than crashing.

// --- state-store sidecar (unchanged shape) ---

func (b *preEnginePluginBundle) makeStateStoreSidecar(cli *scPlugin.Client, pluginName, typeToken string) pApi.InitStateStoreFunc {
	return func(ctx context.Context, authCfg api.StateStorageConfig, log logger.Logger) error {
		resp, err := cli.InitStateStore(ctx, &scpluginv1.InitStateStoreRequest{
			Header:         &scpluginv1.RequestHeader{},
			StateStoreType: typeToken,
			Config:         serializeConfigToInputs(authCfg),
		})
		if err != nil {
			return errors.Wrapf(err, "plugin %q InitStateStore(%q)", pluginName, typeToken)
		}
		for k, v := range resp.GetEnv() {
			if sv := v.GetStringValue(); sv != "" {
				if err := os.Setenv(k, sv); err != nil {
					log.Warn(ctx, "set env %q from plugin %q: %v", k, pluginName, err)
				}
			}
		}
		if url := resp.GetBackendUrl(); url != "" {
			if err := os.Setenv("PULUMI_BACKEND_URL", url); err != nil {
				log.Warn(ctx, "set PULUMI_BACKEND_URL from plugin %q: %v", pluginName, err)
			}
		}
		log.Info(ctx, "plugin %q initialised state-store type %q at %q", pluginName, typeToken, resp.GetBackendUrl())
		return nil
	}
}

// --- secrets-provider sidecar ---

// secretsProviderRequest carries the provisioner's secrets-provider config to
// the plugin. Without it a plugin that needs a key name has nothing to build
// the provider URL from.
func secretsProviderRequest(typeToken string, cfg any) *scpluginv1.InitSecretsProviderRequest {
	return &scpluginv1.InitSecretsProviderRequest{
		Header:              &scpluginv1.RequestHeader{},
		SecretsProviderType: typeToken,
		Config:              serializeConfigToInputs(cfg),
	}
}

func (b *preEnginePluginBundle) makeSecretsProviderSidecar(cli *scPlugin.Client, pluginName, typeToken string) pApi.InitSecretsProviderFunc {
	return func(ctx context.Context, cfg any, log logger.Logger) (string, string, map[string]string, error) {
		resp, err := cli.InitSecretsProvider(ctx, secretsProviderRequest(typeToken, cfg))
		if err != nil {
			return "", "", nil, errors.Wrapf(err, "plugin %q InitSecretsProvider(%q)", pluginName, typeToken)
		}
		envMap := map[string]string{}
		for k, v := range resp.GetEnv() {
			if sv := v.GetStringValue(); sv != "" {
				envMap[k] = sv
			}
		}
		log.Info(ctx, "plugin %q initialised secrets-provider type %q (url=%q)", pluginName, typeToken, resp.GetProviderUrl())
		return resp.GetProviderUrl(), resp.GetPassphrase(), envMap, nil
	}
}

// --- resource sidecar (same as existing pluginProvisionFunc) ---

func (b *preEnginePluginBundle) makeResourceSidecar(cli *scPlugin.Client, pluginName, typeToken string) pApi.ProvisionFunc {
	return func(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, params pApi.ProvisionParams) (*api.ResourceOutput, error) {
		// SC Components dispatch — slice 1a of the sc-components-platform
		// milestone. If this resource type is in ComponentResourceTypes
		// (the plugin advertised it via SchemaResponse.component_resource_types),
		// its config carries `deployTo:` naming one of the parent's templates:
		// core dispatches that template's own ProvisionFunc here, THEN falls
		// through so the plugin's Provision RPC runs and sees the dispatched
		// service URL on its dependency outputs. See
		// the sc-components-platform design notes §P1.
		//
		// Dispatch is set-membership on a Schema-advertised string, NOT a
		// Go-interface assertion on the config value — the production sc
		// binary can't link plugin /api modules, so plugin-owned configs
		// arrive as opaque *api.PluginFieldConfig and no core-defined
		// interface could ever match. See the operator memory
		// `interface_assertion_against_plugin_owned_value_fails_in_prod`.
		if pApi.IsComponentResourceType(input.Descriptor.Type) {
			// PreProvision — the generic "lookup before template
			// dispatch" seam. Fires only when the plugin advertised
			// `supports_pre_provision = true` in Schema. The RPC
			// runs in the plugin's Pulumi context (cloud-SDK lookups
			// legal there; SC core stays cloud-blind). Returned tpl
			// extensions + env vars land on the shared ComputeContext
			// collector so a `${resource:<name>.<key>}` in the merged
			// env map resolves at ResolvePlaceholders time (deploy.go:202
			// + the idempotent re-pass below). See
			// the plugin-preprovision-rpc design notes.
			if pApi.PluginSupportsPreProvision(pluginName) {
				if err := b.invokePreProvision(ctx, cli, pluginName, typeToken, input, params); err != nil {
					return nil, errors.Wrapf(err, "component %q (%s): PreProvision", input.Descriptor.Name, input.Descriptor.Type)
				}
			}
			dispatched, mergedRaw, err := b.dispatchComponentTemplate(ctx, stack, input, params)
			if err != nil {
				return nil, errors.Wrapf(err, "component %q (%s)", input.Descriptor.Name, input.Descriptor.Type)
			}
			// Hand the plugin's OWN Provision the EFFECTIVE config —
			// its ComponentDefaults under the operator's raw — rather
			// than the operator's raw alone. Packed into
			// `ProvisionRequest.component_raw` by the block below, which
			// a non-component Provision leaves unset exactly as before.
			// See dispatchComponentTemplate's second return value.
			input.ComponentRaw = mergedRaw
			// Inject the dispatched template's output as a synthetic sibling
			// dependency so the existing dependency-outputs packer below
			// serializes it to DependencyOutputsJson._deployed_service for the
			// plugin's Provision RPC. The plugin then republishes the URL as
			// its own component-URL output for `uses:` consumers.
			if params.ResourceOutputs == nil {
				params.ResourceOutputs = map[string]*api.ResourceOutput{}
			}
			params.ResourceOutputs[componentDispatchOutputKey] = dispatched
		}
		addr, err := requireMonitorAddr(input.Descriptor.Type)
		if err != nil {
			return nil, err
		}
		if err := b.provisionDomainRegistrar(ctx, pluginName, input, params); err != nil {
			return nil, err
		}
		// Use the api.Stack argument's Name (the childStack name — e.g.
		// "myservice--staging") rather than input.StackParams.StackName
		// (the CLI --stack value — e.g. "myservice"). In-tree drivers
		// receive stack.Name = "<project>--<env>" (via toChildStack +
		// StackNameInEnv in pkg/clouds/pulumi/provisioner.go). An in-plugin
		// resource that names itself off stack.Name — ECR repo, Lambda
		// function, IAM role, API Gateway — would otherwise produce a
		// URN missing the env suffix, breaking the no-destroy invariant.
		stackName := stack.Name
		if stackName == "" {
			stackName, _ = stackAndEnv(input)
		}
		_, env := stackAndEnv(input)
		cliStack, _ := stackAndEnv(input)
		provVersion, provCommit, provRepository := deployIdentity(input)
		req := &scpluginv1.ProvisionRequest{
			Header: &scpluginv1.RequestHeader{
				MonitorAddress: addr,
				// The Pulumi engine's log endpoint. Without it ctx.Log on
				// the plugin's own pctx nil-derefs — pulumi-aws calls
				// ctx.Log.Warn in resolveDeployImageRef's ApplyT when a
				// deploy would ship by tag, and the panic in that
				// background goroutine exits status 2 with no visible
				// trace. The Pulumi engine exports this env var on every
				// RunFunc, so SC core can read it directly.
				EngineAddress: engineAddr(),
				StackName:     stackName,
				// Parent-stack name — see RequestHeader.cli_stack_name in
				// plugin.proto. The plugin uses this to shape
				// `input.StackParams.StackName` for drivers whose state
				// URN carries PARENT prefix (aws secrets, env-var fan-out)
				// while `stack_name` keeps CHILD for the ECR/Lambda URN
				// family #516 fixed.
				CliStackName: cliStack,
				Environment:  env,
				ProjectName:  ctx.Project(),
				ProviderUrns: activeProviderURNs(),
				// Deploy identity — see RequestHeader.deploy_version in
				// plugin.proto. Without these a plugin rebuilding
				// StackParams from this header gets Version "", and every
				// VERSION build-arg SC injects falls back to the driver's
				// "latest" default.
				DeployVersion:    provVersion,
				DeployCommit:     provCommit,
				DeployRepository: provRepository,
				// Preview vs apply. Plugins thread this into
				// sdk.RunInfo.DryRun — see RequestHeader.dry_run in
				// plugin.proto for the 2026-10-31 cloudflare-pages hang
				// that motivated the field.
				DryRun: ctx.DryRun(),
			},
			ResourceType: typeToken,
			ResourceName: input.Descriptor.Name,
			Inputs:       serializeConfigToInputs(input.Descriptor.Config.Config),
			// A compute template (a client stack's deploy) reads the env its
			// `uses:` resources contributed from params.ComputeContext. Without
			// this a plugin template got none of it — no MONGO_*, no bucket env.
			ComputeEnvVars: computeContextToProto(params.ComputeContext),
		}
		// A plugin builds its api.Stack from the request header alone, so the
		// client-level security and imageBuild blocks the image build reads
		// off stack.Client have to travel with the request. Without them a
		// plugin-owned template deploys every image unsigned and unscanned.
		clientCfg, err := stack.Client.PluginClientConfigJSON()
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q Provision(%q): marshal client config", pluginName, typeToken)
		}
		req.ClientConfigJson = clientCfg
		// If the deploying stack has an active registrar backed by a plugin,
		// pack its coordinates so the receiving plugin can proxy DNS back via
		// SCCore.PeerInvoke (D8). pApi.Registrar is a cross-plugin service;
		// without this a plugin's Provision that calls params.Registrar.*
		// nil-dereferences.
		if pr := resolvePluginRegistrar(ctx, params); pr != nil {
			req.RegistrarPluginName = pr.pluginName
			req.RegistrarType = pr.typeToken
			req.RegistrarMainDomain = pr.mainDomain
		}
		// ParentInfo for template Provision: a plugin template whose body
		// reaches into `params.ParentStack.FullReference` (gke-autopilot
		// reading kubeconfig + registry URL, static-website reading the
		// zone's HMAC creds) needs the parent-stack ref across the bus.
		// Same shape as the ComputeProcess sidecar below — json.Marshal
		// when non-nil, plugin side decodes via
		// `runtime.ParentInfoFromProvisionRequest`. Older plugins ignore
		// the field; templates that nil-deref without a guard SIGSEGV
		// loudly per the two-guardrails framing in
		// roadmap item sc-plugin-provisionrequest-missing-parent-info.
		if params.ParentStack != nil {
			b, err := json.Marshal(params.ParentStack)
			if err != nil {
				return nil, errors.Wrapf(err, "plugin %q Provision(%q): marshal ParentStack", pluginName, typeToken)
			}
			req.ParentInfoJson = b
		}
		// Dependency outputs for resources whose config implements
		// api.WithParentDependencies: pack the sibling-published outputs so the
		// plugin's Provision body can read them. The flat `dependency_outputs`
		// proto field (:683 on ProvisionRequest) can't carry the per-value
		// secret flag or nested shape #569 added; the JSON blob does.
		//
		// Only plugin-owned sibling Refs (*api.PluginResourceOutput, produced
		// by harvestPluginOutputs) are packable — in-tree Refs are typed Go
		// structs whose shape the receiving plugin doesn't know how to unmarshal.
		// An in-tree dep without a PluginResourceOutput Ref is dropped silently
		// here; the plugin body sees it as absent and errors with its own
		// resource-not-in-outputs message. That matches the pre-#569 silent
		// behaviour and keeps the plugin bus free of in-tree Go struct shapes.
		if len(params.ResourceOutputs) > 0 {
			depOuts := map[string]*api.PluginResourceOutput{}
			for name, rOut := range params.ResourceOutputs {
				if rOut == nil {
					continue
				}
				if plOut, ok := rOut.Ref.(*api.PluginResourceOutput); ok && plOut != nil {
					depOuts[name] = plOut
				}
			}
			if len(depOuts) > 0 {
				b, err := json.Marshal(depOuts)
				if err != nil {
					return nil, errors.Wrapf(err, "plugin %q Provision(%q): marshal dependency outputs", pluginName, typeToken)
				}
				req.DependencyOutputsJson = b
			}
		}
		// ComponentRaw side-channel (slice 1a.1 of sc-components-platform;
		// design doc §#19 path (b)). Two callers set it, and both pass
		// the MERGED component raw (plugin ComponentDefaults under the
		// operator's config):
		//
		//   - the dispatch above, for the component plugin's own
		//     Provision of an `sc-<name>` resource;
		//   - dispatchComponentTemplate, for the dispatched TEMPLATE
		//     plugin's Provision (aws-lambda & co), which overlays
		//     image/env/ingress on its typed input before building the
		//     cloud resource.
		//
		// Pack it as JSON. Absent on every non-component Provision —
		// plugin sees nil + runs as before.
		if len(input.ComponentRaw) > 0 {
			b, err := json.Marshal(input.ComponentRaw)
			if err != nil {
				return nil, errors.Wrapf(err, "plugin %q Provision(%q): marshal ComponentRaw", pluginName, typeToken)
			}
			req.ComponentRaw = b
		}
		resp, err := cli.Provision(ctx.Context(), req)
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q Provision(%q, %q)", pluginName, typeToken, input.Descriptor.Name)
		}
		// Drain buffer: after the plugin's Provision returns, pulumi-aws
		// (and any other driver with lazy ApplyT chains) still has
		// background goroutines whose closures fire on outputs that
		// resolve during preview finalisation — Function URL,
		// RepositoryUrl, Image.ImageUri. Those goroutines call
		// RegisterResource against the monitor that SC core owns.
		// Returning from this sidecar too fast lets SC core's deploy
		// program progress into finalisation while the plugin's
		// goroutines are mid-registration; the engine then detects
		// a dropped RPC and errors with
		// "waiting for RPCs: error reading from server: EOF".
		//
		// pApi.Registrar's own methods already return promptly because
		// the registrar plugin is a different process; the race is
		// specifically with the driver's self-registered sub-resources.
		//
		// The buffer is bounded so a legitimate slow plugin surfaces as
		// a timeout rather than silent hang. 10s is comfortably above
		// what pulumi-aws's typical Lambda provisioning needs post-RPC.
		// This is option B in the plugin-drain plan; the proper fix
		// (an AwaitDrain RPC the plugin implements with ctx.wait()) is
		// a follow-up — option C.
		time.Sleep(provisionDrainBuffer)

		// Lift the plugin's exports into THIS context's exports map. The
		// plugin's `pctx.Export(k, v)` only stashes into the plugin's own
		// pctx — which SC core never closes, so Pulumi never fires the
		// corresponding RegisterResourceOutputs for them and the parent
		// stack root ends up with zero plugin resource outputs. The compute
		// processor downstream reads parent outputs via StackReference, so
		// a `uses: [mongodb]` client stack sees empty strings for the
		// project id, mongo URI, etc. and refuses.
		//
		// Fix: plugins populate ProvisionResponse.Outputs on their way out
		// (reading back pctx.GetCurrentExportMap() after draining), and SC
		// core re-exports those keys HERE, on its OWN ctx. That lands them
		// in the parent stack root's RegisterResourceOutputs call at the
		// end of this update, exactly like the in-tree code did pre-split.
		//
		// Live-caught 2026-10-31 after the mongodb cascade recovery:
		// a parent stack had 6 output keys, all templates — no plugin
		// resource exports at all (the aws bucket exports were also
		// missing; they just hadn't bitten because pre-split cached
		// outputs still carried them for existing consumers). The next
		// client stack's first `uses: [mongodb]` deploy after the adopt
		// caught it clean.
		//
		// Older plugins that don't populate Outputs just send an empty
		// map; this loop is a no-op for them. New plugins pick up the
		// convention incrementally.
		//
		// The same harvest feeds the in-memory sibling path: a resource
		// provisioned after this one, having declared it in
		// DependsOnResources(), reads these values off .Ref below instead
		// of going through a StackReference — which, into the stack being
		// provisioned right now, would be a cycle rather than a slow path.
		pluginOuts := harvestPluginOutputs(resp.GetOutputs())
		warnSecretComponentOutputs(ctx.Context(), b.log, pluginName, input.Descriptor, pluginOuts)
		for k, v := range pluginOuts {
			// Preserve the Secret flag the plugin set on this InputValue.
			// Without wrapping with sdk.ToSecret, a plaintext access key
			// / password / token that the plugin's own
			// `pulumi.ToSecret(...)`-marked Output flagged as secret would
			// land in the parent stack root as a bare string — readable
			// via `pulumi stack output` by anything with state-bucket
			// access, and printed plaintext in preview + apply logs. The
			// aws plugin's AccessKey.Secret and ECR auth password both
			// hit this on the first harvest. See InputValue.secret in
			// plugin.proto (field 10) — plugins set it when wrapping a
			// secret output; SC core honours it here.
			out := sdk.Any(v.Value)
			if v.Secret {
				ctx.Export(k, sdk.ToSecret(out))
			} else {
				ctx.Export(k, out)
			}
		}

		return &api.ResourceOutput{Ref: &api.PluginResourceOutput{
			PluginName: pluginName,
			Urn:        resp.GetUrn(),
			Outputs:    pluginOuts,
		}}, nil
	}
}

// harvestPluginOutputs converts a plugin's ProvisionResponse.Outputs into plain Go
// values, keeping the per-value `secret` flag with each one.
//
// A value in a shape core cannot represent as a plain Go value is dropped rather
// than recorded as a zero: a consumer that asks for it gets "published no output
// X", which is true and actionable, instead of an empty string that reads like the
// plugin published one.
func harvestPluginOutputs(outs map[string]*scpluginv1.InputValue) map[string]api.PluginOutputValue {
	harvested := make(map[string]api.PluginOutputValue, len(outs))
	for k, v := range outs {
		plain, ok := scPlugin.InputValueToPlain(v)
		if !ok {
			continue
		}
		harvested[k] = api.PluginOutputValue{Value: plain, Secret: v.GetSecret()}
	}
	return harvested
}

// provisionDrainBuffer is how long the sidecar waits after cli.Provision
// returns before letting SC core's deploy move on. See the comment
// at the call site above for the full rationale.
var provisionDrainBuffer = 10 * time.Second

// provisionDomainRegistrar makes sure the plugin holds the registrar for the client
// stack's `domain:` before its Provision runs.
//
// With several registrars core builds each one lazily, the first time it writes a
// record in that zone itself. A plugin compute template publishes the stack's domain
// on its own side, with a registrar it received over ProvisionRegistrar — and since
// core never touched that zone, it never sent one: the yandex plugin answered a
// yc-serverless-container with `domain: x.simple-forge.ru` with "no registrar for
// domain" (and before sc-plugin-yandex#6, a nil-pointer panic).
//
// Only a registrar of a type THIS plugin serves is resolved. A domain whose zone
// belongs to another registrar (e.g. Cloudflare in front of a YC container) is left
// for the plugin to refuse with its own error, and core does not construct a
// registrar the deploy would otherwise never have touched.
// Every `return nil` below says WHY, at DEBUG. That is not decoration: this
// function has four of them, none of them used to say anything, and the only
// thing an operator saw was the downstream plugin's refusal naming a
// CONSEQUENCE ("no yc-dns registrar initialised that serves X"). Finding which
// of the four had fired took three releases and two misaimed fixes on
// 2026-11-09. One run with these lines would have ended it in minutes.
//
// DEBUG rather than INFO because the no-op cases are the common ones — most
// dispatches legitimately take an early return — so this is for `sc -v` when
// something is wrong, not for every deploy log.
func (b *preEnginePluginBundle) provisionDomainRegistrar(ctx *sdk.Context, pluginName string, input api.ResourceInput, params pApi.ProvisionParams) error {
	log := func(format string, args ...any) {
		if b.log == nil {
			return
		}
		b.log.Debug(ctx.Context(), "registrar dispatch for plugin %q: "+format, append([]any{pluginName}, args...)...)
	}
	multi, ok := params.Registrar.(*multiRegistrar)
	if !ok {
		// A single registrar is built eagerly by initRegistrar, so the plugin
		// already has it — true when the stack declares one registrar, and the
		// reason this is a no-op rather than a failure.
		log("stack has a single registrar (%T), which initRegistrar already built and handed over — nothing to dispatch", params.Registrar)
		return nil
	}
	domain := stackConfigDomain(input.Descriptor.Config.Config)
	if domain == "" {
		// A worker-only stack publishes nothing and needs no registrar. It is
		// ALSO what a domain core failed to read looks like, which is why the
		// Go type is logged: `*api.PluginPreparedInput` with no domain means
		// the value never reached core, not that the operator omitted it.
		log("no domain on resource %q (config is %T) — worker-only stack, or the domain did not reach core", input.Descriptor.Name, input.Descriptor.Config.Config)
		return nil
	}
	regType, err := multi.RegistrarTypeFor(domain)
	if err != nil {
		log("no registrar resolves domain %q: %v", domain, err)
		return nil
	}
	if !b.pluginServesRegistrarType(pluginName, regType) {
		// The gate that fired on 2026-11-09: the domain resolved to
		// Cloudflare's registrar while the dispatch was to the yandex plugin,
		// so core correctly declined to hand yandex a registrar it does not
		// serve — and said nothing, leaving the plugin to refuse later with an
		// error about a registrar it had never been offered.
		log("domain %q resolves to registrar type %q, which this plugin does not serve (it serves %v) — not dispatching",
			domain, regType, b.registrarTypesOf(pluginName))
		return nil
	}
	log("dispatching registrar type %q for domain %q", regType, domain)
	if _, err := multi.RegistrarFor(ctx, domain); err != nil {
		return errors.Wrapf(err, "failed to provision registrar %q for domain %q to plugin %q", regType, domain, pluginName)
	}
	return nil
}

// registrarTypesOf is the diagnostic counterpart of
// pluginServesRegistrarType: when the answer is "no", the operator needs to
// see what the plugin DOES serve to tell a misconfiguration from a routing
// fault.
func (b *preEnginePluginBundle) registrarTypesOf(pluginName string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	schema, ok := b.schemas[pluginName]
	if !ok {
		return nil
	}
	return schema.GetRegistrarTypes()
}

func (b *preEnginePluginBundle) pluginServesRegistrarType(pluginName, regType string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	schema, ok := b.schemas[pluginName]
	if !ok {
		return false
	}
	for _, t := range schema.GetRegistrarTypes() {
		if t == regType {
			return true
		}
	}
	return false
}

// stackConfigDomain reads `stackConfig.domain` off a compute template's input — the
// shape SC core converts a client stack into (the template's config plus the client's
// whole stackConfig). It goes through JSON, as the bus does, since the input is a
// plugin-typed struct core has no static type for.
func stackConfigDomain(cfg any) string {
	if cfg == nil {
		return ""
	}
	// A plugin-owned template FIRST, and by type-assertion rather than through
	// JSON, because JSON cannot see it: api.PluginPreparedInput has a
	// MarshalJSON that returns the plugin's Input alone, so core's own fields
	// on that struct are structurally invisible to any probe over marshalled
	// bytes. That is the documented contract of the type — the interface
	// methods are what Go code sees via type-assertion, while the fields exist
	// for the placeholders reflect walker — and it is already how
	// OverriddenBaseZone / Uses / DependsOnResources are consumed.
	//
	// This is the arm that fixes the apex-domain staging stack. A plugin-owned
	// template's descriptor carries a PluginPreparedInput, never the client's
	// `{"stackConfig":{…}}`, so the JSON arms below were being handed the wrong
	// object and returned "" — leaving provisionDomainRegistrar on its early
	// return and the yandex plugin refusing with `no yc-dns registrar
	// initialised that serves "simple-forge.ru"`, on a binary that already
	// contained api#587 (v2026.11.41 / 2d72edfa).
	if aware, ok := cfg.(interface{ StackConfigDomain() string }); ok {
		if domain := aware.StackConfigDomain(); domain != "" {
			return domain
		}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	// TWO spellings, and the second one is not redundant.
	//
	// `StackConfigStatic.Site` is a NAMED field tagged `json:",inline"
	// yaml:",inline"`, and encoding/json has no `,inline`: on a named field
	// it reads the tag as "no rename, plus an option I do not recognise" and
	// keeps the Go field name. So a static website's config marshals as
	// `{"stackConfig":{"bundleDir":…,"Site":{"domain":"…"}}}` — the domain is
	// NESTED under a capital `Site`, while a compose or single-image config
	// carries it flat. Only yaml.v3 honours the tag and flattens it.
	//
	// Live-caught 2026-11-09 on an apex-domain staging stack: this probe
	// returned "" for a `yc-static-website`, so
	// provisionDomainRegistrar took its `domain == ""` early return, the
	// plugin never received ProvisionRegistrar, and the yandex plugin
	// refused with `no yc-dns registrar initialised that serves
	// "simple-forge.ru"` — a parent whose server.yaml declared that
	// registrar and had just provisioned green. Nothing about the plugin's
	// lifecycle was wrong; core simply could not see the domain. Cloudflare
	// never showed it because the stacks in front of it declare `domain:`
	// flat.
	//
	// The `Site` arm becomes dead the day that field is embedded or named on
	// both tags — see
	// roadmap item plugin-bus-json-yaml-inline-tag-asymmetry,
	// which proposes rejecting the tag outright. Delete it then; until then
	// it is the difference between a landing that deploys and one that does
	// not.
	var probe struct {
		// Top level: a plugin-owned template. The descriptor carries an
		// api.PluginPreparedInput, whose Domain_ core sets from the
		// pre-conversion client config — see that field's doc for why the
		// plugin's own Input cannot be read for this. There is no
		// `stackConfig` key anywhere in that object, which is why the two
		// arms below never matched for a `yc-static-website` and
		// the apex-domain staging stack kept being refused its registrar.
		Domain      string `json:"domain"`
		StackConfig struct {
			// Flat: compose and single-image client configs.
			Domain string `json:"domain"`
			// Nested: StackConfigStatic keeps it inside a NAMED field tagged
			// `json:",inline"`, which encoding/json does not inline, so it
			// marshals under a capital `Site`. Reachable only on the non-
			// plugin-owned (in-tree) static path now that plugin-owned
			// templates answer from the top-level field above; kept because
			// that path still exists and costs one struct field.
			Site struct {
				Domain string `json:"domain"`
			} `json:"Site"`
		} `json:"stackConfig"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return ""
	}
	for _, candidate := range []string{
		probe.Domain,
		probe.StackConfig.Domain,
		probe.StackConfig.Site.Domain,
	} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

// --- provider sidecar: plugin creates pulumi:providers:<pkg> via monitor ---

func (b *preEnginePluginBundle) makeProviderSidecar(cli *scPlugin.Client, pluginName, typeToken string) pApi.ProvisionFunc {
	return func(ctx *sdk.Context, _ api.Stack, input api.ResourceInput, _ pApi.ProvisionParams) (*api.ResourceOutput, error) {
		addr, err := requireMonitorAddr(input.Descriptor.Type)
		if err != nil {
			return nil, err
		}
		stackName, env := stackAndEnv(input)
		resp, err := cli.Provider(ctx.Context(), &scpluginv1.ProviderRequest{
			// No deploy identity here: a provider sidecar builds a cloud
			// provider and has no use for the version of the thing being
			// deployed. Keeping it off also keeps the git lookups out of
			// a path that runs once per provider per stack.
			Header: &scpluginv1.RequestHeader{
				MonitorAddress: addr, StackName: stackName, Environment: env, DryRun: ctx.DryRun(),
				ProjectName: ctx.Project(),
			},
			ProviderType:         typeToken,
			ProviderResourceName: input.Descriptor.Name,
			Inputs:               serializeConfigToInputs(input.Descriptor.Config.Config),
		})
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q Provider(%q)", pluginName, typeToken)
		}
		// Record the provider URN so later resource dispatches see it in
		// RequestHeader.provider_urns — matches 04 §3's auto-pin shape.
		recordProviderURN(typeToken, resp.GetProviderUrn())
		// Return a ref that satisfies initProvider's sdk.ProviderResource cast
		// via a thin wrapper. The pluginProviderResource type carries the URN
		// SC-core-side so downstream code that passes it to Pulumi
		// RegisterResource options routes correctly.
		return &api.ResourceOutput{Ref: newPluginProviderResource(ctx, resp.GetProviderUrn())}, nil
	}
}

// --- registrar sidecar: plugin creates DNS resources via monitor ---

func (b *preEnginePluginBundle) makeRegistrarSidecar(cli *scPlugin.Client, pluginName, typeToken string) pApi.RegistrarFunc {
	return func(sdkCtx *sdk.Context, desc api.RegistrarDescriptor, params pApi.ProvisionParams) (pApi.Registrar, error) {
		addr, err := requireMonitorAddr(typeToken)
		if err != nil {
			return nil, err
		}
		// Serialize the registrar config into the plugin bus input map.
		// Handle both cases: PluginFieldConfig passthrough (for `:`-prefixed
		// types) and typed configs produced when the plugin's /api module
		// registered a provider-config reader (type sans `:`). JSON round-trip
		// handles both uniformly.
		configMap := serializeConfigToInputs(desc.Config.Config)
		// Forward the deploying stack's preferred base zone. An in-tree
		// registrar reads this straight off params.DnsPreference; a plugin one
		// can only see it if we put it on the wire. Dropping it made the
		// catch-all registrar's configured zone win, so a green deploy wrote
		// the record into the wrong zone and DELETED the live one — see
		// base_dns_zone in plugin.proto.
		var baseDnsZone string
		if params.DnsPreference != nil {
			baseDnsZone = params.DnsPreference.BaseZone
		}
		resp, err := cli.ProvisionRegistrar(sdkCtx.Context(), &scpluginv1.ProvisionRegistrarRequest{
			Header:        &scpluginv1.RequestHeader{MonitorAddress: addr, ProjectName: sdkCtx.Project()},
			RegistrarType: typeToken,
			Config:        configMap,
			BaseDnsZone:   baseDnsZone,
		})
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q ProvisionRegistrar(%q)", pluginName, typeToken)
		}
		// Sniff static DNS records off the typed config so ProvisionRecords can
		// fan them out — the plugin bus intentionally drops slices on the
		// serialize path (and the Output-bearing api.DnsRecord fields are not
		// JSON-safe anyway; see pkg/api/dns.go DnsRecord ValueOut).
		var staticRecords []api.DnsRecord
		if rc, ok := desc.Config.Config.(api.RegistrarConfig); ok {
			staticRecords = rc.DnsRecords()
		}
		return &pluginRegistrar{
			mainDomain:           resp.GetMainDomain(),
			multiValueRecordsets: resp.GetMultiValueRecordsets(),
			log:                  params.Log,
			pluginName:           pluginName,
			typeToken:            typeToken,
			cli:                  cli,
			records:              staticRecords,
		}, nil
	}
}

// --- compute processor sidecar ---

func (b *preEnginePluginBundle) makeComputeProcessorSidecar(cli *scPlugin.Client, pluginName, typeToken string) pApi.ComputeProcessorFunc {
	return func(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, collector pApi.ComputeContextCollector, params pApi.ProvisionParams) (*api.ResourceOutput, error) {
		addr, err := requireMonitorAddr(typeToken)
		if err != nil {
			return nil, err
		}
		// Pass the child stack name (`myservice--staging`), not
		// `input.StackParams.StackName` (the CLI --stack value — e.g.
		// `myservice`). The in-tree ComputeProcessor + its initProvider
		// baked `stack.Name` into every resource and the provider URN; a plugin
		// that reads the parent name instead produces a byte-different URN and
		// Pulumi plans a destroy of the live mongodb provider +
		// DatabaseUser + random password on first deploy that moves the type
		// to the plugin bus. Mirrors the same guard the resource sidecar got
		// in #516.
		stackName := stack.Name
		if stackName == "" {
			stackName, _ = stackAndEnv(input)
		}
		_, env := stackAndEnv(input)

		// ParentInfo crosses as JSON — the Go struct carries a nested
		// *api.StackConfigDependencyResource whose shape evolves faster than
		// a hand-written proto message, and the plugin unmarshals back into
		// the same type via api.ParentInfo. Absent / zero ParentStack means
		// no parent (byo context), which is fine on the wire as an empty
		// field.
		var parentInfoJSON []byte
		if params.ParentStack != nil {
			parentInfoJSON, err = json.Marshal(params.ParentStack)
			if err != nil {
				return nil, errors.Wrapf(err, "plugin %q ComputeProcess(%q): marshal ParentStack", pluginName, typeToken)
			}
		}

		// Dependency outputs — pack the same way Provision does so the
		// ComputeProcessor can read the consumer's sibling plugin-owned
		// outputs (mongo-uri, db name, etc.). Lights up sc-component-backup's
		// slice 1d scoped-user plumbing (sc-component-backup 06721b1,
		// design doc §5.2) end-to-end — a `uses: [the-mongo, the-backup]`
		// consumer's deploy walks `MatchConsumerToDatabase` against the
		// outputs below and mints a scoped Atlas user on the fly.
		//
		// Same shape as the Provision-side packer at :216 — only plugin-
		// owned Refs (*api.PluginResourceOutput) cross; in-tree struct
		// Refs stay in-process.
		var depOutsJSON []byte
		if len(params.ResourceOutputs) > 0 {
			depOuts := map[string]*api.PluginResourceOutput{}
			for name, rOut := range params.ResourceOutputs {
				if rOut == nil {
					continue
				}
				if plOut, ok := rOut.Ref.(*api.PluginResourceOutput); ok && plOut != nil {
					depOuts[name] = plOut
				}
			}
			if len(depOuts) > 0 {
				b, err := json.Marshal(depOuts)
				if err != nil {
					return nil, errors.Wrapf(err, "plugin %q ComputeProcess(%q): marshal dependency outputs", pluginName, typeToken)
				}
				depOutsJSON = b
			}
		}

		// ComponentRaw side-channel on the compute-process side — mirrors the
		// Provision-side packer at :242 so a Component plugin's ComputeProcessor
		// sees its own operator-declared `.Raw` map (`databases:` + `atlasAdmin:`
		// + ...) the same way the Provision call already does. Without this,
		// the compute handler receives no config at all beyond what crosses
		// as `Inputs` + typed Config.Config, and features that key off the
		// raw map (sc-component-backup's `maybeProvisionScopedUser`) are a
		// silent no-op on the live path.
		//
		// Carried only when non-empty: every non-component ComputeProcess
		// sees this unset and keeps working.
		// Keys the plugin declared provision-only never reach its consumer hook.
		consumerCfg, componentRawJSON, err := consumerViewConfig(*input.Descriptor)
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q ComputeProcess(%q): marshal ComponentRaw", pluginName, typeToken)
		}

		// compute_env_vars — mirror of the Provision-side packer at :174.
		// The ComputeProcess sidecar receives the SAME shared collector SC
		// core wires through `provisionParams.ComputeContext = collector`
		// (deploy.go:218, :288), so a plugin's compute processor sees env
		// vars that prior sibling compute processors in the consumer's
		// `uses:` iteration have already emitted. Lights up
		// sc-component-backup's slice 1d.7 auto-discover path — the backup
		// plugin reads `MONGO_URI`/`MONGO_DATABASE` the mongodb plugin
		// pushed in on its own compute call, and mints a scoped Atlas user
		// without the operator spelling a `databases:` list.
		//
		// The collector interface satisfies `pApi.ComputeContext` by
		// method-set superset (both embed EnvVariables + SecretEnvVariables
		// + Dependencies + Outputs + the Pre/PostProcessor pair), so the
		// cast below is free.
		// client_descriptor_json — the consuming stack's per-env client
		// descriptor. Mirrors the PreDestroy-side packer at :881, which
		// has carried this since the mongodb extraction; a plugin could
		// previously see a consumer's config while being torn down but
		// not while being deployed.
		//
		// Carries the facts that live ONLY in the consumer's own
		// client.yaml: the chosen template, compute shape, scaling
		// bounds, declared schedules, the `uses:` list, and any
		// `healthcheck:` the consumer configured for itself.
		// sc-component-observatory reads it to record what is actually
		// running and which URL to probe.
		//
		// A marshal failure WARNS and leaves the field empty rather
		// than failing the deploy: this is observational data, and no
		// deploy should break because a dashboard could not be told
		// about it.
		var clientDescriptorJSON []byte
		if stack.Client.Stacks != nil {
			if desc, ok := stack.Client.Stacks[env]; ok {
				if b, mErr := json.Marshal(desc); mErr == nil {
					clientDescriptorJSON = b
				} else {
					params.Log.Warn(ctx.Context(), "plugin %q ComputeProcess(%q): marshal client descriptor: %v", pluginName, typeToken, mErr)
				}
			}
		}

		// template_type — the consumer template's server.yaml type, from the
		// descriptor core already resolved for this deploy (deploy.go reads
		// the parent's template descriptor, falling back to the parent's
		// per-env template when client.yaml names none). Only the type
		// crosses: the descriptor's config can hold resolved credentials.
		var templateType string
		if params.StackDescriptor != nil {
			templateType = params.StackDescriptor.Type
		}

		// Siblings such as the Postgres compute processor add their env
		// from inside an ApplyT on a Pulumi output (the generated password),
		// so it lands in the collector only once that output resolves.
		// Drain them before the env crosses to the plugin, or a component
		// consumer reads an incomplete set.
		if err := awaitCollectorOutputs(ctx.Context(), collector); err != nil {
			return nil, errors.Wrapf(err, "plugin %q ComputeProcess(%q)", pluginName, typeToken)
		}

		// A `${resource:<sibling>.<key>}` in the component's own config (a
		// kubeconfig for a registration tunnel, say) is a Pulumi output; the
		// plugin runs on this host mid-plan, so hand it the value when known.
		componentRawJSON, err = resolveConsumerResourceRefs(ctx.Context(), componentRawJSON, params.ResourceOutputs)
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q ComputeProcess(%q)", pluginName, typeToken)
		}

		cpVersion, cpCommit, cpRepository := deployIdentity(input)
		resp, err := cli.ComputeProcess(ctx.Context(), &scpluginv1.ComputeProcessRequest{
			Header: &scpluginv1.RequestHeader{
				MonitorAddress: addr, StackName: stackName, Environment: env, DryRun: ctx.DryRun(),
				ProjectName: ctx.Project(),
				// The CONSUMER's deploy identity, which is the point of
				// this hook: a component registering a tenant needs to
				// know which version of the consumer just deployed.
				DeployVersion:    cpVersion,
				DeployCommit:     cpCommit,
				DeployRepository: cpRepository,
			},
			ResourceType:          typeToken,
			ResourceName:          input.Descriptor.Name,
			Inputs:                serializeConfigToInputs(consumerCfg),
			ParentInfoJson:        parentInfoJSON,
			DependencyOutputsJson: depOutsJSON,
			ComponentRaw:          componentRawJSON,
			ComputeEnvVars:        computeContextToProto(collector),
			ClientDescriptorJson:  clientDescriptorJSON,
			TemplateType:          templateType,
		})
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q ComputeProcess(%q)", pluginName, typeToken)
		}

		// Apply the ComputeContextCollector mutations the plugin asked for.
		// AddEnvVariableIfNotExist / AddSecretEnvVariableIfNotExist and the
		// two tpl-extension methods are the only `pApi.ComputeContextCollector`
		// mutators that are serialisable — the rest (sdk.Resource handles,
		// Go closures) stay in-plugin and are applied against the plugin's
		// own sdk.Context before Build returns. See pkg/plugin/compute.go.
		if collector != nil {
			for _, v := range resp.GetEnvVars() {
				if v.GetSecret() {
					collector.AddSecretEnvVariableIfNotExist(v.GetName(), v.GetValue(), v.GetResourceType(), v.GetResourceName(), v.GetStackName())
				} else {
					collector.AddEnvVariableIfNotExist(v.GetName(), v.GetValue(), v.GetResourceType(), v.GetResourceName(), v.GetStackName())
				}
			}
			for _, t := range resp.GetTplExtensions() {
				switch t.GetKind() {
				case scpluginv1.TemplateExtensionKind_TEMPLATE_EXTENSION_KIND_RESOURCE:
					collector.AddResourceTplExtension(t.GetResName(), t.GetValues())
				case scpluginv1.TemplateExtensionKind_TEMPLATE_EXTENSION_KIND_DEPENDENCY:
					collector.AddDependencyTplExtension(t.GetDepName(), t.GetResName(), t.GetValues())
				}
			}
		}

		return &api.ResourceOutput{Ref: fmt.Sprintf("plugin-compute:%s:%s", pluginName, resp.GetUrn())}, nil
	}
}

// --- vm driver sidecar: plugin creates the machines, core connects to them ---

// makeVmHostsSidecar produces the callable pkg/clouds/pulumi/vm's pluginDriver
// invokes. It adds the two header fields only this side can know — the MonitorProxy
// address the plugin dials to register resources against core's live engine, and the
// provider URNs core has already registered — and forwards everything else verbatim.
//
// Deliberately not a pApi registration: a `type: vm` resource is dispatched by SC's
// own vm resource type and routed to a driver by its `provider:` field, so there is
// no type token for a vm driver to claim. See RegisterSidecars' header note.
func (b *preEnginePluginBundle) makeVmHostsSidecar(cli *scPlugin.Client, pluginName string) pulumiVm.VmHostsCall {
	return func(ctx context.Context, req *scpluginv1.VmHostsRequest) (*scpluginv1.VmHostsResponse, error) {
		addr, err := requireMonitorAddr("vm provider " + req.GetDriver())
		if err != nil {
			return nil, err
		}
		if req.Header == nil {
			req.Header = &scpluginv1.RequestHeader{}
		}
		req.Header.MonitorAddress = addr
		req.Header.ProviderUrns = activeProviderURNs()
		return cli.VmHosts(ctx, req)
	}
}

// --- pre-destroy hook sidecar ---

// consumerViewConfig is a used resource's config as its consumer hook sees
// it: provision-only fields stripped, plus the component's raw map. Shared by
// ComputeProcess and PreDestroy so both carry the same view.
func consumerViewConfig(desc api.ResourceDescriptor) (any, []byte, error) {
	consumerCfg := api.ConsumerView(desc).Config.Config
	cfg, errWrap := api.NewComponentConfig(consumerCfg)
	if errWrap != nil {
		return consumerCfg, nil, nil
	}
	raw := cfg.RawCopy()
	if len(raw) == 0 {
		return consumerCfg, nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, err
	}
	return consumerCfg, b, nil
}

// preDestroyUsedResources packs the used resources whose type the plugin owns.
func preDestroyUsedResources(used []pApi.PreDestroyUsedResource, ownedTypes []string) ([]*scpluginv1.PreDestroyUsedResource, error) {
	var out []*scpluginv1.PreDestroyUsedResource
	for _, u := range used {
		if !lo.Contains(ownedTypes, u.Descriptor.Type) {
			continue
		}
		consumerCfg, componentRawJSON, err := consumerViewConfig(u.Descriptor)
		if err != nil {
			return nil, errors.Wrapf(err, "marshal ComponentRaw of %q", u.Descriptor.Name)
		}
		var parentInfoJSON []byte
		if u.ParentStack != nil {
			if parentInfoJSON, err = json.Marshal(u.ParentStack); err != nil {
				return nil, errors.Wrapf(err, "marshal ParentStack of %q", u.Descriptor.Name)
			}
		}
		parentOutputs := map[string][]byte{}
		for k, v := range u.ParentOutputs {
			b, err := json.Marshal(v)
			if err != nil {
				return nil, errors.Wrapf(err, "marshal parent output %q", k)
			}
			parentOutputs[k] = b
		}
		out = append(out, &scpluginv1.PreDestroyUsedResource{
			ResourceName:   u.Descriptor.Name,
			ResourceType:   u.Descriptor.Type,
			Inputs:         serializeConfigToInputs(consumerCfg),
			ComponentRaw:   componentRawJSON,
			ParentInfoJson: parentInfoJSON,
			ParentOutputs:  parentOutputs,
		})
	}
	return out, nil
}

// makePreDestroySidecar's ownedTypes are the plugin's resource and compute
// processor types: only used resources of those types reach it.
func (b *preEnginePluginBundle) makePreDestroySidecar(cli *scPlugin.Client, pluginName string, ownedTypes []string) pApi.PreDestroyHookFunc {
	return func(ctx context.Context, stack api.Stack, params api.DestroyParams, stackSource auto.Stack, pdc pApi.PreDestroyContext, log logger.Logger) {
		// Pack stack outputs as a map<string, bytes>. mongodb's
		// DropDatabaseHook (and its successors) reads these filtered by
		// key suffix. auto.OutputValue is JSON-friendly (`{"value": ...,
		// "secret": bool}`); encode each one individually so a plugin can
		// unmarshal only the keys it cares about rather than paying the
		// cost of decoding every output.
		outputs := map[string][]byte{}
		// Guard the stackSource.Outputs call: a zero-value auto.Stack (seen
		// in unit tests, and theoretically possible when the pre-destroy
		// hook runs against a stack that was never provisioned) panics
		// rather than returning an error. defer-recover keeps the hook
		// running on whatever we DO have — client descriptor + destroy
		// params — rather than taking the whole deploy down.
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Warn(ctx, "plugin %q PreDestroy: read stack outputs panicked: %v", pluginName, r)
				}
			}()
			raw, err := stackSource.Outputs(ctx)
			if err != nil {
				log.Warn(ctx, "plugin %q PreDestroy: read stack outputs: %v", pluginName, err)
				return
			}
			for key, v := range raw {
				b, err := json.Marshal(v)
				if err != nil {
					log.Warn(ctx, "plugin %q PreDestroy: marshal output %q: %v", pluginName, key, err)
					continue
				}
				outputs[key] = b
			}
		}()

		// The per-env client descriptor. Smaller than packing the whole
		// api.Stack (which carries every env), targeted enough to extend.
		var clientDescriptorJSON []byte
		if stack.Client.Stacks != nil {
			if desc, ok := stack.Client.Stacks[params.Environment]; ok {
				if b, err := json.Marshal(desc); err == nil {
					clientDescriptorJSON = b
				} else {
					log.Warn(ctx, "plugin %q PreDestroy: marshal client descriptor: %v", pluginName, err)
				}
			}
		}

		// DestroyParams. StackParams is embedded; both are plain JSON.
		destroyParamsJSON, err := json.Marshal(params)
		if err != nil {
			log.Warn(ctx, "plugin %q PreDestroy: marshal destroy params: %v", pluginName, err)
		}

		usedResources, err := preDestroyUsedResources(pdc.UsedResources, ownedTypes)
		if err != nil {
			log.Warn(ctx, "plugin %q PreDestroy: %v", pluginName, err)
		}

		if _, err := cli.PreDestroy(ctx, &scpluginv1.PreDestroyRequest{
			Header:               &scpluginv1.RequestHeader{StackName: stack.Name, Environment: params.Environment, DryRun: pdc.DryRun, ProjectName: pdc.Project},
			StackOutputs:         outputs,
			ClientDescriptorJson: clientDescriptorJSON,
			DestroyParamsJson:    destroyParamsJSON,
			UsedResources:        usedResources,
		}); err != nil {
			if status.Code(err) == codes.Unimplemented {
				log.Debug(ctx, "plugin %q has no PreDestroy hook", pluginName)
				return
			}
			log.Warn(ctx, "plugin %q PreDestroy: %v", pluginName, err)
		}
	}
}

// --- shared helpers ---

func stackAndEnv(input api.ResourceInput) (string, string) {
	if input.StackParams == nil {
		return "", ""
	}
	return input.StackParams.StackName, input.StackParams.Environment
}

// deployIdentity resolves the three deploy_* header fields.
//
// Version is authoritative and comes from core's own StackParams — the
// value the CI action passed as `--deploy-version`. Commit and
// repository are resolved from the environment (or the local worktree),
// because core has no other source for them: SC auto-injects only
// VERSION as a build arg, and a commit never reaches a resource config.
//
// Every field may be empty and that is a legitimate state, not a
// failure: `sc provision` has no deploy version, and a deploy from a
// tarballed context outside any git worktree has no SHA. The plugin side
// treats "" as "not known".
//
// The git lookups run against the process working directory rather than
// a build context, which is the repo being deployed in every real
// invocation (the CI action checks out and runs there) and is the only
// directory a sidecar knows about — it is handed a resource, not a
// build. In CI the env vars answer first anyway and no git call happens.
func deployIdentity(input api.ResourceInput) (version, commit, repository string) {
	if input.StackParams != nil {
		version = input.StackParams.Version
	}
	return version, gitid.SHA("."), gitid.Repository(".")
}

func requireMonitorAddr(typeToken string) (string, error) {
	activeSessionMu.Lock()
	defer activeSessionMu.Unlock()
	if activeSession == nil {
		return "", errors.Errorf("plugin dispatch for %q requires an active plugin session (no inline RunFunc running)", typeToken)
	}
	activeSession.mu.Lock()
	addr := activeSession.proxyAddr
	activeSession.mu.Unlock()
	if addr == "" {
		return "", errors.Errorf("plugin monitor proxy not started yet (StartProxy skipped) — dispatch for %q cannot proceed", typeToken)
	}
	return addr, nil
}

// engineAddr returns the active session's EngineProxy address, or an empty
// string when no session is attached. Unlike requireMonitorAddr this is
// best-effort — a plugin that doesn't need ctx.Log (no-op driver) runs
// fine without an engine conn, so an empty return is not an error.
func engineAddr() string {
	activeSessionMu.Lock()
	defer activeSessionMu.Unlock()
	if activeSession == nil {
		return ""
	}
	activeSession.mu.Lock()
	defer activeSession.mu.Unlock()
	return activeSession.engineProxyAddr
}

// activeProviderURNs returns a snapshot of provider URNs the active session
// has recorded via Provider sidecar invocations. Used in RequestHeader for
// downstream Provision calls.
func activeProviderURNs() map[string]string {
	activeSessionMu.Lock()
	defer activeSessionMu.Unlock()
	if activeSession == nil {
		return nil
	}
	activeSession.mu.Lock()
	defer activeSession.mu.Unlock()
	if len(activeSession.providerURNs) == 0 {
		return nil
	}
	out := make(map[string]string, len(activeSession.providerURNs))
	for k, v := range activeSession.providerURNs {
		out[k] = v
	}
	return out
}

func recordProviderURN(providerType, urn string) {
	activeSessionMu.Lock()
	defer activeSessionMu.Unlock()
	if activeSession == nil {
		return
	}
	activeSession.mu.Lock()
	defer activeSession.mu.Unlock()
	if activeSession.providerURNs == nil {
		activeSession.providerURNs = map[string]string{}
	}
	activeSession.providerURNs[providerType] = urn
}

// serializeConfigToInputs converts an arbitrary config value (either an
// api.PluginFieldConfig or a plugin-typed struct the plugin's /api module
// registered) to the plugin bus's InputValue map via JSON round-trip.
//
// Nested objects and lists travel as InputMap / InputList. Until they did, only
// the top-level scalars reached a plugin, which silently dropped every
// structured input — for a compute template, the client stack's whole
// `stackConfig` (image, env, secrets, uses, domain, cloudExtras). The plugin
// side reverses this with plugin.InputsToPlain. JSON numbers arrive as doubles;
// a plugin decoding into an int field gets the integral value back.
func serializeConfigToInputs(cfg any) map[string]*scpluginv1.InputValue {
	out := map[string]*scpluginv1.InputValue{}
	if cfg == nil {
		return out
	}
	// JSON round-trip to map[string]any.
	b, err := json.Marshal(cfg)
	if err != nil {
		return out
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		return out
	}
	for k, v := range raw {
		if iv := toInputValue(v); iv != nil {
			out[k] = iv
		}
	}
	return out
}

// toInputValue maps one decoded-JSON value onto the bus's InputValue. A JSON
// null returns nil and the key is omitted, which a plugin decoding into a struct
// reads as the zero value — the same thing the null meant.
func toInputValue(v any) *scpluginv1.InputValue {
	switch sv := v.(type) {
	case string:
		return &scpluginv1.InputValue{Value: &scpluginv1.InputValue_StringValue{StringValue: sv}}
	case bool:
		return &scpluginv1.InputValue{Value: &scpluginv1.InputValue_BoolValue{BoolValue: sv}}
	case float64:
		return &scpluginv1.InputValue{Value: &scpluginv1.InputValue_DoubleValue{DoubleValue: sv}}
	case map[string]any:
		fields := make(map[string]*scpluginv1.InputValue, len(sv))
		for k, item := range sv {
			if iv := toInputValue(item); iv != nil {
				fields[k] = iv
			}
		}
		return &scpluginv1.InputValue{Value: &scpluginv1.InputValue_MapValue{MapValue: &scpluginv1.InputMap{Fields: fields}}}
	case []any:
		items := make([]*scpluginv1.InputValue, 0, len(sv))
		for _, item := range sv {
			// A list keeps its positions: a null element becomes an empty
			// InputValue (decoded back as nil) rather than vanishing and
			// shifting every later element.
			iv := toInputValue(item)
			if iv == nil {
				iv = &scpluginv1.InputValue{}
			}
			items = append(items, iv)
		}
		return &scpluginv1.InputValue{Value: &scpluginv1.InputValue_ListValue{ListValue: &scpluginv1.InputList{Items: items}}}
	default:
		return nil
	}
}

// computeContextToProto serialises a compute context's env (plain and secret)
// for ProvisionRequest.compute_env_vars. Only the env crosses: Dependencies()
// are live sdk.Resource handles of core's own context and cannot be sent.
func computeContextToProto(cc pApi.ComputeContext) []*scpluginv1.ComputeEnvVariable {
	if cc == nil {
		return nil
	}
	plain, secret := cc.EnvVariables(), cc.SecretEnvVariables()
	if len(plain)+len(secret) == 0 {
		return nil
	}
	out := make([]*scpluginv1.ComputeEnvVariable, 0, len(plain)+len(secret))
	add := func(vars []pApi.ComputeEnvVariable, isSecret bool) {
		for _, v := range vars {
			out = append(out, &scpluginv1.ComputeEnvVariable{
				Name:  v.Name,
				Value: v.Value,
				// The collector keeps secrets in their own list and does not
				// always set the flag on the entry; the list is authoritative.
				Secret:       isSecret || v.Secret,
				ResourceName: v.ResourceName,
				ResourceType: v.ResourceType,
				StackName:    v.StackName,
			})
		}
	}
	add(plain, false)
	add(secret, true)
	return out
}

// resolvePluginRegistrar peeks at ProvisionParams.Registrar and returns
// the active *pluginRegistrar authoritative for the deploying stack's
// base DNS zone, so the sidecar can pack its coordinates into
// ProvisionRequest for the receiving plugin to proxy DNS calls back
// via PeerInvoke (D8).
//
//   - For a plain *pluginRegistrar: return it directly.
//   - For a *multiRegistrar: resolve via its forDomain against the
//     stack's preferred base zone (DnsPreference), then type-assert.
//   - For an in-tree registrar: return nil — in-tree registrars have no
//     plugin bus endpoint and callers that need one must declare one.
func resolvePluginRegistrar(ctx *sdk.Context, params pApi.ProvisionParams) *pluginRegistrar {
	switch r := params.Registrar.(type) {
	case *pluginRegistrar:
		return r
	case *multiRegistrar:
		if r == nil {
			return nil
		}
		baseZone := ""
		if params.DnsPreference != nil {
			baseZone = params.DnsPreference.BaseZone
		}
		if baseZone == "" {
			return nil
		}
		delegate, err := r.forDomain(baseZone)
		if err != nil {
			return nil
		}
		built, err := r.build(ctx, delegate)
		if err != nil {
			return nil
		}
		if pr, ok := built.(*pluginRegistrar); ok {
			return pr
		}
		return nil
	default:
		return nil
	}
}

// pluginRegistrar is the SC-core-side wrapper around a plugin's Registrar
// surface. v1 implements the methods pApi.Registrar requires with the plugin
// bus's current ProvisionRegistrar RPC; richer per-method RPCs land in a
// Phase 1b proto bump. Methods that would need per-call RPCs return a clear
// "not yet supported" error.
type pluginRegistrar struct {
	mainDomain string
	// multiValueRecordsets is the plugin's answer to whether it takes every value of
	// a name+type as one newline-joined record (ProvisionRegistrarResponse
	// multi_value_recordsets). False for a plugin built before the field existed.
	multiValueRecordsets bool
	log                  logger.Logger
	pluginName           string
	typeToken            string
	cli                  *scPlugin.Client
	// records captures the registrar's static dnsRecords block from server.yaml
	// so ProvisionRecords can fan them out to per-record NewDnsRecord RPCs.
	// Populated at ProvisionRegistrar time by sniffing an api.RegistrarConfig
	// interface on the typed config.
	records []api.DnsRecord
}

func (r *pluginRegistrar) MainDomain() string { return r.mainDomain }

// MultiValueRecordsets implements pApi.RecordsetRegistrar.
func (r *pluginRegistrar) MultiValueRecordsets() bool { return r.multiValueRecordsets }

// ProvisionRecords iterates the registrar's static dnsRecords and dispatches
// one per-record NewRecord call to the plugin. This mirrors what the in-tree
// cloudflare / cloudru / yandex registrars do and preserves state shape — each
// record lands as its own Pulumi resource with the plugin's naming scheme.
func (r *pluginRegistrar) ProvisionRecords(ctx *sdk.Context, params pApi.ProvisionParams) (*api.ResourceOutput, error) {
	if len(r.records) == 0 {
		return &api.ResourceOutput{Ref: fmt.Sprintf("plugin-registrar:%s", r.pluginName)}, nil
	}
	refs := make([]any, 0, len(r.records))
	for _, record := range r.records {
		out, err := r.NewRecord(ctx, record)
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q ProvisionRecords(%q)", r.pluginName, record.Name)
		}
		refs = append(refs, out.Ref)
	}
	return &api.ResourceOutput{Ref: refs}, nil
}

// NewRecord — Phase 1b. For a plain-string record.Value we dispatch
// synchronously; otherwise we chain via ApplyT so the plugin receives a
// resolved string. The synchronous path matters: when ProvisionRecords
// discards the returned ref (as the in-tree registrars do too), an unforced
// Output chain never fires, so the gRPC call never happens and no record
// resource gets registered.
func (r *pluginRegistrar) NewRecord(ctx *sdk.Context, record api.DnsRecord) (*api.ResourceOutput, error) {
	addr, err := requireMonitorAddr(r.typeToken)
	if err != nil {
		return nil, err
	}
	if record.Value != "" {
		req := &scpluginv1.NewDnsRecordRequest{
			Header:        &scpluginv1.RequestHeader{MonitorAddress: addr},
			RegistrarType: r.typeToken,
			RecordName:    record.Name,
			RecordType:    record.Type,
			ValueResolved: record.Value,
			Proxied:       record.Proxied,
		}
		if record.Priority != nil {
			p := int32(*record.Priority)
			req.Priority = &p
		}
		resp, err := r.cli.NewDnsRecord(ctx.Context(), req)
		if err != nil {
			return nil, errors.Wrapf(err, "plugin %q NewDnsRecord(%q)", r.pluginName, record.Name)
		}
		// Wrapped rather than returned bare: a registrar's Ref is an Output in
		// every other implementation (cloudru hands back cmd.ID(), the in-tree
		// cloudflare handed back the record resource's ID), and callers rely on
		// that — gcp/static_website.go exports it straight through an
		// sdk.Output assertion. The dispatch above already happened, so this
		// costs nothing and keeps the two paths of this method interchangeable.
		return &api.ResourceOutput{Ref: sdk.String(resp.GetUrn()).ToStringOutput()}, nil
	}
	urnOut := record.ValueOut.ApplyT(func(resolved string) (string, error) {
		req := &scpluginv1.NewDnsRecordRequest{
			Header:        &scpluginv1.RequestHeader{MonitorAddress: addr},
			RegistrarType: r.typeToken,
			RecordName:    record.Name,
			RecordType:    record.Type,
			ValueResolved: resolved,
			Proxied:       record.Proxied,
		}
		if record.Priority != nil {
			p := int32(*record.Priority)
			req.Priority = &p
		}
		resp, err := r.cli.NewDnsRecord(ctx.Context(), req)
		if err != nil {
			return "", errors.Wrapf(err, "plugin %q NewDnsRecord(%q)", r.pluginName, record.Name)
		}
		return resp.GetUrn(), nil
	})
	return &api.ResourceOutput{Ref: urnOut}, nil
}

// NewOverrideHeaderRule — Phase 1b. Resolves rule.ToHost via ApplyT.
func (r *pluginRegistrar) NewOverrideHeaderRule(ctx *sdk.Context, stack api.Stack, rule pApi.OverrideHeaderRule) (*api.ResourceOutput, error) {
	addr, err := requireMonitorAddr(r.typeToken)
	if err != nil {
		return nil, err
	}
	toHost := rule.ToHost
	if toHost == nil {
		toHost = sdk.String("")
	}
	urnOut := toHost.ToStringOutput().ApplyT(func(resolvedToHost string) (string, error) {
		req := &scpluginv1.NewOverrideHeaderRuleRequest{
			Header:         &scpluginv1.RequestHeader{MonitorAddress: addr, StackName: stack.Name},
			RegistrarType:  r.typeToken,
			StackName:      stack.Name,
			RuleName:       rule.Name,
			FromHost:       rule.FromHost,
			ToHostResolved: resolvedToHost,
			PathPrefix:     rule.PathPrefix,
		}
		if rule.BasicAuth != nil {
			req.BasicAuth = &scpluginv1.BasicAuthMsg{
				Username: rule.BasicAuth.Username,
				Password: rule.BasicAuth.Password,
				Realm:    rule.BasicAuth.Realm,
			}
		}
		if rule.OverridePages != nil {
			req.OverridePages = &scpluginv1.OverridePagesMsg{
				IndexPage:    rule.OverridePages.IndexPage,
				NotFoundPage: rule.OverridePages.NotFoundPage,
			}
		}
		resp, err := r.cli.NewOverrideHeaderRule(ctx.Context(), req)
		if err != nil {
			return "", errors.Wrapf(err, "plugin %q NewOverrideHeaderRule(%q)", r.pluginName, rule.Name)
		}
		return resp.GetUrn(), nil
	})
	return &api.ResourceOutput{Ref: urnOut}, nil
}

// ProvisionDomainForEndpoint — Phase 1b. Resolves endpoint.TargetHost via ApplyT.
func (r *pluginRegistrar) ProvisionDomainForEndpoint(ctx *sdk.Context, stack api.Stack, endpoint pApi.DomainEndpoint) (*api.ResourceOutput, error) {
	addr, err := requireMonitorAddr(r.typeToken)
	if err != nil {
		return nil, err
	}
	target := endpoint.TargetHost
	if target == nil {
		target = sdk.String("")
	}
	urnOut := target.ToStringOutput().ApplyT(func(resolvedTarget string) (string, error) {
		resp, err := r.cli.ProvisionDomainForEndpoint(ctx.Context(), &scpluginv1.ProvisionDomainForEndpointRequest{
			Header:             &scpluginv1.RequestHeader{MonitorAddress: addr, StackName: stack.Name},
			RegistrarType:      r.typeToken,
			StackName:          stack.Name,
			EndpointName:       endpoint.Name,
			Domain:             endpoint.Domain,
			TargetHostResolved: resolvedTarget,
			Websocket:          endpoint.WebSocket,
			// Per-call zone override (api PR for base_zone proto field).
			// Empty when the caller doesn't need an override — the plugin's
			// registrar impl then uses its init-time zone binding. Non-empty
			// when the Component ingress path derived a baseZone from the
			// hostname (wireComponentDomain). Dropping this field
			// (pre-field api binary) is what let the Workers Route for
			// backup.simple-forge.com land on simple-container.com on a
			// parent provision.
			BaseZone: endpoint.BaseZone,
		})
		if err != nil {
			return "", errors.Wrapf(err, "plugin %q ProvisionDomainForEndpoint(%q)", r.pluginName, endpoint.Domain)
		}
		return resp.GetUrn(), nil
	})
	return &api.ResourceOutput{Ref: urnOut}, nil
}

// pluginProviderResource is a thin shim that satisfies sdk.ProviderResource
// for a provider the plugin registered against the monitor. The SC-core-side
// cast at pkg/clouds/pulumi/provision.go:336 accepts this because it
// implements the ProviderResource interface via embedding ResourceState.
type pluginProviderResource struct {
	sdk.ProviderResourceState
	urn string
}

func (p *pluginProviderResource) URN() sdk.URNOutput {
	return sdk.String(p.urn).ToStringOutput().ApplyT(func(s string) sdk.URN {
		return sdk.URN(s)
	}).(sdk.URNOutput)
}

func newPluginProviderResource(_ *sdk.Context, urn string) sdk.ProviderResource {
	// Return an opaque reference. SC's initProvider only uses the Ref downstream
	// via its URN; the ResourceState embedding keeps type-checks happy without
	// needing to actually construct a Pulumi provider resource in SC core.
	return &pluginProviderResource{urn: urn}
}

// componentDispatchOutputKey is the synthetic key the SC Components dispatch
// (slice 1a) writes into params.ResourceOutputs after invoking the operator-
// chosen template's ProvisionFunc. The component plugin's Provision RPC reads
// it back off DependencyOutputsJson to learn its deployed service's URL.
const componentDispatchOutputKey = "_deployed_service"

// componentDNSWiredKey is published by a template that has already provisioned the
// Component's DNS record itself; wireComponentDomain must not write it a second time.
// Must match kubernetes.ComponentDNSWiredKey.
const componentDNSWiredKey = "_dns_wired"

// ComponentEndpointURLKey is the convention plugin-dispatched templates use
// to publish their public endpoint URL to SC core. SC core's
// `dispatchComponentTemplate` reads this from the template's returned
// *api.PluginResourceOutput.Outputs; when the Component declared
// `ingress.hostname`, SC core uses the value as the TargetHost when calling
// the parent-stack registrar's ProvisionDomainForEndpoint — wiring DNS
// without the template plugin needing to know anything about the registrar's
// RPC surface.
//
// Admission test for a template to publish this key:
//
//  1. The published value is a public URL of the just-deployed service
//     (scheme + host, path optional — SC core parses it and uses only the
//     host).
//
//  2. The value is resolvable at ProvisionResponse return time. The plugin
//     either sends a resolved string (AWS Function URL via ApplyT+await in
//     its Settle drain, for example) or Pulumi's unknown-at-preview sentinel
//     if the template is in preview. SC core's downstream
//     ProvisionDomainForEndpoint call must tolerate both.
//
//  3. SC core strips the Component's `ingress` block from the merged
//     `.Raw` BEFORE dispatching the template, so the template plugin
//     never sees `cfg.Domain` and never tries to wire DNS itself with
//     the nil Registrar it holds across the plugin bus. If the template
//     stills sees an unset-ingress'd config with a non-empty endpoint
//     and its own code is wired to attempt DNS, that is a nil-deref
//     waiting to happen — see sc-plugin-aws aws_lambda.go:548, the
//     crash that drove this convention in a smoke-stack provision
//     preview on 2026-11-17.
//
// Design + options + rejection notes:
// the component-parent-dns-wiring design notes.
const ComponentEndpointURLKey = "_endpoint_url"

// Component template merge registry moved to pulumi/api/mapping.go so
// per-template drivers (pulumi/vm, pulumi/aws, …) can register from
// their own init() without an import cycle back up into pulumi. Type
// alias kept here for callers that reference the old name.
type ComponentTemplateMergeFunc = pApi.ComponentTemplateMergeFunc

// RegisterComponentTemplateMergeFunc is a shim that forwards to
// pApi.RegisterComponentTemplateMergeFunc. Kept for API continuity.
func RegisterComponentTemplateMergeFunc(templateType string, fnc ComponentTemplateMergeFunc) {
	pApi.RegisterComponentTemplateMergeFunc(templateType, fnc)
}

// dispatchComponentTemplate runs the operator-chosen template's ProvisionFunc
// with the component plugin's config overlaid (slice 1a: pass-through merge
// by default; per-template-type merges opt in via RegisterComponentTemplateMergeFunc).
//
// Preconditions: called only when input.Descriptor.Type is in ComponentResourceTypes.
//
// Returns two things:
//
//   - the template's ResourceOutput — the caller wraps it into
//     params.ResourceOutputs so the plugin's own Provision RPC sees it
//     as a sibling-published dependency output;
//   - the MERGED component raw (plugin ComponentDefaults under the
//     operator's config, interpolated and placeholder-resolved) — the
//     caller packs it as `ProvisionRequest.component_raw` for the
//     component plugin's OWN Provision RPC, so a plugin reads one
//     effective config on both sides of the dispatch rather than the
//     operator's raw on one side and the merged map on the other. This
//     snapshot keeps `ingress`, which the dispatch path strips below
//     before handing `merged` to the template plugin.
func (b *preEnginePluginBundle) dispatchComponentTemplate(
	ctx *sdk.Context,
	stack api.Stack,
	input api.ResourceInput,
	params pApi.ProvisionParams,
) (*api.ResourceOutput, map[string]any, error) {
	cfg, err := api.NewComponentConfig(input.Descriptor.Config.Config)
	if err != nil {
		return nil, nil, errors.Wrap(err, "wrapping component config")
	}
	tplName, err := cfg.DeployTo()
	if err != nil {
		return nil, nil, err
	}
	// Read off the OPERATOR's raw, before any defaults merge: `uses:` is
	// an operator declaration (that is what makes it order-safe), and the
	// names are needed below to refuse a reference that never resolved.
	componentUses, err := cfg.Uses()
	if err != nil {
		return nil, nil, err
	}
	tpl, ok := stack.Server.Templates[tplName]
	if !ok {
		return nil, nil, errors.Errorf("deployTo template %q not declared in parent `templates:` block", tplName)
	}
	tplFn, ok := pApi.ProvisionFuncByType[tpl.Type]
	if !ok {
		return nil, nil, errors.Errorf("template %q (type %q) has no registered ProvisionFunc", tplName, tpl.Type)
	}

	// Defense-in-depth: if the plugin's .Raw map carries any top-level key
	// that's neither in the Component's well-known keys nor in the plugin's
	// own allowlist, refuse. Parse-time validation catches this first; this
	// guard protects a code path where the dispatch runs against a config
	// that bypassed parse-time (e.g. test fixtures, future direct callers).
	//
	// Enforced on the OPERATOR's raw (before merging plugin defaults). The
	// plugin's defaults are self-declared and don't need to pass the
	// allowlist — the allowlist is a guard against the plugin overriding
	// dispatched-template internals, not a guard against the plugin
	// setting its own documented defaults.
	operatorRaw := cfg.RawCopy()
	for k := range operatorRaw {
		if api.IsComponentConfigTopLevelKey(k) {
			continue
		}
		if pApi.IsComponentOverrideAllowed(input.Descriptor.Type, k) {
			continue
		}
		return nil, nil, errors.Errorf("plugin override %q is not in the allowlist for component type %q", k, input.Descriptor.Type)
	}

	// Defense-in-depth: refuse an operator-written value with the
	// DefaultsSentinel prefix. Parse-time validation catches this
	// first; this guard protects the same code paths as the override
	// allowlist above (test fixtures, future direct callers) from
	// an operator string that would fake a plugin-authored default.
	if err := pApi.RefuseSentinelInOperatorRaw(operatorRaw); err != nil {
		return nil, nil, errors.Wrapf(err, "component type %q", input.Descriptor.Type)
	}

	// ComponentDefaults merge (slice 1d.6 of sc-components-platform):
	// overlay the operator's declared .Raw ON TOP of the plugin's
	// defaults. Operator always wins — a plugin version bump that
	// changes a default never silently rewrites a field the operator
	// wrote. Keys the operator did NOT write get the plugin's default
	// value, which is the whole point: an sc-backup component stack
	// doesn't need to spell out `cloudExtras.{lambdaRoutingType,
	// awsRoles}` because the backup plugin ships sane defaults.
	//
	// Nil-defaults case (older plugin binaries, or plugins that didn't
	// declare one for this type): merge is a no-op, operatorRaw crosses
	// through — today's behaviour.
	merged := mergeComponentDefaults(input.Descriptor.Type, tpl.Type, operatorRaw)

	// Defaults interpolation (sc-components-defaults-template-interpolation):
	// substitute self-derived tokens (${name}/${env}/${stack}/
	// ${template.*}) inside $$sc:-prefixed strings that came from the
	// plugin's defaults. Operator-written strings pass through
	// unchanged — the refuse check above guarantees they never
	// carry the sentinel.
	//
	// `${parent:<resource>.<field>}` tokens resolve via
	// `parentOutputResolver`, which opens `sdk.NewStackReference` to
	// the parent stack (lazily, on first parent-token hit) and reads
	// outputs via `GetOutputDetails` + `internals.UnsafeAwaitOutput`.
	//
	// stackName may carry an env suffix (`myservice--staging`)
	// in child-stack contexts; the Env field strips that so
	// `${env}` is the clean environment name.
	envName := ""
	if input.StackParams != nil {
		envName = input.StackParams.Environment
	}
	parentResolver := parentOutputResolver(ctx, params.ParentStack)
	parentListResolver := parentListOutputResolver(ctx, params.ParentStack)
	merged = pApi.InterpolateDefaults(merged, pApi.DefaultsContext{
		Name:               input.Descriptor.Name,
		Env:                envName,
		Stack:              stack.Name,
		TemplateName:       tplName,
		TemplateConfig:     templateConfigMap(tpl),
		ParentResolver:     parentResolver,
		ParentListResolver: parentListResolver,
	})

	// Resolve `${resource:<name>.<key>}` / `${dependency:…}` placeholders
	// that SURVIVED the self/parent-token pass (ComponentDefaults strips
	// the `$$sc:` sentinel on non-parent tokens, so a plugin-default
	// `$$sc:${resource:${name}.subnets-csv}` lands here as a literal
	// `${resource:my-backup.subnets-csv}`).
	//
	// `deploy.go:202` already ran one `ResolvePlaceholders` pass BEFORE
	// this `fnc` dispatch — but at that moment the shared collector held
	// only dependency-processing values. PreProvision (:105 call above)
	// may have since landed per-component template extensions
	// (`AddResourceTplExtension`) that resolve against the component's
	// own name. Re-running the pass here against the merged map picks
	// them up idempotently — values already resolved at :202 remain
	// unchanged. Guarded by `params.ComputeContext != nil` so in-tree
	// template dispatch without a collector keeps working.
	//
	// Fix 2 from the plugin-preprovision-rpc design notes.
	// The consumer pass runs FIRST, so a key published for this consumer
	// specifically (`${resource:my-notifier.token}`, whose value carries
	// this component's own tenant claim) wins over anything the shared
	// collector holds under the same name. Both passes fail open, so
	// running two is safe; precedence is the only thing order decides.
	if params.ConsumerContext != nil {
		if err := params.ConsumerContext.ResolvePlaceholders(&merged); err != nil {
			return nil, nil, errors.Wrap(err, "resolving ${resource:…} placeholders published by this component's `uses:` resources")
		}
	}
	if params.ComputeContext != nil {
		if err := params.ComputeContext.ResolvePlaceholders(&merged); err != nil {
			return nil, nil, errors.Wrap(err, "resolving ${resource:…}/${dependency:…} placeholders on merged ComponentRaw post-PreProvision")
		}
	}

	// A reference to a resource the operator named in `uses:` that is
	// STILL a literal has nowhere left to resolve — refuse rather than
	// deploy the placeholder string as a value. See
	// refuseUnresolvedUsesPlaceholders for why this is narrow by design.
	if err := refuseUnresolvedUsesPlaceholders(merged, input.Descriptor.Name, componentUses); err != nil {
		return nil, nil, err
	}

	// What the used resources published for this consumer: plain values
	// into `env:`, secrets into `secrets:` (a per-function SecretsManager
	// entry, never a plain env var at rest). Merged BEFORE
	// applyComponentSecretEnvMap so both sources land in the same place
	// and the operator-wins rule is applied once.
	if err := mergeConsumerEnvIntoComponentRaw(merged, params.ConsumerContext); err != nil {
		return nil, nil, errors.Wrapf(err, "component %q", input.Descriptor.Name)
	}

	// `uses:` is an instruction to SC core, consumed above. The
	// dispatched template must never see it: `uses` is also a legal
	// top-level key on a CLIENT stack descriptor, so leaving it on the
	// overlay would hand a template plugin a second, meaningless
	// dependency list to interpret.
	delete(merged, componentUsesKey)

	// Generic secret-env translation (slice: Schema-declared secret-env
	// map). The Component's owning plugin advertised
	// `SchemaResponse.component_secret_env_map` naming which top-level
	// `.Raw` fields hold `${secret:...}` references and which env var
	// name the dispatched service should bind each to. Rewrite them
	// here into `merged["secrets"]` so the template's ProvisionFunc
	// overlay can pass them through verbatim to `cfg.Secrets` — which
	// the Lambda / compose provisioner then wires to a per-function
	// SecretsManager entry (never a plain env var at rest), matching
	// the fleet secret-handling convention.
	//
	// Pre-field plugins advertise nothing and the registry is empty for
	// this resource type — translation is a no-op and any existing
	// template-side hardcoded path (sc-plugin-aws's historical
	// signingKey → SERVICE_JWT_SECRET block) keeps working unchanged.
	//
	// Operator wins: a `secrets:` entry the operator already wrote
	// under the Component (unusual, but legal if the plugin's
	// allowlist permits it) is preserved against the plugin's
	// declared mapping.
	applyComponentSecretEnvMap(input.Descriptor.Type, merged)

	// Snapshot the merged raw for the component plugin's OWN Provision
	// RPC, BEFORE the ingress-hostname strip below (the strip exists so
	// the dispatched TEMPLATE plugin never sees `ingress.hostname` —
	// the component plugin, which published that hostname in the first
	// place, must still see it).
	//
	// Without this the component plugin's Provision saw the operator's
	// raw config while the dispatched template saw the merged one: a
	// plugin could ship a `worker:`/`metadata:` default, watch it reach
	// the Lambda, and still hard-fail its own Provision on the key
	// being absent. Live-caught 2026-11-25 on forge#2032, which deleted
	// the hand-written `worker:` block from `my-backup` after
	// sc-component-backup started defaulting it:
	// `EcsProvisionInputFromRaw: deployTo: lambda requires `worker`
	// block`. sc-component-backup's own code had the follow-up filed in
	// a comment (plugin/internal/ecs_provision.go:62-77).
	//
	// `DeepMergeComponentRaw(merged, nil)` is a documented deep copy
	// ("a nil operator map returns the defaults copy"), so the two
	// consumers cannot mutate each other's view.
	mergedForPlugin := pApi.DeepMergeComponentRaw(merged, nil)

	// Rebuild cfg from the merged Raw so mergeComponentIntoTemplate
	// (and any downstream read via cfg) sees defaulted values.
	mergedCfg, err := api.NewComponentConfig(merged)
	if err != nil {
		return nil, nil, errors.Wrap(err, "wrapping merged component config")
	}

	mergedDesc, err := mergeComponentIntoTemplate(tpl, input.Descriptor.Name, mergedCfg)
	if err != nil {
		return nil, nil, errors.Wrap(err, "merging component config into template")
	}

	// Hold ingress.hostname aside before dispatch so the template plugin
	// never sees it on its component_raw overlay. If we left it on
	// `merged`, the template's own overlay would surface it as
	// `cfg.Domain`, and the template would try to call
	// `params.Registrar.ProvisionDomainForEndpoint` inside the plugin
	// subprocess — where `params.Registrar` is nil over the plugin bus.
	// Live-caught 2026-11-17 on a smoke-stack provision preview
	// (nil-deref at sc-plugin-aws aws_lambda.go:548).
	// SC core wires the DNS itself after dispatch, below, using its
	// own real `params.Registrar`.
	var componentIngressHost string
	if ingress, ok := merged["ingress"].(map[string]any); ok {
		if host, ok := ingress["hostname"].(string); ok && host != "" {
			componentIngressHost = host
			// Clone without hostname. Keep any OTHER ingress keys
			// (future: registrar, path, …) so the template plugin's
			// overlay can still read them. Delete the whole block
			// only when it's empty post-hostname-removal.
			remaining := map[string]any{}
			for k, v := range ingress {
				if k == "hostname" {
					continue
				}
				remaining[k] = v
			}
			if len(remaining) == 0 {
				delete(merged, "ingress")
			} else {
				merged["ingress"] = remaining
			}
		}
	}

	// ComponentRaw side-channel (slice 1a.1 of sc-components-platform;
	// design doc §#19 path (b)): pass the component's merged .Raw map
	// through to the dispatched template's ProvisionFunc. The dispatched
	// template is typically plugin-owned (aws-lambda in sc-plugin-aws,
	// ecs-fargate, yc-serverless-container, k8s-run); its ProvisionFunc
	// reads ComponentRaw and overlays image/env/ingress on its typed
	// input struct before building the cloud resource. In-tree templates
	// with a per-type ComponentTemplateMergeFunc registration (vm-compose)
	// have already consumed the fields in mergeComponentIntoTemplate above;
	// ComponentRaw is harmless for them but still populated for consistency.
	dispatchedInput := api.ResourceInput{
		Descriptor:   mergedDesc,
		StackParams:  input.StackParams,
		ComponentRaw: merged,
	}
	dispatched, err := tplFn(ctx, stack, dispatchedInput, params)
	if err != nil {
		return nil, nil, err
	}

	// Post-dispatch DNS wire for plugin-dispatched Components whose
	// Component declared `ingress.hostname`. See the
	// component-parent-dns-wiring design notes for the architecture +
	// options walk. Short version: the template
	// plugin cannot call `params.Registrar` itself (Registrar is nil
	// across the bus); SC core has the real Registrar here and uses
	// the endpoint URL the template published via `ComponentEndpointURLKey`
	// as the TargetHost.
	if componentIngressHost != "" {
		if err := wireComponentDomain(ctx, stack, params, input.Descriptor.Name, componentIngressHost, dispatched); err != nil {
			return nil, nil, errors.Wrapf(err, "wiring DNS for component %q at %q", input.Descriptor.Name, componentIngressHost)
		}
	}
	return dispatched, mergedForPlugin, nil
}

// wireComponentDomain is the SC-core-side DNS wire for a plugin-dispatched
// Component (slice 1 of sc-components-plugin-dispatched-dns-wire). Called
// only when the Component's config carried `ingress.hostname` and the
// template plugin has returned — the plugin cannot do this itself because
// its `params.Registrar` is nil across the plugin bus.
//
// Three fast-exit guards before the registrar call, each with its own
// reason the operator should see:
//
//  1. `params.Registrar` is nil or `*notConfigured` — the parent stack
//     declared no registrar at all, so a Component with
//     `ingress.hostname` cannot be served. Error (not log) so the deploy
//     fails loudly; a silent skip here would ship a Component with a
//     domain the operator asked for and the DNS never wired.
//
//  2. The dispatched output is NOT a `*api.PluginResourceOutput` — the
//     dispatch went to an in-tree template that doesn't publish plugin
//     outputs. These in-tree templates ALREADY handle `ingress.hostname`
//     themselves at provision time (they hold the real Registrar), so
//     SC-core wiring here would be a double-write. Silently skip.
//
//  3. The dispatched output has no `ComponentEndpointURLKey` entry —
//     the template plugin is pre-convention. Log a warning + skip; the
//     operator sees "DNS wiring unavailable on pre-convention plugin;
//     please bump the template plugin version". This case should
//     disappear as the four fleet templates adopt the convention.
func wireComponentDomain(
	ctx *sdk.Context,
	stack api.Stack,
	params pApi.ProvisionParams,
	componentName, hostname string,
	dispatched *api.ResourceOutput,
) error {
	if params.Registrar == nil {
		return errors.New("stack has no registrar configured; cannot wire ingress.hostname on a Component")
	}
	if _, isNotConfigured := params.Registrar.(*notConfigured); isNotConfigured {
		return errors.New("stack has no registrar configured; cannot wire ingress.hostname on a Component")
	}
	if dispatched == nil {
		return errors.New("dispatched template returned no output; cannot resolve endpoint URL for DNS wiring")
	}
	pluginRef, ok := dispatched.Ref.(*api.PluginResourceOutput)
	if !ok {
		// In-tree templates (today only vm-compose in the component
		// path) wire DNS themselves at provision time using the real
		// Registrar they already hold. Nothing for SC core to do.
		return nil
	}
	if _, wired := pluginRef.Lookup(componentDNSWiredKey); wired {
		// Kubernetes templates deploy the Component through the shared client-stack
		// path, which writes the DNS record itself (and fronts it with Caddy).
		return nil
	}
	endpointVal, found := pluginRef.Lookup(ComponentEndpointURLKey)
	if !found {
		if params.Log != nil {
			logCtx := context.Background()
			if ctx != nil {
				logCtx = ctx.Context()
			}
			params.Log.Warn(logCtx,
				"template plugin did not publish %q for Component %q (hostname=%q); "+
					"DNS wiring skipped. Bump the template plugin to a version that "+
					"publishes its endpoint URL.",
				ComponentEndpointURLKey, componentName, hostname)
		}
		return nil
	}
	endpointStr, ok := endpointVal.Value.(string)
	if !ok || endpointStr == "" {
		return errors.Errorf("template plugin published %q as %T, want non-empty string", ComponentEndpointURLKey, endpointVal.Value)
	}
	targetHost, err := extractHostFromEndpointURL(endpointStr)
	if err != nil {
		return errors.Wrapf(err, "template plugin published %q=%q but it is not a parseable URL", ComponentEndpointURLKey, endpointStr)
	}
	if _, err := params.Registrar.ProvisionDomainForEndpoint(ctx, stack, pApi.DomainEndpoint{
		Name:       componentName,
		Domain:     hostname,
		TargetHost: sdk.String(targetHost),
		BaseZone:   deriveBaseZoneFromHostname(hostname),
	}); err != nil {
		return err
	}
	return nil
}

// deriveBaseZoneFromHostname strips the first label of a hostname to get
// the DNS zone — `backup.simple-forge.com` → `simple-forge.com`,
// `x.backup.simple-forge.com` → `backup.simple-forge.com`. Returns the
// hostname verbatim for bare-TLD-apex inputs (`example.com` →
// `example.com`) because the registrar is then being asked to serve the
// apex itself.
//
// Heuristic and not sufficient on its own: a hostname nested two labels
// deep into a zone (`a.b.c.example.com` into zone `example.com`) ends up
// with `b.c.example.com`, which isn't the right zone for `example.com`.
// multiRegistrar.ProvisionDomainForEndpoint reconciles with the known
// delegate zones (longest-suffix match) before binding, so the derived
// value here is a hint, not a hard assignment. See the forge fleet
// smoke 2026-11-17 for the live case this unblocks (one subdomain
// deep, which the heuristic handles correctly).
func deriveBaseZoneFromHostname(hostname string) string {
	i := strings.Index(hostname, ".")
	if i < 0 {
		return hostname
	}
	return hostname[i+1:]
}

// extractHostFromEndpointURL accepts the resolved endpoint URL a template
// plugin publishes under ComponentEndpointURLKey and returns the host
// portion the registrar's DomainEndpoint.TargetHost wants. Accepts bare
// hosts (what a plugin that has nothing but a hostname might publish) by
// returning them verbatim; accepts fully-qualified URLs by parsing out
// the host.
func extractHostFromEndpointURL(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		return raw, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if parsed.Host == "" {
		return "", errors.Errorf("URL %q has no host", raw)
	}
	return parsed.Host, nil
}

// mergeComponentIntoTemplate produces the ResourceDescriptor the template's
// ProvisionFunc consumes. Pass-through semantics for slice 1a: the operator's
// template config is used verbatim; only the resource's Name is rewritten to
// the component's own name so the template's Pulumi URN carries the component's
// identity (URN parity invariant — same component declaration produces the
// same URN across re-provisions).
//
// Per-template-type merge funcs (registered via RegisterComponentTemplateMergeFunc)
// can opt into plugin-side image / env / ingressRoutes overrides. Slice 1a
// registers no per-type merge func by default; the pass-through covers the
// first smoke's compose-on-vm shape (operator provides the compose file, the
// plugin's image lands via its own compute processor at consumer deploy time).
// invokePreProvision calls the plugin's PreProvision RPC for one
// Component resource and flows the returned template extensions +
// env vars onto the shared ComputeContextCollector carried by
// params.ComputeContext. Idempotent: if the plugin returns an empty
// response, nothing is registered and the caller proceeds to
// `dispatchComponentTemplate` unchanged.
//
// Guarded by `pApi.PluginSupportsPreProvision(pluginName)` at the
// call site; this helper assumes support is advertised. An
// Unimplemented reply from the plugin (version skew — plugin binary
// older than its own Schema) is logged + treated as a no-op so a
// hot deploy with partial rollout doesn't crash.
//
// Sentinel consideration: SC core's `collector.ResolvePlaceholders`
// walks `clientStackDesc.Config.Config` at deploy.go:202 BEFORE this
// dispatch runs. For the `${resource:…}` tokens landed here to
// resolve at Lambda-create time, SC core relies on the template's
// own env-building path invoking placeholder resolution (compute
// sidecars do this via ComputeContext's resolver before passing
// env to the Lambda). If a template dispatches env values
// unresolved, those tokens would land literally — fix in the
// template's own env wiring, not here.
func (b *preEnginePluginBundle) invokePreProvision(
	ctx *sdk.Context,
	cli *scPlugin.Client,
	pluginName, typeToken string,
	input api.ResourceInput,
	params pApi.ProvisionParams,
) error {
	addr, err := requireMonitorAddr(input.Descriptor.Type)
	if err != nil {
		return err
	}
	stackName, env := stackAndEnv(input)
	cliStack := stackName

	// ComponentRaw: the OPERATOR's .Raw, pre-ComponentDefaults — not
	// the effective config the two Provision calls see. Structural,
	// not an oversight: the defaults merge happens inside
	// `dispatchComponentTemplate` below, which by construction runs
	// after this RPC has returned (PreProvision exists to land values
	// on the collector BEFORE dispatch).
	//
	// A plugin that needs the effective value can reproduce it
	// side-effect-free with `pApi.DeepMergeComponentRaw(
	// pApi.ComponentDefaults[type], raw)`. Documented on
	// PreProvisionRequest.component_raw in plugin.proto.
	//
	// Two shapes for input.Descriptor.Config.Config:
	//   (a) `map[string]any` — client-stack provision, the YAML was
	//       decoded into a plain map.
	//   (b) `*api.PluginFieldConfig` — parent-stack provision of a
	//       plugin-owned type (the production `sc` binary can't link
	//       the plugin's /api module; plugin-owned configs arrive at
	//       core as this opaque carrier with `.Raw` populated).
	// Try both; if neither matches, pass an empty Raw and the plugin
	// treats it as "nothing to look up".
	var rawMap map[string]any
	switch c := input.Descriptor.Config.Config.(type) {
	case map[string]any:
		rawMap = c
	case *api.PluginFieldConfig:
		if c != nil {
			rawMap = c.Raw
		}
	}
	rawBytes, _ := json.Marshal(rawMap)

	var parentInfoJSON []byte
	if params.ParentStack != nil {
		parentInfoJSON, err = json.Marshal(params.ParentStack)
		if err != nil {
			return errors.Wrapf(err, "plugin %q PreProvision(%q): marshal ParentStack", pluginName, typeToken)
		}
	}

	preVersion, preCommit, preRepository := deployIdentity(input)
	req := &scpluginv1.PreProvisionRequest{
		Header: &scpluginv1.RequestHeader{
			MonitorAddress: addr,
			EngineAddress:  engineAddr(),
			StackName:      stackName,
			CliStackName:   cliStack,
			Environment:    env,
			ProjectName:    ctx.Project(),
			ProviderUrns:   activeProviderURNs(),
			DryRun:         ctx.DryRun(),
			// Carried here too: PreProvision is where a Component
			// derives the values its own deployed service receives as
			// env, and a version-stamped name or URL is a legitimate
			// thing to derive.
			DeployVersion:    preVersion,
			DeployCommit:     preCommit,
			DeployRepository: preRepository,
		},
		ResourceType:   typeToken,
		ResourceName:   input.Descriptor.Name,
		ComponentRaw:   rawBytes,
		ParentInfoJson: parentInfoJSON,
	}

	resp, err := cli.PreProvision(ctx.Context(), req)
	if err != nil {
		if grpcStatus, ok := status.FromError(err); ok && grpcStatus.Code() == codes.Unimplemented {
			// Advertised but not implemented (version skew). Log + no-op.
			return nil
		}
		return errors.Wrapf(err, "plugin %q PreProvision(%q)", pluginName, typeToken)
	}

	// params.ComputeContext is the pApi.ComputeContext (read-only)
	// interface, but SC core always wires the backing value as the
	// full Collector (provision.go:378, deploy.go:218). Type-assert
	// to the mutator surface. A nil or non-collector interface value
	// means no sidecar bound a collector — not an error, just no
	// landing spot for the plugin's values.
	collector, ok := params.ComputeContext.(pApi.ComputeContextCollector)
	if !ok || collector == nil {
		return nil
	}

	for _, t := range resp.GetTplExtensions() {
		switch t.GetKind() {
		case scpluginv1.TemplateExtensionKind_TEMPLATE_EXTENSION_KIND_RESOURCE:
			collector.AddResourceTplExtension(t.GetResName(), t.GetValues())
		case scpluginv1.TemplateExtensionKind_TEMPLATE_EXTENSION_KIND_DEPENDENCY:
			collector.AddDependencyTplExtension(t.GetDepName(), t.GetResName(), t.GetValues())
		}
	}
	for _, e := range resp.GetEnvVars() {
		if e.GetSecret() {
			collector.AddSecretEnvVariableIfNotExist(
				e.GetName(), e.GetValue(), e.GetResourceType(), e.GetResourceName(), e.GetStackName(),
			)
		} else {
			collector.AddEnvVariableIfNotExist(
				e.GetName(), e.GetValue(), e.GetResourceType(), e.GetResourceName(), e.GetStackName(),
			)
		}
	}
	return nil
}

// parentOutputResolver builds a closure that resolves
// `${parent:<resource>.<field>}` tokens against the parent stack's
// exports. Opens an `sdk.NewStackReference` LAZILY on the first call
// (parent-token-free defaults skip the StackReference open entirely)
// and caches it per dispatch.
//
// Lookup strategy:
//  1. `<resource>-<field>` — SC convention: plugin exports flat keys.
//  2. `<resource>` map export with `<field>` key — alternative shape
//     for plugins that export per-resource maps.
//
// Returns ok=false when neither convention yields a scalar string.
// The caller's interpolation pass keeps the token in place (fail-open)
// so a missing export surfaces as a `$$sc:${parent:…}` literal in the
// dispatched template config — grep-able, non-silent.
//
// Nil ParentStack = nil resolver (older dispatchers, in-tree templates
// with no parent info) → every `${parent:…}` token stays unresolved.
func parentOutputResolver(ctx *sdk.Context, parent *pApi.ParentInfo) func(resource, field string) (string, bool) {
	if ctx == nil || parent == nil || parent.FullReference == "" {
		return nil
	}
	var (
		stackRef *sdk.StackReference
		dialErr  error
		once     sync.Once
	)
	dial := func() {
		stackRef, dialErr = sdk.NewStackReference(ctx, parent.FullReference, nil)
	}
	return func(resource, field string) (string, bool) {
		once.Do(dial)
		if dialErr != nil || stackRef == nil {
			return "", false
		}
		// Flat-key convention first (<resource>-<field>).
		if v, ok := awaitStackRefString(ctx, stackRef, resource+"-"+field); ok {
			return v, true
		}
		// Map-convention fallback (<resource>.<field> inside a map
		// output named <resource>).
		if v, ok := awaitStackRefMapField(ctx, stackRef, resource, field); ok {
			return v, true
		}
		return "", false
	}
}

// awaitStackRefString reads a single exported output by key and awaits
// its sdk.Output to a string. Returns ok=false on any shape mismatch
// (missing key, non-string value, resolve error).
func awaitStackRefString(ctx *sdk.Context, ref *sdk.StackReference, key string) (string, bool) {
	od, err := ref.GetOutputDetails(key)
	if err != nil {
		return "", false
	}
	// GetOutputDetails returns `OutputDetails{Value, SecretValue}`.
	// Prefer Value; fall back to SecretValue (plain-text form of a
	// pulumi-side secret, which StackReference unwraps).
	if s, ok := od.Value.(string); ok && s != "" {
		return s, true
	}
	if s, ok := od.SecretValue.(string); ok && s != "" {
		return s, true
	}
	return "", false
}

// parentListOutputResolver is the list-shaped sibling of
// parentOutputResolver. Resolves `${parent-list:<resource>.<field>}`
// tokens against the parent stack's exports that are `[]any` of
// strings.
//
// Same two-strategy lookup as the scalar resolver — flat-key
// (`<resource>-<field>` returning a `[]any`) first, then map-key
// (`<resource>` returning a map whose `<field>` is a `[]any`).
// Element-type coercion: every element must be a string; a
// non-string element returns ok=false (fail-open, same as scalar).
//
// The caller's interpolation pass REPLACES the sole-content list
// token with the resulting `[]string` (widened to `[]any` at the
// map leaf). Missing exports retain the sentinel so later passes can
// complete the substitution.
func parentListOutputResolver(ctx *sdk.Context, parent *pApi.ParentInfo) func(resource, field string) ([]string, bool) {
	if ctx == nil || parent == nil || parent.FullReference == "" {
		return nil
	}
	var (
		stackRef *sdk.StackReference
		dialErr  error
		once     sync.Once
	)
	dial := func() {
		stackRef, dialErr = sdk.NewStackReference(ctx, parent.FullReference, nil)
	}
	return func(resource, field string) ([]string, bool) {
		once.Do(dial)
		if dialErr != nil || stackRef == nil {
			return nil, false
		}
		if v, ok := awaitStackRefStringList(stackRef, resource+"-"+field); ok {
			return v, true
		}
		if v, ok := awaitStackRefMapStringList(stackRef, resource, field); ok {
			return v, true
		}
		return nil, false
	}
}

// awaitStackRefStringList reads a single exported output by key and
// coerces its sdk.Output to `[]string`. Returns ok=false on any
// shape mismatch (missing key, non-slice value, a non-string
// element, empty list).
func awaitStackRefStringList(ref *sdk.StackReference, key string) ([]string, bool) {
	od, err := ref.GetOutputDetails(key)
	if err != nil {
		return nil, false
	}
	if list, ok := coerceStringList(od.Value); ok {
		return list, true
	}
	if list, ok := coerceStringList(od.SecretValue); ok {
		return list, true
	}
	return nil, false
}

// awaitStackRefMapStringList reads a map-shaped output and extracts
// a `[]string` at the named field. Same fail-open shape as
// awaitStackRefStringList.
func awaitStackRefMapStringList(ref *sdk.StackReference, mapKey, field string) ([]string, bool) {
	od, err := ref.GetOutputDetails(mapKey)
	if err != nil {
		return nil, false
	}
	m, ok := od.Value.(map[string]any)
	if !ok {
		m, ok = od.SecretValue.(map[string]any)
		if !ok {
			return nil, false
		}
	}
	return coerceStringList(m[field])
}

// coerceStringList accepts an `any` that MUST be a `[]any` of
// strings (the stack-ref JSON-shape for a Pulumi export of a string
// list) and returns the typed `[]string`. Rejects empty lists, nil,
// and any non-string element — same fail-open discipline as the
// scalar paths.
func coerceStringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, el := range list {
		s, ok := el.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// awaitStackRefMapField reads a map-shaped output and extracts a
// scalar string at the named field. Mirrors awaitStackRefString's
// fail-open shape.
func awaitStackRefMapField(ctx *sdk.Context, ref *sdk.StackReference, mapKey, field string) (string, bool) {
	od, err := ref.GetOutputDetails(mapKey)
	if err != nil {
		return "", false
	}
	m, ok := od.Value.(map[string]any)
	if !ok {
		m, ok = od.SecretValue.(map[string]any)
		if !ok {
			return "", false
		}
	}
	v, ok := m[field]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return "", false
	}
	return s, true
}

// templateConfigMap unwraps a parent-stack template's `config:` block
// into a `map[string]any` the interpolation layer can read. The
// template's `Config.Config` is `any` in the public type (operators
// may supply typed plugin configs); interpolation only cares about
// scalar string values keyed by name, so we check-cast and no-op the
// non-map shapes. Returns nil if nothing is interpolatable — the
// interpolation layer then can't resolve `${template.…}` tokens and
// leaves them in place (fail-open contract).
func templateConfigMap(tpl api.StackDescriptor) map[string]any {
	m, ok := tpl.Config.Config.(map[string]any)
	if !ok {
		return nil
	}
	return m
}

// mergeComponentDefaults overlays an operator's .Raw map on top of the
// plugin's declared defaults for a component resource type. Returns a
// fresh map; operator-wins per `pApi.DeepMergeComponentRaw`. When no
// defaults are registered (plugin pre-dates slice 1d.6), the operator
// map is returned as-is so today's behaviour is preserved.
//
// Unmarshal error on the stored defaults is logged (debug) and swallowed
// — that path should be impossible because `RegisterComponentDefaults`
// accepts the bytes verbatim from the plugin's SchemaResponse and the
// plugin produced them via json.Marshal. A bogus defaults blob would
// deterministically break every dispatch for that component type if we
// returned an error here, so we fail-open to today's behaviour rather
// than fail-closed on a plugin author's mistake.
func mergeComponentDefaults(resourceType, templateType string, operatorRaw map[string]any) map[string]any {
	defaultsJSON := pApi.GetComponentDefaults(resourceType)
	if len(defaultsJSON) == 0 {
		// No defaults registered — operator config crosses verbatim.
		return operatorRaw
	}
	var defaults map[string]any
	if err := json.Unmarshal(defaultsJSON, &defaults); err != nil {
		// Fail-open — see function-level comment.
		return operatorRaw
	}
	return pApi.DeepMergeComponentRaw(pApi.ResolveComponentDefaults(defaults, templateType), operatorRaw)
}

func mergeComponentIntoTemplate(
	template api.StackDescriptor,
	componentResourceName string,
	cfg *api.ComponentConfig,
) (*api.ResourceDescriptor, error) {
	if fnc, ok := pApi.ComponentTemplateMergeFuncs[template.Type]; ok {
		return fnc(template, componentResourceName, cfg)
	}
	// Pass-through default — the template config is used unchanged.
	return &api.ResourceDescriptor{
		Type:    template.Type,
		Name:    componentResourceName,
		Config:  template.Config,
		Inherit: template.Inherit,
	}, nil
}

// awaitCollectorOutputs resolves every output the compute processors
// registered on the collector, repeating until no new ones appear (an
// apply may register further outputs).
func awaitCollectorOutputs(ctx context.Context, collector pApi.ComputeContextCollector) error {
	drained := 0
	for {
		outs := collector.Outputs()
		if len(outs) == drained {
			return nil
		}
		for _, o := range outs[drained:] {
			if _, err := internals.UnsafeAwaitOutput(ctx, o); err != nil {
				return errors.Wrap(err, "await compute-context output")
			}
		}
		drained = len(outs)
	}
}
