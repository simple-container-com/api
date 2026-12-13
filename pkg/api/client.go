// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"context"
	"encoding/json"

	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/clouds/compose"
)

const (
	ClientSchemaVersion = "1.0"

	ClientTypeCloudCompose = "cloud-compose"
	ClientTypeStatic       = "static"
	ClientTypeSingleImage  = "single-image"
)

// ClientDescriptor describes the client schema
type ClientDescriptor struct {
	SchemaVersion string                           `json:"schemaVersion" yaml:"schemaVersion"`
	Defaults      map[string]interface{}           `json:"defaults,omitempty" yaml:"defaults,omitempty"` // Maximum flexibility - supports any user-defined YAML anchors, templates, and configuration
	Stacks        map[string]StackClientDescriptor `json:"stacks" yaml:"stacks"`
	Security      *SecurityDescriptor              `json:"security,omitempty" yaml:"security,omitempty"` // Container security configuration
	ImageBuild    *ImageBuildDescriptor            `json:"imageBuild,omitempty" yaml:"imageBuild,omitempty"`

	// Additional flexible root-level properties for future extensibility
	// Any other user-defined root-level sections will be preserved via our text manipulation approach
}

// PluginClientConfig is the part of the client descriptor that crosses the
// plugin bus with a template's Provision request: what docker.BuildAndPushImage
// reads off stack.Client. A plugin cannot rebuild it, because it builds its
// api.Stack from the request header alone.
type PluginClientConfig struct {
	Security   *SecurityDescriptor   `json:"security,omitempty"`
	ImageBuild *ImageBuildDescriptor `json:"imageBuild,omitempty"`

	// SigningPassword carries Security.Signing.Password, which is json:"-" on
	// the descriptor so a config dump never prints it. A template needs it to
	// sign with a private key.
	SigningPassword string `json:"signingPassword,omitempty"`
}

// PluginClientConfigJSON serialises the client-level configuration a plugin's
// template needs, or nil when the descriptor sets none of it.
func (c *ClientDescriptor) PluginClientConfigJSON() ([]byte, error) {
	if c == nil || (c.Security == nil && c.ImageBuild == nil) {
		return nil, nil
	}
	cfg := PluginClientConfig{Security: c.Security, ImageBuild: c.ImageBuild}
	if c.Security != nil && c.Security.Signing != nil {
		cfg.SigningPassword = c.Security.Signing.Password
	}
	return json.Marshal(cfg)
}

// ClientDescriptorFromPluginConfig rebuilds the client descriptor a plugin's
// template reads from the JSON PluginClientConfigJSON wrote. Empty input is the
// zero descriptor: an older core sends none, and a plugin must run as it did.
func ClientDescriptorFromPluginConfig(raw []byte) (ClientDescriptor, error) {
	var cfg PluginClientConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return ClientDescriptor{}, err
		}
	}
	if cfg.SigningPassword != "" && cfg.Security != nil && cfg.Security.Signing != nil {
		cfg.Security.Signing.Password = cfg.SigningPassword
	}
	return ClientDescriptor{Security: cfg.Security, ImageBuild: cfg.ImageBuild}, nil
}

// HasDefaults checks if the client configuration has a defaults section
func (c *ClientDescriptor) HasDefaults() bool {
	return len(c.Defaults) > 0
}

// ReuseExistingCommitTagEnabled reports whether tag reuse is configured.
func (c *ClientDescriptor) ReuseExistingCommitTagEnabled() bool {
	return c != nil && c.ImageBuild != nil && c.ImageBuild.ReuseExistingCommitTag
}

// GetDefaultsSection returns the defaults section as a map for flexible access
// This allows users to define any YAML anchors and templates they need
func (c *ClientDescriptor) GetDefaultsSection() map[string]interface{} {
	if c.Defaults == nil {
		return make(map[string]interface{})
	}
	return c.Defaults
}

// SetDefaultsSection sets the entire defaults section (used for programmatic configuration)
func (c *ClientDescriptor) SetDefaultsSection(defaults map[string]interface{}) {
	c.Defaults = defaults
}

// GetDefaultValue retrieves a specific value from the defaults section
// Supports nested access using dot notation (e.g., "stack.type", "config.baseDnsZone")
func (c *ClientDescriptor) GetDefaultValue(key string) (interface{}, bool) {
	if !c.HasDefaults() {
		return nil, false
	}

	// Support simple key access
	if val, exists := c.Defaults[key]; exists {
		return val, true
	}

	// Support nested key access (basic implementation)
	// Could be enhanced further if needed
	return nil, false
}

// SetDefaultValue sets a specific value in the defaults section
func (c *ClientDescriptor) SetDefaultValue(key string, value interface{}) {
	if c.Defaults == nil {
		c.Defaults = make(map[string]interface{})
	}
	c.Defaults[key] = value
}

type StackClientDescriptor struct {
	Type        string `json:"type" yaml:"type"`
	ParentStack string `json:"parent" yaml:"parent"`
	ParentEnv   string `json:"parentEnv" yaml:"parentEnv"`
	Template    string `json:"template" yaml:"template"`
	Config      Config `json:",inline" yaml:",inline"`
}

type ImagePlatform string

const (
	ImagePlatformLinuxAmd64 ImagePlatform = "linux/amd64"
)

const (
	ComposeLabelIngressContainer            = "simple-container.com/ingress"
	ComposeLabelVolumeSize                  = "simple-container.com/volume-size"
	ComposeLabelVolumeAccessModes           = "simple-container.com/volume-access-modes"
	ComposeLabelVolumeStorageClass          = "simple-container.com/volume-storage-class"
	ComposeLabelIngressPort                 = "simple-container.com/ingress/port"
	ComposeLabelHealthcheckSuccessCodes     = "simple-container.com/healthcheck/success-codes"
	ComposeLabelHealthcheckHealthyThreshold = "simple-container.com/healthcheck/healthy-threshold"
	ComposeLabelHealthcheckPath             = "simple-container.com/healthcheck/path"
	ComposeLabelHealthcheckPort             = "simple-container.com/healthcheck/port"
)

type RemoteImage struct {
	Name string `json:"name" yaml:"name"`
	Tag  string `json:"tag" yaml:"tag"`
}

type ContainerImage struct {
	Name       string `json:"name" yaml:"name"`
	Dockerfile string `json:"dockerfile" yaml:"dockerfile"`
	Context    string `json:"context" yaml:"context"`

	Build    *ContainerImageBuild `json:"build" yaml:"build"`
	Platform ImagePlatform        `json:"platform" yaml:"platform"`
}

type Container struct {
	ContainerImage `json:",inline" yaml:",inline"`
	Name           string `json:"name" yaml:"name"`
}

type ContainerImageBuild struct {
	Args map[string]string `json:"args" yaml:"args"`
}

type StackConfigSingleImage struct {
	Image  *ContainerImage `json:"image" yaml:"image"`
	Domain string          `json:"domain" yaml:"domain"`
	// DomainProxied mirrors StackConfigCompose.DomainProxied, which is where every
	// target actually reads it from (vm-compose, gke-autopilot, kubernetes). Without
	// it here the key parses and is then dropped on the floor by the single-image →
	// compose conversion: no error, no warning, and an UNPROXIED record pointing at a
	// fleet whose origin is deliberately plain HTTP. Live-caught 2026-11-08 on the
	// 3-VPS compose smoke, where `domainProxied: true` produced three `proxied=false`
	// A records and a name reachable only over cleartext.
	DomainProxied       *bool                           `json:"domainProxied" yaml:"domainProxied"`
	BaseDnsZone         string                          `json:"baseDnsZone" yaml:"baseDnsZone"` // only necessary if differs from parent stack
	Env                 map[string]string               `json:"env" yaml:"env"`
	Secrets             map[string]string               `json:"secrets" yaml:"secrets"`
	Min                 int                             `yaml:"min" json:"min"`
	Max                 int                             `yaml:"max" json:"max"`
	Version             string                          `json:"version" yaml:"version"` // only when need to forcefully redeploy (e.g. aws secrets)
	Timeout             *int                            `json:"timeout" yaml:"timeout"`
	BasePath            string                          `json:"basePath" yaml:"basePath"`                       // base path where API will listen on (e.g. for aws apigateway -> lambda integration)
	MaxMemory           *int                            `json:"maxMemory" yaml:"maxMemory"`                     // max memory to use for container
	MaxEphemeralStorage *int                            `json:"maxEphemeralStorage" yaml:"maxEphemeralStorage"` // max ephemeral storage in MB
	Uses                []string                        `json:"uses" yaml:"uses"`
	StaticEgressIP      *bool                           `json:"staticEgressIP" yaml:"staticEgressIP"`                 // when need to provision NAT with fixed egress IP address (e.g. AWS Lambda with static IP)
	CloudExtras         *any                            `json:"cloudExtras" yaml:"cloudExtras"`                       // when need to specify additional extra config for the specific cloud (e.g. AWS extra roles)
	Dependencies        []StackConfigDependencyResource `json:"dependencies,omitempty" yaml:"dependencies,omitempty"` // when service wants to use resources from another service
	Security            *SecurityDescriptor             `json:"security,omitempty" yaml:"security,omitempty"`         // container image security configuration
}

type TextVolume struct {
	Content   string `json:"content" yaml:"content"`
	Name      string `json:"name" yaml:"name"`
	MountPath string `json:"mountPath" yaml:"mountPath"`
}

type Headers map[string]string

type SimpleContainerLBConfig struct {
	// Https is the DEPRECATED spelling of OriginTls. Still honoured, and means
	// exactly the same thing — `originTls` is the name that says what it does.
	Https bool `json:"https" yaml:"https"`

	// OriginTls is whether the edge serving this stack's site terminates TLS for
	// it: whether the generated Caddy site address is `https://<domain>` rather
	// than `http://<domain>`. The scheme is not decoration — `https://` is what
	// arms Caddy's automatic HTTPS, and therefore ACME, for this site.
	//
	// Unset means "inherit the edge's default" (the template's `originTls`) and,
	// failing that, FALSE: something in front — Cloudflare's proxy, a cloud load
	// balancer — terminates TLS and the edge serves plain HTTP. That is the
	// fleet's normal arrangement, which is why this defaults off while the vm
	// resource's `ingress.originTls` defaults on: there, the machine's Caddy IS
	// the front door.
	//
	// NOT the same decision as the template's `clientTls` (formerly `useSSL`),
	// which only governs HSTS and which side owns the HTTP→HTTPS redirect.
	//
	// Has no effect on the vm path, where origin TLS is a property of the
	// machine's one Caddy and belongs to the vm resource (`ingress.originTls`)
	// rather than to each site.
	OriginTls *bool `json:"originTls,omitempty" yaml:"originTls,omitempty"`
	// ExtraHelpers renders one directive per line INSIDE the per-stack
	// `reverse_proxy { ... }` block (alongside `header_down`, `import
	// handle_server_error`, etc.). Use this for reverse-proxy-subdirective
	// configuration: `header_down`, `lb_retries`, `transport`, `header_up`.
	ExtraHelpers []string `json:"extraHelpers" yaml:"extraHelpers"`
	// SiteExtraHelpers renders one directive per line at the SITE LEVEL,
	// AFTER the `reverse_proxy { ... }` block closes (alongside `import
	// gzip`, `import hsts`, etc.). Use this for site-level HTTP handlers
	// that aren't valid as reverse_proxy subdirectives — `rate_limit`,
	// `redir`, top-level matchers, `route` blocks, `respond` on specific
	// paths. The two fields are distinct because Caddy's grammar gates
	// what's accepted at each scope; mis-placing a directive yields a
	// Caddyfile parse error at reload time.
	SiteExtraHelpers []string `json:"siteExtraHelpers" yaml:"siteExtraHelpers"`
	// RequestBufferSize controls the `request_buffers` directive on the
	// generated reverse_proxy block. Bodies up to this size are buffered so
	// the upstream receives Content-Length instead of Transfer-Encoding:
	// chunked — WSGI frameworks (Django #28668) read an empty body on chunked
	// requests. The value is parsed as a byte size (humanize: "512KB",
	// "4MiB"), validated (max 16MiB — the buffer is held in edge-proxy memory
	// per in-flight request), and rendered as a plain byte count, so no
	// user-controlled text reaches the shared Caddyfile. "0" omits the
	// directive entirely (also the escape hatch for edges running Caddy
	// < 2.6.0, which predates request_buffers). Unset/empty = default 1MiB.
	// Chunked bodies LARGER than the buffer still reach the upstream chunked
	// and remain subject to Django #28668 — raise the size for endpoints
	// receiving large chunked uploads.
	RequestBufferSize string `json:"requestBufferSize,omitempty" yaml:"requestBufferSize,omitempty"`
}

// OriginTlsEnabled reports whether the edge terminates TLS for this stack's site, and
// therefore whether the site address is rendered `https://` (automatic HTTPS and ACME
// armed) or `http://`.
//
// Precedence: this stack's `originTls`, then its deprecated `https`, then the
// edge-wide default from the template, then false. A nil receiver answers the same as
// an empty block, because a client.yaml with no `lbConfig` at all is the majority case
// and must not behave differently from one that declares the block and says nothing.
func (c *SimpleContainerLBConfig) OriginTlsEnabled(edgeDefault *bool) bool {
	if c != nil {
		if c.OriginTls != nil {
			return *c.OriginTls
		}
		if c.Https {
			return true
		}
	}
	if edgeDefault != nil {
		return *edgeDefault
	}
	return false
}

// ValidateTls refuses the one combination of the two spellings that cannot be honoured
// both ways. Everything else resolves by the documented precedence.
func (c *SimpleContainerLBConfig) ValidateTls() error {
	if c == nil || c.OriginTls == nil {
		return nil
	}
	if c.Https && !*c.OriginTls {
		return errors.Errorf("`lbConfig.https: true` contradicts `lbConfig.originTls: false`: " +
			"`https` is the deprecated spelling of `originTls` and they are the same switch — " +
			"drop `https` and keep `originTls`")
	}
	return nil
}

type StackConfigCompose struct {
	DockerComposeFile string                          `json:"dockerComposeFile" yaml:"dockerComposeFile"`
	Domain            string                          `json:"domain" yaml:"domain"`
	Prefix            string                          `json:"prefix" yaml:"prefix"`                   // prefix for service under LB (e.g. /<service>) default: empty
	ProxyKeepPrefix   bool                            `json:"proxyKeepPrefix" yaml:"proxyKeepPrefix"` // if prefix is specified, whether we need to keep it when proxying to service
	DomainProxied     *bool                           `json:"domainProxied" yaml:"domainProxied"`
	BaseDnsZone       string                          `json:"baseDnsZone" yaml:"baseDnsZone"` // only necessary if differs from parent stack
	Uses              []string                        `json:"uses" yaml:"uses"`
	Runs              []string                        `json:"runs" yaml:"runs"`
	Env               map[string]string               `json:"env" yaml:"env"`
	Secrets           map[string]string               `json:"secrets" yaml:"secrets"`
	Version           string                          `json:"version" yaml:"version"` // only when need to forcefully redeploy (e.g. aws secrets)
	Size              *StackConfigComposeSize         `json:"size,omitempty" yaml:"size,omitempty"`
	Scale             *StackConfigComposeScale        `json:"scale,omitempty" yaml:"scale,omitempty"`
	Dependencies      []StackConfigDependencyResource `json:"dependencies,omitempty" yaml:"dependencies,omitempty"` // when service wants to use resources from another service
	Alerts            *AlertsConfig                   `json:"alerts,omitempty" yaml:"alerts,omitempty"`
	TextVolumes       *[]TextVolume                   `json:"textVolumes" yaml:"textVolumes"`               // extra text volumes to mount to containers (e.g. for k8s deployments)
	Headers           *Headers                        `json:"headers" yaml:"headers"`                       // extra headers to add when serving requests
	LBConfig          *SimpleContainerLBConfig        `json:"lbConfig" yaml:"lbConfig"`                     // load balancer configuration (so far only applicable for k8s deployments)
	CloudExtras       *any                            `json:"cloudExtras" yaml:"cloudExtras"`               // when need to specify additional extra config for the specific cloud (e.g. AWS extra roles)
	StaticEgressIP    *bool                           `json:"staticEgressIP" yaml:"staticEgressIP"`         // when need to provision NAT with fixed egress IP address (e.g. AWS Lambda with static IP)
	ImagePullPolicy   *string                         `json:"imagePullPolicy" yaml:"imagePullPolicy"`       // applicable only for certain compute types, e.g. Kubernetes
	ClusterIPAddress  *string                         `json:"clusterIPAddress" yaml:"clusterIPAddress"`     // applicable only for certain compute types, e.g. Kubernetes
	Security          *SecurityDescriptor             `json:"security,omitempty" yaml:"security,omitempty"` // container image security configuration
}

// StackConfigDependencyResource when stack depends on resource context of another stack (client configuration)
type StackConfigDependencyResource struct {
	Name     string  `json:"name" yaml:"name"`
	Owner    string  `json:"owner" yaml:"owner"`
	Resource string  `json:"resource" yaml:"resource"`
	Env      *string `json:"env" yaml:"env"`
}

// ParentResourceDependency when a resource depends on resource within the same stack
type ParentResourceDependency struct {
	Name string `json:"name" yaml:"name"`
}

type StackConfigComposeSize struct {
	Name      string                       `yaml:"name" json:"name"`
	Cpu       string                       `yaml:"cpu" json:"cpu"`
	Memory    string                       `yaml:"memory" json:"memory"`
	Ephemeral string                       `yaml:"ephemeral" json:"ephemeral"`
	Requests  *StackConfigComposeResources `yaml:"requests,omitempty" json:"requests,omitempty"`
	Limits    *StackConfigComposeResources `yaml:"limits,omitempty" json:"limits,omitempty"`
}

type StackConfigComposeResources struct {
	Cpu       string `yaml:"cpu,omitempty" json:"cpu,omitempty"`
	Memory    string `yaml:"memory,omitempty" json:"memory,omitempty"`
	Ephemeral string `yaml:"ephemeral,omitempty" json:"ephemeral,omitempty"`
}

type StackConfigComposeScale struct {
	Min int `yaml:"min" json:"min"`
	Max int `yaml:"max" json:"max"`

	Policy *StackConfigComposeScalePolicy `json:"policy" yaml:"policy"`
}

type StackConfigComposeScalePolicy struct {
	Cpu    *StackConfigComposeScaleCpu    `yaml:"cpu" json:"cpu"`
	Memory *StackConfigComposeScaleMemory `yaml:"memory" json:"memory"`
}

type StackConfigComposeScaleMemory struct {
	Max int `yaml:"max" json:"max"`
}

type StackConfigComposeScaleCpu struct {
	Max int `yaml:"max" json:"max"`
}

type StaticSiteConfig struct {
	Domain             string      `json:"domain" yaml:"domain"`
	BaseDnsZone        string      `json:"baseDnsZone" yaml:"baseDnsZone"` // only necessary if differs from parent stack
	IndexDocument      string      `json:"indexDocument" yaml:"indexDocument"`
	ErrorDocument      string      `json:"errorDocument" yaml:"errorDocument"`
	ProvisionWwwDomain bool        `json:"provisionWwwDomain" yaml:"provisionWwwDomain"`
	CorsConfig         *CorsConfig `json:"corsConfig,omitempty" yaml:"corsConfig,omitempty"`
}

type CorsConfig struct {
	AllowedOrigins string   `json:"allowedOrigins" yaml:"allowedOrigins"`
	AllowedMethods []string `json:"allowedMethods,omitempty" yaml:"allowedMethods"`
}

type StackConfigStatic struct {
	BundleDir  string           `json:"bundleDir" yaml:"bundleDir"`
	Site       StaticSiteConfig `json:",inline" yaml:",inline"`
	BucketName string           `json:"bucketName" yaml:"bucketName"` // if necessary to override bucket name, only applicable in some clouds (e.g. gcp)
	Location   string           `json:"location" yaml:"location"`
}

type StackParams struct {
	StacksDir    string   `json:"stacksDir" yaml:"stacksDir"`
	StackDir     string   `json:"stackDir" yaml:"stackDir"`
	Profile      string   `json:"profile" yaml:"profile"`
	StackName    string   `json:"stack" yaml:"stack"`
	Environment  string   `json:"environment" yaml:"environment"`
	ParentEnv    string   `json:"parentEnv" yaml:"parentEnv"`
	SkipRefresh  bool     `json:"skipRefresh" yaml:"skipRefresh"`
	SkipPreview  bool     `json:"skipPreview" yaml:"skipPreview"`
	DetailedDiff bool     `json:"detailedDiff" yaml:"detailedDiff"` // Enable detailed diff output for granular change visibility
	Version      string   `json:"version" yaml:"version"`
	Timeouts     Timeouts `json:",inline" yaml:",inline"`
	Parent       bool     `json:"parent" yaml:"parent"`
}

type Timeouts struct {
	ExecutionTimeout string `json:"executionTimeout" yaml:"executionTimeout"`
	PreviewTimeout   string `json:"previewTimeout" yaml:"previewTimeout"`
	DeployTimeout    string `json:"deployTimeout" yaml:"deployTimeout"`
}

type DeployParams struct {
	StackParams `json:",inline" yaml:",inline"`
	Vars        VariableValues `json:"vars" yaml:"vars"`
}

type UpdateResult struct {
	StackName  string         `json:"stackName" yaml:"stackName"`
	Summary    string         `json:"summary" yaml:"summary"`
	Operations map[string]int `json:"operations" yaml:"operations"`
}

type PreviewResult struct {
	StackName  string         `json:"stackName" yaml:"stackName"`
	Summary    string         `json:"summary" yaml:"summary"`
	Operations map[string]int `json:"operations" yaml:"operations"`
	// Unresolved is how many of Operations' replace/delete are artifacts of values
	// the engine cannot compute before apply (an unknown provider ID, the helm chart
	// children behind it). They are still counted in Operations; the apply usually
	// does not perform them. Nil when there are none.
	Unresolved map[string]int `json:"unresolved,omitempty" yaml:"unresolved,omitempty"`
}

type OutputsResult struct {
	StackName string         `json:"stackName" yaml:"stackName"`
	Outputs   map[string]any `json:"outputs" yaml:"outputs"`
}

func (r *UpdateResult) String() string {
	res, _ := json.Marshal(r)
	return string(res)
}

// Brief omits Summary: it is the whole engine stdout, already streamed live,
// and a multi-megabyte log line makes CI runners drop the rest of the step's log.
func (r *UpdateResult) Brief() string {
	res, _ := json.Marshal(struct {
		StackName  string         `json:"stackName"`
		Operations map[string]int `json:"operations"`
	}{r.StackName, r.Operations})
	return string(res)
}

func (r *PreviewResult) String() string {
	res, _ := json.Marshal(r)
	return string(res)
}

func (r *DestroyResult) String() string {
	res, _ := json.Marshal(r)
	return string(res)
}

func (r *RefreshResult) String() string {
	res, _ := json.Marshal(r)
	return string(res)
}

type DestroyResult struct {
	Operations map[string]int `json:"operations" yaml:"operations"`
}
type RefreshResult struct {
	Operations map[string]int `json:"operations" yaml:"operations"`
}

type DestroyParams struct {
	StackParams         `json:",inline" yaml:",inline"`
	DestroySecretsStack bool `json:"destroySecretsStack" yaml:"destroySecretsStack"`
}

func (p *StackParams) ToProvisionParams() ProvisionParams {
	return ProvisionParams{
		StacksDir:   p.StacksDir,
		Profile:     p.Profile,
		Stacks:      []string{p.StackName},
		SkipRefresh: p.SkipRefresh,
		Timeouts:    p.Timeouts,
	}
}

func (p *StackParams) CopyForParentEnv(env string) *StackParams {
	return &StackParams{
		StacksDir:   p.StackDir,
		StackDir:    p.StackDir,
		Profile:     p.Profile,
		StackName:   p.StackName,
		Environment: p.Environment,
		SkipRefresh: p.SkipRefresh,
		SkipPreview: p.SkipPreview,
		Version:     p.Version,
		Timeouts:    p.Timeouts,
		Parent:      p.Parent,
		ParentEnv:   env,
	}
}

func PrepareCloudSingleImageForDeploy(ctx context.Context, stackDir, stackName string, tpl StackDescriptor, clientConfig *StackConfigSingleImage, parentStack string) (*StackDescriptor, error) {
	stackDesc, err := DetectTemplateType(tpl)
	if err != nil {
		return nil, err
	}
	// Plugin-owned template path (A2) — a plugin that advertised this
	// type via Schema answers ConvertStackConfig to produce its typed
	// Input. SC core's in-tree converter mapping is skipped. The
	// returned pluginPreparedInput satisfies the three downstream
	// interface asserts (DnsConfigAware, ResourceAware,
	// WithDependsOnResources).
	if desc, isPluginOwned, err := convertPluginOwnedTemplate(ctx, stackDir, stackName, parentStack, *stackDesc, clientConfig); isPluginOwned {
		if err != nil {
			return nil, errors.Wrapf(err, "failed to convert single image via plugin for type %q in stack %q", stackDesc.Type, stackName)
		}
		return desc, nil
	}
	if tplFun, found := cloudSingleImageConverterMapping[stackDesc.Type]; !found {
		return nil, incompatibleTemplateTypeError(stackName, stackDesc.Type)
	} else if input, err := tplFun(stackDesc.Config.Config, clientConfig); err != nil {
		return nil, errors.Wrapf(err, "failed to convert single image for type %q in stack %q", stackDesc.Type, stackName)
	} else {
		return &StackDescriptor{
			Type:        stackDesc.Type,
			ParentStack: parentStack,
			Config: Config{
				Config: input,
			},
		}, nil
	}
}

func PrepareCloudComposeForDeploy(ctx context.Context, stackDir, stackName string, tpl StackDescriptor, clientConfig *StackConfigCompose, parentStack string) (*StackDescriptor, error) {
	stackDesc, err := DetectTemplateType(tpl)
	if err != nil {
		return nil, err
	}

	// Plugin-owned template path (A2) — ConvertStackConfig over the bus.
	// Note the plugin receives clientConfig directly; it is responsible
	// for reading docker-compose.yaml via its own stackDir-relative
	// resolution if its converter needs the compose tree. The in-tree
	// `compose.ReadDockerCompose` call below is for the legacy converter
	// mapping only.
	if desc, isPluginOwned, err := convertPluginOwnedTemplate(ctx, stackDir, stackName, parentStack, *stackDesc, clientConfig); isPluginOwned {
		if err != nil {
			return nil, errors.Wrapf(err, "failed to convert cloud compose via plugin for type %q in stack %q", stackDesc.Type, stackName)
		}
		return desc, nil
	}

	composeCfg, err := compose.ReadDockerCompose(ctx, stackDir, clientConfig.DockerComposeFile)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read docker-compose config from %q/%q", stackDir, clientConfig.DockerComposeFile)
	}

	if tplFun, found := cloudComposeConverterMapping[stackDesc.Type]; !found {
		return nil, incompatibleTemplateTypeError(stackName, stackDesc.Type)
	} else if input, err := tplFun(stackDesc.Config.Config, composeCfg, clientConfig); err != nil {
		return nil, errors.Wrapf(err, "failed to convert cloud compose for type %q in stack %q", stackDesc.Type, stackName)
	} else {
		return &StackDescriptor{
			Type:        stackDesc.Type,
			ParentStack: parentStack,
			Config: Config{
				Config: input,
			},
		}, nil
	}
}

func PrepareStaticForDeploy(ctx context.Context, stackDir, stackName string, tpl StackDescriptor, clientConfig *StackConfigStatic, parentStack string) (*StackDescriptor, error) {
	stackDesc, err := DetectTemplateType(tpl)
	if err != nil {
		return nil, err
	}

	// Plugin-owned template path (A2). yc-static-site, cloudflare-pages,
	// aws-static-website and friends go through ConvertStackConfig.
	if desc, isPluginOwned, err := convertPluginOwnedTemplate(ctx, stackDir, stackName, parentStack, *stackDesc, clientConfig); isPluginOwned {
		if err != nil {
			return nil, errors.Wrapf(err, "failed to convert cloud static site via plugin for type %q in stack %q", stackDesc.Type, stackName)
		}
		return desc, nil
	}

	if tplFun, found := cloudStaticSiteConverterMapping[stackDesc.Type]; !found {
		return nil, incompatibleTemplateTypeError(stackName, stackDesc.Type)
	} else if input, err := tplFun(stackDesc.Config.Config, stackDir, stackName, clientConfig); err != nil {
		return nil, errors.Wrapf(err, "failed to convert cloud static site for type %q in stack %q", stackDesc.Type, stackName)
	} else {
		return &StackDescriptor{
			Type:        stackDesc.Type,
			ParentStack: parentStack,
			Config: Config{
				Config: input,
			},
		}, nil
	}
}

func PrepareClientConfigForDeploy(ctx context.Context, stackDir, stackName string, tpl StackDescriptor, clientDesc StackClientDescriptor) (*StackDescriptor, error) {
	if fnc, found := clientConfigsPrepareMap[clientDesc.Type]; !found {
		return nil, errors.Errorf("unsupported client type %q", tpl.Type)
	} else if sDesc, err := fnc(ctx, stackDir, stackName, tpl, clientDesc); err != nil {
		return nil, errors.Wrapf(err, "failed to prepare config for deploy")
	} else {
		return sDesc, nil
	}
}

func ConvertClientConfig(clientDesc StackClientDescriptor) (*StackClientDescriptor, error) {
	if fnc, found := clientConfigsConvertMap[clientDesc.Type]; !found {
		return nil, errors.Errorf("unsupported client config type %q", clientDesc.Type)
	} else if converted, err := fnc(&clientDesc.Config); err != nil {
		return nil, errors.Wrapf(err, "failed to convert client config")
	} else {
		clientDesc.Config = converted
		return &clientDesc, nil
	}
}
