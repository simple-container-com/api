// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k3s

import (
	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/compose"
	"github.com/simple-container-com/api/pkg/clouds/docker"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
)

// TemplateTypeK3sCloudrun deploys a cloud-compose stack onto a k3s-cluster resource of
// the parent stack.
//
// It exists for one reason, and it is not a difference in what gets deployed: the
// existing `kubernetes-cloudrun` template takes its kubeconfig as a LITERAL string in
// the template config (k8s.KubernetesConfig.Kubeconfig, surfaced through
// CredentialsValue() so provision.go's initProvider can build the provider from it).
// A k3s cluster's kubeconfig does not exist until the cluster has been provisioned, so
// it can only arrive as a parent-stack output — the same way gke-autopilot's does.
// Hence a template that names a cluster resource instead of carrying credentials.
//
// Everything below the kubeconfig is reused unchanged: the compose→containers mapping
// is k8s.ToKubernetesRunConfig, and the deploy is kubernetes.KubeRunWithProvider.
const TemplateTypeK3sCloudrun = "k3s-cloudrun"

// K3sCloudrunTemplate is the parent-stack template for deploying onto a k3s cluster.
//
// Deliberately NOT embedding k8s.CloudrunTemplate: that would inherit a `kubeconfig`
// field which must always be empty here, and a config field that must never be set is
// a field someone will eventually set. The provisioning side builds a k8s.KubeRunInput
// from these values instead.
type K3sCloudrunTemplate struct {
	api.Credentials `json:",inline" yaml:",inline"`

	// K3sClusterResource is the name of the k3s-cluster resource in the same parent
	// stack whose kubeconfig this template deploys through. Same role as
	// gke-autopilot's `gkeClusterResource`.
	K3sClusterResource string `json:"k3sClusterResource" yaml:"k3sClusterResource"`

	// RegistryResource is the name of a container-registry resource in the same parent
	// stack whose URL and credentials this template deploys with. Same role as
	// gke-autopilot's `artifactRegistryResource`. The values are read from the parent
	// stack's outputs (see pkg/clouds/pulumi/kubernetes ToRegistry*Export), so the
	// provider that created the registry owns them and nothing is copied by hand.
	//
	// Mutually exclusive with the inline `dockerRegistry*` fields below, which remain
	// the way to point at a registry that is not a resource of this parent stack.
	RegistryResource string `json:"registryResource,omitempty" yaml:"registryResource,omitempty"`

	// The registry images are pushed to and pulled from, for a registry that is not a
	// resource of the parent stack. One of this or `registryResource` is required, and
	// there is no further fallback: unlike the vm-compose path, which can ship an image
	// over SSH with `imageDelivery: ssh-tar`, a kubelet can only pull. A k3s stand with
	// no reachable registry is a stand that cannot deploy — which on the RU-market track
	// is a deliberate thing to surface at config time rather than at image-pull time.
	docker.RegistryCredentials `json:",inline" yaml:",inline"`

	CaddyResource *string `json:"caddyResource,omitempty" yaml:"caddyResource,omitempty"` // name of the caddy resource in the parent stack

	// TlsConfig carries `clientTls` / `originTls` and the deprecated `useSSL`,
	// inline — the same vocabulary as the kubernetes-cloudrun template, because
	// this template builds one.
	k8s.TlsConfig `json:",inline" yaml:",inline"`
}

// ProviderType reports k3s for the same reason K3sClusterConfig does, and with a
// sharper consequence here: provision.go's initProvider builds a provider from this
// value on the DEPLOY path too (deploy.go:193 → getProvisionParams → initProvider,
// against the converted client-stack config). Reporting "kubernetes" would send it to
// kubernetes.Provider, which calls CredentialsValue() and builds a real
// pulumi-kubernetes provider out of an empty kubeconfig — and pulumi-kubernetes with
// no kubeconfig falls back to the AMBIENT one. On a laptop with a live ~/.kube/config
// that is a provider pointed at whatever cluster the operator last used.
//
// So: k3s, whose provider is pulumi-command's and is simply unused on this path.
// K3sCloudrun overrides params.Provider with the real Kubernetes provider it builds
// from the parent's kubeconfig export.
func (t *K3sCloudrunTemplate) ProviderType() string {
	return ProviderType
}

func (t *K3sCloudrunTemplate) ProjectIdValue() string {
	return "n/a"
}

// CredentialsValue returns an empty JSON object rather than "": api.ConvertAuth
// json.Unmarshals this, and "" is not valid JSON. There are no credentials to carry —
// reaching the cluster needs the parent's kubeconfig output, and pushing images needs
// the registry fields above.
func (t *K3sCloudrunTemplate) CredentialsValue() string {
	if t.Credentials.Credentials == "" {
		return "{}"
	}
	return t.Credentials.Credentials
}

func (t *K3sCloudrunTemplate) Validate() error {
	if t.K3sClusterResource == "" {
		return errors.Errorf("`k3sClusterResource` must be specified: it names the %s resource in the parent stack whose kubeconfig to deploy through", ResourceTypeK3sCluster)
	}
	if t.RegistryResource != "" {
		// Two sources for one value is a precedence rule someone has to remember, and
		// the loser is silent. Refuse instead.
		if t.hasInlineRegistry() {
			return errors.Errorf("`registryResource` and the inline `dockerRegistry*` fields are mutually exclusive: the registry's URL and credentials come from the parent stack's outputs when `registryResource` is set")
		}
	} else if url := t.DockerRegistryURL; url == nil || *url == "" {
		return errors.Errorf("either `registryResource` or `dockerRegistryURL` must be specified: a kubelet can only pull images, so a k3s deploy has no equivalent of vm-compose's ssh-tar delivery")
	}
	if err := t.ValidateTls(); err != nil {
		return err
	}
	return nil
}

// hasInlineRegistry reports whether any of the inline registry fields is set.
func (t *K3sCloudrunTemplate) hasInlineRegistry() bool {
	for _, v := range []*string{
		t.DockerRegistryURL,
		t.DockerRegistryUsername,
		t.DockerRegistryPassword,
		t.DockerRegistryPullUsername,
		t.DockerRegistryPullPassword,
	} {
		if v != nil && *v != "" {
			return true
		}
	}
	return false
}

func ReadK3sCloudrunTemplateConfig(config *api.Config) (api.Config, error) {
	return api.ConvertConfig(config, &K3sCloudrunTemplate{})
}

// K3sCloudrunInput is what a converted client stack carries into provisioning. The
// embedded k8s.KubeRunInput is the point: it is byte-for-byte what
// kubernetes.KubeRunWithProvider consumes, so the deploy below the kubeconfig is the
// existing code path and not a second copy of it.
type K3sCloudrunInput struct {
	k8s.KubeRunInput `json:",inline" yaml:",inline"`

	// K3sClusterResource is carried through from the template because the
	// provisioning side needs it to spell the parent's export names, and the
	// embedded KubeRunInput has nowhere to put it.
	K3sClusterResource string `json:"k3sClusterResource" yaml:"k3sClusterResource"`

	// RegistryResource is carried through for the same reason. When set, the inline
	// registry fields of the embedded KubeRunInput are empty and K3sCloudrun fills
	// them from the parent stack's outputs before the deploy.
	RegistryResource string `json:"registryResource,omitempty" yaml:"registryResource,omitempty"`
}

// ProviderType/ProjectIdValue/CredentialsValue are re-declared on the input rather
// than inherited: the embedded k8s.KubeRunInput promotes k8s.KubernetesConfig's
// versions, which report "kubernetes" and hand back an empty kubeconfig as
// credentials. See K3sCloudrunTemplate.ProviderType for what that would cost.
func (i *K3sCloudrunInput) ProviderType() string {
	return ProviderType
}

func (i *K3sCloudrunInput) ProjectIdValue() string {
	return "n/a"
}

func (i *K3sCloudrunInput) CredentialsValue() string {
	return "{}"
}

// ToK3sCloudrunConfig converts a cloud-compose client stack for the k3s path.
//
// It delegates the entire mapping to k8s.ToKubernetesRunConfig against a synthesised
// k8s.CloudrunTemplate. That is not laziness: ConvertComposeToContainers, the
// cloudExtras handling (probes, VPA, topology spread, security context) and ingress
// container detection are a few hundred lines that are identical for every Kubernetes
// flavour, and a second copy would drift silently — the symptom being a cloudExtras
// field that works on GKE and is ignored on k3s.
func ToK3sCloudrunConfig(tpl any, composeCfg compose.Config, stackCfg *api.StackConfigCompose) (any, error) {
	templateCfg, ok := tpl.(*K3sCloudrunTemplate)
	if !ok {
		return nil, errors.Errorf("template config is not of type *k3s.K3sCloudrunTemplate (given %T)", tpl)
	}
	if templateCfg == nil {
		return nil, errors.Errorf("template config is nil")
	}
	if err := templateCfg.Validate(); err != nil {
		return nil, errors.Wrapf(err, "invalid %s template config", TemplateTypeK3sCloudrun)
	}

	// Kubeconfig is left empty on purpose and filled in by K3sCloudrun from the
	// parent stack's output. It cannot be known here.
	kubeTpl := &k8s.CloudrunTemplate{
		RegistryCredentials: templateCfg.RegistryCredentials,
		CaddyResource:       templateCfg.CaddyResource,
		// One assignment carries all three TLS switches, which is the point of
		// the shared struct: a new one cannot be forgotten here.
		TlsConfig: templateCfg.TlsConfig,
	}

	converted, err := k8s.ToKubernetesRunConfig(kubeTpl, composeCfg, stackCfg)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert compose config for %s", TemplateTypeK3sCloudrun)
	}
	kubeRunInput, ok := converted.(*k8s.KubeRunInput)
	if !ok {
		return nil, errors.Errorf("expected *k8s.KubeRunInput from k8s converter, got %T", converted)
	}

	return &K3sCloudrunInput{
		KubeRunInput:       *kubeRunInput,
		K3sClusterResource: templateCfg.K3sClusterResource,
		RegistryResource:   templateCfg.RegistryResource,
	}, nil
}
