// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k3s

import (
	"encoding/json"
	"fmt"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	sdkK8s "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/simple-container-com/api/pkg/api"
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
		creds, err := pulumiKubernetes.ReadRegistryFromParent(registryName, func(outName string, secret bool) (string, error) {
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
// that deploys to it (see componentTemplateDeps) — and its `caddyResource` too, so
// a Component can take a `domain` on the same edge a client stack would: the caddy
// config and the cluster's ingress addresses are read off those two siblings
// instead of a parent stack's exports.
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
	// kubeRunInput.Kubeconfig is left empty on purpose: the in-stack kubeconfig is
	// an Output, and its only reader — the Caddy patch — takes it as one through
	// InStackKubeconfig below.
	opts, err := inStackKubeRunOpts(ctx, input, params, in, kubeconfig)
	if err != nil {
		return nil, err
	}
	if in.RegistryResource != "" {
		creds, err := pulumiKubernetes.ReadRegistryFromSibling(input.ToResName(in.RegistryResource), in.RegistryResource, params.ResourceOutputs)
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
	return pulumiKubernetes.KubeRunWithProvider(ctx, stack, input, params, &kubeRunInput, pulumiKubernetes.ComponentOpts(input, opts))
}

// inStackKubeRunOpts reads what a client stack would take from its parent's exports
// off the sibling resources of this stack instead: the Caddy's config, when the
// template names a Caddy, and the cluster's node addresses, when the Component has
// a `domain`. Neither is read when it is not needed, so a Component without either
// deploys exactly as it did before they existed.
func inStackKubeRunOpts(ctx *sdk.Context, input api.ResourceInput, params pApi.ProvisionParams, in *cfgK3s.K3sCloudrunInput, kubeconfig sdk.StringOutput) (pulumiKubernetes.KubeRunOpts, error) {
	opts := pulumiKubernetes.KubeRunOpts{InStackKubeconfig: &kubeconfig}
	if caddy := lo.FromPtr(in.CaddyResource); caddy != "" {
		caddyJson, err := awaitSiblingOutput(ctx, params, caddy, k8s.CaddyConfigRefKey)
		if err != nil {
			return opts, errors.Wrapf(err, "caddy config of %q for component %q", caddy, input.Descriptor.Name)
		}
		if caddyJson == "" {
			return opts, errors.Errorf("caddy %q published an empty config for component %q", caddy, input.Descriptor.Name)
		}
		if err := json.Unmarshal([]byte(caddyJson), &opts.InStackCaddyConfig); err != nil {
			return opts, errors.Wrapf(err, "failed to unmarshal the config of caddy %q", caddy)
		}
	}
	if domain := lo.FromPtr(in.Deployment.StackConfig).Domain; domain != "" {
		joined, err := awaitSiblingOutput(ctx, params, in.K3sClusterResource, k8s.IngressIPsRefKey)
		if err != nil {
			return opts, errors.Wrapf(err, "ingress addresses of k3s cluster %q for component %q", in.K3sClusterResource, input.Descriptor.Name)
		}
		opts.InStackIngressAddresses = pulumiKubernetes.FleetAddresses(joined)
		if len(opts.InStackIngressAddresses) == 0 && ctx.DryRun() {
			// A cluster created by this very update has no node addresses yet, so a
			// preview cannot know them. The real update reads them once the nodes exist.
			params.Log.Warn(ctx.Context(), "k3s cluster %q has not published its ingress addresses yet (preview)", in.K3sClusterResource)
			// Placeholder (TEST-NET-1) so the rest of the preview can run; no record is created with it.
			opts.InStackIngressAddresses = []string{"192.0.2.1"}
		}
	}
	return opts, nil
}

// awaitSiblingOutput reads one `${resource:<name>.<key>}` value of a resource this
// stack provisioned earlier in the same update, as a plain string — for a value the
// deploy has to branch on (a caddy config to parse, addresses to make records of)
// rather than pass through to a resource as an Output.
//
// An unknown value — a preview of an update that creates the producer — comes back
// as "", and so does a missing one; the caller decides what empty means.
func awaitSiblingOutput(ctx *sdk.Context, params pApi.ProvisionParams, resource, key string) (string, error) {
	ref, _, err := api.ParseResourceRef(fmt.Sprintf("${resource:%s.%s}", resource, key))
	if err != nil {
		return "", err
	}
	out, err := pApi.ResolveResourceRef(ref, params.ResourceOutputs)
	if err != nil {
		return "", err
	}
	res, err := internals.UnsafeAwaitOutput(ctx.Context(), out)
	if err != nil {
		return "", errors.Wrapf(err, "resolve %s", ref)
	}
	value, _ := res.Value.(string)
	return value, nil
}
