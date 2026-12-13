// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

func inheritStack() api.Stack {
	comp := api.ResourceDescriptor{Type: "sc-component-notifier:notifier:Notifier"}
	return api.Stack{
		Name: "infra",
		Server: api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{Resources: map[string]api.PerEnvResourcesDescriptor{
			"staging": {Resources: map[string]api.ResourceDescriptor{"notifier": comp}},
			"production": {Resources: map[string]api.ResourceDescriptor{
				"notifier": {Inherit: api.Inherit{Inherit: "staging"}},
			}},
		}}},
	}
}

func TestComponentUsesFollowsInherit(t *testing.T) {
	RegisterTestingT(t)
	pApi.RegisterComponentResourceType("sc-component-notifier:notifier:Notifier", nil)
	st := inheritStack()
	Expect(componentUses(st, "production", []string{"notifier", "other"})).To(Equal([]string{"notifier"}))
	Expect(componentResources(st, "production", []string{"notifier"})).To(HaveLen(1))
	Expect(componentResources(st, "production", []string{"notifier"})[0].typ).To(Equal("sc-component-notifier:notifier:Notifier"))
}
