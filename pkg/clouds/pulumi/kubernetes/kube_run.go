// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	sdkK8s "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

type KubeRunOutput struct {
	Images          []*ContainerImage
	SimpleContainer *SimpleContainer
}

// KubeRunOpts carries the few things that differ between the Kubernetes flavours
// deploying through KubeRunWithProvider. Everything else about the deploy — images,
// the SimpleContainer, the DNS record, the Caddy patch — is identical, which is the
// whole reason the body below is shared rather than copied.
type KubeRunOpts struct {
	// IngressIPExport names the parent-stack output holding the address a
	// domain-bearing workload's A record must point at. Empty means
	// ToIngressIpExport(<parent stack name>), which is what kubernetes-cloudrun has
	// always asked for.
	//
	// It is an option rather than a constant because the two existing readers of that
	// output do NOT agree on the name: GkeAutopilotStack asks for
	// ToIngressIpExport(ToClusterName(input, clusterResource)) — the cluster resource
	// plus env suffix, which is what caddy.go and adopt_gke_autopilot.go actually
	// export — while the default here asks for the bare parent stack name. A flavour
	// whose cluster exports under the resource-name spelling (k3s does) has to say so,
	// or the lookup misses and every domain-bearing workload fails at deploy with an
	// empty IP. kubernetes-cloudrun with caddyResource reads the export of that Caddy
	// (caddy.go exports it under ToClusterName(input, caddyResource)): nothing exports
	// the bare parent stack name, and a parent may run several Caddies. Without
	// caddyResource it keeps asking for the bare parent stack name.
	IngressIPExport string

	// IngressIPsExport names an OPTIONAL parent-stack output holding EVERY address of
	// the cluster's front door, comma-separated (see ToIngressIpsExport). Set it only
	// for a flavour whose cluster exports one — k3s does, because klipper-lb makes
	// every node an edge; a managed cluster has a single load-balancer address and
	// leaves this empty.
	//
	// Three ways it degrades, all of them to today's behaviour, because every one of
	// them is reachable in a real deploy:
	//
	//   - empty here (every flavour but k3s) → the single record, unchanged;
	//   - set here but ABSENT from the parent stack (a k3s parent provisioned before
	//     this output existed, which is every k3s parent alive at the time of writing)
	//     → the single record, because GetValueFromStack answers a missing output with
	//     the zero value and no error;
	//   - `clusterIPAddress:` set on the client stack → that address wins outright and
	//     neither output is read at all. An operator naming one address means one
	//     record.
	//
	// So this is additive: the fleet records appear on the first deploy after the
	// PARENT has been re-provisioned, and nothing in between fails.
	IngressIPsExport string

	// CaddyOwnerEnv is the parent-stack env that provisions the template's
	// `caddyResource`, when the flavour has resolved it (see resolveParentEdge). The
	// Caddy's exports are keyed by that env and its Deployment is named after it.
	// CaddyCluster is the resource's name spelled with it. Empty means the stack's own
	// parent env, which is what k3s-cloudrun relies on.
	CaddyOwnerEnv string
	CaddyCluster  string

	// Namespace and DeploymentName override the names DeploySimpleContainer derives
	// from the stack name. They are set only for an SC Component dispatched onto a
	// cluster (see ComponentOutput): there the "stack" is the parent stack, so the
	// default would put every component in one namespace under one Deployment name.
	Namespace      string
	DeploymentName string

	// InStackCaddyConfig and InStackIngressAddresses stand in for the parent-stack
	// outputs a client stack reads, for an SC Component deployed in the stack that
	// owns the cluster and the Caddy (params.ParentStack is nil there). The caller
	// resolves them from sibling resources: the caddy's `caddy-config`, the
	// cluster's `ingress-ips`. They are read only when ParentStack is nil.
	InStackCaddyConfig      *k8s.CaddyConfig
	InStackIngressAddresses []string
	// InStackKubeconfig is the kubeconfig the Caddy patch connects with when it is an
	// Output rather than a string — the in-stack cluster's kubeconfig does not exist
	// as a string until that cluster has been provisioned. Takes precedence over
	// kubeRunInput.Kubeconfig.
	InStackKubeconfig *sdk.StringOutput
}

// FleetAddresses reads the cluster's ingress-ips output back into the addresses it
// carries, and is the single point at which "the fleet" and "fall back to one record"
// are decided: an empty result means the single-address path, so every way the output
// can be useless has to land on empty here.
//
// Hence Compact. A missing output arrives as "" and strings.Split("", ",") is [""] —
// one empty address, which is not a fleet of nothing, it is a DnsRecord with an empty
// value, and a registrar is entitled to accept that. A trailing separator, or an
// address the parent could not resolve, is the same failure in the middle of a real
// list; dropping it costs one record out of N rather than pointing the name at nothing.
func FleetAddresses(joined string) []string {
	return lo.Compact(lo.Map(strings.Split(joined, ","), func(s string, _ int) string {
		return strings.TrimSpace(s)
	}))
}

func (o KubeRunOpts) ingressIPExport(parentStack, caddyCluster string) string {
	if o.IngressIPExport != "" {
		return o.IngressIPExport
	}
	if caddyCluster != "" {
		return ToIngressIpExport(caddyCluster)
	}
	return ToIngressIpExport(parentStack)
}

// stackConfigFacts reads the two optional client-stack fields the deploy needs before
// it has anything to attach them to.
//
// Both are optional, and `size:` being absent is the ordinary case — so
// StackConfig.Size is nil for any cloud-compose stack that does not declare one, and
// reading `.Ephemeral` straight through it panicked the whole deploy with a bare
// SIGSEGV before a single resource was touched. It had done so since #185
// (2026-03-23); only stacks that happen to declare `size:` escaped. The GKE flavour
// was given this exact guard (gcp/gke_autopilot_stack.go:125) and the shared body it
// was copied from never got it. Live-caught on the first k3s deploy smoke, 2026-10-18.
func stackConfigFacts(cfg *api.StackConfigCompose) (domain, ephemeralSize string) {
	if cfg == nil {
		return "", ""
	}
	if cfg.Size != nil {
		ephemeralSize = cfg.Size.Ephemeral
	}
	return cfg.Domain, ephemeralSize
}

// resolveEdgeOriginTls answers the edge-wide origin-TLS default: whether the cluster's
// shared Caddy terminates TLS for the sites it serves, for stacks whose own `lbConfig`
// says nothing.
//
// The caddy RESOURCE wins over the cloudrun TEMPLATE, because the edge is the thing that
// terminates and the template only says how stacks reach it; in practice an operator sets
// one or the other, never both.
//
// nil means "no edge-wide default", which leaves every stack's `lbConfig` deciding on its
// own exactly as it did before this field existed — which is why unset must stay
// distinguishable from false all the way down. Pulled out of KubeRunWithProvider so the
// precedence is assertable; it is the kind of rule that inverts silently and then costs a
// certificate nobody asked for, or none where one was expected.
func resolveEdgeOriginTls(caddyConfig *k8s.CaddyConfig, in *k8s.KubeRunInput) *bool {
	caddyCfg := lo.FromPtrOr(caddyConfig, k8s.CaddyConfig{})
	if fromCaddy := caddyCfg.OriginTlsDefault(); fromCaddy != nil {
		return fromCaddy
	}
	if in == nil {
		return nil
	}
	return in.OriginTlsDefault()
}

func KubeRun(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, params pApi.ProvisionParams) (*api.ResourceOutput, error) {
	if input.Descriptor.Type != k8s.TemplateTypeKubernetesCloudrun {
		return nil, errors.Errorf("unsupported template type %q", input.Descriptor.Type)
	}

	kubeRunInput, ok := input.Descriptor.Config.Config.(*k8s.KubeRunInput)
	if !ok {
		return nil, errors.Errorf("failed to convert kubernetes run config for %q", input.Descriptor.Type)
	}

	if err := kubeRunInput.ValidateRegistry(); err != nil {
		return nil, errors.Wrapf(err, "invalid %s template config", k8s.TemplateTypeKubernetesCloudrun)
	}
	if kubeRunInput.RegistryResource != "" {
		// Work on a copy: the descriptor's config is shared, and the credentials read
		// here must not leak into it.
		in := *kubeRunInput
		creds, err := resolveRegistryResource(ctx, stack, input, params, in.RegistryResource)
		if err != nil {
			return nil, err
		}
		in.RegistryCredentials = creds
		kubeRunInput = &in
	}

	opts, err := resolveParentEdge(stack.Server.Resources, input, params, kubeRunInput)
	if err != nil {
		return nil, err
	}

	return KubeRunWithProvider(ctx, stack, input, params, kubeRunInput, ComponentOpts(input, opts))
}

// KubeRunWithProvider is KubeRun's body, reachable by a flavour that has already
// resolved its own kubeconfig and built its own *sdkK8s.Provider — it deploys through
// params.Provider and kubeRunInput as given, and type-checks neither. k3s-cloudrun is
// the first such caller: its kubeconfig arrives as a parent-stack output rather than
// as a literal in the template, so it cannot reach the provider-from-credentials path
// that kubernetes-cloudrun uses.
//
// Callers MUST set params.Provider to a *sdkK8s.Provider (ProvisionParams is a value,
// so assigning to the field is local to the caller) and kubeRunInput.Kubeconfig to the
// matching kubeconfig — the Caddy patch at the end reads both, and a mismatch there
// patches a different cluster than the one just deployed to.
func KubeRunWithProvider(
	ctx *sdk.Context,
	stack api.Stack,
	input api.ResourceInput,
	params pApi.ProvisionParams,
	kubeRunInput *k8s.KubeRunInput,
	opts KubeRunOpts,
) (*api.ResourceOutput, error) {
	// Debug logging at the very start to see what we receive
	params.Log.Info(ctx.Context(), "🔍 DEBUG: KubeRun function called")
	params.Log.Info(ctx.Context(), "🔍 DEBUG: kubeRunInput.Deployment: %+v", kubeRunInput.Deployment)
	params.Log.Info(ctx.Context(), "🔍 DEBUG: kubeRunInput.Deployment.Affinity at start: %+v", kubeRunInput.Deployment.Affinity)

	environment := input.StackParams.Environment
	stackName := input.StackParams.StackName
	// params.ParentStack is nil for a Component deployed in the stack that owns the
	// cluster; nothing below reads a parent output on that path — the caddy config and
	// the ingress addresses come from opts.InStack* instead.
	parentStack := lo.FromPtr(params.ParentStack).StackName
	fullParentReference := lo.FromPtr(params.ParentStack).FullReference

	out := &KubeRunOutput{}

	registryURL := lo.FromPtr(kubeRunInput.DockerRegistryURL)
	if registryURL == "" {
		return nil, errors.Errorf("parent stack's registry url is empty for stack %q", stackName)
	}

	var caddyConfig *k8s.CaddyConfig
	var caddyCluster string
	inStack := params.ParentStack == nil
	if inStack && kubeRunInput.CaddyResource != nil {
		// A Component of the stack that owns the Caddy: the caller read the config off
		// the sibling resource, since there is no parent export to read it from.
		if opts.InStackCaddyConfig == nil {
			return nil, errors.Errorf("component %q deployed in the cluster-owning stack names caddy %q, but its config was not resolved from that resource", stackName, lo.FromPtr(kubeRunInput.CaddyResource))
		}
		caddyConfig = opts.InStackCaddyConfig
		caddyCluster = ToClusterName(input, lo.FromPtr(kubeRunInput.CaddyResource))
	} else if kubeRunInput.CaddyResource != nil {
		caddyResource := lo.FromPtr(kubeRunInput.CaddyResource)
		clusterName := lo.CoalesceOrEmpty(opts.CaddyCluster, ToClusterName(input, caddyResource))
		caddyCluster = clusterName
		suffix := lo.If(params.ParentStack.DependsOnResource != nil, "--"+lo.FromPtr(params.ParentStack.DependsOnResource).Name).Else("")
		params.Log.Info(ctx.Context(), "Getting caddy config for %q from parent stack %q (%s)", caddyResource, fullParentReference, suffix)
		params.Log.Debug(ctx.Context(), "🔧 DEBUG: caddyResource=%q, clusterName=%q, suffix=%q", caddyResource, clusterName, suffix)
		caddyCfgExport := ToCaddyConfigExport(clusterName)
		params.Log.Debug(ctx.Context(), "🔧 Reading Caddy config from parent's output: %v", caddyCfgExport)
		caddyConfigJson, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s%s-stack-caddy-cfg", parentStack, suffix), fullParentReference, caddyCfgExport, false)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to get caddy config from parent stack's %q resources for resource %q", fullParentReference, caddyResource)
		}
		if caddyConfigJson == "" {
			return nil, errors.Errorf("parent stack's caddy config JSON is empty for stack %q. Looking for output '%s' in parent stack '%s'. This could indicate a naming mismatch between parent export and child import", stackName, caddyCfgExport, fullParentReference)
		}
		// DEBUG: Log caddy config JSON content and length for debugging
		params.Log.Debug(ctx.Context(), "🔧 Caddy config JSON content: %q", caddyConfigJson)
		params.Log.Debug(ctx.Context(), "🔧 Caddy config JSON length: %d", len(caddyConfigJson))
		params.Log.Debug(ctx.Context(), "🔧 Caddy config JSON as bytes: %v", []byte(caddyConfigJson))

		err = json.Unmarshal([]byte(caddyConfigJson), &caddyConfig)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to unmarshal caddy config from parent stack: JSON was %q", caddyConfigJson)
		}
	}

	params.Log.Info(ctx.Context(), "Building and pushing images to registry %q for stack %q in %q", registryURL, stackName, environment)
	images, err := BuildAndPushImages(ctx, BuildArgs{
		RegistryURL:      registryURL,
		RegistryUsername: kubeRunInput.DockerRegistryUsername,
		RegistryPassword: kubeRunInput.DockerRegistryPassword,
		Stack:            stack,
		Input:            input,
		Params:           params,
		Deployment:       kubeRunInput.Deployment,
		Opts:             []sdk.ResourceOption{},
	})
	if err != nil {
		return nil, errors.Wrapf(err, "failed to build and push docker images for stack %q in %q", stackName, input.StackParams.Environment)
	}
	out.Images = images

	params.Log.Info(ctx.Context(), "Configure simple container deployment for stack %q in %q", stackName, environment)

	stackCfg := kubeRunInput.Deployment.StackConfig
	domain, ephemeralSize := stackConfigFacts(stackCfg)

	if domain != "" && lo.FromPtr(caddyConfig).UsePrefixes {
		return nil, errors.Errorf("caddy is configured to use prefixes, but domain for service is specified")
	}

	if err := kubeRunInput.ValidateTls(); err != nil {
		return nil, err
	}
	useSSL := kubeRunInput.ClientTlsEnabled()

	originTlsDefault := resolveEdgeOriginTls(caddyConfig, kubeRunInput)

	kubeconfig := kubeRunInput.Kubeconfig

	var nodeSelector map[string]string
	params.Log.Info(ctx.Context(), "🔍 DEBUG: kubeRunInput.Deployment.StackConfig.CloudExtras: %+v", lo.FromPtr(stackCfg).CloudExtras)
	if lo.FromPtr(stackCfg).CloudExtras != nil {
		if cExtras, err := api.ConvertDescriptor(stackCfg.CloudExtras, &k8s.CloudExtras{}); err != nil {
			params.Log.Error(ctx.Context(), "failed to convert cloud extras to k8s.CloudExtras: %v", err)
		} else {
			params.Log.Info(ctx.Context(), "using node selector from cloudExtras: %v", cExtras.NodeSelector)
			params.Log.Info(ctx.Context(), "🔍 DEBUG: cExtras.Affinity from CloudExtras conversion: %+v", cExtras.Affinity)
			nodeSelector = cExtras.NodeSelector
		}
	} else {
		params.Log.Info(ctx.Context(), "🔍 DEBUG: kubeRunInput.Deployment.StackConfig.CloudExtras is nil")
	}

	// Debug logging for affinity rules
	params.Log.Info(ctx.Context(), "🔍 DEBUG: kubeRunInput.Deployment.Affinity: %+v", kubeRunInput.Deployment.Affinity)
	if kubeRunInput.Deployment.Affinity != nil {
		params.Log.Info(ctx.Context(), "🔍 DEBUG: Affinity details - NodePool: %v, ComputeClass: %v, ExclusiveNodePool: %v",
			kubeRunInput.Deployment.Affinity.NodePool,
			kubeRunInput.Deployment.Affinity.ComputeClass,
			kubeRunInput.Deployment.Affinity.ExclusiveNodePool)
	} else {
		params.Log.Info(ctx.Context(), "🔍 DEBUG: kubeRunInput.Deployment.Affinity is nil")
	}

	kubeArgs := Args{
		Input:                  input,
		Deployment:             kubeRunInput.Deployment,
		UseSSL:                 useSSL,
		OriginTls:              originTlsDefault,
		Images:                 images,
		Params:                 params,
		KubeProvider:           params.Provider,
		ComputeContext:         params.ComputeContext,
		GenerateCaddyfileEntry: domain != "" || lo.FromPtr(caddyConfig).UsePrefixes,
		Annotations: map[string]string{
			"pulumi.com/patchForce": "true",
		},
		NodeSelector:          nodeSelector,
		Affinity:              kubeRunInput.Deployment.Affinity,
		VPA:                   kubeRunInput.Deployment.VPA,                   // Pass VPA configuration from DeploymentConfig
		ReadinessProbe:        kubeRunInput.Deployment.ReadinessProbe,        // Pass global readiness probe configuration
		LivenessProbe:         kubeRunInput.Deployment.LivenessProbe,         // Pass global liveness probe configuration
		StartupProbe:          kubeRunInput.Deployment.StartupProbe,          // Pass global startup probe configuration
		ServiceType:           kubeRunInput.Deployment.ServiceType,           // Pass Service type override (e.g. LoadBalancer for UDP)
		ExternalTrafficPolicy: kubeRunInput.Deployment.ExternalTrafficPolicy, // e.g. Local, required for WebRTC return media
		EphemeralSize:         ephemeralSize,
		Namespace:             opts.Namespace,
		DeploymentName:        opts.DeploymentName,
	}

	params.Log.Info(ctx.Context(), "🔍 DEBUG: kubeArgs.Affinity passed to DeploySimpleContainer: %+v", kubeArgs.Affinity)

	// The cluster only pulls, so it gets the pull-only pair when one is configured.
	if pull := kubeRunInput.PullCredentials(); pull.RegistryRequiresAuth() {
		kubeArgs.ImagePullSecret = lo.ToPtr(pull)
	}

	sc, err := DeploySimpleContainer(ctx, kubeArgs)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to provision simple container for stack %q in %q", stackName, input.StackParams.Environment)
	}
	out.SimpleContainer = sc

	if domain != "" {
		if params.Registrar == nil {
			return nil, errors.Errorf("cannot provision domain %q for stack %q in %q: registrar is not configured", domain, stackName, input.StackParams.Environment)
		}
		var clusterIPAddress string
		// The fleet, when the cluster has one. Empty everywhere else, and empty is the
		// single-address path — see KubeRunOpts.IngressIPsExport for the three ways
		// that happens.
		var clusterIPAddresses []string

		if lo.FromPtr(stackCfg.ClusterIPAddress) != "" {
			params.Log.Info(ctx.Context(), "Using specified cluster IP address for domain %q (%q)", domain, lo.FromPtr(stackCfg.ClusterIPAddress))
			clusterIPAddress = lo.FromPtr(stackCfg.ClusterIPAddress)
		} else if inStack {
			// No parent stack to read the address from: the caller resolved it from
			// the cluster resource of this same stack.
			if len(opts.InStackIngressAddresses) == 0 {
				return nil, errors.Errorf("component %q deployed in the cluster-owning stack has domain %q, but the cluster's ingress addresses were not resolved", stackName, domain)
			}
			clusterIPAddresses = opts.InStackIngressAddresses
		} else {
			suffix := lo.If(params.ParentStack.DependsOnResource != nil, "--"+lo.FromPtr(params.ParentStack.DependsOnResource).Name).Else("")
			params.Log.Info(ctx.Context(), "Using provisioned cluster IP address for domain %q", domain)
			if opts.IngressIPsExport != "" {
				joined, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s-%s%s-ips", stackName, input.StackParams.Environment, suffix), fullParentReference, opts.IngressIPsExport, false)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to get the cluster's ingress addresses from parent stack's resources")
				}
				clusterIPAddresses = FleetAddresses(joined)
			}
			if len(clusterIPAddresses) == 0 {
				clusterIPAddress, err = pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s-%s%s-ip", stackName, input.StackParams.Environment, suffix), fullParentReference, opts.ingressIPExport(parentStack, caddyCluster), false)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to get cluster IP address from parent stack's resources")
				}
				if clusterIPAddress == "" && kubeRunInput.IngressClusterResource != "" {
					return nil, errors.Errorf("cluster %q named by `ingressClusterResource` has no ingress address for domain %q: outputs %q and %q are empty in parent stack %q. Either the resource is not a cluster, or it has not been provisioned yet",
						kubeRunInput.IngressClusterResource, domain, opts.IngressIPsExport, opts.IngressIPExport, fullParentReference)
				}
			}
		}
		// Determine if domain should be proxied - defaults to true if not explicitly set to false
		domainProxied := true
		if stackCfg.DomainProxied != nil {
			domainProxied = *stackCfg.DomainProxied
		}

		if len(clusterIPAddresses) > 0 {
			// One A record per node, sharing the name, plus the guard that catches a
			// registrar collapsing them into one — the same implementation the compose
			// fleet uses, deliberately, because the failure it refuses (a green deploy
			// whose name resolves to a single machine) is identical on both paths.
			if err := pApi.FleetDnsRecords(ctx, params, stackName, domain, clusterIPAddresses, domainProxied); err != nil {
				return nil, errors.Wrapf(err, "failed to provision domain %q for stack %q in %q", domain, stackName, environment)
			}
		} else {
			_, err = params.Registrar.NewRecord(ctx, api.DnsRecord{
				Name:    domain,
				Type:    "A",
				Value:   clusterIPAddress,
				Proxied: domainProxied,
			})
			if err != nil {
				return nil, errors.Wrapf(err, "failed to provision domain %q for stack %q in %q", domain, stackName, environment)
			}
		}
	}

	if caddyConfig != nil {
		// Attempt to patch caddy deployment annotations (non-critical - skip if it fails).
		// Use deployment name override if specified, otherwise resolve via the parent-aware helper
		// so sub-env client stacks (parentEnv != stackEnv) target the parent's caddy-<parentEnv>
		// deployment instead of a non-existent caddy-<stackEnv>.
		// parentEnv lives on params.ParentStack — input.StackParams.ParentEnv is empty for client
		// stack deploys (matches the pattern in aws/compute_proc.go and gcp/compute_proc.go).
		// A Caddy inherited from another env is named after the env that provisions it.
		parentEnv := lo.CoalesceOrEmpty(opts.CaddyOwnerEnv, lo.FromPtr(params.ParentStack).ParentEnv)
		caddyServiceName, caddyNamespace := ChildCaddyTarget(caddyConfig, input.StackParams.Environment, parentEnv)

		// Cast params.Provider to Kubernetes provider for patch operations
		kubeProvider, ok := params.Provider.(*sdkK8s.Provider)
		if !ok {
			params.Log.Warn(ctx.Context(), "⚠️  Failed to cast provider to Kubernetes provider for caddy patch")
		} else {
			kubeconfigOutput := sdk.String(kubeconfig).ToStringOutput()
			if opts.InStackKubeconfig != nil {
				kubeconfigOutput = *opts.InStackKubeconfig
			}
			updateHash := CaddyUpdateHash(sc.Service, sc.CaddyfileEntry)
			patchResult, patchErr := PatchDeployment(ctx, &DeploymentPatchArgs{
				PatchName:    input.ToResName(stackName),
				ServiceName:  caddyServiceName, // Use helper to add environment suffix consistently
				Namespace:    caddyNamespace,
				KubeProvider: kubeProvider,
				Kubeconfig:   &kubeconfigOutput,
				// caddy-update-hash goes into spec.template.metadata so Caddy pods roll only when
				// the Caddyfile actually changes. Content-hash, not wall-clock time, prevents
				// spurious restarts (and Cloudflare 521s) on every pulumi up. Taken over the
				// Service's APPLIED annotation, which is also what orders this patch after it —
				// see CaddyUpdateHash.
				Annotations: map[string]sdk.StringOutput{
					AnnotationCaddyUpdateHash: updateHash,
				},
				// Informational annotations live on deployment metadata only — no pod restarts.
				DeploymentAnnotations: map[string]sdk.StringOutput{
					"simple-container.com/caddy-updated-by": sdk.String(stackName).ToStringOutput(),
					"simple-container.com/caddy-updated-at": updateHash.ApplyT(func(hash string) string {
						return hash[:8]
					}).(sdk.StringOutput),
				},
			})
			if patchErr != nil {
				// Log warning but continue - caddy annotation patch is not critical for deployment
				params.Log.Warn(ctx.Context(), "⚠️  Failed to patch caddy deployment annotations (non-critical): %v", patchErr)
			} else if patchResult != nil {
				patchResult.ApplyT(func(msg string) string {
					params.Log.Info(ctx.Context(), "✅ Caddy deployment patched: %s", msg)
					return msg
				})
			}
		}
	}

	if input.ComponentRaw != nil {
		return ComponentOutput(input, params, kubeRunInput, opts), nil
	}
	return &api.ResourceOutput{Ref: out}, nil
}

func ToCaddyConfigExport(clusterName string) string {
	return fmt.Sprintf("%s-caddy-config", clusterName)
}
