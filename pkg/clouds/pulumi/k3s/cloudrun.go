// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k3s

import (
	"fmt"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	sdkK8s "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/docker"
	cfgK3s "github.com/simple-container-com/api/pkg/clouds/k3s"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	pulumiKubernetes "github.com/simple-container-com/api/pkg/clouds/pulumi/kubernetes"
)

// K3sCloudrun deploys a cloud-compose client stack onto a k3s cluster this parent
// stack provisioned.
//
// Its entire job is the kubeconfig: read it from the parent stack's output, build a
// Kubernetes provider from it, and hand both to the shared deploy path. Nothing about
// the workload itself is k3s-specific, so there is no k3s-specific deploy code below
// this function — that is the design claim the roadmap item makes ("everything below
// the kubeconfig seam is reused unchanged"), and this is where it is either true or
// not.
func K3sCloudrun(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, params pApi.ProvisionParams) (*api.ResourceOutput, error) {
	if input.Descriptor.Type != cfgK3s.TemplateTypeK3sCloudrun {
		return nil, errors.Errorf("unsupported template type %q", input.Descriptor.Type)
	}

	in, ok := input.Descriptor.Config.Config.(*cfgK3s.K3sCloudrunInput)
	if !ok {
		return nil, errors.Errorf("failed to convert %s config for %q (given %T)",
			cfgK3s.TemplateTypeK3sCloudrun, input.Descriptor.Name, input.Descriptor.Config.Config)
	}
	if in.K3sClusterResource == "" {
		return nil, errors.Errorf("`k3sClusterResource` is empty for %q: it names the %s resource in the parent stack whose kubeconfig to deploy through",
			input.Descriptor.Name, cfgK3s.ResourceTypeK3sCluster)
	}
	if params.ParentStack == nil {
		return k3sCloudrunInStack(ctx, stack, input, params, in)
	}

	// Same correction GkeAutopilotStack makes (gke_autopilot_stack.go:46-51), and for
	// the same reason: a custom (sub-env) client stack reaches a parent resource whose
	// name carries the PARENT's env suffix, and ToResName reads that suffix off
	// StackParams.ParentEnv. Without this the cluster name is spelled with the child's
	// env and the lookup below misses.
	environment := input.StackParams.Environment
	if params.ParentStack.ParentEnv != "" && params.ParentStack.ParentEnv != environment {
		input.StackParams.ParentEnv = params.ParentStack.ParentEnv
		params.Log.Info(ctx.Context(), "custom stack detected: resolving %s resource names against parent env %q",
			cfgK3s.ResourceTypeK3sCluster, params.ParentStack.ParentEnv)
	}

	clusterName := pulumiKubernetes.ToClusterName(input, in.K3sClusterResource)
	stackName := input.StackParams.StackName
	fullParentReference := params.ParentStack.FullReference
	suffix := lo.If(params.ParentStack.DependsOnResource != nil, "--"+lo.FromPtr(params.ParentStack.DependsOnResource).Name).Else("")

	params.Log.Info(ctx.Context(), "Getting kubeconfig for k3s cluster %q from parent stack %q (%q)",
		clusterName, fullParentReference, suffix)
	// `true` is the secret flag, and it is not optional: this is a cluster-admin
	// kubeconfig with an embedded client key. The same call site is how
	// gke-autopilot reads its own (gke_autopilot_stack.go:76).
	kubeconfig, err := pApi.GetValueFromStack[string](ctx,
		fmt.Sprintf("%s%s-stack-kubeconfig", clusterName, suffix),
		fullParentReference,
		pulumiKubernetes.ToKubeconfigExport(clusterName),
		true)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get kubeconfig for k3s cluster %q from parent stack %q", clusterName, fullParentReference)
	}
	if kubeconfig == "" {
		return nil, errors.Errorf("kubeconfig for k3s cluster %q is empty: looked for output %q in parent stack %q. Either the cluster resource is named differently in the parent stack, or it has not been provisioned yet",
			clusterName, pulumiKubernetes.ToKubeconfigExport(clusterName), fullParentReference)
	}

	kubeProvider, err := sdkK8s.NewProvider(ctx, input.ToResName(stackName), &sdkK8s.ProviderArgs{
		// SecretKubeconfig, not the bare string: pulumi-kubernetes's generated
		// NewProvider declares no AdditionalSecretOutputs, so an unwrapped kubeconfig
		// is stored in plaintext in the checkpoint and printed in the update summary.
		Kubeconfig:            pulumiKubernetes.SecretKubeconfig(kubeconfig),
		EnableServerSideApply: sdk.BoolPtr(true), // required for the DeploymentPatch the Caddy patch uses
	})
	if err != nil {
		return nil, errors.Wrapf(err, "failed to init kubernetes provider from k3s cluster %q kubeconfig for stack %q in %q",
			clusterName, stackName, environment)
	}

	// Both halves of KubeRunWithProvider's contract. params.Provider is what the
	// deployed resources are created against; kubeRunInput.Kubeconfig is what the
	// Caddy patch at the end of the deploy connects with. ProvisionParams is a value,
	// so this assignment is local to this call and does not leak into the caller.
	params.Provider = kubeProvider
	kubeRunInput := in.KubeRunInput
	kubeRunInput.Kubeconfig = kubeconfig

	if in.RegistryResource != "" {
		registryName := input.ToResName(in.RegistryResource)
		params.Log.Info(ctx.Context(), "Getting registry %q from parent stack %q (%q)", registryName, fullParentReference, suffix)
		creds, err := readRegistryFromParent(registryName, func(outName string, secret bool) (string, error) {
			return pApi.GetValueFromStack[string](ctx,
				fmt.Sprintf("%s%s-%s", registryName, suffix, outName),
				fullParentReference, outName, secret)
		})
		if err != nil {
			return nil, errors.Wrapf(err, "registry %q for stack %q", in.RegistryResource, stackName)
		}
		kubeRunInput.RegistryCredentials = creds
	}

	params.Log.Info(ctx.Context(), "Deploying stack %q in %q onto k3s cluster %q", stackName, environment, clusterName)
	return pulumiKubernetes.KubeRunWithProvider(ctx, stack, input, params, &kubeRunInput, pulumiKubernetes.ComponentOpts(input, pulumiKubernetes.KubeRunOpts{
		// Must be said explicitly. KubeRun's default asks the parent for
		// ToIngressIpExport(<parent stack name>), but a k3s cluster exports its
		// ingress address under ToIngressIpExport(<cluster resource>--<env>)
		// (cluster.go, matching what caddy.go and gke-autopilot export). Leaving the
		// default would miss the output and fail every workload that declares a
		// `domain` — and only those, which is why it would have shipped green.
		IngressIPExport: pulumiKubernetes.ToIngressIpExport(clusterName),
		// And the reason a k3s cluster needs more than that one: there is no load
		// balancer in front of it. klipper-lb binds the Service's ports on every node,
		// so a name pointed at a single node sends every request to that node and
		// loses the cluster the moment it reboots. One A record per node instead —
		// which also means a `domain:` here behaves the way it already does on a
		// compose fleet of the same machines.
		//
		// Harmless on a parent provisioned before that output existed: a missing output
		// reads as empty and KubeRun falls back to the single record (see
		// KubeRunOpts.IngressIPsExport).
		IngressIPsExport: pulumiKubernetes.ToIngressIpsExport(clusterName),
	}))
}

// k3sCloudrunInStack deploys a Component onto a k3s cluster that the SAME stack
// provisions. There is no parent stack to read an output from, so the kubeconfig
// comes from the in-stack cluster resource's published `kubeconfig` — the same
// `${resource:<cluster>.kubeconfig}` reference a kubernetes-postgres sibling uses.
//
// Only the Component path gets here: a client stack always has a parent. The
// cluster must already be provisioned, which the provision order guarantees by
// treating the template's `k3sClusterResource` as a dependency of every Component
// that deploys to it (see componentTemplateDeps).
func k3sCloudrunInStack(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, params pApi.ProvisionParams, in *cfgK3s.K3sCloudrunInput) (*api.ResourceOutput, error) {
	if input.ComponentRaw == nil {
		return nil, errors.Errorf("cannot deploy %q onto a %s: no parent stack, so there is no kubeconfig output to read",
			input.Descriptor.Name, cfgK3s.ResourceTypeK3sCluster)
	}
	ref, _, err := api.ParseResourceRef(fmt.Sprintf("${resource:%s.%s}", in.K3sClusterResource, k8s.KubeconfigRefKey))
	if err != nil {
		return nil, err
	}
	kubeconfig, err := pApi.ResolveResourceRef(ref, params.ResourceOutputs)
	if err != nil {
		return nil, errors.Wrapf(err, "kubeconfig of k3s cluster %q for component %q", in.K3sClusterResource, input.Descriptor.Name)
	}
	kubeProvider, err := sdkK8s.NewProvider(ctx, input.ToResName(input.Descriptor.Name), &sdkK8s.ProviderArgs{
		Kubeconfig:            pulumiKubernetes.SecretKubeconfigOutput(kubeconfig),
		EnableServerSideApply: sdk.BoolPtr(true),
		UpsertExistingObjects: sdk.BoolPtr(true),
	})
	if err != nil {
		return nil, errors.Wrapf(err, "failed to init kubernetes provider from k3s cluster %q kubeconfig for component %q", in.K3sClusterResource, input.Descriptor.Name)
	}
	params.Provider = kubeProvider
	kubeRunInput := in.KubeRunInput
	// Left empty on purpose: the in-stack kubeconfig is an Output, and the only
	// reader of this string is the Caddy patch, which a Component never reaches
	// (it has no CaddyResource).
	if in.RegistryResource != "" {
		creds, err := readRegistryFromSibling(input.ToResName(in.RegistryResource), in.RegistryResource, params.ResourceOutputs)
		switch {
		case err == nil:
			kubeRunInput.RegistryCredentials = creds
		case ctx.DryRun():
			// A registry created by this very update has published nothing yet, so a
			// preview cannot know its login. The real update reads it once it exists.
			params.Log.Warn(ctx.Context(), "registry %q has not published its login yet (preview): %v", in.RegistryResource, err)
			// Placeholder so the rest of the preview can run; nothing is deployed with it.
			kubeRunInput.DockerRegistryURL = lo.ToPtr("registry.preview.invalid/" + in.RegistryResource)
		default:
			return nil, errors.Wrapf(err, "registry %q for component %q", in.RegistryResource, input.Descriptor.Name)
		}
	}
	params.Log.Info(ctx.Context(), "Deploying component %q onto k3s cluster %q of this stack", input.Descriptor.Name, in.K3sClusterResource)
	return pulumiKubernetes.KubeRunWithProvider(ctx, stack, input, params, &kubeRunInput, pulumiKubernetes.ComponentOpts(input, pulumiKubernetes.KubeRunOpts{}))
}

// readRegistryFromParent assembles the registry credentials a parent stack's
// container-registry resource published. read is GetValueFromStack with its stack
// reference bound; it is a parameter so the rules below are testable without a
// Pulumi engine.
//
// GetValueFromStack returns the zero value and NO error for an output that does not
// exist, so every emptiness check here is the only thing standing between a
// misspelled or not-yet-provisioned registry and an image tagged "/app:latest".
func readRegistryFromParent(registryName string, read func(outName string, secret bool) (string, error)) (docker.RegistryCredentials, error) {
	var creds docker.RegistryCredentials

	get := func(outName string, secret bool) (string, error) {
		v, err := read(outName, secret)
		if err != nil {
			return "", errors.Wrapf(err, "failed to read output %q", outName)
		}
		return v, nil
	}

	urlOut := pulumiKubernetes.ToRegistryUrlExport(registryName)
	url, err := get(urlOut, false)
	if err != nil {
		return creds, err
	}
	if url == "" {
		return creds, errors.Errorf("output %q is empty in the parent stack: either `registryResource` is named differently from the registry resource, or the registry's provider does not export it (see the registry output contract in pkg/clouds/pulumi/kubernetes/names.go), or it has not been provisioned yet", urlOut)
	}
	creds.DockerRegistryURL = &url

	// Credentials are optional as a pair, the way RegistryRequiresAuth reads them: a
	// registry that needs none exports neither. One without the other is a provider
	// bug, reported here instead of as a 401 at image-pull time.
	pushUser, pushPass, err := readPair(get, pulumiKubernetes.ToRegistryUsernameExport(registryName), pulumiKubernetes.ToRegistryPasswordExport(registryName))
	if err != nil {
		return creds, err
	}
	creds.DockerRegistryUsername, creds.DockerRegistryPassword = pushUser, pushPass

	pullUser, pullPass, err := readPair(get, pulumiKubernetes.ToRegistryPullUsernameExport(registryName), pulumiKubernetes.ToRegistryPullPasswordExport(registryName))
	if err != nil {
		return creds, err
	}
	creds.DockerRegistryPullUsername, creds.DockerRegistryPullPassword = pullUser, pullPass

	return creds, nil
}

// readPair reads a username (plain) and password (secret) output. Both or neither.
func readPair(get func(string, bool) (string, error), userOut, passOut string) (*string, *string, error) {
	user, err := get(userOut, false)
	if err != nil {
		return nil, nil, err
	}
	pass, err := get(passOut, true)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case user == "" && pass == "":
		return nil, nil, nil
	case user == "" || pass == "":
		return nil, nil, errors.Errorf("outputs %q and %q must be exported together: one is set and the other is empty", userOut, passOut)
	}
	return &user, &pass, nil
}

// readRegistryFromSibling is readRegistryFromParent for a registry the SAME stack
// provisions (a Component's template, which has no parent stack to read from). The
// registry's provider published its login contract on the resource's outputs, under
// the same names it exports on the stack root; a registry owned by a plugin that
// predates publishing them reads as "output ... is empty", not as a zero credential.
func readRegistryFromSibling(registryName, resourceName string, outs map[string]*api.ResourceOutput) (docker.RegistryCredentials, error) {
	pluginOut, err := api.PluginOutputsOf(outs, resourceName)
	if err != nil {
		return docker.RegistryCredentials{}, err
	}
	return readRegistryFromParent(registryName, func(outName string, _ bool) (string, error) {
		if _, found := pluginOut.Lookup(outName); !found {
			return "", nil
		}
		return pluginOut.StringOf(outName)
	})
}
