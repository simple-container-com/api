// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
)

func TestOwnerRegistryName(t *testing.T) {
	RegisterTestingT(t)

	resources := api.PerStackResourcesDescriptor{Resources: map[string]api.PerEnvResourcesDescriptor{
		"staging": {Resources: map[string]api.ResourceDescriptor{
			"reg": {Type: "yc-container-registry"},
		}},
		"production": {Resources: map[string]api.ResourceDescriptor{
			"reg": {Inherit: api.Inherit{Inherit: "staging"}},
		}},
	}}

	// A declared registry is named after its own env.
	name, err := ownerRegistryName(resources, "staging", "reg")
	Expect(err).ToNot(HaveOccurred())
	Expect(name).To(Equal("reg--staging"))

	// An inherited one is named after the env that provisions it: that is the env its
	// exports are keyed by, not the consumer's.
	name, err = ownerRegistryName(resources, "production", "reg")
	Expect(err).ToNot(HaveOccurred())
	Expect(name).To(Equal("reg--staging"))

	_, err = ownerRegistryName(resources, "production", "missing")
	Expect(err).To(MatchError(ContainSubstring("not declared in env \"production\"")))
}
