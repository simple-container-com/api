// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"sort"

	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	"github.com/simple-container-com/api/pkg/provisioner/placeholders"
)

// servedResource is a resource name and type a plugin may be granted.
type servedResource struct{ name, typ string }

func (b *preEnginePluginBundle) warn(format string, args ...any) {
	b.log.Warn(b.logCtx, format, args...)
}

// pluginsServing maps each loaded plugin to the given resources of a type
// it serves.
func (b *preEnginePluginBundle) pluginsServing(resources []servedResource) map[string][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	served := map[string][]string{}
	for name, schema := range b.schemas {
		types := append(append([]string{}, schema.GetResourceTypes()...), schema.GetComponentResourceTypes()...)
		for _, r := range resources {
			if lo.Contains(types, r.typ) {
				served[name] = append(served[name], r.name)
			}
		}
	}
	return served
}

// grantSecrets points ResolveSecret at stack's secrets, exactly what a
// ${secret:} placeholder in this deploy resolves against, and lets each
// plugin read the "<name>-" prefix of the resources it serves.
func (b *preEnginePluginBundle) grantSecrets(stack api.Stack, resources []servedResource) {
	b.secrets.Set(func(name string) (string, bool) {
		return placeholders.SecretValue(stack, name)
	}, b.pluginsServing(resources))
}

// addSecretGrants widens the current grant by more resources.
func (b *preEnginePluginBundle) addSecretGrants(resources []servedResource) {
	for plugin, names := range b.pluginsServing(resources) {
		b.secrets.Add(plugin, names...)
	}
}

// parentResources is every resource the parent stack declares, in any env.
func parentResources(stack api.Stack) []servedResource {
	var out []servedResource
	for _, env := range stack.Server.Resources.Resources {
		for name, res := range env.Resources {
			out = append(out, servedResource{name: name, typ: res.Type})
		}
	}
	return out
}

// consumerComponents is the Components a client stack uses in env.
func consumerComponents(stack api.Stack, env string) []servedResource {
	clientDesc, ok := stack.Client.Stacks[env]
	if !ok {
		return nil
	}
	parentEnv, _ := deployTemplateName(stack, env)
	return componentResources(stack, parentEnv, clientUses(clientDesc.Config.Config))
}

func componentResources(stack api.Stack, parentEnv string, names []string) []servedResource {
	var out []servedResource
	for _, name := range componentUses(stack, parentEnv, names) {
		res, _, _ := stack.Server.Resources.ResolveResource(parentEnv, name)
		out = append(out, servedResource{name: name, typ: res.Type})
	}
	return out
}

func (p *pulumi) grantPluginSecrets(stack api.Stack, resources []servedResource) {
	if p.preEnginePlugins != nil {
		p.preEnginePlugins.grantSecrets(stack, resources)
	}
}

// warnSecretComponentOutputs flags a Component exporting a secret into the
// parent stack: every consumer deployer can read and decrypt parent outputs.
func warnSecretComponentOutputs(ctx context.Context, log logger.Logger, pluginName string, desc *api.ResourceDescriptor, outs map[string]api.PluginOutputValue) {
	if desc == nil || !pApi.IsComponentResourceType(desc.Type) {
		return
	}
	keys := lo.Keys(outs)
	sort.Strings(keys)
	for _, k := range keys {
		if outs[k].Secret {
			log.Warn(ctx, "component %q (%s) from plugin %q exports secret output %q into the parent stack; every consumer deployer can read and decrypt parent outputs, so a component must not export keys or credentials", desc.Name, desc.Type, pluginName, k)
		}
	}
}
