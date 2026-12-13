// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"fmt"
	"sort"
	"strings"

	"github.com/pkg/errors"
)

// ResolveResource finds the resource `name` of env, following `inherit: <env>`
// placeholders to the env that actually declares it.
//
// A placeholder is a resource that carries nothing but `inherit: <env>`: it says
// "this resource is the one declared in <env>, same name". It exists so a client
// stack deployed to one env can `uses:` a shared resource (an SC Component that
// serves every env) that is provisioned once, in another env. The placeholder is
// never provisioned; the owner is.
//
// ownerEnv is the env that declares the real resource, which is also the env its
// stack exports are keyed by. For a resource that is not a placeholder it is env.
// found is false when env has no such resource or the chain does not end in one;
// ValidateResourceInherit reports the reason at read time, so by the time a
// deploy runs a false here means the name simply is not declared.
func (p PerStackResourcesDescriptor) ResolveResource(env, name string) (res ResourceDescriptor, ownerEnv string, found bool) {
	seen := map[string]bool{}
	for {
		if seen[env] {
			return ResourceDescriptor{}, "", false
		}
		seen[env] = true
		res, ok := p.Resources[env].Resources[name]
		if !ok {
			return ResourceDescriptor{}, "", false
		}
		if !res.IsInherited() {
			return res, env, true
		}
		env = res.Inherit.Inherit
	}
}

// IsResourcePlaceholder reports whether env declares `name` as `inherit:` only.
func (p PerStackResourcesDescriptor) IsResourcePlaceholder(env, name string) bool {
	res, ok := p.Resources[env].Resources[name]
	return ok && res.IsInherited()
}

// ValidateResourceInherit checks every `inherit: <env>` resource placeholder:
// the named env must exist, declare the same resource name, and the chain must
// end in a real resource without looping. Errors are collected so a config with
// several mistakes reports them in one pass.
func (p PerStackResourcesDescriptor) ValidateResourceInherit() error {
	var problems []string
	for env, perEnv := range p.Resources {
		if perEnv.IsInherited() {
			continue
		}
		for name, res := range perEnv.Resources {
			if !res.IsInherited() {
				continue
			}
			where := fmt.Sprintf("resources.resources.%s.resources.%s", env, name)
			src := res.Inherit.Inherit
			if src == env {
				problems = append(problems, fmt.Sprintf("%s: inherit %q names its own env", where, src))
				continue
			}
			srcEnv, ok := p.Resources[src]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: inherit %q is not an env of this stack (envs: %s)", where, src, strings.Join(p.envNames(), ", ")))
				continue
			}
			if _, ok := srcEnv.Resources[name]; !ok {
				problems = append(problems, fmt.Sprintf("%s: env %q declares no resource named %q to inherit", where, src, name))
				continue
			}
			owner, ownerEnv, found := p.ResolveResource(env, name)
			if !found {
				problems = append(problems, fmt.Sprintf("%s: inherit chain through %q never reaches a resource (loop)", where, src))
				continue
			}
			if res.Type != "" && res.Type != owner.Type {
				problems = append(problems, fmt.Sprintf("%s: type %q differs from %q declared by env %q", where, res.Type, owner.Type, ownerEnv))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return errors.Errorf("invalid resource inherit:\n  - %s", strings.Join(problems, "\n  - "))
}

func (p PerStackResourcesDescriptor) envNames() []string {
	names := make([]string, 0, len(p.Resources))
	for n := range p.Resources {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
