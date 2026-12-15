// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"context"
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// A kubernetes-caddy publishes `caddy-config` to its siblings, for a Component of
// the same stack that patches it. It is the same JSON as the caddy-config export:
// the deployment a child patches, and none of the certificate store's credentials.
func TestCaddyResource_PublishesItsConfigToSiblings(t *testing.T) {
	RegisterTestingT(t)

	store := testAcmeStore()
	var published string
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		desc := api.ResourceDescriptor{
			Name: "edge",
			Type: k8s.ResourceTypeCaddy,
			Config: api.Config{Config: &k8s.CaddyResource{
				KubernetesConfig: &k8s.KubernetesConfig{Kubeconfig: "apiVersion: v1\n"},
				CaddyConfig:      &k8s.CaddyConfig{DeploymentName: strPtr("caddy-edge"), AcmeStorage: store},
			}},
		}
		stack := api.Stack{Name: "infra", Server: api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{
			Resources: map[string]api.PerEnvResourcesDescriptor{"staging": {Resources: map[string]api.ResourceDescriptor{
				"edge": desc,
			}}},
		}}}
		out, err := CaddyResource(ctx, stack, api.ResourceInput{
			Descriptor:  &desc,
			StackParams: &api.StackParams{StackName: "infra", Environment: "staging"},
		}, pApi.ProvisionParams{
			Log:            logger.New(),
			ComputeContext: pApi.NewComputeContextCollector(context.Background(), logger.New(), "infra", "staging"),
		})
		if err != nil {
			return err
		}
		siblings, ok := out.Ref.(pApi.SiblingOutputs)
		Expect(ok).To(BeTrue(), "a kubernetes-caddy output is not referenceable (got %T)", out.Ref)
		Expect(siblings.PublishedOutputKeys()).To(ConsistOf(k8s.CaddyConfigRefKey))
		value, ok := siblings.OutputValue(k8s.CaddyConfigRefKey)
		Expect(ok).To(BeTrue())
		res, err := internals.UnsafeAwaitOutput(ctx.Context(), value)
		if err != nil {
			return err
		}
		published, _ = res.Value.(string)
		return nil
	}, sdk.WithMocks("test", "test", NewSimpleContainerMocks()))
	Expect(err).ToNot(HaveOccurred())

	var cfg k8s.CaddyConfig
	Expect(json.Unmarshal([]byte(published), &cfg)).To(Succeed())
	Expect(cfg.DeploymentName).ToNot(BeNil())
	Expect(*cfg.DeploymentName).To(Equal("caddy-edge"))
	Expect(published).ToNot(ContainSubstring(store.AccessKey))
	Expect(published).ToNot(ContainSubstring(store.SecretKey))
	Expect(published).ToNot(ContainSubstring(store.EncryptionKey))
}

func TestCaddyOutput_PublishesNothingElse(t *testing.T) {
	RegisterTestingT(t)

	_, ok := (&CaddyOutput{}).OutputValue(k8s.KubeconfigRefKey)
	Expect(ok).To(BeFalse())
	var absent *CaddyOutput
	_, ok = absent.OutputValue(k8s.CaddyConfigRefKey)
	Expect(ok).To(BeFalse())
}
