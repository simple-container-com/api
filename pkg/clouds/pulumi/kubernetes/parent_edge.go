// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"fmt"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// resolveParentEdge finds the parent-stack Caddy and cluster a `kubernetes-cloudrun`
// template names, and the env that provisions each: either may be an `inherit: <env>`
// placeholder in the stack's parent env, while the exports are keyed by the owner.
//
// A Component deployed in the stack that owns the cluster has no parent exports to
// name, so it gets empty opts.
func resolveParentEdge(resources api.PerStackResourcesDescriptor, input api.ResourceInput, params pApi.ProvisionParams, in *k8s.KubeRunInput) (KubeRunOpts, error) {
	var opts KubeRunOpts
	if params.ParentStack == nil {
		return opts, nil
	}
	parentEnv := lo.CoalesceOrEmpty(params.ParentStack.ParentEnv, input.StackParams.Environment)

	if in.CaddyResource != nil {
		name, ownerEnv, err := ownerResourceName(resources, parentEnv, "caddyResource", *in.CaddyResource)
		if err != nil {
			return opts, err
		}
		opts.CaddyCluster, opts.CaddyOwnerEnv = name, ownerEnv
	}
	if in.IngressClusterResource != "" {
		name, _, err := ownerResourceName(resources, parentEnv, "ingressClusterResource", in.IngressClusterResource)
		if err != nil {
			return opts, err
		}
		opts.IngressIPExport = ToIngressIpExport(name)
		opts.IngressIPsExport = ToIngressIpsExport(name)
	}
	return opts, nil
}

// ownerResourceName spells a parent resource's name the way its exports do: suffixed
// with the env that declares the real resource. field is the template field naming it.
//
// Exports carry the resource's own `name:` when the config sets one, so a template may
// name a resource by that as well as by its key.
func ownerResourceName(resources api.PerStackResourcesDescriptor, parentEnv, field, resName string) (name, ownerEnv string, err error) {
	res, ownerEnv, found := resources.ResolveResource(parentEnv, resName)
	if !found {
		for key, r := range resources.Resources[parentEnv].Resources {
			if !r.IsInherited() && descriptorName(key, r) == resName {
				res, ownerEnv, found = r, parentEnv, true
				break
			}
		}
	}
	if !found {
		return "", "", errors.Errorf("resource %q named by `%s` is not declared in env %q of the parent stack (directly or through `inherit`)", resName, field, parentEnv)
	}
	return fmt.Sprintf("%s--%s", descriptorName(resName, res), ownerEnv), ownerEnv, nil
}
