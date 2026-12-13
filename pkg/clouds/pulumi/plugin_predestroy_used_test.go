// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	scPlugin "github.com/simple-container-com/api/pkg/plugin"
)

const (
	pdCompType  = "sc-test-predestroy-comp"
	pdOtherType = "sc-test-predestroy-other"
)

func pdComponent(name, typ string) api.ResourceDescriptor {
	return api.ResourceDescriptor{
		Name: name,
		Type: typ,
		Config: api.Config{Config: &api.PluginFieldConfig{Raw: map[string]any{
			"signingKey":       "tenant-key",
			"operatorPassword": "provision-only-secret",
		}}},
	}
}

func TestPreDestroySidecar_SendsOwnedUsedResourcesInConsumerView(t *testing.T) {
	RegisterTestingT(t)
	api.RegisterComponentProvisionOnlyFields(pdCompType, []string{"operatorPassword"})
	t.Cleanup(func() { api.UnregisterComponentProvisionOnlyFields(pdCompType) })

	stub := &stubPreDestroyClient{}
	sidecar := (&preEnginePluginBundle{}).makePreDestroySidecar(scPlugin.NewClientWithStub(stub), "sc-test", []string{pdCompType})
	pdc := pApi.PreDestroyContext{UsedResources: []pApi.PreDestroyUsedResource{
		{
			Descriptor:    pdComponent("other", pdOtherType),
			ParentOutputs: auto.OutputMap{"other-service-url": {Value: "https://other.example"}},
		},
		{
			Descriptor:    pdComponent("my-comp", pdCompType),
			ParentStack:   &pApi.ParentInfo{FullReference: "org/proj/infra", ParentEnv: "prod"},
			ParentOutputs: auto.OutputMap{"my-comp-service-url": {Value: "https://comp.example"}},
		},
	}}
	sidecar(context.Background(), api.Stack{Name: "app--prod"}, api.DestroyParams{StackParams: api.StackParams{StackName: "app", Environment: "prod"}}, auto.Stack{}, pdc, logger.New())

	Expect(stub.gotReq).ToNot(BeNil())
	Expect(stub.gotReq.GetHeader().GetDryRun()).To(BeFalse())
	used := stub.gotReq.GetUsedResources()
	Expect(used).To(HaveLen(1), "a resource of a type the plugin does not own must not reach it")
	u := used[0]
	Expect(u.GetResourceName()).To(Equal("my-comp"))
	Expect(u.GetResourceType()).To(Equal(pdCompType))

	var raw map[string]any
	Expect(json.Unmarshal(u.GetComponentRaw(), &raw)).To(Succeed())
	Expect(raw).To(HaveKeyWithValue("signingKey", "tenant-key"))
	Expect(raw).ToNot(HaveKey("operatorPassword"))
	Expect(u.GetInputs()).To(HaveKey("signingKey"))
	Expect(u.GetInputs()).ToNot(HaveKey("operatorPassword"))

	Expect(u.GetParentOutputs()).To(HaveLen(1))
	var out auto.OutputValue
	Expect(json.Unmarshal(u.GetParentOutputs()["my-comp-service-url"], &out)).To(Succeed())
	Expect(out.Value).To(Equal("https://comp.example"))

	var parent pApi.ParentInfo
	Expect(json.Unmarshal(u.GetParentInfoJson(), &parent)).To(Succeed())
	Expect(parent.FullReference).To(Equal("org/proj/infra"))
}

func TestPreDestroySidecar_DryRunReachesHeader(t *testing.T) {
	RegisterTestingT(t)
	stub := &stubPreDestroyClient{}
	sidecar := (&preEnginePluginBundle{}).makePreDestroySidecar(scPlugin.NewClientWithStub(stub), "sc-test", []string{pdCompType})
	sidecar(context.Background(), api.Stack{Name: "app--prod"}, api.DestroyParams{}, auto.Stack{}, pApi.PreDestroyContext{DryRun: true}, logger.New())
	Expect(stub.gotReq.GetHeader().GetDryRun()).To(BeTrue())
}

// pdConsumerStack is a client stack in env "staging" whose parent env is
// "prod", using an in-tree resource, a plugin component and a missing name.
func pdConsumerStack() api.Stack {
	return api.Stack{
		Name: "app--staging",
		Client: api.ClientDescriptor{Stacks: map[string]api.StackClientDescriptor{
			"staging": {
				Type:        api.ClientTypeCloudCompose,
				ParentStack: "infra",
				ParentEnv:   "prod",
				Config: api.Config{Config: &api.StackConfigCompose{
					Uses: []string{"db", "my-comp", "missing", "my-comp"},
				}},
			},
		}},
		Server: api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{Resources: map[string]api.PerEnvResourcesDescriptor{
			"prod": {Resources: map[string]api.ResourceDescriptor{
				"db":      {Type: "in-tree-db"},
				"my-comp": pdComponent("", pdCompType),
			}},
			"staging": {Resources: map[string]api.ResourceDescriptor{
				"my-comp": pdComponent("", pdOtherType),
			}},
		}}},
	}
}

func pdPulumi() *pulumi {
	return &pulumi{
		logger:         logger.New(),
		provisionerCfg: &ProvisionerConfig{Organization: "org"},
		configFile:     &api.ConfigFile{ProjectName: "proj"},
	}
}

func TestChildPreDestroyContext_ResolvesPluginUsesFromParentEnv(t *testing.T) {
	RegisterTestingT(t)
	pApi.RegisterPluginType(pdCompType)
	t.Cleanup(func() { delete(pApi.PluginResourceTypes, pdCompType) })

	reads := 0
	pdc := pdPulumi().childPreDestroyContext(context.Background(), pdConsumerStack(),
		api.DestroyParams{StackParams: api.StackParams{StackName: "app", Environment: "staging"}}, false,
		func(string) (auto.OutputMap, error) {
			reads++
			return auto.OutputMap{
				"my-comp-service-url":             {Value: "https://comp.example"},
				"infra-my-comp-prod-function-url": {Value: "https://fn.example"},
				"infra-other-prod-function-url":   {Value: "https://other.example"},
				"my-comp2-service-url":            {Value: "https://comp2.example"},
				"db-uri":                          {Value: "secret", Secret: true},
			}, nil
		})

	Expect(reads).To(Equal(1))
	Expect(pdc.DryRun).To(BeFalse())
	Expect(pdc.UsedResources).To(HaveLen(1))
	u := pdc.UsedResources[0]
	Expect(u.Descriptor.Name).To(Equal("my-comp"))
	Expect(u.Descriptor.Type).To(Equal(pdCompType), "must read the parent env (prod), not the child env")
	Expect(u.ParentOutputs).To(HaveLen(2))
	Expect(u.ParentOutputs).To(HaveKey("my-comp-service-url"))
	Expect(u.ParentOutputs).To(HaveKey("infra-my-comp-prod-function-url"))
	Expect(u.ParentStack).ToNot(BeNil())
	Expect(u.ParentStack.FullReference).To(Equal("org/proj/infra"))
	Expect(u.ParentStack.ParentEnv).To(Equal("prod"))
	Expect(u.ParentStack.StackEnv).To(Equal("staging"))
}

func TestChildPreDestroyContext_NoPluginUsesReadsNoParentOutputs(t *testing.T) {
	RegisterTestingT(t)
	reads := 0
	pdc := pdPulumi().childPreDestroyContext(context.Background(), pdConsumerStack(),
		api.DestroyParams{StackParams: api.StackParams{Environment: "staging"}}, false,
		func(string) (auto.OutputMap, error) { reads++; return nil, nil })
	Expect(pdc.UsedResources).To(BeEmpty())
	Expect(reads).To(BeZero())
}

func TestPreDestroyHooks_ParentDestroySendsNoUsedResources(t *testing.T) {
	RegisterTestingT(t)
	pApi.RegisterPluginType(pdCompType)
	saved := pApi.PreDestroyHookFuncs
	t.Cleanup(func() {
		delete(pApi.PluginResourceTypes, pdCompType)
		pApi.PreDestroyHookFuncs = saved
	})
	var got []pApi.PreDestroyContext
	pApi.PreDestroyHookFuncs = []pApi.PreDestroyHookFunc{func(_ context.Context, _ api.Stack, _ api.DestroyParams, _ auto.Stack, pdc pApi.PreDestroyContext, _ logger.Logger) {
		got = append(got, pdc)
	}}
	p := pdPulumi()
	stack := pdConsumerStack()
	params := api.DestroyParams{StackParams: api.StackParams{Environment: "staging"}}
	outputs := func(string) (auto.OutputMap, error) { return auto.OutputMap{}, nil }

	p.childPreDestroyHook(context.Background(), stack, params, false, outputs)(auto.Stack{})
	p.parentPreDestroyHook(context.Background(), stack, params, false)(auto.Stack{})

	Expect(got).To(HaveLen(2))
	Expect(got[0].UsedResources).To(HaveLen(1), "control: the same stack as a child carries its used resource")
	Expect(got[1].UsedResources).To(BeEmpty())
}

func TestRunPreDestroyHooks_NotOnPreview(t *testing.T) {
	RegisterTestingT(t)
	calls := 0
	hooks := []func(auto.Stack){func(auto.Stack) { calls++ }}
	runPreDestroyHooks(true, hooks, auto.Stack{})
	Expect(calls).To(BeZero(), "a preview destroy must not run any hook")
	runPreDestroyHooks(false, hooks, auto.Stack{})
	Expect(calls).To(Equal(1))
}

func TestResolvePreDestroyRefs_KubeconfigRefComesFromParentExport(t *testing.T) {
	RegisterTestingT(t)
	desc := pdComponent("my-comp", pdCompType)
	desc.Config.Config.(*api.PluginFieldConfig).Raw["registrationKubeconfig"] = "${resource:my-cluster.kubeconfig}"
	desc.Config.Config.(*api.PluginFieldConfig).Raw["other"] = "${resource:my-cluster.endpoint}"
	outs := auto.OutputMap{"my-cluster--staging-kubeconfig": {Value: "apiVersion: v1", Secret: true}}

	got := resolvePreDestroyRefs(desc, "staging", outs).Config.Config.(*api.PluginFieldConfig).Raw
	Expect(got["registrationKubeconfig"]).To(Equal("apiVersion: v1"))
	Expect(got["other"]).To(Equal("${resource:my-cluster.endpoint}"), "only the kubeconfig has a parent export")
	Expect(got["signingKey"]).To(Equal("tenant-key"))
	Expect(desc.Config.Config.(*api.PluginFieldConfig).Raw["registrationKubeconfig"]).To(Equal("${resource:my-cluster.kubeconfig}"), "the shared descriptor must not be mutated")

	missing := resolvePreDestroyRefs(desc, "prod", outs).Config.Config.(*api.PluginFieldConfig).Raw
	Expect(missing["registrationKubeconfig"]).To(Equal("${resource:my-cluster.kubeconfig}"))
}
