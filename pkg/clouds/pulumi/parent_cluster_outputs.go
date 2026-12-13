// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"fmt"
	"sort"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	cfgK3s "github.com/simple-container-com/api/pkg/clouds/k3s"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	pulumiKubernetes "github.com/simple-container-com/api/pkg/clouds/pulumi/kubernetes"
)

// parentClusterOutput lets a client stack resolve `${resource:<cluster>.kubeconfig}`
// the same way the parent stack does. In the parent stack the reference finds the
// cluster resource provisioned a moment earlier in the same program; a client
// stack provisions no siblings, so without this the reference names a resource
// that "was not provisioned before this one" and every consumer of it (a
// database sibling's Kubernetes provider, a component's registration tunnel)
// fails. The value is read back from the parent's stack export, which is where
// the client stack already reads the same kubeconfig for its own deploy.
type parentClusterOutput struct {
	kubeconfig sdk.StringOutput
}

func (o *parentClusterOutput) OutputValue(key string) (sdk.StringOutput, bool) {
	if o != nil && key == k8s.KubeconfigRefKey {
		return o.kubeconfig, true
	}
	return sdk.StringOutput{}, false
}

func (o *parentClusterOutput) PublishedOutputKeys() []string {
	return []string{k8s.KubeconfigRefKey}
}

// parentClusterOutputs builds ResourcesOutputs for the k3s-cluster resources
// declared in the parent's environment, from the parent stack's exports. It is
// for the client-stack `uses:` path only.
//
// A used resource that parentEnv only declares as an `inherit:` placeholder is
// configured by its owner env, so a `${resource:<cluster>.kubeconfig}` inside
// it names a cluster of that env. The clusters of those owner envs are
// therefore read too; the parent env's own cluster wins a name clash.
func parentClusterOutputs(ctx *sdk.Context, stack api.Stack, parentEnv, parentStackRef string, uses ...string) (pApi.ResourcesOutputs, error) {
	envs := []string{parentEnv}
	for _, name := range uses {
		if _, owner, ok := stack.Server.Resources.ResolveResource(parentEnv, name); ok && !lo.Contains(envs, owner) {
			envs = append(envs, owner)
		}
	}
	names := []string{}
	// owners maps a cluster name to the env that declares it; the cluster's
	// exports are keyed by that env.
	owners := map[string]string{}
	for _, env := range envs {
		for name := range stack.Server.Resources.Resources[env].Resources {
			if _, taken := owners[name]; taken {
				continue
			}
			if res, owner, ok := stack.Server.Resources.ResolveResource(env, name); ok && res.Type == cfgK3s.ResourceTypeK3sCluster {
				names = append(names, name)
				owners[name] = owner
			}
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	sort.Strings(names)

	outs := pApi.ResourcesOutputs{}
	for _, name := range names {
		clusterName := fmt.Sprintf("%s--%s", name, owners[name])
		kubeconfig, err := pApi.GetValueFromStack[string](ctx,
			fmt.Sprintf("%s-uses-kubeconfig", clusterName),
			parentStackRef,
			pulumiKubernetes.ToKubeconfigExport(clusterName),
			true)
		if err != nil {
			return nil, errors.Wrapf(err, "read kubeconfig of k3s cluster %q from parent stack %q", clusterName, parentStackRef)
		}
		if kubeconfig == "" {
			// Not provisioned yet (or an older parent): leave it out, the
			// reference then fails with the usual "not provisioned" message.
			continue
		}
		outs[name] = &api.ResourceOutput{Ref: &parentClusterOutput{
			kubeconfig: pulumiKubernetes.SecretKubeconfig(kubeconfig),
		}}
	}
	return outs, nil
}
