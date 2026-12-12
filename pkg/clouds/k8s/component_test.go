// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
)

func TestComponentDeployment(t *testing.T) {
	RegisterTestingT(t)

	cfg, err := api.NewComponentConfig(map[string]any{
		"deployTo": "k3s-run",
		"image":    "simplecontainer/sc-component-notifier:latest",
		"env":      map[string]any{"A": "b"},
		"secrets":  map[string]any{"SERVICE_JWT_SECRET": "s3"},
		"ingress":  map[string]any{"hostname": "n.example.com"},
		"port":     9090,
		"replicas": 2,
		"volumes": []any{
			map[string]any{"name": "data", "mountPath": "/data", "storage": "1Gi"},
		},
	})
	Expect(err).NotTo(HaveOccurred())

	d, err := ComponentDeployment("notifier", cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(d.Containers).To(HaveLen(1))
	c := d.Containers[0]
	Expect(c.Name).To(Equal("notifier"))
	Expect(c.Image.Name).To(Equal("simplecontainer/sc-component-notifier:latest"))
	Expect(c.Ports).To(Equal([]ContainerPort{{Port: 9090}}))
	Expect(*c.MainPort).To(Equal(9090))
	Expect(c.Volumes).To(HaveLen(1))
	Expect(d.IngressContainer.Name).To(Equal("notifier"))
	Expect(d.Scale.Replicas).To(Equal(2))
	Expect(d.StackConfig.Domain).To(Equal("n.example.com"))
	Expect(d.StackConfig.Env).To(Equal(map[string]string{"A": "b"}))
	Expect(d.StackConfig.Secrets).To(Equal(map[string]string{"SERVICE_JWT_SECRET": "s3"}))
}

func TestComponentDeploymentDefaultsAndBuildSpec(t *testing.T) {
	RegisterTestingT(t)

	cfg, err := api.NewComponentConfig(map[string]any{
		"image": map[string]any{
			"dockerfile": "Dockerfile",
			"context":    ".",
			"build":      map[string]any{"args": map[string]any{"X": "1"}},
		},
	})
	Expect(err).NotTo(HaveOccurred())

	d, err := ComponentDeployment("backup", cfg)
	Expect(err).NotTo(HaveOccurred())
	c := d.Containers[0]
	Expect(c.Image.Name).To(BeEmpty())
	Expect(c.Image.Dockerfile).To(Equal("Dockerfile"))
	Expect(c.Image.Build.Args).To(Equal(map[string]string{"X": "1"}))
	Expect(*c.MainPort).To(Equal(DefaultComponentPort))
	Expect(d.Scale.Replicas).To(Equal(1))
	Expect(d.StackConfig.Domain).To(BeEmpty())
}

func TestComponentDeploymentServiceAccount(t *testing.T) {
	RegisterTestingT(t)

	cfg, err := api.NewComponentConfig(map[string]any{
		"image": "simplecontainer/sc-component-observatory:latest",
		"serviceAccount": map[string]any{"rules": []any{
			map[string]any{"apiGroups": []any{""}, "resources": []any{"pods", "pods/log"}, "verbs": []any{"get", "list"}},
		}},
	})
	Expect(err).NotTo(HaveOccurred())

	d, err := ComponentDeployment("observatory", cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(d.ServiceAccount).NotTo(BeNil())
	Expect(d.ServiceAccount.Rules).To(Equal([]ServiceAccountRule{
		{APIGroups: []string{""}, Resources: []string{"pods", "pods/log"}, Verbs: []string{"get", "list"}},
	}))

	cfg, err = api.NewComponentConfig(map[string]any{"image": "x:1"})
	Expect(err).NotTo(HaveOccurred())
	d, err = ComponentDeployment("plain", cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(d.ServiceAccount).To(BeNil())
}

func TestComponentDeploymentPodLevelCloudExtras(t *testing.T) {
	RegisterTestingT(t)

	cfg, err := api.NewComponentConfig(map[string]any{
		"deployTo": "k3s-run",
		"image":    "simplecontainer/sc-component-notifier:latest",
		"cloudExtras": map[string]any{
			"securityContext": map[string]any{"fsGroup": 10001},
			"hostAliases": []any{
				map[string]any{"ip": "149.154.167.220", "hostnames": []any{"api.telegram.org"}},
			},
		},
	})
	Expect(err).NotTo(HaveOccurred())

	d, err := ComponentDeployment("notifier", cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(*d.SecurityContext.FSGroup).To(Equal(10001))
	Expect(d.HostAliases).To(Equal([]HostAlias{{IP: "149.154.167.220", Hostnames: []string{"api.telegram.org"}}}))
}

func TestComponentDeploymentRejectsBadHostAlias(t *testing.T) {
	RegisterTestingT(t)

	cfg, err := api.NewComponentConfig(map[string]any{
		"deployTo": "k3s-run",
		"image":    "simplecontainer/sc-component-notifier:latest",
		"cloudExtras": map[string]any{
			"hostAliases": []any{map[string]any{"ip": "not-an-ip", "hostnames": []any{"x"}}},
		},
	})
	Expect(err).NotTo(HaveOccurred())

	_, err = ComponentDeployment("notifier", cfg)
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).To(ContainSubstring("hostAliases"))
}
