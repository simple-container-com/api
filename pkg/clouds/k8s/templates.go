// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/docker"
)

const (
	TemplateTypeKubernetesCloudrun = "kubernetes-cloudrun"
)

type CloudrunTemplate struct {
	KubernetesConfig           `json:",inline" yaml:",inline"`
	docker.RegistryCredentials `json:",inline" yaml:",inline"`
	// TlsConfig carries `clientTls` / `originTls` and the deprecated `useSSL`.
	// Inline, so `useSSL` keeps its place in an existing server.yaml and
	// `templateCfg.UseSSL` keeps compiling through field promotion.
	TlsConfig     `json:",inline" yaml:",inline"`
	CaddyResource *string `json:"caddyResource,omitempty" yaml:"caddyResource,omitempty"` // name of the caddy resource in base stack; may be an `inherit: <env>` placeholder

	// IngressClusterResource is the name of the parent stack's cluster resource whose
	// nodes front the Caddy edge. A `domain` then gets its A records from the ingress
	// addresses that cluster exports, one per node, instead of the single address the
	// Caddy's Service reports. Needed on a cluster without a load balancer (k3s), where
	// every node is the edge. The resource may be an `inherit: <env>` placeholder.
	IngressClusterResource string `json:"ingressClusterResource,omitempty" yaml:"ingressClusterResource,omitempty"`

	// RegistryResource is the name of a container-registry resource of the parent stack
	// whose URL and credentials this template deploys with, read from the parent's
	// outputs (see pkg/clouds/pulumi/kubernetes ToRegistry*Export). Same role as the
	// field of the same name on k3s-cloudrun. The resource may be an `inherit: <env>`
	// placeholder, so a registry provisioned once by one env serves every env.
	//
	// Mutually exclusive with the inline `dockerRegistry*` fields.
	RegistryResource string `json:"registryResource,omitempty" yaml:"registryResource,omitempty"`
}

// ValidateRegistry refuses a template that names two sources for one value: the
// loser of such a precedence rule would be silent.
func (t *CloudrunTemplate) ValidateRegistry() error {
	if t.RegistryResource == "" {
		return nil
	}
	for _, v := range []*string{
		t.DockerRegistryURL,
		t.DockerRegistryUsername,
		t.DockerRegistryPassword,
		t.DockerRegistryPullUsername,
		t.DockerRegistryPullPassword,
	} {
		if v != nil && *v != "" {
			return errors.Errorf("`registryResource` and the inline `dockerRegistry*` fields are mutually exclusive: the registry's URL and credentials come from the parent stack's outputs when `registryResource` is set")
		}
	}
	return nil
}

func ReadTemplateConfig(config *api.Config) (api.Config, error) {
	return api.ConvertConfig(config, &CloudrunTemplate{})
}
