// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"fmt"

	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// ComponentDNSWiredKey marks a dispatched output whose DNS record the template
// already provisioned. SC core's post-dispatch wiring (wireComponentDomain) skips
// such an output rather than writing the record a second time.
const ComponentDNSWiredKey = "_dns_wired"

// componentEndpointURLKey / componentServiceURLSuffix mirror the keys SC core and
// the component plugins read off a dispatched output (ComponentEndpointURLKey in
// plugin_sidecars.go; `<resource>-service-url` in the component plugins).
const (
	componentEndpointURLKey   = "_endpoint_url"
	componentServiceURLSuffix = "-service-url"
)

// ComponentOpts names the namespace and Deployment of a Component dispatched onto a
// cluster after the component itself. input.ComponentRaw is non-nil only on that
// path; every other caller gets opts back untouched.
//
// Without it the workload is named after the stack, and in a parent stack that is
// the parent's name — every component would collide on one Deployment.
func ComponentOpts(input api.ResourceInput, opts KubeRunOpts) KubeRunOpts {
	if input.ComponentRaw == nil {
		return opts
	}
	opts.Namespace = input.Descriptor.Name
	opts.DeploymentName = input.Descriptor.Name
	return opts
}

// ComponentServiceURL is the in-cluster URL a Component dispatched onto a cluster
// answers on. Computed from the same naming helpers the deploy uses, so it is known
// without waiting on a Pulumi output.
func ComponentServiceURL(input api.ResourceInput, params pApi.ProvisionParams, in *k8s.KubeRunInput) string {
	var parentEnv string
	if params.ParentStack != nil {
		parentEnv = params.ParentStack.ParentEnv
	}
	env := input.StackParams.Environment
	name := input.Descriptor.Name
	ns := GenerateNamespaceName(name, env, parentEnv)
	svc := SanitizeK8sName(generateDeploymentName(name, env, parentEnv))
	port := k8s.DefaultComponentPort
	if ic := in.Deployment.IngressContainer; ic != nil && ic.MainPort != nil {
		port = *ic.MainPort
	}
	return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", svc, ns, port)
}

// ComponentOutput is what a Component dispatched onto a cluster returns.
//
// A *PluginResourceOutput, deliberately: SC core packs only that type into the
// component plugin's DependencyOutputsJson, so any other Ref would be dropped and the
// plugin would never learn where its service runs. It publishes the in-cluster URL
// under both the generic endpoint key and the `<resource>-service-url` key the
// component plugins read.
func ComponentOutput(input api.ResourceInput, params pApi.ProvisionParams, in *k8s.KubeRunInput, opts KubeRunOpts) *api.ResourceOutput {
	url := ComponentServiceURL(input, params, in)
	outs := map[string]api.PluginOutputValue{
		componentEndpointURLKey:                           {Value: url},
		input.Descriptor.Name + componentServiceURLSuffix: {Value: url},
	}
	if lo.FromPtr(in.Deployment.StackConfig).Domain != "" {
		outs[ComponentDNSWiredKey] = api.PluginOutputValue{Value: true}
	}
	return &api.ResourceOutput{Ref: &api.PluginResourceOutput{
		PluginName: "kubernetes",
		Urn:        fmt.Sprintf("kubernetes:%s", input.Descriptor.Name),
		Outputs:    outs,
	}}
}
