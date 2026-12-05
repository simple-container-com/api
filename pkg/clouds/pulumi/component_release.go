// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// usedComponentsOutput lists a client stack's `uses:` entries that are SC
// Components, so the next deploy can tell which components it dropped.
const usedComponentsOutput = "sc-used-components"

// componentUses keeps the `uses:` names that resolve to SC Components in the
// parent env. Only Components: other plugin-owned resources (a database, a
// bucket) do real cleanup in PreDestroy, which no `uses:` edit may trigger.
func componentUses(stack api.Stack, parentEnv string, uses []string) []string {
	out := []string{}
	for _, name := range uses {
		if res, ok := stack.Server.Resources.Resources[parentEnv].Resources[name]; ok && pApi.IsComponentResourceType(res.Type) {
			out = append(out, name)
		}
	}
	return out
}

// usedFromOutputs reads usedComponentsOutput; ok is false when the
// stack has never exported it, so nothing can be called dropped.
func usedFromOutputs(outs auto.OutputMap) (names []string, ok bool) {
	v, found := outs[usedComponentsOutput]
	if !found {
		return nil, false
	}
	items, isList := v.Value.([]any)
	if !isList {
		return nil, false
	}
	for _, it := range items {
		if s, isStr := it.(string); isStr {
			names = append(names, s)
		}
	}
	return names, true
}

// droppedComponentUses is what the previous deploy used and this one does not.
func droppedComponentUses(before, after auto.OutputMap) []string {
	prev, okPrev := usedFromOutputs(before)
	now, okNow := usedFromOutputs(after)
	if !okPrev || !okNow {
		return nil
	}
	return lo.Without(prev, now...)
}

// releaseDroppedComponents runs the PreDestroy hook of the plugins that own
// the dropped resources, and of no other plugin: to a component, a stack
// that stops using it is gone, exactly as on destroy.
func (p *pulumi) releaseDroppedComponents(ctx context.Context, stack api.Stack, params api.StackParams, stackSource auto.Stack, dropped []string, readParentOutputs func(fullRef string) (auto.OutputMap, error)) {
	if len(dropped) == 0 {
		return
	}
	pdc := p.usedResourcesContext(ctx, stack, params.Environment, dropped, false, readParentOutputs)
	pdc.UsedResources = lo.Filter(pdc.UsedResources, func(u pApi.PreDestroyUsedResource, _ int) bool {
		return pApi.IsComponentResourceType(u.Descriptor.Type)
	})
	resolved := lo.Map(pdc.UsedResources, func(u pApi.PreDestroyUsedResource, _ int) string { return u.Descriptor.Name })
	for _, name := range lo.Without(dropped, resolved...) {
		p.logger.Warn(ctx, "stack %q no longer uses %q, but it is not a component in the parent's resources any more: deregister it by hand", stack.Name, name)
	}
	if len(pdc.UsedResources) == 0 {
		return
	}
	types := lo.Uniq(lo.Map(pdc.UsedResources, func(u pApi.PreDestroyUsedResource, _ int) string { return u.Descriptor.Type }))
	if p.preEnginePlugins != nil {
		p.preEnginePlugins.addSecretGrants(lo.Map(pdc.UsedResources, func(u pApi.PreDestroyUsedResource, _ int) servedResource {
			return servedResource{name: u.Descriptor.Name, typ: u.Descriptor.Type}
		}))
	}
	p.logger.Info(ctx, "stack %q no longer uses %v: deregistering it from those components", stack.Name, resolved)
	for _, h := range pApi.ComponentReleaseHooks {
		if !lo.Some(h.OwnedTypes, types) {
			continue
		}
		h.Fn(ctx, stack, api.DestroyParams{StackParams: params}, stackSource, pdc, p.logger)
	}
}
