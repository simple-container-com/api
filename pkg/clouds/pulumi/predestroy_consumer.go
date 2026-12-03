// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	"github.com/pulumi/pulumi/pkg/v3/backend"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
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

func (p *pulumi) childPreDestroyHook(ctx context.Context, childStack api.Stack, params api.DestroyParams, preview bool, readParentOutputs func() (auto.OutputMap, error)) func(auto.Stack) {
	return func(stackSource auto.Stack) {
		pdc := p.childPreDestroyContext(ctx, childStack, params, preview, readParentOutputs)
		runPreDestroyHookFuncs(ctx, childStack, params, stackSource, pdc, p)
	}
}

// childPreDestroyContext resolves the child's plugin-owned `uses:` entries
// the way deployStackProgram does: names from the client descriptor, the
// resource from the parent's server.yaml in the parent env. The parent
// outputs are read only when there is something to send.
func (p *pulumi) childPreDestroyContext(ctx context.Context, stack api.Stack, params api.DestroyParams, preview bool, readParentOutputs func() (auto.OutputMap, error)) pApi.PreDestroyContext {
	pdc := pApi.PreDestroyContext{DryRun: preview}
	clientDesc, ok := stack.Client.Stacks[params.Environment]
	if !ok {
		return pdc
	}
	parentEnv, _ := deployTemplateName(stack, params.Environment)
	for _, name := range clientUses(clientDesc.Config.Config) {
		res, ok := stack.Server.Resources.Resources[parentEnv].Resources[name]
		if !ok || !pApi.IsPluginType(res.Type) {
			continue
		}
		if res.Name == "" {
			res.Name = name
		}
		pdc.UsedResources = append(pdc.UsedResources, pApi.PreDestroyUsedResource{Descriptor: res})
	}
	if len(pdc.UsedResources) == 0 {
		return pdc
	}

	parent := p.preDestroyParentInfo(clientDesc.ParentStack, parentEnv, params.Environment)
	var outs auto.OutputMap
	if readParentOutputs != nil {
		var err error
		if outs, err = readParentOutputs(); err != nil {
			p.logger.Warn(ctx, "pre-destroy: read outputs of parent stack %q: %v", clientDesc.ParentStack, err)
		}
	}
	for i := range pdc.UsedResources {
		prefixes := componentOutputPrefixes(parent.StackName, pdc.UsedResources[i].Descriptor.Name, parentEnv, params.Environment)
		pdc.UsedResources[i].ParentStack = parent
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

// readStackOutputs reads a stack's outputs, secrets included, the way
// OutputsStack does.
func (p *pulumi) readStackOutputs(ctx context.Context, cfg *api.ConfigFile, s backend.Stack) (auto.OutputMap, error) {
	if s == nil {
		return nil, errors.New("stack has no state")
	}
	stackSource, err := p.prepareStackForOperations(ctx, s.Ref(), cfg, nil)
	if err != nil {
		return nil, err
	}
	return stackSource.Outputs(ctx)
}
