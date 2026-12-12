// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"context"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
)

type (
	ProvisionFunc           func(sdkCtx *sdk.Context, stack api.Stack, input api.ResourceInput, params ProvisionParams) (*api.ResourceOutput, error)
	ComputeProcessorFunc    func(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, collector ComputeContextCollector, params ProvisionParams) (*api.ResourceOutput, error)
	RegistrarFunc           func(sdkCtx *sdk.Context, desc api.RegistrarDescriptor, params ProvisionParams) (Registrar, error)
	InitStateStoreFunc      func(ctx context.Context, authCfg api.StateStorageConfig, log logger.Logger) error
	InitSecretsProviderFunc func(ctx context.Context, log logger.Logger) (secretsProviderURL string, passphrase string, env map[string]string, err error)
	PreDestroyHookFunc      func(ctx context.Context, stack api.Stack, params api.DestroyParams, stackSource auto.Stack, pdc PreDestroyContext, log logger.Logger)
)

// PreDestroyContext is what a pre-destroy hook gets beyond the stack itself.
type PreDestroyContext struct {
	DryRun bool
	// Project is the Pulumi project of the stack being destroyed.
	Project string
	// UsedResources is set on a child stack destroy only: the child's
	// plugin-owned `uses:` entries, in declaration order.
	UsedResources []PreDestroyUsedResource
}

// PreDestroyUsedResource is one `uses:` entry of the child being destroyed.
type PreDestroyUsedResource struct {
	// Descriptor is the server.yaml resource as deploy resolves it; the
	// sidecar applies api.ConsumerView before it crosses the bus.
	Descriptor  api.ResourceDescriptor
	ParentStack *ParentInfo
	// ParentOutputs holds the parent stack outputs keyed `<name>-*`.
	ParentOutputs auto.OutputMap
}

var (
	InitStateStoreFuncByType      = map[string]InitStateStoreFunc{}
	InitSecretsProviderFuncByType = map[string]InitSecretsProviderFunc{}
	ProviderFuncByType            = map[string]ProvisionFunc{}
	ProvisionFuncByType           = map[string]ProvisionFunc{}
	RegistrarFuncByType           = map[string]RegistrarFunc{}
	ComputeProcessorFuncByType    = map[string]ComputeProcessorFunc{}
	PreDestroyHookFuncs           []PreDestroyHookFunc

	// PluginResourceTypes names every resource / provider / compute-processor
	// / registrar type that a plugin has advertised in its Schema. SC core's
	// configureResource and getProvisionParams consult it to decide whether
	// to run initProvider — plugin-managed types own their provider
	// construction internally, in the plugin's own pulumi.Context, since a
	// ProviderResource handle doesn't cross pctx boundaries. See
	// forge/docs/design/2026-10-24/sc-plugin-architecture/04 Addendum H.
	PluginResourceTypes = map[string]struct{}{}

	// ComponentResourceTypes names every resource type a plugin has
	// advertised as an SC Component in its Schema
	// (SchemaResponse.component_resource_types, slice 1a of the
	// sc-components-platform milestone).
	//
	// The sidecar wrapper in plugin_sidecars.go consults this to decide
	// whether to run its template-dispatch pre-step before the plugin's
	// Provision RPC fires: a Component resource's config carries a
	// `deployTo:` key naming a template, and core dispatches that template
	// with plugin-supplied overrides merged over the operator's template
	// config.
	//
	// Populated at plugin-load time by preEnginePluginBundle.RegisterSidecars.
	// Set-membership is the dispatch discriminator — NOT a Go-interface
	// assertion on the config value, which can't match for plugin-owned
	// types in production (see pkg/api/component_config.go header + the
	// operator memory interface_assertion_against_plugin_owned_value_fails_in_prod).
	//
	// Design: forge/docs/design/2026-11-10/sc-components-platform/ §P1.
	ComponentResourceTypes = map[string]struct{}{}

	// ComponentAllowedOverrides records, per Component resource type, the
	// `.Raw` keys a plugin may set on its dispatched template's config.
	// Populated at plugin-load time from
	// SchemaResponse.component_allowed_overrides. Parse-time validation
	// (pkg/api/plugin_requirements.go) refuses any override not on this
	// list; the sidecar wrapper enforces the same as defense-in-depth.
	//
	// Starter allowlist for most components:
	// [image, env, ingressRoutes, imagePullSecretRef]. Operator-locked
	// by omission: vpc, subnets, iam, anything that would let a plugin
	// re-point the operator's compute at an attacker VPC.
	ComponentAllowedOverrides = map[string][]string{}

	// SupportsComponent records, per plugin name, which of its resource
	// types the plugin's Provision RPC accepts SC Components dispatch
	// for — i.e. its ProvisionFunc reads ProvisionRequest.component_raw
	// and overlays operator-declared component fields onto its typed
	// input struct before building the cloud resource.
	//
	// Populated at plugin-load time by preEnginePluginBundle.RegisterSidecars
	// from SchemaResponse.supports_component (slice 1a.1 of
	// sc-components-platform; design doc §#19 path (b)).
	//
	// Parse-time validation (pkg/api/component_validation.go) refuses a
	// Component resource whose deployTo:-target template type is not in
	// SupportsComponent for any loaded plugin — unless the type has an
	// in-tree componentTemplateMergeFuncs entry (vm-compose). This
	// mitigates the path-(b) foot-gun: a plugin that forgets to honour
	// ComponentRaw silently behaving as pass-through; the parse-time
	// refusal forces the plugin's Schema to opt in before any dispatch
	// can reach the plugin.
	SupportsComponent = map[string]map[string]struct{}{}

	// ComponentDefaults records, per SC Component resource type, the
	// plugin-provided default `.Raw` map (as JSON bytes, as it crossed
	// the plugin bus). SC core deep-merges the operator's declared
	// `.Raw` ON TOP of this at dispatch time — operator keys win.
	//
	// Populated at plugin-load time by preEnginePluginBundle.RegisterSidecars
	// from SchemaResponse.component_defaults (slice 1d.6 of
	// sc-components-platform). Older plugin binaries that pre-date the
	// field register no entry; dispatch merges onto nil → operator config
	// used verbatim — i.e. today's behaviour.
	//
	// Keyed by resource type, not plugin name — one plugin owns one
	// defaults blob per component type it advertises.
	ComponentDefaults = map[string][]byte{}

	// PeerCapabilities records, per loaded plugin NAME, the set of
	// capability names the plugin advertised via
	// `SchemaResponse.peer_capabilities`. SC core's peer dispatcher
	// (plugin_peer_dispatch.go `"PluginInvoke"` case) refuses a
	// cross-plugin call whose `capability` is not advertised on the
	// target plugin — operator-safe default is "no peer surface".
	//
	// Populated at plugin-load time by preEnginePluginBundle.RegisterSidecars
	// from SchemaResponse.peer_capabilities. Keyed by plugin name
	// because capabilities are plugin-local tokens (two plugins may
	// each expose `mint-scoped-user` with different semantics).
	PeerCapabilities = map[string]map[string]struct{}{}
)

// RegisterSupportsComponent marks a (pluginName, resourceType) pair as
// opted into the SC Components dispatch surface via the ComponentRaw
// side-channel. Called by preEnginePluginBundle.RegisterSidecars for
// every entry in the plugin's SchemaResponse.supports_component.
func RegisterSupportsComponent(pluginName, resourceType string) {
	if pluginName == "" || resourceType == "" {
		return
	}
	if SupportsComponent[pluginName] == nil {
		SupportsComponent[pluginName] = map[string]struct{}{}
	}
	SupportsComponent[pluginName][resourceType] = struct{}{}
}

// AnyPluginSupportsComponent reports whether any loaded plugin has
// advertised supports_component for the given resource type. Used by
// parse-time validation to refuse a Component resource whose deployTo:
// template type no plugin has opted into (unless the type has an
// in-tree merge func).
func AnyPluginSupportsComponent(resourceType string) bool {
	for _, perPlugin := range SupportsComponent {
		if _, ok := perPlugin[resourceType]; ok {
			return true
		}
	}
	return false
}

// RegisterComponentResourceType marks a resource type as an SC Component.
// Called by preEnginePluginBundle.RegisterSidecars for every entry in
// the plugin's SchemaResponse.component_resource_types.
func RegisterComponentResourceType(resourceType string, allowedOverrides []string) {
	if resourceType == "" {
		return
	}
	ComponentResourceTypes[resourceType] = struct{}{}
	if allowedOverrides != nil {
		ComponentAllowedOverrides[resourceType] = append([]string(nil), allowedOverrides...)
	}
}

// IsComponentResourceType reports whether a resource type is an SC
// Component.
func IsComponentResourceType(resourceType string) bool {
	_, ok := ComponentResourceTypes[resourceType]
	return ok
}

// IsComponentOverrideAllowed reports whether a plugin may set the given
// `.Raw` key as an override on the Component resource type's dispatched
// template config.
func IsComponentOverrideAllowed(resourceType, key string) bool {
	for _, k := range ComponentAllowedOverrides[resourceType] {
		if k == key {
			return true
		}
	}
	return false
}

// RegisterPeerCapability marks a (pluginName, capability) pair as an
// advertised peer-invoke surface. Called by
// preEnginePluginBundle.RegisterSidecars for every entry in a plugin's
// SchemaResponse.peer_capabilities. Empty inputs are a no-op.
func RegisterPeerCapability(pluginName, capability string) {
	if pluginName == "" || capability == "" {
		return
	}
	if PeerCapabilities[pluginName] == nil {
		PeerCapabilities[pluginName] = map[string]struct{}{}
	}
	PeerCapabilities[pluginName][capability] = struct{}{}
}

// HasPeerCapability reports whether the given target plugin has
// advertised the capability. SC core's PluginInvoke dispatcher refuses
// a call to an unadvertised capability — operator-safe default is "no
// peer surface" for plugins that pre-date the field.
func HasPeerCapability(pluginName, capability string) bool {
	if _, ok := PeerCapabilities[pluginName]; !ok {
		return false
	}
	_, ok := PeerCapabilities[pluginName][capability]
	return ok
}

// PreProvisionSupport records, per plugin name, whether the plugin's
// Schema advertised `supports_pre_provision = true`. Populated at
// plugin-load time by preEnginePluginBundle.RegisterSidecars from the
// Schema response. Plugins that pre-date the field default to false
// — SC core's dispatch skips the PreProvision RPC entirely for them.
var PreProvisionSupport = map[string]bool{}

// RegisterPreProvisionSupport marks the given plugin name as
// implementing the PreProvision RPC. Empty input is a no-op.
func RegisterPreProvisionSupport(pluginName string) {
	if pluginName == "" {
		return
	}
	PreProvisionSupport[pluginName] = true
}

// PluginSupportsPreProvision reports whether the plugin has
// advertised PreProvision support — gates the dispatch-site call so
// older plugin binaries (and plugins that chose not to implement the
// RPC) are never dialled for it.
func PluginSupportsPreProvision(pluginName string) bool {
	return PreProvisionSupport[pluginName]
}

// RegisterComponentDefaults records the plugin's default `.Raw` for a
// Component resource type. Called by preEnginePluginBundle.RegisterSidecars
// from SchemaResponse.component_defaults. Empty / nil input is a no-op so
// a plugin advertising a component without defaults is fine.
func RegisterComponentDefaults(resourceType string, defaultsJSON []byte) {
	if resourceType == "" || len(defaultsJSON) == 0 {
		return
	}
	ComponentDefaults[resourceType] = append([]byte(nil), defaultsJSON...)
}

// ComponentSecretEnvMap records, per Component resource type, the
// plugin's `{<secret-field-on-config>: <ENV_VAR_NAME>}` mapping. SC
// core's Component dispatch sidecar reads the Schema advertisement
// (`SchemaResponse.component_secret_env_map`) and populates this
// map at plugin-load time; the template-side overlay (e.g.
// sc-plugin-aws/plugin/internal/component_raw.go) then translates
// each populated field on the operator's `.Raw` into
// `cfg.Secrets[<ENV_VAR>]`.
//
// Why keyed by resource type rather than plugin name: two plugins
// could, in principle, advertise the same Component type (they
// won't in practice — `supports_component` takes exclusive
// ownership — but the shape stays symmetric with the rest of the
// Component registries here). Lookup is O(1) on the type.
var ComponentSecretEnvMap = map[string]map[string]string{}

// RegisterComponentSecretEnvMap records the plugin's secret-env
// mapping for one Component resource type. Called by
// preEnginePluginBundle.RegisterSidecars from
// SchemaResponse.component_secret_env_map. Empty inputs are no-ops.
//
// Repeated calls for the same resource type merge; later calls
// win per-key. Plugins should keep the Schema value authoritative
// — the merge is defensive.
func RegisterComponentSecretEnvMap(resourceType string, mapping map[string]string) {
	if resourceType == "" || len(mapping) == 0 {
		return
	}
	existing := ComponentSecretEnvMap[resourceType]
	if existing == nil {
		existing = map[string]string{}
	}
	for k, v := range mapping {
		if k == "" || v == "" {
			continue
		}
		existing[k] = v
	}
	ComponentSecretEnvMap[resourceType] = existing
}

// GetComponentSecretEnvMap returns a copy of the plugin's declared
// secret-env mapping for a Component resource type. Returns nil
// when the plugin advertised none.
func GetComponentSecretEnvMap(resourceType string) map[string]string {
	m, ok := ComponentSecretEnvMap[resourceType]
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// GetComponentDefaults returns a copy of the plugin's declared default
// `.Raw` for a Component resource type. Nil when the plugin advertised
// none (or hasn't loaded yet).
func GetComponentDefaults(resourceType string) []byte {
	b, ok := ComponentDefaults[resourceType]
	if !ok {
		return nil
	}
	return append([]byte(nil), b...)
}

// DeepMergeComponentRaw overlays an operator's `.Raw` map on top of a
// plugin's defaults map, operator-wins:
//
//   - Nested maps are merged per-key: plugin keys the operator did NOT
//     set stay; operator keys overwrite.
//   - Lists are REPLACED by the operator's value (no append). Rationale:
//     a list override should be a complete declaration so the operator
//     can see the exact effective value. Matches the precedent set by
//     the `ComponentAllowedOverrides` enforcement on `env:` + `secrets:`.
//   - Scalars: operator wins.
//
// A nil defaults map returns the operator map unchanged (today's
// behaviour for plugins that never declared defaults). A nil operator
// map returns the defaults copy — all plugin defaults applied as-is.
//
// Both inputs are left unmutated; the returned map is freshly allocated
// so the operator's own config (held by SC core elsewhere) is not
// modified by the merge.
func DeepMergeComponentRaw(defaults, operator map[string]any) map[string]any {
	if len(defaults) == 0 {
		return deepCopyAnyMap(operator)
	}
	out := deepCopyAnyMap(defaults)
	if operator == nil {
		return out
	}
	for k, opV := range operator {
		// `IsComponentConfigTopLevelKey` keys (storage/metadata/databases/…)
		// are structurally identical across operator and defaults; fall
		// through to the per-value merge. We don't need to special-case
		// them here because the per-value rules below handle every shape.
		defV, inDefaults := out[k]
		if !inDefaults {
			out[k] = deepCopyAny(opV)
			continue
		}
		out[k] = mergeValue(defV, opV)
	}
	return out
}

// ComponentTemplateDefaultsKey names the optional block inside a plugin's
// ComponentDefaults that holds defaults for ONE kind of deployTo template:
//
//	{ "env": {...}, "templateDefaults": { "k3s-cloudrun": {...} } }
//
// A component's base defaults are written for the template it was first built
// for (a Lambda, say); on another template some of them are wrong — a bucket
// env var on a cluster that has no AWS bucket — and an operator cannot delete a
// default, only overwrite it. This block lets the plugin say "on THIS template
// type, change these", without a per-template registry on the wire.
const ComponentTemplateDefaultsKey = "templateDefaults"

// ResolveComponentDefaults returns the defaults to merge operator config onto
// for a component deployed to a template of templateType: the base defaults with
// the matching templateDefaults entry applied on top, and the templateDefaults
// block itself removed (it is an instruction to core, never a config key).
//
// The entry is deep-merged like operator config (maps merge, lists and scalars
// replace) except that an explicit null DELETES the base key — the one thing an
// operator cannot do, and the reason this exists. An empty templateType, or one
// the block does not name, yields the base defaults. The input is not mutated.
func ResolveComponentDefaults(defaults map[string]any, templateType string) map[string]any {
	out := deepCopyAnyMap(defaults)
	if out == nil {
		return nil
	}
	byTemplate, _ := out[ComponentTemplateDefaultsKey].(map[string]any)
	delete(out, ComponentTemplateDefaultsKey)
	if overlay, ok := byTemplate[templateType].(map[string]any); ok && templateType != "" {
		return mergeWithDeletes(out, overlay)
	}
	return out
}

// mergeWithDeletes is DeepMergeComponentRaw where a nil overlay value removes
// the key. Mutates and returns base, which the caller owns.
func mergeWithDeletes(base, overlay map[string]any) map[string]any {
	for k, v := range overlay {
		if v == nil {
			delete(base, k)
			continue
		}
		baseMap, bOk := base[k].(map[string]any)
		overMap, oOk := v.(map[string]any)
		if bOk && oOk {
			base[k] = mergeWithDeletes(baseMap, overMap)
			continue
		}
		base[k] = deepCopyAny(v)
	}
	return base
}

// mergeValue applies the merge rules for a single value pair. Factored
// out of DeepMergeComponentRaw so recursion on nested maps reuses the
// same logic.
func mergeValue(defV, opV any) any {
	// Nested map: recurse.
	defMap, defOk := defV.(map[string]any)
	opMap, opOk := opV.(map[string]any)
	if defOk && opOk {
		return DeepMergeComponentRaw(defMap, opMap)
	}
	// Any other shape: operator wins, including lists-vs-lists and
	// scalar-vs-scalar. deepCopy so the returned map shares no
	// slices with the operator's live config (future mutations
	// would otherwise bleed back).
	return deepCopyAny(opV)
}

// deepCopyAnyMap copies a map[string]any, recursively copying its
// values. Used by DeepMergeComponentRaw so the merge result is safe to
// mutate without touching either input.
func deepCopyAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyAny(v)
	}
	return out
}

// deepCopyAny recursively copies an `any` tree rooted at a map / slice
// / scalar. Preserves original scalar types (string / bool / float64 /
// int / nil) — json.Unmarshal into `map[string]any` produces only these
// plus map[string]any and []any, which is the universe this helper
// handles. Any other concrete type is returned by value (fine for
// immutable types; a shared pointer would be a hazard, but SC's
// component raw path doesn't put those here).
func deepCopyAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return deepCopyAnyMap(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopyAny(e)
		}
		return out
	default:
		return v
	}
}

// RegisterPluginType marks a resource type as plugin-dispatched. Called
// by preEnginePluginBundle.RegisterSidecars for every type the plugin
// advertises in Schema (resource / provider / compute-processor). SC
// core's provision flow uses this to skip initProvider for the type.
func RegisterPluginType(resourceType string) {
	if resourceType == "" {
		return
	}
	PluginResourceTypes[resourceType] = struct{}{}
}

// IsPluginType reports whether a resource type is plugin-dispatched.
func IsPluginType(resourceType string) bool {
	_, ok := PluginResourceTypes[resourceType]
	return ok
}

func RegisterInitStateStore(providerType string, fnc InitStateStoreFunc) {
	InitStateStoreFuncByType = lo.Assign(InitStateStoreFuncByType, map[string]InitStateStoreFunc{
		providerType: fnc,
	})
}

func RegisterInitSecretsProvider(providerType string, fnc InitSecretsProviderFunc) {
	InitSecretsProviderFuncByType = lo.Assign(InitSecretsProviderFuncByType, map[string]InitSecretsProviderFunc{
		providerType: fnc,
	})
}

func RegisterProvider(providerType string, fnc ProvisionFunc) {
	ProviderFuncByType = lo.Assign(ProviderFuncByType, map[string]ProvisionFunc{
		providerType: fnc,
	})
}

func RegisterResources(register map[string]ProvisionFunc) {
	ProvisionFuncByType = lo.Assign(ProvisionFuncByType, register)
}

func RegisterRegistrar(providerType string, fnc RegistrarFunc) {
	RegistrarFuncByType = lo.Assign(RegistrarFuncByType, map[string]RegistrarFunc{
		providerType: fnc,
	})
}

func RegisterComputeProcessor(register map[string]ComputeProcessorFunc) {
	ComputeProcessorFuncByType = lo.Assign(ComputeProcessorFuncByType, register)
}

func RegisterPreDestroyHook(fnc PreDestroyHookFunc) {
	PreDestroyHookFuncs = append(PreDestroyHookFuncs, fnc)
}

// ComponentReleaseHook is a plugin's PreDestroy hook with the types the
// plugin owns. A deploy that drops a plugin-owned `uses:` entry calls only
// the owners of the dropped types, so no other plugin sees a destroy.
type ComponentReleaseHook struct {
	OwnedTypes []string
	Fn         PreDestroyHookFunc
}

var ComponentReleaseHooks []ComponentReleaseHook

func RegisterComponentReleaseHook(ownedTypes []string, fnc PreDestroyHookFunc) {
	ComponentReleaseHooks = append(ComponentReleaseHooks, ComponentReleaseHook{OwnedTypes: ownedTypes, Fn: fnc})
}

// ComponentTemplateMergeFunc — see pulumi/plugin_sidecars.go for the full
// doc. Lives here rather than in the pulumi package so per-template
// drivers (pulumi/vm, pulumi/aws, …) can register without creating an
// import cycle back up into pulumi.
type ComponentTemplateMergeFunc func(
	template api.StackDescriptor,
	componentResourceName string,
	cfg *api.ComponentConfig,
) (*api.ResourceDescriptor, error)

var ComponentTemplateMergeFuncs = map[string]ComponentTemplateMergeFunc{}

// RegisterComponentTemplateMergeFunc registers a per-template-type merge
// function for the SC Components dispatch. Thread-safety matches the
// ProvisionFuncByType pattern — populated once at startup, not mutex-guarded.
func RegisterComponentTemplateMergeFunc(templateType string, fnc ComponentTemplateMergeFunc) {
	if templateType == "" || fnc == nil {
		return
	}
	ComponentTemplateMergeFuncs[templateType] = fnc
}
