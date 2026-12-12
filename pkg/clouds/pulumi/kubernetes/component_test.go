// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

func TestComponentOpts(t *testing.T) {
	RegisterTestingT(t)
	in := api.ResourceInput{Descriptor: &api.ResourceDescriptor{Name: "notifier"}}

	Expect(ComponentOpts(in, KubeRunOpts{}).Namespace).To(BeEmpty())

	in.ComponentRaw = map[string]any{}
	got := ComponentOpts(in, KubeRunOpts{IngressIPExport: "x"})
	Expect(got.Namespace).To(Equal("notifier"))
	Expect(got.DeploymentName).To(Equal("notifier"))
	Expect(got.IngressIPExport).To(Equal("x"))
}

func TestComponentOutput(t *testing.T) {
	RegisterTestingT(t)
	port := 9090
	ic := k8s.CloudRunContainer{Name: "notifier", MainPort: &port}
	kin := &k8s.KubeRunInput{Deployment: k8s.DeploymentConfig{
		StackConfig:      &api.StackConfigCompose{},
		IngressContainer: &ic,
	}}
	in := api.ResourceInput{
		Descriptor:   &api.ResourceDescriptor{Name: "notifier"},
		StackParams:  &api.StackParams{Environment: "staging"},
		ComponentRaw: map[string]any{},
	}
	out := ComponentOutput(in, pApi.ProvisionParams{}, kin, KubeRunOpts{})
	ref, ok := out.Ref.(*api.PluginResourceOutput)
	Expect(ok).To(BeTrue())
	want := "http://notifier.notifier.svc.cluster.local:9090"
	Expect(ref.StringOf("_endpoint_url")).To(Equal(want))
	Expect(ref.StringOf("notifier-service-url")).To(Equal(want))
	_, wired := ref.Lookup(ComponentDNSWiredKey)
	Expect(wired).To(BeFalse())

	kin.Deployment.StackConfig.Domain = "n.example.com"
	ref = ComponentOutput(in, pApi.ProvisionParams{}, kin, KubeRunOpts{}).Ref.(*api.PluginResourceOutput)
	_, wired = ref.Lookup(ComponentDNSWiredKey)
	Expect(wired).To(BeTrue())
}
