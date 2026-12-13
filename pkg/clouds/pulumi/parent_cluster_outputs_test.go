// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"sync"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	cfgK3s "github.com/simple-container-com/api/pkg/clouds/k3s"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// parentExportMocks answers a StackReference with the given exports of the parent
// stack, the way the Pulumi engine does for a real one.
type parentExportMocks struct{ exports map[string]string }

func (m *parentExportMocks) NewResource(args sdk.MockResourceArgs) (string, resource.PropertyMap, error) {
	if args.TypeToken != "pulumi:pulumi:StackReference" {
		return args.Name, args.Inputs, nil
	}
	outs := resource.PropertyMap{}
	for k, v := range m.exports {
		outs[resource.PropertyKey(k)] = resource.MakeSecret(resource.NewStringProperty(v))
	}
	return args.Name, resource.PropertyMap{
		"name":    args.Inputs["name"],
		"outputs": resource.NewObjectProperty(outs),
	}, nil
}

func (*parentExportMocks) Call(args sdk.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func parentServerWithResources(res map[string]api.ResourceDescriptor) api.Stack {
	return api.Stack{Server: api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{
		Resources: map[string]api.PerEnvResourcesDescriptor{"staging": {Resources: res}},
	}}}
}

func TestParentClusterOutputs_ExposesKubeconfigOfK3sClusters(t *testing.T) {
	RegisterTestingT(t)
	stack := parentServerWithResources(map[string]api.ResourceDescriptor{
		"bunker-cluster":  {Type: cfgK3s.ResourceTypeK3sCluster},
		"bunker-postgres": {Type: "kubernetes-helm-postgres-operator"},
	})

	var (
		mu  sync.Mutex
		got string
		ok  bool
		has map[string]bool
	)
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		outs, err := parentClusterOutputs(ctx, stack, "staging", "org/proj/parent--staging")
		if err != nil {
			return err
		}
		has = map[string]bool{}
		for name := range outs {
			has[name] = true
		}
		ref := outs["bunker-cluster"].Ref.(pApi.SiblingOutputs)
		out, found := ref.OutputValue(k8s.KubeconfigRefKey)
		ok = found
		done := make(chan struct{})
		out.ApplyT(func(s string) string { mu.Lock(); got = s; mu.Unlock(); close(done); return s })
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("kubeconfig output never resolved")
		}
		_, other := ref.OutputValue("nope")
		Expect(other).To(BeFalse())
		return nil
	}, sdk.WithMocks("project", "stack", &parentExportMocks{
		exports: map[string]string{"bunker-cluster--staging-kubeconfig": "apiVersion: v1"},
	}))
	Expect(err).ToNot(HaveOccurred())
	Expect(ok).To(BeTrue())
	Expect(has).To(Equal(map[string]bool{"bunker-cluster": true}), "only k3s-cluster resources are exposed")
	mu.Lock()
	defer mu.Unlock()
	Expect(got).To(Equal("apiVersion: v1"))
}

func TestParentClusterOutputs_NoClusterOrNoExport(t *testing.T) {
	RegisterTestingT(t)

	// No k3s-cluster in the parent: nothing to read, no StackReference created.
	none := parentServerWithResources(map[string]api.ResourceDescriptor{"db": {Type: "kubernetes-helm-postgres-operator"}})
	// A cluster whose kubeconfig the parent has not exported yet (older parent).
	missing := parentServerWithResources(map[string]api.ResourceDescriptor{"bunker-cluster": {Type: cfgK3s.ResourceTypeK3sCluster}})

	err := sdk.RunErr(func(ctx *sdk.Context) error {
		outs, err := parentClusterOutputs(ctx, none, "staging", "org/proj/parent--staging")
		Expect(err).ToNot(HaveOccurred())
		Expect(outs).To(BeNil())

		outs, err = parentClusterOutputs(ctx, missing, "staging", "org/proj/parent--staging")
		Expect(err).ToNot(HaveOccurred())
		Expect(outs).To(BeEmpty(), "an unexported kubeconfig is left out so the ref fails with the usual message")
		return nil
	}, sdk.WithMocks("project", "stack", &parentExportMocks{exports: map[string]string{}}))
	Expect(err).ToNot(HaveOccurred())
}

// A production client stack `uses:` a Component that production only declares as
// `inherit: staging`. The Component is configured by staging, so the cluster its
// `${resource:<cluster>.kubeconfig}` names is staging's, and is read from the
// staging-keyed export.
func TestParentClusterOutputs_ReadsClusterOfInheritedUse(t *testing.T) {
	RegisterTestingT(t)
	stack := api.Stack{Server: api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{
		Resources: map[string]api.PerEnvResourcesDescriptor{
			"staging": {Resources: map[string]api.ResourceDescriptor{
				"bunker-cluster": {Type: cfgK3s.ResourceTypeK3sCluster},
				"notifier":       {Type: "sc-component-notifier:notifier:Notifier"},
			}},
			"production": {Resources: map[string]api.ResourceDescriptor{
				"notifier": {Inherit: api.Inherit{Inherit: "staging"}},
			}},
		},
	}}}

	var has map[string]bool
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		outs, err := parentClusterOutputs(ctx, stack, "production", "org/proj/parent--production")
		Expect(err).ToNot(HaveOccurred())
		Expect(outs).To(BeNil(), "without a `uses:` of an inherited resource production owns no cluster")

		outs, err = parentClusterOutputs(ctx, stack, "production", "org/proj/parent--production", "notifier")
		if err != nil {
			return err
		}
		has = map[string]bool{}
		for name := range outs {
			has[name] = true
		}
		return nil
	}, sdk.WithMocks("project", "stack", &parentExportMocks{
		exports: map[string]string{"bunker-cluster--staging-kubeconfig": "apiVersion: v1"},
	}))
	Expect(err).ToNot(HaveOccurred())
	Expect(has).To(Equal(map[string]bool{"bunker-cluster": true}))
}
