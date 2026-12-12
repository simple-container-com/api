// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"fmt"
	"sort"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	v1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/docker"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	"github.com/simple-container-com/api/pkg/util"
)

type Args struct {
	Namespace              string
	DeploymentName         string
	Annotations            map[string]string
	PodAnnotations         map[string]string // pod template only; SC's own annotations win on conflict
	NodeSelector           map[string]string
	Affinity               *k8s.AffinityRules
	Tolerations            []k8s.Toleration
	Input                  api.ResourceInput
	Deployment             k8s.DeploymentConfig
	Images                 []*ContainerImage
	Params                 pApi.ProvisionParams
	ServiceAccountName     *sdk.StringOutput
	KubeProvider           sdk.ProviderResource
	InitContainers         []corev1.ContainerArgs
	GenerateCaddyfileEntry bool
	ServiceType            *string
	ExternalTrafficPolicy  *string
	Sidecars               []corev1.ContainerArgs
	ComputeContext         pApi.ComputeContext
	SecretVolumes          []k8s.SimpleTextVolume
	SecretVolumeOutputs    []any
	SecretEnvs             map[string]string
	ImagePullSecret        *docker.RegistryCredentials
	ProvisionIngress       bool
	// UseSSL is the resolved `clientTls` (formerly `useSSL`): send HSTS and let
	// Caddy own the HTTP→HTTPS redirect. It does NOT make the edge serve TLS —
	// OriginTls below is that decision. The Go name is kept because plugins
	// construct this struct (sc-plugin-gcp's gke_autopilot_stack.go does).
	UseSSL bool
	// OriginTls is the edge-wide default for whether the edge terminates TLS,
	// consulted only when the stack's own `lbConfig` says nothing. nil means the
	// edge states no default and the stack decides alone.
	OriginTls      *bool
	VPA            *k8s.VPAConfig     // Vertical Pod Autoscaler configuration
	ReadinessProbe *k8s.CloudRunProbe // Global readiness probe configuration
	LivenessProbe  *k8s.CloudRunProbe // Global liveness probe configuration
	StartupProbe   *k8s.CloudRunProbe // Global startup probe configuration
	EphemeralSize  string
	// TerminationGracePeriodSeconds overrides pod-level terminationGracePeriodSeconds.
	TerminationGracePeriodSeconds *int
	// PreStopSleepSeconds injects a preStop exec sleep on all containers, allowing LB drain before SIGTERM.
	PreStopSleepSeconds *int
}

// imageSecurityOpts collects the security-gate resource options every built
// image contributes. Images that were not built by SC (pre-built references)
// and stacks with security disabled contribute none.
func imageSecurityOpts(images []*ContainerImage) []sdk.ResourceOption {
	var opts []sdk.ResourceOption
	for _, img := range images {
		if img == nil {
			continue
		}
		opts = append(opts, img.AddOpts...)
	}
	return opts
}

func DeploySimpleContainer(ctx *sdk.Context, args Args, opts ...sdk.ResourceOption) (*SimpleContainer, error) {
	stackName := args.Input.StackParams.StackName
	stackEnv := args.Input.StackParams.Environment

	// Extract parentEnv from ParentStack if available
	var parentEnv string
	if args.Params.ParentStack != nil {
		parentEnv = args.Params.ParentStack.ParentEnv
	}

	// Derive namespace via GenerateNamespaceName: standard stacks keep the stackName-based
	// namespace; custom stacks (parentEnv != stackEnv) get a stackEnv-suffixed namespace so
	// sibling sub-envs no longer share a physical namespace. See the helper's docstring for
	// migration semantics. The shared parent namespace stays intact through the per-stack
	// migration thanks to RetainOnDelete on the namespace resource.
	baseNamespace := lo.If(args.Namespace == "", stackName).Else(args.Namespace)
	namespace := GenerateNamespaceName(baseNamespace, stackEnv, parentEnv)

	// Generate deployment name with environment suffix for custom stacks
	baseDeploymentName := lo.If(args.DeploymentName == "", stackName).Else(args.DeploymentName)
	deploymentName := generateDeploymentName(baseDeploymentName, stackEnv, parentEnv)

	args.Params.Log.Info(ctx.Context(), "📦 Deploying to namespace=%q, deployment=%q (stackEnv=%q, parentEnv=%q, isCustomStack=%v)",
		namespace, deploymentName, stackEnv, parentEnv, isCustomStack(stackEnv, parentEnv))

	opts = append(opts, sdk.Provider(args.KubeProvider), sdk.DependsOn(args.Params.ComputeContext.Dependencies()))

	// Gate the rollout on the image security operations.
	//
	// BuildAndPushImages hands back the fan-in of sign / verify / SBOM
	// attestation / provenance attestation on ContainerImage.AddOpts. Nothing
	// was consuming it here, so the workload had no dependency edge to any of
	// them and Pulumi was free to update the Deployment first. A signing
	// failure then arrived after the rollout had already completed, which
	// leaves an unsigned, unattested image serving traffic while the run
	// reports failure. Folding the options in makes signing a precondition of
	// the rollout, matching the dependency graph documented in
	// pkg/clouds/pulumi/docker/build_and_push.go and the wiring the ECS path
	// already had.
	opts = append(opts, imageSecurityOpts(args.Images)...)

	replicas := 1
	if args.Deployment.Scale != nil {
		// TODO: support autoscaling
		replicas = args.Deployment.Scale.Replicas
	}

	// secret ENV
	contextSecretEnvs := lo.SliceToMap(args.Params.ComputeContext.SecretEnvVariables(), func(v pApi.ComputeEnvVariable) (string, string) {
		return v.Name, v.Value
	})
	secretEnvs := lo.Assign(contextSecretEnvs, args.Deployment.StackConfig.Secrets)

	// env
	contextEnvVars := lo.Filter(args.Params.ComputeContext.EnvVariables(), func(v pApi.ComputeEnvVariable, _ int) bool {
		_, exists := args.Deployment.StackConfig.Env[v.Name]
		return !exists
	})
	envVars := lo.SliceToMap(contextEnvVars, func(v pApi.ComputeEnvVariable) (string, string) {
		return v.Name, v.Value
	})

	// persistent volumes
	pvs := lo.FlatMap(args.Images, func(c *ContainerImage, _ int) []k8s.PersistentVolume {
		return c.Container.Volumes
	})

	containers, err := util.MapErr(args.Images, func(c *ContainerImage, _ int) (corev1.ContainerArgs, error) {
		for _, w := range c.Container.Warnings {
			args.Params.Log.Warn(ctx.Context(), "container %q warning: %s", c.Container.Name, w)
		}
		// Merge all env sources (container, context, stack config) and exclude secret env keys
		containerEnvVars := lo.Assign(c.Container.Env, envVars, args.Deployment.StackConfig.Env)
		containerEnvVars = lo.OmitByKeys(containerEnvVars, lo.Keys(secretEnvs))

		// Convert to Kubernetes env var array with sorted keys to ensure consistent ordering
		var env corev1.EnvVarArray
		envKeys := lo.Keys(containerEnvVars)
		sort.Strings(envKeys)
		for _, k := range envKeys {
			env = append(env, corev1.EnvVarArgs{
				Name:  sdk.String(k),
				Value: sdk.String(containerEnvVars[k]),
			})
		}
		ports := toContainerPorts(c.Container.Ports)

		cReadyProbe := c.Container.ReadinessProbe
		// Use global readiness probe if container doesn't have one AND it's the ingress container
		// This prevents applying HTTP/TCP probes to worker containers that don't expose ports
		isIngressContainer := args.Deployment.IngressContainer != nil && args.Deployment.IngressContainer.Name == c.Container.Name
		if cReadyProbe == nil && args.ReadinessProbe != nil && isIngressContainer {
			cReadyProbe = args.ReadinessProbe
		}

		var readinessProbe *corev1.ProbeArgs
		if cReadyProbe != nil {
			readinessProbe = toProbeArgs(c, cReadyProbe)
		} else {
			probe, probeErr := autoTCPReadinessProbe(c.Container)
			if probeErr != nil {
				return corev1.ContainerArgs{}, probeErr
			}
			readinessProbe = probe
		}

		// Handle liveness probe
		var livenessProbe *corev1.ProbeArgs
		cLivenessProbe := c.Container.LivenessProbe
		// Use global liveness probe if container doesn't have one AND it's the ingress container
		// This prevents applying HTTP/TCP probes to worker containers that don't expose ports
		if cLivenessProbe == nil && args.LivenessProbe != nil && isIngressContainer {
			cLivenessProbe = args.LivenessProbe
		}

		if cLivenessProbe != nil {
			livenessProbe = toProbeArgs(c, cLivenessProbe)
		}

		var startupProbe *corev1.ProbeArgs
		cStartupProbe := c.Container.StartupProbe
		// Global fallback for the ingress container only, mirroring readiness/liveness above
		if cStartupProbe == nil && args.StartupProbe != nil && isIngressContainer {
			cStartupProbe = args.StartupProbe
		}
		if cStartupProbe == nil && (len(c.Container.Ports) == 1 || c.Container.MainPort != nil) {
			startupProbe = readinessProbe
		} else if cStartupProbe != nil {
			// Explicit probes resolve their own port — apply even on multi-port containers
			startupProbe = toProbeArgs(c, cStartupProbe)
		}

		var resources corev1.ResourceRequirementsArgs
		if c.Container.Resources != nil {
			args.Params.Log.Info(ctx.Context(), "container %q configure resources: %v", c.Container.Name, c.Container.Resources)

			resources.Limits = sdk.ToStringMap(c.Container.Resources.Limits)
			resources.Requests = sdk.ToStringMap(c.Container.Resources.Requests)
		}

		lifecycle := buildPreStopLifecycle(args.PreStopSleepSeconds)

		return corev1.ContainerArgs{
			Args:            sdk.ToStringArray(c.Container.Args),
			Command:         sdk.ToStringArray(c.Container.Command),
			Env:             env,
			Image:           c.ImageName,
			ImagePullPolicy: sdk.String(lo.If(c.Container.ImagePullPolicy != nil, lo.FromPtr(c.Container.ImagePullPolicy)).Else("IfNotPresent")),
			Lifecycle:       lifecycle,
			LivenessProbe:   livenessProbe,
			Name:            sdk.String(c.Container.Name),
			Ports:           ports,
			ReadinessProbe:  readinessProbe,
			StartupProbe:    startupProbe,
			Resources:       resources,
		}, nil
	})
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert containers to k8s containers")
	}
	if args.Deployment.IngressContainer == nil {
		args.Params.Log.Warn(ctx.Context(), "failed to detect ingress container for %q in %q, service won't be exposed", stackName, stackEnv)
	}

	// Merge secret environment variables from Args with those from Deployment config
	mergedSecretEnvs := lo.Assign(secretEnvs, args.SecretEnvs)

	// Ports declared by non-ingress run containers, so the Service can publish
	// them too (they share the pod's network namespace). Lets serviceType:
	// LoadBalancer expose e.g. a self-hosted SFU sidecar's UDP media port.
	ingressContainerName := ""
	if args.Deployment.IngressContainer != nil {
		ingressContainerName = args.Deployment.IngressContainer.Name
	}
	var extraServicePorts []k8s.ContainerPort
	for _, c := range args.Images {
		if c.Container.Name == ingressContainerName {
			continue
		}
		extraServicePorts = append(extraServicePorts, c.Container.Ports...)
	}

	args.Params.Log.Warn(ctx.Context(), "configure simple container deployment for %q in %q", stackName, stackEnv)
	sc, err := NewSimpleContainer(ctx, &SimpleContainerArgs{
		KubeProvider:              args.KubeProvider,
		ComputeContext:            args.ComputeContext,
		ServiceType:               args.ServiceType,
		ExternalTrafficPolicy:     args.ExternalTrafficPolicy,
		UseSSL:                    args.UseSSL,
		OriginTls:                 args.OriginTls,
		ProvisionIngress:          args.ProvisionIngress,
		Namespace:                 namespace,
		Service:                   deploymentName,
		Deployment:                deploymentName,
		ScEnv:                     stackEnv,
		IngressContainer:          args.Deployment.IngressContainer,
		ExtraServicePorts:         extraServicePorts,
		Domain:                    lo.FromPtr(args.Deployment.StackConfig).Domain,
		Prefix:                    lo.FromPtr(args.Deployment.StackConfig).Prefix,
		ProxyKeepPrefix:           lo.FromPtr(args.Deployment.StackConfig).ProxyKeepPrefix,
		ParentStack:               lo.If(args.Params.ParentStack != nil, lo.ToPtr(lo.FromPtr(args.Params.ParentStack).FullReference)).Else(nil),
		ParentEnv:                 lo.If(parentEnv != "", lo.ToPtr(parentEnv)).Else(nil),
		Replicas:                  replicas,
		Headers:                   args.Deployment.Headers,
		SecretEnvs:                mergedSecretEnvs,
		LbConfig:                  args.Deployment.StackConfig.LBConfig,
		Volumes:                   args.Deployment.TextVolumes,
		PersistentVolumes:         pvs,
		EphemeralVolumes:          args.Deployment.EphemeralVolumes, // Pass generic ephemeral volumes configuration
		PriorityClassName:         args.Deployment.PriorityClassName,
		Containers:                containers,
		ServiceAccountName:        args.ServiceAccountName,
		ServiceAccount:            args.Deployment.ServiceAccount,
		InitContainers:            args.InitContainers,
		GenerateCaddyfileEntry:    args.GenerateCaddyfileEntry,
		Annotations:               args.Annotations,
		PodAnnotations:            args.PodAnnotations,
		NodeSelector:              args.NodeSelector,
		Affinity:                  args.Affinity,
		TopologySpreadConstraints: args.Deployment.TopologySpreadConstraints,
		Sidecars:                  args.Sidecars,
		VPA:                       args.VPA,              // Pass VPA configuration to SimpleContainer
		Scale:                     args.Deployment.Scale, // Pass Scale configuration to SimpleContainer
		PodDisruption: lo.If(args.Deployment.DisruptionBudget != nil, args.Deployment.DisruptionBudget).Else(&k8s.DisruptionBudget{
			MinAvailable: lo.ToPtr(1),
		}),
		RollingUpdate:                 lo.If(args.Deployment.RollingUpdate != nil, toRollingUpdateArgs(args.Deployment.RollingUpdate)).Else(nil),
		SecurityContext:               toPodSecurityContextArgs(args.Deployment.SecurityContext),
		HostAliases:                   toHostAliasArgs(args.Deployment.HostAliases),
		Log:                           args.Params.Log,
		SecretVolumes:                 args.SecretVolumes,
		SecretVolumeOutputs:           args.SecretVolumeOutputs,
		ImagePullSecret:               args.ImagePullSecret,
		EphemeralSize:                 args.EphemeralSize,
		TerminationGracePeriodSeconds: args.TerminationGracePeriodSeconds,
	}, opts...)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to provision simple container for stack %q in %q", stackName, args.Input.StackParams.Environment)
	}

	// Validate HPA configuration before passing to SimpleContainer
	if args.Deployment.Scale != nil && args.Deployment.Scale.EnableHPA {
		// Get resources from the first container (assuming all containers have similar resource requirements)
		var containerResources *k8s.Resources
		if len(args.Deployment.Containers) > 0 {
			containerResources = args.Deployment.Containers[0].Resources
		}

		// Validate HPA configuration
		if err := ValidateHPAConfiguration(args.Deployment.Scale, containerResources); err != nil {
			return nil, errors.Wrapf(err, "invalid HPA configuration for deployment %s", stackName)
		}
	}

	return sc, nil
}

// buildPreStopLifecycle returns a LifecycleArgs with an exec sleep preStop hook when
// preStopSleepSeconds is set and > 0. The sleep lets the load-balancer finish draining
// connections before the container receives SIGTERM, preventing 502/521 errors during
// rolling updates.
func buildPreStopLifecycle(preStopSleepSeconds *int) *corev1.LifecycleArgs {
	if preStopSleepSeconds == nil || *preStopSleepSeconds <= 0 {
		return nil
	}
	return &corev1.LifecycleArgs{
		PreStop: &corev1.LifecycleHandlerArgs{
			Exec: &corev1.ExecActionArgs{
				Command: sdk.ToStringArray([]string{"sleep", fmt.Sprintf("%d", *preStopSleepSeconds)}),
			},
		},
	}
}

func toRollingUpdateArgs(update *k8s.RollingUpdate) *v1.RollingUpdateDeploymentArgs {
	return &v1.RollingUpdateDeploymentArgs{
		MaxUnavailable: lo.If(lo.FromPtr(update).MaxUnavailable != nil, sdk.IntPtrFromPtr(lo.FromPtr(update).MaxUnavailable)).Else(nil),
		MaxSurge:       lo.If(lo.FromPtr(update).MaxSurge != nil, sdk.IntPtrFromPtr(lo.FromPtr(update).MaxSurge)).Else(nil),
	}
}

func toProbeArgs(c *ContainerImage, probe *k8s.CloudRunProbe) *corev1.ProbeArgs {
	// Determine the port for the probe:
	// 1. Use probe's HttpGet.Port if specified
	// 2. Fall back to container's MainPort if available
	// 3. Fall back to first container port as last resort
	var probePort int
	if probe.HttpGet.Port > 0 {
		probePort = probe.HttpGet.Port
	} else if c.Container.MainPort != nil && *c.Container.MainPort > 0 {
		probePort = *c.Container.MainPort
	} else if len(c.Container.Ports) > 0 {
		probePort = c.Container.Ports[0].Port
	}

	// periodSeconds (k8s-native) wins over the legacy duration-typed interval
	periodSeconds := probe.PeriodSeconds
	if periodSeconds == nil && probe.Interval != nil {
		periodSeconds = lo.ToPtr(int(lo.FromPtr(probe.Interval).Seconds()))
	}
	probeArgs := &corev1.ProbeArgs{
		PeriodSeconds:       sdk.IntPtrFromPtr(periodSeconds),
		InitialDelaySeconds: sdk.IntPtrFromPtr(probe.InitialDelaySeconds),
		FailureThreshold:    sdk.IntPtrFromPtr(probe.FailureThreshold),
		SuccessThreshold:    sdk.IntPtrFromPtr(probe.SuccessThreshold),
		TimeoutSeconds:      sdk.IntPtrFromPtr(probe.TimeoutSeconds),
	}

	// Use HttpGet probe if path is specified, otherwise fall back to TcpSocket
	if probe.HttpGet.Path != "" {
		httpGetArgs := &corev1.HTTPGetActionArgs{
			Path: sdk.String(probe.HttpGet.Path),
			Port: sdk.Int(probePort),
		}

		// Add HTTP headers if specified
		if len(probe.HttpGet.HTTPHeaders) > 0 {
			httpHeaders := make(corev1.HTTPHeaderArray, 0, len(probe.HttpGet.HTTPHeaders))
			for _, header := range probe.HttpGet.HTTPHeaders {
				httpHeaders = append(httpHeaders, corev1.HTTPHeaderArgs{
					Name:  sdk.String(header.Name),
					Value: sdk.String(header.Value),
				})
			}
			httpGetArgs.HttpHeaders = httpHeaders
		}

		probeArgs.HttpGet = httpGetArgs
	} else {
		probeArgs.TcpSocket = corev1.TCPSocketActionArgs{
			Port: sdk.String(toPortName(probePort)),
		}
	}

	return probeArgs
}

func toPortName(p int) string {
	return fmt.Sprintf("http-%d", p)
}

func tcpSocketProbe(portName string) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		TcpSocket: corev1.TCPSocketActionArgs{
			Port: sdk.String(portName),
		},
		PeriodSeconds:       sdk.IntPtr(10),
		InitialDelaySeconds: sdk.IntPtr(5),
	}
}

// autoTCPReadinessProbe derives the default TCP readiness probe for a container
// that has no explicit (or global ingress) probe configured. UDP-only ports
// have no HTTP/TCP health surface, so no probe is attached to them.
func autoTCPReadinessProbe(container k8s.CloudRunContainer) (*corev1.ProbeArgs, error) {
	switch {
	case len(container.Ports) == 1:
		if isUDP(container.Ports[0].Protocol) {
			return nil, nil
		}
		return tcpSocketProbe(toPortName(container.Ports[0].Port)), nil
	case container.MainPort != nil:
		if isUDP(portProtocol(container, *container.MainPort)) {
			return nil, nil
		}
		return tcpSocketProbe(toPortName(*container.MainPort)), nil
	case len(container.Ports) > 1:
		return nil, errors.Errorf("container %q has multiple ports and no readiness probe specified", container.Name)
	default:
		return nil, nil
	}
}

// toPodSecurityContextArgs maps cloudExtras.securityContext onto the pod spec. An unset
// context stays nil, so stacks that do not use it render exactly as before.
func toPodSecurityContextArgs(sc *k8s.PodSecurityContext) *corev1.PodSecurityContextArgs {
	if sc == nil {
		return nil
	}
	res := &corev1.PodSecurityContextArgs{
		RunAsUser:           sdk.IntPtrFromPtr(sc.RunAsUser),
		RunAsGroup:          sdk.IntPtrFromPtr(sc.RunAsGroup),
		RunAsNonRoot:        sdk.BoolPtrFromPtr(sc.RunAsNonRoot),
		FsGroup:             sdk.IntPtrFromPtr(sc.FSGroup),
		FsGroupChangePolicy: sdk.StringPtrFromPtr(sc.FSGroupChangePolicy),
	}
	if len(sc.SupplementalGroups) > 0 {
		res.SupplementalGroups = sdk.ToIntArray(sc.SupplementalGroups)
	}
	return res
}

// toHostAliasArgs maps cloudExtras.hostAliases onto the pod spec. An empty list stays nil, so
// stacks that do not use it render exactly as before.
func toHostAliasArgs(aliases []k8s.HostAlias) corev1.HostAliasArray {
	if len(aliases) == 0 {
		return nil
	}
	res := make(corev1.HostAliasArray, 0, len(aliases))
	for _, a := range aliases {
		res = append(res, corev1.HostAliasArgs{
			Ip:        sdk.String(a.IP),
			Hostnames: sdk.ToStringArray(a.Hostnames),
		})
	}
	return res
}
