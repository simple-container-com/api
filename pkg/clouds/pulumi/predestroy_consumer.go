// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	bSecrets "github.com/pulumi/pulumi/pkg/v3/backend/secrets"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	pulumiKubernetes "github.com/simple-container-com/api/pkg/clouds/pulumi/kubernetes"
)

// runPreDestroyHooks runs the hooks of a real destroy only. A preview must
// not let a plugin act on anything.
func runPreDestroyHooks(preview bool, hooks []func(auto.Stack), stackSource auto.Stack) {
	if preview {
		return
	}
	for _, hook := range hooks {
		hook(stackSource)
	}
}

func runPreDestroyHookFuncs(ctx context.Context, stack api.Stack, params api.DestroyParams, stackSource auto.Stack, pdc pApi.PreDestroyContext, p *pulumi) {
	if pdc.Project == "" {
		pdc.Project = stackProject(ctx, stackSource)
	}
	for _, hook := range pApi.PreDestroyHookFuncs {
		hook(ctx, stack, params, stackSource, pdc, p.logger)
	}
}

// parentPreDestroyHook never carries used resources: a parent stack is no
// component's consumer.
func (p *pulumi) parentPreDestroyHook(ctx context.Context, parentStack api.Stack, params api.DestroyParams, preview bool) func(auto.Stack) {
	return func(stackSource auto.Stack) {
		runPreDestroyHookFuncs(ctx, parentStack, params, stackSource, pApi.PreDestroyContext{DryRun: preview}, p)
	}
}

func (p *pulumi) childPreDestroyHook(ctx context.Context, childStack api.Stack, params api.DestroyParams, preview bool, readParentOutputs func(fullRef string) (auto.OutputMap, error)) func(auto.Stack) {
	return func(stackSource auto.Stack) {
		pdc := p.childPreDestroyContext(ctx, childStack, params, preview, readParentOutputs)
		runPreDestroyHookFuncs(ctx, childStack, params, stackSource, pdc, p)
	}
}

// childPreDestroyContext resolves the child's plugin-owned `uses:` entries
// the way deployStackProgram does: names from the client descriptor, the
// resource from the parent's server.yaml in the parent env. The parent
// outputs are read only when there is something to send.
func (p *pulumi) childPreDestroyContext(ctx context.Context, stack api.Stack, params api.DestroyParams, preview bool, readParentOutputs func(fullRef string) (auto.OutputMap, error)) pApi.PreDestroyContext {
	clientDesc, ok := stack.Client.Stacks[params.Environment]
	if !ok {
		return pApi.PreDestroyContext{DryRun: preview}
	}
	return p.usedResourcesContext(ctx, stack, params.Environment, clientUses(clientDesc.Config.Config), preview, readParentOutputs)
}

// usedResourcesContext builds the PreDestroy context for the named `uses:`
// entries of stack in env; names that are not plugin-owned are skipped.
func (p *pulumi) usedResourcesContext(ctx context.Context, stack api.Stack, env string, names []string, preview bool, readParentOutputs func(fullRef string) (auto.OutputMap, error)) pApi.PreDestroyContext {
	pdc := pApi.PreDestroyContext{DryRun: preview}
	clientDesc, ok := stack.Client.Stacks[env]
	if !ok {
		return pdc
	}
	parentEnv, _ := deployTemplateName(stack, env)
	// ownerEnvs: the env that declares each used resource. It differs from
	// parentEnv for an `inherit:` placeholder, and it is the env the
	// resource's parent-stack exports are keyed by.
	ownerEnvs := map[string]string{}
	for _, name := range names {
		res, ownerEnv, ok := stack.Server.Resources.ResolveResource(parentEnv, name)
		if !ok || !pApi.IsPluginType(res.Type) {
			continue
		}
		if res.Name == "" {
			res.Name = name
		}
		ownerEnvs[res.Name] = ownerEnv
		pdc.UsedResources = append(pdc.UsedResources, pApi.PreDestroyUsedResource{Descriptor: res})
	}
	if len(pdc.UsedResources) == 0 {
		return pdc
	}

	parent := p.preDestroyParentInfo(clientDesc.ParentStack, parentEnv, env)
	var outs auto.OutputMap
	if readParentOutputs != nil {
		var err error
		if outs, err = readParentOutputs(parent.FullReference); err != nil {
			p.logger.Warn(ctx, "pre-destroy: read outputs of parent stack %q: %v", parent.FullReference, err)
		}
	}
	for i := range pdc.UsedResources {
		name := pdc.UsedResources[i].Descriptor.Name
		ownerEnv := ownerEnvs[name]
		prefixes := componentOutputPrefixes(parent.StackName, name, ownerEnv, env)
		resParent := *parent
		resParent.ParentEnv = ownerEnv
		pdc.UsedResources[i].Descriptor = resolvePreDestroyRefs(pdc.UsedResources[i].Descriptor, ownerEnv, outs)
		pdc.UsedResources[i].ParentStack = &resParent
		pdc.UsedResources[i].ParentOutputs = lo.PickBy(outs, func(k string, _ auto.OutputValue) bool {
			return lo.SomeBy(prefixes, func(p string) bool { return strings.HasPrefix(k, p) })
		})
	}
	return pdc
}

// componentOutputPrefixes are the parent output keys a component owns: its
// own `<name>-*` exports and its dispatched template's
// `<parentStack>-<name>-<env>-*` ones.
func componentOutputPrefixes(parentStack, name string, envs ...string) []string {
	prefixes := []string{name + "-"}
	for _, env := range lo.Uniq(envs) {
		prefixes = append(prefixes, parentStack+"-"+name+"-"+env+"-")
	}
	return prefixes
}

func (p *pulumi) preDestroyParentInfo(parentStack, parentEnv, env string) *pApi.ParentInfo {
	var org, project string
	if p.provisionerCfg != nil {
		org = p.provisionerCfg.Organization
	}
	if p.configFile != nil {
		project = p.configFile.ProjectName
	}
	full := pApi.ExpandStackReference(parentStack, org, project)
	return &pApi.ParentInfo{
		StackName:     pApi.CollapseStackReference(full),
		ParentEnv:     parentEnv,
		StackEnv:      env,
		FullReference: full,
		UsesResource:  true,
	}
}

// clientUses reads `uses:` off a client descriptor before the deploy-time
// template merge, which destroy does not run. Declaration order, deduplicated.
func clientUses(cfg any) []string {
	if uses := orderedUses(cfg); uses != nil {
		return uses
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil
	}
	var v struct {
		Uses []string `json:"uses"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil
	}
	return lo.Uniq(v.Uses)
}

// readStackOutputs reads a stack's outputs, secrets included, the way a
// StackReference does: through the logged-in backend by fully-qualified
// reference, so a parent in another project resolves.
func (p *pulumi) readStackOutputs(ctx context.Context, fullRef string) (auto.OutputMap, error) {
	if p.backend == nil {
		return nil, errors.New("not logged in to a backend")
	}
	ref, err := p.backend.ParseStackReference(fullRef)
	if err != nil {
		return nil, err
	}
	s, err := p.backend.GetStack(ctx, ref)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, errors.Errorf("stack %q has no state", fullRef)
	}
	if p.secretsProviderPassphrase != "" {
		if err := os.Setenv(pApi.ConfigPassphraseEnvVar, p.secretsProviderPassphrase); err != nil {
			return nil, err
		}
	}
	props, err := s.SnapshotStackOutputs(ctx, bSecrets.DefaultProvider)
	if err != nil {
		return nil, err
	}
	out := auto.OutputMap{}
	for k, v := range props.All {
		pv := resource.ToResourcePropertyValue(v)
		out[k] = auto.OutputValue{Value: plainOutput(pv), Secret: pv.ContainsSecrets()}
	}
	return out, nil
}

func plainOutput(v resource.PropertyValue) any {
	return v.MapRepl(nil, func(v resource.PropertyValue) (any, bool) {
		if v.IsSecret() {
			return plainOutput(v.SecretValue().Element), true
		}
		return nil, false
	})
}

// stackProject is the Pulumi project of stackSource, empty when the stack
// has no workspace (a zero-value auto.Stack).
func stackProject(ctx context.Context, stackSource auto.Stack) string {
	ws := stackSource.Workspace()
	if ws == nil {
		return ""
	}
	ps, err := ws.ProjectSettings(ctx)
	if err != nil || ps == nil {
		return ""
	}
	return string(ps.Name)
}

// resolvePreDestroyRefs replaces a whole-string `${resource:<sibling>.kubeconfig}`
// in a used component's config with the sibling's kubeconfig as the parent stack
// exported it. ComputeProcess resolves such a reference from the live sibling
// outputs; a destroy has none, and a plugin that tunnels into the cluster (its
// deregistration call) would otherwise be handed the literal. An export that is
// not there leaves the reference as written, which the plugin must treat as
// "not available". The descriptor is copied: the caller's is shared.
func resolvePreDestroyRefs(desc api.ResourceDescriptor, ownerEnv string, outs auto.OutputMap) api.ResourceDescriptor {
	cfg, ok := desc.Config.Config.(*api.PluginFieldConfig)
	if !ok || cfg == nil || len(cfg.Raw) == 0 || len(outs) == 0 {
		return desc
	}
	raw := make(map[string]any, len(cfg.Raw))
	for k, v := range cfg.Raw {
		raw[k] = v
		s, isStr := v.(string)
		if !isStr {
			continue
		}
		ref, isRef, err := api.ParseResourceRef(s)
		if err != nil || !isRef || ref.Key != k8s.KubeconfigRefKey {
			continue
		}
		clusterName := ref.ResourceName + lo.If(ownerEnv != "", "--"+ownerEnv).Else("")
		if out, found := outs[pulumiKubernetes.ToKubeconfigExport(clusterName)]; found {
			if str, _ := out.Value.(string); str != "" {
				raw[k] = str
			}
		}
	}
	stripped := *cfg
	stripped.Raw = raw
	desc.Config.Config = &stripped
	return desc
}
