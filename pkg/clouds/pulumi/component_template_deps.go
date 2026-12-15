// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	cfgK3s "github.com/simple-container-com/api/pkg/clouds/k3s"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
)

// componentTemplateDeps returns, per Component resource, the cluster resource its
// `deployTo:` template deploys through, when that cluster is declared in the same
// resource set. Without the edge a Component is ordered by name alone and can reach
// the cluster's kubeconfig before it exists.
//
// A template that names a cluster living elsewhere (a parent stack) contributes
// nothing: resourceProvisionOrderWith ignores names absent from the set.
func componentTemplateDeps(stack api.Stack, resources map[string]api.ResourceDescriptor) map[string][]string {
	out := map[string][]string{}
	for name, res := range resources {
		pc, ok := res.Config.Config.(*api.PluginFieldConfig)
		if !ok || pc == nil {
			continue
		}
		tplName, _ := pc.Raw["deployTo"].(string)
		if tplName == "" {
			continue
		}
		tpl, ok := stack.Server.Templates[tplName]
		if !ok {
			continue
		}
		if kubeTpl, ok := tpl.Config.Config.(*k8s.CloudrunTemplate); ok && kubeTpl.RegistryResource != "" {
			out[name] = append(out[name], kubeTpl.RegistryResource)
		}
		if k3sTpl, ok := tpl.Config.Config.(*cfgK3s.K3sCloudrunTemplate); ok {
			if k3sTpl.K3sClusterResource != "" {
				out[name] = append(out[name], k3sTpl.K3sClusterResource)
			}
			// The registry whose login the Component pulls with must exist first.
			if k3sTpl.RegistryResource != "" {
				out[name] = append(out[name], k3sTpl.RegistryResource)
			}
			// And the Caddy edge whose config a Component with a `domain` reads.
			if caddy := lo.FromPtr(k3sTpl.CaddyResource); caddy != "" {
				out[name] = append(out[name], caddy)
			}
		}
	}
	return out
}
