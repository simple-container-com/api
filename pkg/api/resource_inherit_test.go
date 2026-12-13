// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"testing"

	. "github.com/onsi/gomega"
)

func inheritFixture() PerStackResourcesDescriptor {
	return PerStackResourcesDescriptor{Resources: map[string]PerEnvResourcesDescriptor{
		"staging": {Resources: map[string]ResourceDescriptor{
			"backup": {Type: "sc-backup"},
			"db":     {Type: "postgres"},
		}},
		"production": {Resources: map[string]ResourceDescriptor{
			"backup": {Inherit: Inherit{Inherit: "staging"}},
			"db":     {Type: "postgres"},
		}},
	}}
}

func TestResolveResource(t *testing.T) {
	RegisterTestingT(t)
	p := inheritFixture()

	res, owner, ok := p.ResolveResource("production", "backup")
	Expect(ok).To(BeTrue())
	Expect(owner).To(Equal("staging"))
	Expect(res.Type).To(Equal("sc-backup"))

	_, owner, ok = p.ResolveResource("production", "db")
	Expect(ok).To(BeTrue())
	Expect(owner).To(Equal("production"))

	_, _, ok = p.ResolveResource("production", "missing")
	Expect(ok).To(BeFalse())
	Expect(p.IsResourcePlaceholder("production", "backup")).To(BeTrue())
	Expect(p.IsResourcePlaceholder("production", "db")).To(BeFalse())
}

func TestValidateResourceInherit(t *testing.T) {
	RegisterTestingT(t)
	p := inheritFixture()
	Expect(p.ValidateResourceInherit()).To(Succeed())

	// restating the same type is fine, a different one is not
	r := p.Resources["production"].Resources["backup"]
	r.Type = "sc-backup"
	p.Resources["production"].Resources["backup"] = r
	Expect(p.ValidateResourceInherit()).To(Succeed())
	r.Type = "postgres"
	p.Resources["production"].Resources["backup"] = r
	Expect(p.ValidateResourceInherit()).To(MatchError(ContainSubstring("differs")))

	// unknown env, missing resource, self reference
	p = inheritFixture()
	p.Resources["production"].Resources["backup"] = ResourceDescriptor{Inherit: Inherit{Inherit: "qa"}}
	Expect(p.ValidateResourceInherit()).To(MatchError(ContainSubstring("not an env")))
	p.Resources["production"].Resources["backup"] = ResourceDescriptor{Inherit: Inherit{Inherit: "production"}}
	Expect(p.ValidateResourceInherit()).To(MatchError(ContainSubstring("own env")))
	p = inheritFixture()
	delete(p.Resources["staging"].Resources, "backup")
	Expect(p.ValidateResourceInherit()).To(MatchError(ContainSubstring("declares no resource")))
}

func TestValidateResourceInheritLoop(t *testing.T) {
	RegisterTestingT(t)
	p := PerStackResourcesDescriptor{Resources: map[string]PerEnvResourcesDescriptor{
		"a": {Resources: map[string]ResourceDescriptor{"x": {Inherit: Inherit{Inherit: "b"}}}},
		"b": {Resources: map[string]ResourceDescriptor{"x": {Inherit: Inherit{Inherit: "a"}}}},
	}}
	Expect(p.ValidateResourceInherit()).To(MatchError(ContainSubstring("loop")))
}

func TestChainedInherit(t *testing.T) {
	RegisterTestingT(t)
	p := PerStackResourcesDescriptor{Resources: map[string]PerEnvResourcesDescriptor{
		"a": {Resources: map[string]ResourceDescriptor{"x": {Type: "t"}}},
		"b": {Resources: map[string]ResourceDescriptor{"x": {Inherit: Inherit{Inherit: "a"}}}},
		"c": {Resources: map[string]ResourceDescriptor{"x": {Inherit: Inherit{Inherit: "b"}}}},
	}}
	Expect(p.ValidateResourceInherit()).To(Succeed())
	_, owner, ok := p.ResolveResource("c", "x")
	Expect(ok).To(BeTrue())
	Expect(owner).To(Equal("a"))
}
