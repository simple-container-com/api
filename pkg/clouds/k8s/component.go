// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
	"encoding/json"

	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
)

// DefaultComponentPort is the container port a Component listens on when its
// config names none. Matches the port every sc-component-* service binds by default.
const DefaultComponentPort = 8080

// ComponentWorkload is the optional, Kubernetes-shaped part of a Component's config:
// the fields beyond the universal deployTo/image/env/ingress/signingKey set that a
// workload on a cluster needs (a port other than 8080, a data volume, resource
// limits). A plugin must list each one in its ComponentAllowedOverrides before an
// operator may set it, exactly as for any other override.
type ComponentWorkload struct {
	Port            *int               `json:"port,omitempty"`
	Replicas        *int               `json:"replicas,omitempty"`
	Command         []string           `json:"command,omitempty"`
	Args            []string           `json:"args,omitempty"`
	Resources       *Resources         `json:"resources,omitempty"`
	Volumes         []PersistentVolume `json:"volumes,omitempty"`
	ReadinessProbe  *CloudRunProbe     `json:"readinessProbe,omitempty"`
	LivenessProbe   *CloudRunProbe     `json:"livenessProbe,omitempty"`
	StartupProbe    *CloudRunProbe     `json:"startupProbe,omitempty"`
	ImagePullPolicy *string            `json:"imagePullPolicy,omitempty"`
	Secrets         map[string]string  `json:"secrets,omitempty"`
	CloudExtras     *any               `json:"cloudExtras,omitempty"`

	// ServiceAccount asks SC to create a ServiceAccount + ClusterRole for the
	// component and run its pods as it (e.g. observatory reading pods cluster-wide).
	ServiceAccount *ServiceAccountConfig `json:"serviceAccount,omitempty"`
}

// ComponentDeployment builds the DeploymentConfig for an SC Component dispatched onto
// a Kubernetes template: one container named after the component, running the
// operator's image (a pre-built reference or a build spec) with the component's env,
// fronted by a Service on its port.
//
// The Component's ingress hostname becomes the stack's Domain, so the shared deploy
// path wires the DNS record and the Caddy entry the same way it does for a client
// stack. A component without one is reachable in-cluster only.
func ComponentDeployment(name string, cfg *api.ComponentConfig) (DeploymentConfig, error) {
	if cfg == nil {
		return DeploymentConfig{}, errors.New("component config is nil")
	}
	image, err := cfg.Image()
	if err != nil {
		return DeploymentConfig{}, errors.Wrap(err, "component merge: image required")
	}
	envMap, err := cfg.ServiceEnv()
	if err != nil {
		return DeploymentConfig{}, errors.Wrap(err, "component merge: env parse")
	}
	host, err := cfg.IngressHostname()
	if err != nil {
		return DeploymentConfig{}, errors.Wrap(err, "component merge: ingress")
	}

	var wl ComponentWorkload
	if err := roundTrip(cfg.Raw(), &wl); err != nil {
		return DeploymentConfig{}, errors.Wrap(err, "component merge: workload fields")
	}

	img := api.ContainerImage{Name: image}
	if image == "" {
		// Build spec: {dockerfile|context, build: {args}}.
		if err := roundTrip(cfg.Raw()["image"], &img); err != nil {
			return DeploymentConfig{}, errors.Wrap(err, "component merge: image build spec")
		}
	}

	port := DefaultComponentPort
	if wl.Port != nil {
		port = *wl.Port
	}
	container := CloudRunContainer{
		Name:            name,
		Image:           img,
		Command:         wl.Command,
		Args:            wl.Args,
		Ports:           ContainerPorts(port),
		MainPort:        &port,
		ReadinessProbe:  wl.ReadinessProbe,
		LivenessProbe:   wl.LivenessProbe,
		StartupProbe:    wl.StartupProbe,
		Resources:       wl.Resources,
		Volumes:         wl.Volumes,
		ImagePullPolicy: wl.ImagePullPolicy,
	}
	replicas := 1
	if wl.Replicas != nil {
		replicas = *wl.Replicas
	}
	dc := DeploymentConfig{
		StackConfig: &api.StackConfigCompose{
			Domain:      host,
			Env:         envMap,
			Secrets:     wl.Secrets,
			CloudExtras: wl.CloudExtras,
		},
		Containers:       []CloudRunContainer{container},
		IngressContainer: &container,
		Scale:            &Scale{Replicas: replicas},
		ServiceAccount:   wl.ServiceAccount,
	}
	// The pod-level settings a client stack gets from ToKubernetesRunConfig. A Component's
	// cloudExtras reaches the deployment through StackConfig only, so without this they were
	// accepted by the schema and silently dropped.
	if wl.CloudExtras != nil {
		extras, err := api.ConvertDescriptor(wl.CloudExtras, &CloudExtras{})
		if err != nil {
			return DeploymentConfig{}, errors.Wrap(err, "component merge: cloudExtras")
		}
		if err := extras.SecurityContext.Validate(); err != nil {
			return DeploymentConfig{}, errors.Wrap(err, "component merge: invalid cloudExtras.securityContext")
		}
		for _, ha := range extras.HostAliases {
			if err := ha.Validate(); err != nil {
				return DeploymentConfig{}, errors.Wrap(err, "component merge: invalid cloudExtras.hostAliases")
			}
		}
		dc.SecurityContext = extras.SecurityContext
		dc.HostAliases = extras.HostAliases
	}
	return dc, nil
}

func roundTrip(in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
