// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"testing"

	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	cfgK3s "github.com/simple-container-com/api/pkg/clouds/k3s"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
)

func TestComponentTemplateDeps_OrdersComponentAfterCluster(t *testing.T) {
	stack := api.Stack{Server: api.ServerDescriptor{Templates: map[string]api.StackDescriptor{
		"k3s-run": {Type: cfgK3s.TemplateTypeK3sCloudrun, Config: api.Config{Config: &cfgK3s.K3sCloudrunTemplate{K3sClusterResource: "zz-cluster"}}},
	}}}
	resources := map[string]api.ResourceDescriptor{
		// sorts before the cluster, so only the template edge can put it after
		"aa-notifier": {Type: "sc-notifier", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{"deployTo": "k3s-run"}}}},
		"zz-cluster":  {Type: "k3s-cluster", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{}}}},
	}
	deps := componentTemplateDeps(stack, resources)
	if got := deps["aa-notifier"]; len(got) != 1 || got[0] != "zz-cluster" {
		t.Fatalf("deps = %v", deps)
	}
	order, err := resourceProvisionOrderWith(resources, deps)
	if err != nil {
		t.Fatal(err)
	}
	if order[0] != "zz-cluster" || order[1] != "aa-notifier" {
		t.Fatalf("order = %v", order)
	}
}

func TestComponentTemplateDeps_OrdersComponentAfterRegistry(t *testing.T) {
	stack := api.Stack{Server: api.ServerDescriptor{Templates: map[string]api.StackDescriptor{
		"k3s-run": {Type: cfgK3s.TemplateTypeK3sCloudrun, Config: api.Config{Config: &cfgK3s.K3sCloudrunTemplate{
			K3sClusterResource: "cluster", RegistryResource: "zz-registry"}}},
	}}}
	resources := map[string]api.ResourceDescriptor{
		"aa-notifier": {Type: "sc-notifier", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{"deployTo": "k3s-run"}}}},
		"cluster":     {Type: "k3s-cluster", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{}}}},
		"zz-registry": {Type: "yc-container-registry", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{}}}},
	}
	deps := componentTemplateDeps(stack, resources)
	order, err := resourceProvisionOrderWith(resources, deps)
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string]int{}
	for i, n := range order {
		pos[n] = i
	}
	if pos["zz-registry"] > pos["aa-notifier"] || pos["cluster"] > pos["aa-notifier"] {
		t.Fatalf("order = %v", order)
	}
}

func TestComponentTemplateDeps_OrdersComponentAfterCaddy(t *testing.T) {
	stack := api.Stack{Server: api.ServerDescriptor{Templates: map[string]api.StackDescriptor{
		"k3s-edge": {Type: cfgK3s.TemplateTypeK3sCloudrun, Config: api.Config{Config: &cfgK3s.K3sCloudrunTemplate{
			K3sClusterResource: "cluster", CaddyResource: lo.ToPtr("zz-edge")}}},
	}}}
	resources := map[string]api.ResourceDescriptor{
		"aa-observatory": {Type: "sc-observatory", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{"deployTo": "k3s-edge"}}}},
		"cluster":        {Type: "k3s-cluster", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{}}}},
		"zz-edge":        {Type: k8s.ResourceTypeCaddy, Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{}}}},
	}
	deps := componentTemplateDeps(stack, resources)
	order, err := resourceProvisionOrderWith(resources, deps)
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string]int{}
	for i, n := range order {
		pos[n] = i
	}
	if pos["zz-edge"] > pos["aa-observatory"] || pos["cluster"] > pos["aa-observatory"] {
		t.Fatalf("order = %v", order)
	}
}

func TestComponentTemplateDeps_KubernetesCloudrunRegistry(t *testing.T) {
	stack := api.Stack{Server: api.ServerDescriptor{Templates: map[string]api.StackDescriptor{
		"kube-run": {Type: k8s.TemplateTypeKubernetesCloudrun, Config: api.Config{Config: &k8s.CloudrunTemplate{RegistryResource: "zz-registry"}}},
	}}}
	resources := map[string]api.ResourceDescriptor{
		"aa-notifier": {Type: "sc-notifier", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{"deployTo": "kube-run"}}}},
		"zz-registry": {Type: "yc-container-registry", Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{}}}},
	}
	deps := componentTemplateDeps(stack, resources)
	if got := deps["aa-notifier"]; len(got) != 1 || got[0] != "zz-registry" {
		t.Fatalf("deps = %v", deps)
	}
}
