// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/types"
	"github.com/pkg/errors"
	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/caddy"
	"github.com/simple-container-com/api/pkg/clouds/compose"
)

type DeploymentConfig struct {
	StackConfig       *api.StackConfigCompose  `json:"stackConfig" yaml:"stackConfig"`
	Containers        []CloudRunContainer      `json:"containers" yaml:"containers"`
	IngressContainer  *CloudRunContainer       `json:"ingressContainer" yaml:"ingressContainer"`
	Scale             *Scale                   `json:"scale" yaml:"scale"`
	Headers           *Headers                 `json:"headers" yaml:"headers"`
	TextVolumes       []SimpleTextVolume       `json:"textVolumes" yaml:"textVolumes"`
	DisruptionBudget  *DisruptionBudget        `json:"disruptionBudget" yaml:"disruptionBudget"`
	RollingUpdate     *RollingUpdate           `json:"rollingUpdate" yaml:"rollingUpdate"`
	NodeSelector      map[string]string        `json:"nodeSelector" yaml:"nodeSelector"`
	Affinity          *AffinityRules           `json:"affinity" yaml:"affinity"`
	Tolerations       []Toleration             `json:"tolerations" yaml:"tolerations"`
	VPA               *VPAConfig               `json:"vpa" yaml:"vpa"`                                     // Vertical Pod Autoscaler configuration
	ReadinessProbe    *CloudRunProbe           `json:"readinessProbe" yaml:"readinessProbe"`               // Global readiness probe configuration
	LivenessProbe     *CloudRunProbe           `json:"livenessProbe" yaml:"livenessProbe"`                 // Global liveness probe configuration
	StartupProbe      *CloudRunProbe           `json:"startupProbe" yaml:"startupProbe"`                   // Global startup probe configuration
	EphemeralVolumes  []GenericEphemeralVolume `json:"ephemeralVolumes" yaml:"ephemeralVolumes"`           // Generic ephemeral volumes for large temp storage
	PriorityClassName *string                  `json:"priorityClassName" yaml:"priorityClassName"`         // Kubernetes PriorityClass for pod scheduling and preemption
	ServiceType       *string                  `json:"serviceType,omitempty" yaml:"serviceType,omitempty"` // Kubernetes Service type for the service (default: ClusterIP; LoadBalancer to expose UDP/non-HTTP ports directly)
	// ExternalTrafficPolicy for the service's LoadBalancer (default: Cluster). "Local" preserves
	// the LB IP and client source IP on the return path — required for WebRTC media behind the LB
	// (Cluster SNATs to a node IP, which clients reject: dtls timeout).
	ExternalTrafficPolicy *string `json:"externalTrafficPolicy,omitempty" yaml:"externalTrafficPolicy,omitempty"`

	TopologySpreadConstraints []TopologySpreadConstraint `json:"topologySpreadConstraints" yaml:"topologySpreadConstraints"`

	// SecurityContext is the pod-level securityContext from cloudExtras (fsGroup etc.).
	SecurityContext *PodSecurityContext `json:"securityContext,omitempty" yaml:"securityContext,omitempty"`

	// HostAliases are extra /etc/hosts entries for the pod, from cloudExtras.
	HostAliases []HostAlias `json:"hostAliases,omitempty" yaml:"hostAliases,omitempty"`

	// ServiceAccount, when set, makes SC create a ServiceAccount for the workload
	// (with a ClusterRole holding Rules and a ClusterRoleBinding) and run the pods
	// as it. Creating cluster-scoped RBAC needs a cluster-admin deployer.
	ServiceAccount *ServiceAccountConfig `json:"serviceAccount,omitempty" yaml:"serviceAccount,omitempty"`
}

// ServiceAccountConfig is the RBAC a workload asks SC to create for itself.
type ServiceAccountConfig struct {
	Rules []ServiceAccountRule `json:"rules" yaml:"rules"`
}

// ServiceAccountRule is one RBAC PolicyRule.
type ServiceAccountRule struct {
	APIGroups []string `json:"apiGroups" yaml:"apiGroups"`
	Resources []string `json:"resources" yaml:"resources"`
	Verbs     []string `json:"verbs" yaml:"verbs"`
}

type CaddyConfig struct {
	Enable           *bool      `json:"enable,omitempty" yaml:"enable,omitempty"`
	Caddyfile        *string    `json:"caddyfile,omitempty" yaml:"caddyfile,omitempty"`             // TODO: support overwriting
	CaddyfilePrefix  *string    `json:"caddyfilePrefix,omitempty" yaml:"caddyfilePrefix,omitempty"` // custom content to inject at the top of Caddyfile (e.g., storage configuration)
	Namespace        *string    `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Image            *string    `json:"image,omitempty" yaml:"image,omitempty"`
	Replicas         *int       `json:"replicas,omitempty" yaml:"replicas,omitempty"`
	Resources        *Resources `json:"resources,omitempty" yaml:"resources,omitempty"`               // CPU and memory limits/requests for Caddy container
	VPA              *VPAConfig `json:"vpa,omitempty" yaml:"vpa,omitempty"`                           // Vertical Pod Autoscaler configuration for Caddy
	TrustedProxies   []string   `json:"trustedProxies,omitempty" yaml:"trustedProxies,omitempty"`     // CIDR ranges trusted as reverse proxies (preserves X-Forwarded-For from these sources)
	UsePrefixes      bool       `json:"usePrefixes,omitempty" yaml:"usePrefixes,omitempty"`           // whether to use prefixes instead of domains (default: false)
	ServiceType      *string    `json:"serviceType,omitempty" yaml:"serviceType,omitempty"`           // whether to use custom service type instead of LoadBalancer (default: LoadBalancer)
	ProvisionIngress bool       `json:"provisionIngress,omitempty" yaml:"provisionIngress,omitempty"` // whether to provision ingress for caddy (default: false)
	// TlsConfig carries `clientTls` / `originTls` and the deprecated `useSSL`.
	// Inline, so the resource's yaml shape is unchanged and `cfg.UseSSL` keeps
	// compiling through field promotion.
	TlsConfig `json:",inline" yaml:",inline"`
	// TrustedProxiesStrict makes Caddy read X-Forwarded-For from the right and take the first
	// address that is not a trusted proxy. Without it Caddy takes the LEFTMOST value, which a
	// visitor can set when the request arrives through a trusted proxy (a CDN appends the real
	// address instead of replacing the header). Requires trustedProxies.
	TrustedProxiesStrict bool `json:"trustedProxiesStrict,omitempty" yaml:"trustedProxiesStrict,omitempty"`
	// Deployment name override for existing Caddy deployments (used when adopting clusters)
	DeploymentName *string `json:"deploymentName,omitempty" yaml:"deploymentName,omitempty"` // override deployment name when adopting existing Caddy
	// TerminationGracePeriodSeconds overrides the pod-level terminationGracePeriodSeconds for Caddy.
	// Should be greater than preStopSleepSeconds. Default: Kubernetes default (30s).
	TerminationGracePeriodSeconds *int `json:"terminationGracePeriodSeconds,omitempty" yaml:"terminationGracePeriodSeconds,omitempty"`
	// PreStopSleepSeconds inserts a preStop exec sleep before SIGTERM is sent to Caddy.
	// Allows load-balancer endpoint propagation and in-flight connection drain before shutdown.
	// Prevents Cloudflare 521 errors during rolling updates. Default: 0 (disabled).
	PreStopSleepSeconds *int `json:"preStopSleepSeconds,omitempty" yaml:"preStopSleepSeconds,omitempty"`
	// ExternalTrafficPolicy controls how traffic is routed to the Caddy LoadBalancer Service.
	// "Local" preserves the client source IP (required for correct X-Forwarded-For from Cloudflare).
	// "Cluster" (default) SNATs source IP to a node IP, losing the direct client IP.
	ExternalTrafficPolicy *string `json:"externalTrafficPolicy,omitempty" yaml:"externalTrafficPolicy,omitempty"`
	// HSTSValue overrides the Strict-Transport-Security value emitted by
	// the embedded `(hsts)` snippet. Applies to every site this Caddy
	// aggregator serves; there is no per-stack override. Unset or empty
	// uses the snippet's default (`max-age=31536000; includeSubDomains; preload`).
	HSTSValue *string `json:"hstsValue,omitempty" yaml:"hstsValue,omitempty"`
	// PodAnnotations are added to the Caddy pod template only (not the Deployment,
	// Service or Namespace). e.g. cluster-autoscaler.kubernetes.io/safe-to-evict: "false"
	// keeps GKE Autopilot scale-down from evicting the ingress pod. Keys under
	// simple-container.com/ and pulumi.com/ are reserved and rejected.
	PodAnnotations map[string]string `json:"podAnnotations,omitempty" yaml:"podAnnotations,omitempty"`
	// TopologySpreadConstraints spread Caddy replicas, e.g. across nodes with
	// topologyKey kubernetes.io/hostname. Without it the scheduler may put every
	// replica on one node. labelSelector defaults to the Caddy pod labels.
	TopologySpreadConstraints []TopologySpreadConstraint `json:"topologySpreadConstraints,omitempty" yaml:"topologySpreadConstraints,omitempty"`
	// NodeSelector constrains Caddy pods to matching nodes, e.g.
	// cloud.google.com/gke-spot: "true" to run a non-production ingress on Spot.
	// Caddy is the one ingress for every child stack, and a PDB does not stop
	// preemption: one reclaim can take all replicas and cut the preStop drain
	// short. GKE Autopilot adds the Spot toleration itself; there is no
	// tolerations field, so a tainted Standard node pool will not schedule.
	NodeSelector map[string]string `json:"nodeSelector,omitempty" yaml:"nodeSelector,omitempty"`
	// AcmeStorage is an S3-compatible bucket holding this edge's certificates and ACME
	// challenge state, shared by every replica.
	//
	// WITHOUT IT, `replicas` ABOVE 1 IS NOT AN HA EDGE. Each replica keeps its
	// certificates on its own emptyDir, so N replicas are N independent ACME clients
	// issuing N certificates for the same names — against Let's Encrypt's 5-per-week
	// duplicate-certificate limit, which is reached by the third rolling update of a
	// 2-replica edge and then locks the whole edge out of issuance for a week. The
	// failure presents as a TLS handshake that never completes on a fraction of
	// requests, from pods that are Ready by every signal k8s has.
	//
	// The one place this is already solved is GKE, whose cluster resource provisions a
	// GCS bucket and renders its own `storage gcs` block into `caddyfilePrefix`. Setting
	// both is refused rather than silently ignored: two `storage` directives in one
	// global options block is a config-load failure, and whichever SC dropped would be
	// the one the operator was looking at.
	//
	// The three credentials reach the pod as a Secret, never as part of the rendered
	// Caddyfile — which is world-readable in the container and echoed by `caddy adapt`.
	AcmeStorage *caddy.AcmeStorage `json:"acmeStorage,omitempty" yaml:"acmeStorage,omitempty"`
}

// AcmeStorageEnabled reports whether this edge has a shared certificate store.
func (c *CaddyConfig) AcmeStorageEnabled() bool {
	return c != nil && c.AcmeStorage.Enabled()
}

type DisruptionBudget struct {
	MaxUnavailable *int `json:"maxUnavailable" yaml:"maxUnavailable"`
	MinAvailable   *int `json:"minAvailable" yaml:"minAvailable"`
}

type RollingUpdate struct {
	MaxSurge       *int `json:"maxSurge" yaml:"maxSurge"`
	MaxUnavailable *int `json:"maxUnavailable" yaml:"maxUnavailable"`
}

// Toleration represents a Kubernetes toleration for pod scheduling
type Toleration struct {
	Key      string `json:"key" yaml:"key"`
	Operator string `json:"operator,omitempty" yaml:"operator,omitempty"` // Equal or Exists
	Value    string `json:"value,omitempty" yaml:"value,omitempty"`
	Effect   string `json:"effect,omitempty" yaml:"effect,omitempty"` // NoSchedule, PreferNoSchedule, NoExecute
}

type Headers = map[string]string

type Resources struct {
	Limits    map[string]string `json:"limits" yaml:"limits"`
	Requests  map[string]string `json:"requests" yaml:"requests"`
	Ephemeral string            `json:"ephemeral" yaml:"ephemeral"`
}

type SimpleTextVolume struct {
	api.TextVolume `json:",inline" yaml:",inline"`
}

type PersistentVolume struct {
	Name             string   `json:"name" yaml:"name"`
	MountPath        string   `json:"mountPath" yaml:"mountPath"`
	Storage          string   `json:"storage" yaml:"storage"`
	AccessModes      []string `json:"accessModes" yaml:"accessModes"`
	StorageClassName *string  `json:"storageClassName" yaml:"storageClassName"`
}

// GenericEphemeralVolume defines a generic ephemeral volume configuration
// These volumes use Kubernetes generic ephemeral volumes feature, which creates
// a PersistentVolumeClaim for each pod and deletes it when the pod is deleted.
// This is useful for applications requiring large temporary storage (>10GB) on
// GKE Autopilot, which has a 10GB limit on regular ephemeral storage.
type GenericEphemeralVolume struct {
	Name             string  `json:"name" yaml:"name"`
	MountPath        string  `json:"mountPath" yaml:"mountPath"`
	Size             string  `json:"size" yaml:"size"`
	StorageClassName *string `json:"storageClassName" yaml:"storageClassName"` // Optional, defaults to cluster default
}

type Scale struct {
	Replicas int `json:"replicas" yaml:"replicas"`

	// HPA Configuration
	EnableHPA    bool `json:"enableHPA" yaml:"enableHPA"`
	MinReplicas  int  `json:"minReplicas,omitempty" yaml:"minReplicas,omitempty"`
	MaxReplicas  int  `json:"maxReplicas,omitempty" yaml:"maxReplicas,omitempty"`
	CPUTarget    *int `json:"cpuTarget,omitempty" yaml:"cpuTarget,omitempty"`       // CPU utilization percentage (e.g., 70)
	MemoryTarget *int `json:"memoryTarget,omitempty" yaml:"memoryTarget,omitempty"` // Memory utilization percentage (e.g., 80)
}

type CloudRunProbe struct {
	HttpGet             ProbeHttpGet   `json:"httpGet" yaml:"httpGet"`
	Interval            *time.Duration `json:"interval" yaml:"interval"`
	InitialDelaySeconds *int           `json:"initialDelaySeconds" yaml:"initialDelaySeconds"`
	IntervaSeconds      *int           `json:"intervaSeconds" yaml:"intervaSeconds"` // Deprecated: misspelled and never consumed; use periodSeconds
	PeriodSeconds       *int           `json:"periodSeconds" yaml:"periodSeconds"`   // k8s-native spelling; takes precedence over Interval
	FailureThreshold    *int           `json:"failureThreshold" yaml:"failureThreshold"`
	SuccessThreshold    *int           `json:"successThreshold" yaml:"successThreshold"`
	TimeoutSeconds      *int           `json:"timeoutSeconds" yaml:"timeoutSeconds"`
}

// HTTPHeader represents an HTTP header name-value pair for health probe requests.
// This allows customizing HTTP headers sent in readiness, liveness, and startup probes.
//
// Example:
//
//	HTTPHeader{
//		Name:  "Authorization",
//		Value: "Bearer token123",
//	}
//
// Kubernetes Reference: https://kubernetes.io/docs/tasks/configure-pod-container/configure-liveness-readiness-startup-probes/
type HTTPHeader struct {
	// Name is the header field name (case-insensitive per HTTP spec)
	Name string `json:"name" yaml:"name"`
	// Value is the header field value
	Value string `json:"value" yaml:"value"`
}

type ProbeHttpGet struct {
	Path        string       `json:"path" yaml:"path"`
	Port        int          `json:"port" yaml:"port"`
	HTTPHeaders []HTTPHeader `json:"httpHeaders,omitempty" yaml:"httpHeaders,omitempty"`
}

// ContainerPort is a single exposed container port together with its L4
// protocol. Protocol is the Kubernetes protocol name ("TCP" or "UDP"); an empty
// value means the Kubernetes default (TCP) and is emitted as no protocol at all,
// so ports without an explicit protocol stay byte-for-byte identical to before
// protocol support was added.
type ContainerPort struct {
	Port     int    `json:"port" yaml:"port"`
	Protocol string `json:"protocol,omitempty" yaml:"protocol,omitempty"`
}

// ContainerPorts builds ContainerPort entries with the default (TCP) protocol.
func ContainerPorts(ports ...int) []ContainerPort {
	return lo.Map(ports, func(p int, _ int) ContainerPort {
		return ContainerPort{Port: p}
	})
}

type CloudRunContainer struct {
	Name            string             `json:"name" yaml:"name"`
	Command         []string           `json:"command" yaml:"command"`
	Args            []string           `json:"args" yaml:"args"`
	Image           api.ContainerImage `json:"image" yaml:"image"`
	Env             map[string]string  `json:"env" yaml:"env"`
	Secrets         map[string]string  `json:"secrets" yaml:"secrets"`
	Ports           []ContainerPort    `json:"ports" yaml:"ports"`
	MainPort        *int               `json:"mainPort" yaml:"mainPort"`
	ReadinessProbe  *CloudRunProbe     `json:"readinessProbe" yaml:"readinessProbe"`
	LivenessProbe   *CloudRunProbe     `json:"livenessProbe" yaml:"livenessProbe"`
	StartupProbe    *CloudRunProbe     `json:"startupProbe" yaml:"startupProbe"`
	ComposeDir      string             `json:"composeDir" yaml:"composeDir"`
	Resources       *Resources         `json:"resources" yaml:"resources"`
	Volumes         []PersistentVolume `json:"volumes" yaml:"volumes"`
	ImagePullPolicy *string            `json:"imagePullPolicy" yaml:"imagePullPolicy"`

	Warnings []string `json:"warnings" yaml:"warnings"` // non-critical errors happened during conversion (should be reported later)
}

type CloudRunScale struct {
	Min int `json:"min" yaml:"min"`
	Max int `json:"max" yaml:"max"`
}

func ToSimpleTextVolumes(cfg *api.StackConfigCompose) []SimpleTextVolume {
	return lo.Map(lo.FromPtr(cfg.TextVolumes), func(v api.TextVolume, _ int) SimpleTextVolume {
		return SimpleTextVolume{
			TextVolume: v,
		}
	})
}

func ToResources(cfg *api.StackConfigCompose, svc types.ServiceConfig) (*Resources, error) {
	// Get limits
	cpuLimitInt, err := toCpuLimit(cfg, svc)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert CPU limits")
	}
	memLimitInBytesInt, err := toMemoryLimit(cfg, svc)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert memory limits")
	}

	// Get requests (with fallback to limits if not specified)
	cpuRequestInt, err := toCpuRequest(cfg, svc, cpuLimitInt)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert CPU requests")
	}
	memRequestInBytesInt, err := toMemoryRequest(cfg, svc, memLimitInBytesInt)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert memory requests")
	}

	return &Resources{
		Limits: map[string]string{
			"memory": bytesSizeToHuman(memLimitInBytesInt), // must be in MB
			"cpu":    fmt.Sprintf("%dm", cpuLimitInt),
		},
		Requests: map[string]string{
			"memory": bytesSizeToHuman(memRequestInBytesInt), // must be in MB
			"cpu":    fmt.Sprintf("%dm", cpuRequestInt),
		},
	}, nil
}

// toCpuLimit extracts CPU limits from configuration
func toCpuLimit(cfg *api.StackConfigCompose, svc types.ServiceConfig) (int64, error) {
	// Priority 1: Explicit limits in size configuration
	if len(cfg.Runs) == 1 && cfg.Size != nil && cfg.Size.Limits != nil && cfg.Size.Limits.Cpu != "" {
		if v, err := strconv.Atoi(cfg.Size.Limits.Cpu); err != nil {
			return 0, errors.Wrapf(err, "failed to parse cpu limit specified for stack: %q", cfg.Size.Limits.Cpu)
		} else {
			return int64(v), nil
		}
	}

	// Priority 2: Legacy size.cpu field (used as limit)
	if len(cfg.Runs) == 1 && cfg.Size != nil && cfg.Size.Cpu != "" {
		if v, err := strconv.Atoi(cfg.Size.Cpu); err != nil {
			return 0, errors.Wrapf(err, "failed to parse cpu value specified for stack: %q", cfg.Size.Cpu)
		} else {
			return int64(v), nil
		}
	}

	// Priority 3: Docker compose deploy resources
	if svc.Deploy != nil && svc.Deploy.Resources.Limits != nil {
		if f, err := strconv.ParseFloat(svc.Deploy.Resources.Limits.NanoCPUs, 32); err != nil {
			return 0, errors.Wrapf(err, "failed to parse cpu limit: %q for service %q", svc.Deploy.Resources.Limits.NanoCPUs, svc.Name)
		} else {
			return int64(1024.0 * f), nil
		}
	}

	// Default CPU limit
	return 256, nil
}

// toCpuRequest extracts CPU requests from configuration, with fallback to limits
func toCpuRequest(cfg *api.StackConfigCompose, svc types.ServiceConfig, cpuLimit int64) (int64, error) {
	// Priority 1: Explicit requests in size configuration
	if len(cfg.Runs) == 1 && cfg.Size != nil && cfg.Size.Requests != nil && cfg.Size.Requests.Cpu != "" {
		if v, err := strconv.Atoi(cfg.Size.Requests.Cpu); err != nil {
			return 0, errors.Wrapf(err, "failed to parse cpu request specified for stack: %q", cfg.Size.Requests.Cpu)
		} else {
			return int64(v), nil
		}
	}

	// Priority 2: Docker compose deploy resources
	if svc.Deploy != nil && svc.Deploy.Resources.Reservations != nil {
		if f, err := strconv.ParseFloat(svc.Deploy.Resources.Reservations.NanoCPUs, 32); err != nil {
			return 0, errors.Wrapf(err, "failed to parse cpu request: %q for service %q", svc.Deploy.Resources.Reservations.NanoCPUs, svc.Name)
		} else {
			return int64(1024.0 * f), nil
		}
	}

	// Fallback: Use 50% of limit as request (Kubernetes best practice)
	return cpuLimit / 2, nil
}

// toMemoryLimit extracts memory limits from configuration
func toMemoryLimit(cfg *api.StackConfigCompose, svc types.ServiceConfig) (int64, error) {
	// Priority 1: Explicit limits in size configuration
	if len(cfg.Runs) == 1 && cfg.Size != nil && cfg.Size.Limits != nil && cfg.Size.Limits.Memory != "" {
		if v, err := strconv.Atoi(cfg.Size.Limits.Memory); err != nil {
			return 0, errors.Wrapf(err, "failed to parse memory limit specified for stack: %q", cfg.Size.Limits.Memory)
		} else {
			return int64(v) * 1024 * 1024, nil // Convert MB to bytes
		}
	}

	// Priority 2: Legacy size.memory field (used as limit)
	if len(cfg.Runs) == 1 && cfg.Size != nil && cfg.Size.Memory != "" {
		if v, err := strconv.Atoi(cfg.Size.Memory); err != nil {
			return 0, errors.Wrapf(err, "failed to parse memory value specified for stack: %q", cfg.Size.Memory)
		} else {
			return int64(v) * 1024 * 1024, nil // Convert MB to bytes (consistent with ECS Fargate)
		}
	}

	// Priority 3: Docker compose deploy resources
	if svc.Deploy != nil && svc.Deploy.Resources.Limits != nil {
		return int64(svc.Deploy.Resources.Limits.MemoryBytes), nil
	}

	// Default memory limit (512MB in bytes)
	return 512 * 1024 * 1024, nil
}

// toMemoryRequest extracts memory requests from configuration, with fallback to limits
func toMemoryRequest(cfg *api.StackConfigCompose, svc types.ServiceConfig, memoryLimit int64) (int64, error) {
	// Priority 1: Explicit requests in size configuration
	if len(cfg.Runs) == 1 && cfg.Size != nil && cfg.Size.Requests != nil && cfg.Size.Requests.Memory != "" {
		if v, err := strconv.Atoi(cfg.Size.Requests.Memory); err != nil {
			return 0, errors.Wrapf(err, "failed to parse memory request specified for stack: %q", cfg.Size.Requests.Memory)
		} else {
			return int64(v) * 1024 * 1024, nil // Convert MB to bytes
		}
	}

	// Priority 2: Docker compose deploy resources
	if svc.Deploy != nil && svc.Deploy.Resources.Reservations != nil {
		return int64(svc.Deploy.Resources.Reservations.MemoryBytes), nil
	}

	// Fallback: Use 50% of limit as request (Kubernetes best practice)
	return memoryLimit / 2, nil
}

func ToHeaders(headers *api.Headers) Headers {
	if headers == nil {
		return nil
	}
	return lo.Assign(*headers)
}

func ToScale(stack *api.StackConfigCompose) *Scale {
	if stack == nil || stack.Scale == nil {
		return nil
	}

	scaleConfig := stack.Scale

	// Detect if autoscaling should be enabled
	// HPA is enabled when: min != max AND policy is defined with CPU or Memory targets
	shouldAutoscale := scaleConfig.Min != scaleConfig.Max &&
		scaleConfig.Policy != nil &&
		(scaleConfig.Policy.Cpu != nil || scaleConfig.Policy.Memory != nil)

	scale := &Scale{
		Replicas:    scaleConfig.Min, // Use min as base replica count
		EnableHPA:   shouldAutoscale,
		MinReplicas: scaleConfig.Min,
		MaxReplicas: scaleConfig.Max,
	}

	// Set CPU target if configured
	if scaleConfig.Policy != nil && scaleConfig.Policy.Cpu != nil {
		scale.CPUTarget = &scaleConfig.Policy.Cpu.Max
	}

	// Set Memory target if configured
	if scaleConfig.Policy != nil && scaleConfig.Policy.Memory != nil {
		scale.MemoryTarget = &scaleConfig.Policy.Memory.Max
	}

	return scale
}

func ToPersistentVolumes(svc types.ServiceConfig, cfg compose.Config) []PersistentVolume {
	var volumes []PersistentVolume
	for _, v := range svc.Volumes {
		pv := PersistentVolume{
			Name:      v.Source,
			MountPath: v.Target,
		}
		if v.Tmpfs != nil {
			pv.Storage = bytesSizeToHuman(int64(v.Tmpfs.Size))
		}
		if volCfg, ok := cfg.Project.Volumes[v.Source]; ok {
			if size, ok := volCfg.Labels[api.ComposeLabelVolumeSize]; ok {
				pv.Storage = size
			}
			if accessModes, ok := volCfg.Labels[api.ComposeLabelVolumeAccessModes]; ok {
				pv.AccessModes = strings.Split(accessModes, ",")
			}
			if storageClass, ok := volCfg.Labels[api.ComposeLabelVolumeStorageClass]; ok {
				pv.StorageClassName = lo.ToPtr(storageClass)
			}
		}
		volumes = append(volumes, pv)
	}
	return volumes
}

func bytesSizeToHuman(size int64) string {
	if size == 0 {
		return "0"
	}

	units := []string{"", "Ki", "Mi", "Gi", "Ti"}
	i := math.Floor(math.Log(float64(size)) / math.Log(1024))

	// Ensure index doesn't exceed available units array bounds
	maxIndex := len(units) - 1
	if int(i) > maxIndex {
		i = float64(maxIndex)
	}

	humanSize := float64(size) / math.Pow(1024, i)

	return fmt.Sprintf("%d%s", int64(humanSize), units[int(i)])
}

func ConvertComposeToContainers(composeCfg compose.Config, stackCfg *api.StackConfigCompose) ([]CloudRunContainer, error) {
	if composeCfg.Project == nil {
		return nil, errors.Errorf("compose config is nil")
	}

	services := lo.Associate(composeCfg.Project.Services, func(svc types.ServiceConfig) (string, types.ServiceConfig) {
		return svc.Name, svc
	})

	var containers []CloudRunContainer

	for _, svcName := range stackCfg.Runs {
		svc := services[svcName]

		if svc.Name == "" {
			return nil, errors.Errorf("service %s not found in docker-compose config", svcName)
		}

		context := ""
		dockerFile := ""
		buildArgs := make(map[string]string)
		if svc.Build != nil {
			context = svc.Build.Context
			dockerFile = svc.Build.Dockerfile
			// Apply docker-compose defaults: when context is set but dockerfile is empty, default to "Dockerfile"
			if context != "" && dockerFile == "" {
				dockerFile = "Dockerfile"
			}
			buildArgs = lo.MapValues(svc.Build.Args, func(value *string, _ string) string {
				return lo.FromPtr(value)
			})
		}

		resources, err := ToResources(stackCfg, svc)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to convert stack compose resources for service %s", svcName)
		}

		container := CloudRunContainer{
			Name:    svcName,
			Command: svc.Entrypoint,
			Args:    svc.Command,
			Image: api.ContainerImage{
				// A service that only declares `image:` is deployed from that
				// reference — the Kubernetes path used to drop it and substitute the
				// SERVICE NAME as the image (see the no-build branch of
				// pulumi/kubernetes/images_build.go), which resolves only when the two
				// happen to coincide and silently deploys a nonexistent image when they
				// don't: `mongodb: {image: mongo:7}` became image `mongodb`. The ECS
				// converter has always carried it (aws/ecs_fargate.go:278), so k8s was
				// the outlier. Live-caught on the first k3s smoke, 2026-10-18, where a
				// `image: nginx:1.27-alpine` service tried to pull `api`.
				Name:       svc.Image,
				Context:    context,
				Platform:   api.ImagePlatformLinuxAmd64,
				Dockerfile: dockerFile,
				Build: &api.ContainerImageBuild{
					Args: buildArgs,
				},
			},
			ComposeDir:      composeCfg.Project.WorkingDir,
			Env:             toRunEnv(svc.Environment),
			Secrets:         toRunSecrets(svc.Environment),
			Ports:           toRunPorts(svc.Ports),
			ReadinessProbe:  toReadinessProbe(svc.HealthCheck),
			StartupProbe:    toStartupProbe(svc.HealthCheck),
			Resources:       resources,
			Volumes:         ToPersistentVolumes(svc, composeCfg),
			ImagePullPolicy: stackCfg.ImagePullPolicy,
		}
		if container.MainPort == nil && len(container.Ports) > 1 {
			container.Warnings = append(container.Warnings, fmt.Sprintf("container %q has multiple ports and no main port specified", container.Name))
		} else if len(container.Ports) > 0 {
			container.MainPort = lo.ToPtr(container.Ports[0].Port)
		}
		containers = append(containers, container)
	}
	return containers, nil
}

func FindIngressContainer(composeCfg compose.Config, contaniers []CloudRunContainer) (*CloudRunContainer, error) {
	iContainers := lo.Filter(composeCfg.Project.Services, func(s types.ServiceConfig, _ int) bool {
		v, hasLabel := s.Labels[api.ComposeLabelIngressContainer]
		return hasLabel && v == "true"
	})
	if len(iContainers) > 1 {
		return nil, errors.Errorf("must have exactly 1 ingress container, but found (%v) in compose files %q,"+
			"did you forget to add label %q to the main container?",
			lo.Map(iContainers, func(item types.ServiceConfig, _ int) string {
				return item.Name
			}), composeCfg.Project.ComposeFiles, api.ComposeLabelIngressContainer)
	}
	iContainer, found := lo.Find(contaniers, func(item CloudRunContainer) bool {
		return len(iContainers) > 0 && item.Name == iContainers[0].Name
	})
	if !found && len(contaniers) == 1 && len(contaniers[0].Ports) == 1 {
		iContainer = contaniers[0]
		iContainer.MainPort = lo.ToPtr(iContainer.Ports[0].Port)
		found = true
	}
	if !found {
		return nil, nil
	}
	if len(iContainers) == 1 {
		if portLabel, ok := iContainers[0].Labels[api.ComposeLabelIngressPort]; ok {
			if mainPort, err := strconv.Atoi(portLabel); err != nil {
				iContainer.Warnings = append(iContainer.Warnings, fmt.Sprintf("%q label is specified for container, but failed to convert to int: %v", api.ComposeLabelIngressPort, err.Error()))
			} else {
				iContainer.MainPort = lo.ToPtr(mainPort)
			}
		}
	}
	if iContainer.MainPort == nil && len(iContainer.Ports) == 1 {
		iContainer.MainPort = lo.ToPtr(iContainer.Ports[0].Port)
	}
	return &iContainer, nil
}

func toRunPorts(ports []types.ServicePortConfig) []ContainerPort {
	return lo.Map(ports, func(p types.ServicePortConfig, _ int) ContainerPort {
		return ContainerPort{
			Port:     int(p.Target),
			Protocol: normalizeComposeProtocol(p.Protocol),
		}
	})
}

// normalizeComposeProtocol maps a docker-compose port protocol ("tcp"/"udp"/"")
// to the Kubernetes protocol stored on ContainerPort. TCP (the default) is
// stored as an empty string so downstream resources omit the protocol field and
// remain byte-for-byte identical to specs generated before UDP support.
func normalizeComposeProtocol(proto string) string {
	if strings.EqualFold(proto, "udp") {
		return "UDP"
	}
	return ""
}

func toStartupProbe(check *types.HealthCheckConfig) *CloudRunProbe {
	if check == nil {
		return nil
	}
	return &CloudRunProbe{
		Interval:            lo.If(check.Interval != nil, lo.ToPtr(time.Duration(lo.FromPtr(check.Interval)))).Else(nil),
		InitialDelaySeconds: lo.If(check.StartInterval != nil, lo.ToPtr(int(time.Duration(lo.FromPtr(check.StartPeriod)).Seconds()))).Else(nil),
		FailureThreshold:    lo.If(check.Retries != nil, lo.ToPtr(int(lo.FromPtr(check.Retries)))).Else(nil),
		TimeoutSeconds:      lo.If(check.Timeout != nil, lo.ToPtr(int(time.Duration(lo.FromPtr(check.Timeout)).Seconds()))).Else(nil),
	}
}

func toReadinessProbe(check *types.HealthCheckConfig) *CloudRunProbe {
	if check == nil {
		return nil
	}
	return &CloudRunProbe{
		Interval:            lo.If(check.Interval != nil, lo.ToPtr(time.Duration(lo.FromPtr(check.Interval)))).Else(nil),
		InitialDelaySeconds: lo.If(check.StartInterval != nil, lo.ToPtr(int(time.Duration(lo.FromPtr(check.StartPeriod)).Seconds()))).Else(nil),
		FailureThreshold:    lo.If(check.Retries != nil, lo.ToPtr(int(lo.FromPtr(check.Retries)))).Else(nil),
		TimeoutSeconds:      lo.If(check.Timeout != nil, lo.ToPtr(int(time.Duration(lo.FromPtr(check.Timeout)).Seconds()))).Else(nil),
	}
}

func toRunSecrets(environment types.MappingWithEquals) map[string]string {
	// TODO: implement secrets with ${secret:blah}
	return map[string]string{}
}

func toRunEnv(environment types.MappingWithEquals) map[string]string {
	res := make(map[string]string)
	for env, envVal := range environment {
		if envVal != nil {
			res[env] = *envVal
		}
	}
	return res
}
