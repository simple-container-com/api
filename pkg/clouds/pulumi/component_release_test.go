// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

func usedOutput(names ...string) auto.OutputMap {
	items := make([]any, 0, len(names))
	for _, n := range names {
		items = append(items, n)
	}
	return auto.OutputMap{usedComponentsOutput: {Value: items}}
}

func registerComponent(t *testing.T, typ string) {
	pApi.RegisterPluginType(typ)
	pApi.RegisterComponentResourceType(typ, nil)
	t.Cleanup(func() {
		delete(pApi.PluginResourceTypes, typ)
		delete(pApi.ComponentResourceTypes, typ)
	})
}

func TestComponentUses_KeepsOnlyComponentsOfParentEnv(t *testing.T) {
	RegisterTestingT(t)
	pApi.RegisterPluginType("plugin-db")
	t.Cleanup(func() { delete(pApi.PluginResourceTypes, "plugin-db") })
	stack := pdConsumerStack()
	stack.Server.Resources.Resources["prod"].Resources["db"] = api.ResourceDescriptor{Type: "plugin-db"}

	Expect(componentUses(stack, "prod", []string{"db", "my-comp", "missing"})).To(Equal([]string{}), "control: no component registered yet")
	registerComponent(t, pdCompType)
	Expect(componentUses(stack, "prod", []string{"db", "my-comp", "missing"})).To(Equal([]string{"my-comp"}), "a plugin-owned database is not a component")
	Expect(componentUses(stack, "prod", nil)).To(Equal([]string{}), "an empty list is exported, so dropping the last component is seen")
}

func TestDroppedComponentUses(t *testing.T) {
	RegisterTestingT(t)
	Expect(droppedComponentUses(usedOutput("a", "b"), usedOutput("a"))).To(Equal([]string{"b"}))
	Expect(droppedComponentUses(usedOutput("a"), usedOutput())).To(Equal([]string{"a"}))
	Expect(droppedComponentUses(usedOutput("a"), usedOutput("a", "c"))).To(BeEmpty())
	Expect(droppedComponentUses(auto.OutputMap{}, usedOutput())).To(BeEmpty(), "a stack deployed before this output existed drops nothing")
	Expect(droppedComponentUses(usedOutput("a"), auto.OutputMap{})).To(BeEmpty())
}

type releaseCall struct {
	owner string
	pdc   pApi.PreDestroyContext
}

func withReleaseHooks(t *testing.T, calls *[]releaseCall, owners map[string][]string) {
	saved := pApi.ComponentReleaseHooks
	t.Cleanup(func() { pApi.ComponentReleaseHooks = saved })
	pApi.ComponentReleaseHooks = nil
	for owner, types := range owners {
		owner := owner
		pApi.RegisterComponentReleaseHook(types, func(_ context.Context, _ api.Stack, _ api.DestroyParams, _ auto.Stack, pdc pApi.PreDestroyContext, _ logger.Logger) {
			*calls = append(*calls, releaseCall{owner: owner, pdc: pdc})
		})
	}
}

func TestReleaseDroppedComponents_CallsOnlyTheOwner(t *testing.T) {
	RegisterTestingT(t)
	registerComponent(t, pdCompType)
	var calls []releaseCall
	withReleaseHooks(t, &calls, map[string][]string{"component": {pdCompType}, "cloud": {"gcp-gke-autopilot"}})

	reads := 0
	pdPulumi().releaseDroppedComponents(context.Background(), pdConsumerStack(),
		api.StackParams{StackName: "app", Environment: "staging"}, auto.Stack{}, []string{"my-comp"},
		func(string) (auto.OutputMap, error) {
			reads++
			return auto.OutputMap{"my-comp-service-url": {Value: "https://comp.example"}}, nil
		})

	Expect(calls).To(HaveLen(1), "the cloud plugin must not see a destroy")
	Expect(calls[0].owner).To(Equal("component"))
	Expect(calls[0].pdc.DryRun).To(BeFalse())
	Expect(calls[0].pdc.UsedResources).To(HaveLen(1))
	u := calls[0].pdc.UsedResources[0]
	Expect(u.Descriptor.Name).To(Equal("my-comp"))
	Expect(u.ParentOutputs).To(HaveKey("my-comp-service-url"))
	Expect(reads).To(Equal(1))
}

func TestReleaseDroppedComponents_UnknownOrNothingCallsNoHook(t *testing.T) {
	RegisterTestingT(t)
	registerComponent(t, pdCompType)
	pApi.RegisterPluginType("plugin-db")
	t.Cleanup(func() { delete(pApi.PluginResourceTypes, "plugin-db") })
	var calls []releaseCall
	withReleaseHooks(t, &calls, map[string][]string{"component": {pdCompType}, "db-plugin": {"plugin-db"}})

	log := &recordingLogger{}
	p := pdPulumi()
	p.logger = log
	params := api.StackParams{StackName: "app", Environment: "staging"}
	noRead := func(string) (auto.OutputMap, error) { t.Fatal("parent outputs read"); return nil, nil }

	p.releaseDroppedComponents(context.Background(), pdConsumerStack(), params, auto.Stack{}, nil, noRead)
	p.releaseDroppedComponents(context.Background(), pdConsumerStack(), params, auto.Stack{}, []string{"gone"}, noRead)
	stack := pdConsumerStack()
	stack.Server.Resources.Resources["prod"].Resources["db"] = api.ResourceDescriptor{Type: "plugin-db"}
	p.releaseDroppedComponents(context.Background(), stack, params, auto.Stack{}, []string{"db"}, func(string) (auto.OutputMap, error) { return nil, nil })

	Expect(calls).To(BeEmpty(), "a dropped plugin-owned database must never reach its plugin's PreDestroy")
	warns := 0
	for _, l := range log.lines {
		if l.level == "WARN" && strings.Contains(l.text, `"gone"`) {
			warns++
		}
	}
	Expect(warns).To(Equal(1))
}
