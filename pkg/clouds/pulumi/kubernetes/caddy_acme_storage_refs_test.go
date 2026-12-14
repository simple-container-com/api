// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"context"
	"fmt"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	caddyassets "github.com/simple-container-com/api/pkg/clouds/caddy"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

var testEncryptionKey = strings.Repeat("k", caddyassets.AcmeStorageEncryptionKeyLen)

// acmeBucketOutputs is what a plugin-owned yc-bucket named `acme` leaves for its
// siblings, keyed the way sc-plugin-yandex exports them.
func acmeBucketOutputs() pApi.ResourcesOutputs {
	return pApi.ResourcesOutputs{
		"acme": {Ref: &api.PluginResourceOutput{PluginName: "yandex", Urn: "urn:acme", Outputs: map[string]api.PluginOutputValue{
			"acme--staging-bucket-name":       {Value: "acme-staging-4f2a"},
			"acme--staging-bucket-endpoint":   {Value: "https://storage.yandexcloud.net"},
			"acme--staging-access-key-name":   {Value: "YCAJEresolvedaccess"},
			"acme--staging-access-key-secret": {Value: "YCNresolvedsecret", Secret: true},
		}}},
		"keys": {Ref: &api.PluginResourceOutput{PluginName: "yandex", Urn: "urn:keys", Outputs: map[string]api.PluginOutputValue{
			"acme-encryption-key": {Value: testEncryptionKey, Secret: true},
		}}},
	}
}

func refStore() *caddyassets.AcmeStorage {
	return &caddyassets.AcmeStorage{
		Bucket:        "${resource:acme.acme--staging-bucket-name}",
		Endpoint:      "${resource:acme.acme--staging-bucket-endpoint}",
		Region:        "ru-central1",
		AccessKey:     "${resource:acme.acme--staging-access-key-name}",
		SecretKey:     "${resource:acme.acme--staging-access-key-secret}",
		EncryptionKey: "${resource:keys.acme-encryption-key}",
	}
}

// runResolve calls resolveCaddyAcmeStorageRefs inside a Pulumi program.
func runResolve(cfg *k8s.CaddyConfig, outs pApi.ResourcesOutputs, dryRun bool) (*k8s.CaddyConfig, error) {
	var got *k8s.CaddyConfig
	var resolveErr error
	opts := []sdk.RunOption{sdk.WithMocks("test", "test", NewSimpleContainerMocks())}
	if dryRun {
		opts = append(opts, func(ri *sdk.RunInfo) { ri.DryRun = true })
	}
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		got, resolveErr = resolveCaddyAcmeStorageRefs(ctx, cfg, pApi.ProvisionParams{
			Log:             logger.New(),
			ResourceOutputs: outs,
		})
		return nil
	}, opts...)
	if err != nil {
		return nil, err
	}
	return got, resolveErr
}

func TestResolveCaddyAcmeStorageRefs(t *testing.T) {
	t.Run("every reference is replaced by the sibling's output", func(t *testing.T) {
		g := NewGomegaWithT(t)
		cfg := &k8s.CaddyConfig{AcmeStorage: refStore()}

		got, err := runResolve(cfg, acmeBucketOutputs(), false)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(*got.AcmeStorage).To(Equal(caddyassets.AcmeStorage{
			Bucket:        "acme-staging-4f2a",
			Endpoint:      "https://storage.yandexcloud.net",
			Region:        "ru-central1",
			AccessKey:     "YCAJEresolvedaccess",
			SecretKey:     "YCNresolvedsecret",
			EncryptionKey: testEncryptionKey,
		}))
		g.Expect(got.AcmeStorage.Validate("caddy.acmeStorage")).To(Succeed())

		// The descriptor's own config is untouched: a resolved credential written
		// back into it would reach anything that marshals the descriptor later.
		g.Expect(cfg.AcmeStorage.SecretKey).To(Equal("${resource:acme.acme--staging-access-key-secret}"))
	})

	t.Run("a store without references is returned as is", func(t *testing.T) {
		g := NewGomegaWithT(t)
		cfg := &k8s.CaddyConfig{AcmeStorage: testAcmeStore()}

		got, err := runResolve(cfg, nil, false)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(got).To(BeIdenticalTo(cfg))

		got, err = runResolve(&k8s.CaddyConfig{}, nil, false)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(got.AcmeStorage).To(BeNil())

		got, err = runResolve(nil, nil, false)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(got).To(BeNil())
	})

	t.Run("an absent sibling is refused on apply, naming the field", func(t *testing.T) {
		g := NewGomegaWithT(t)
		_, err := runResolve(&k8s.CaddyConfig{AcmeStorage: refStore()}, pApi.ResourcesOutputs{}, false)
		g.Expect(err).To(MatchError(ContainSubstring("caddy.acmeStorage.bucket")))
		g.Expect(err).To(MatchError(ContainSubstring(`names resource "acme"`)))
	})

	t.Run("an unpublished key is refused on apply", func(t *testing.T) {
		g := NewGomegaWithT(t)
		store := refStore()
		store.Bucket = "${resource:acme.acme--production-bucket-name}"
		_, err := runResolve(&k8s.CaddyConfig{AcmeStorage: store}, acmeBucketOutputs(), false)
		g.Expect(err).To(MatchError(ContainSubstring("caddy.acmeStorage.bucket")))
		g.Expect(err).To(MatchError(ContainSubstring(`published no output "acme--production-bucket-name"`)))
	})

	t.Run("a preview stands in values that still pass validation", func(t *testing.T) {
		g := NewGomegaWithT(t)
		got, err := runResolve(&k8s.CaddyConfig{AcmeStorage: refStore()}, pApi.ResourcesOutputs{}, true)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(got.AcmeStorage.Bucket).To(Equal("<unknown until apply: ${resource:acme.acme--staging-bucket-name}>"))
		g.Expect(got.AcmeStorage.Endpoint).To(Equal(unknownUntilApplyEndpoint))
		g.Expect(got.AcmeStorage.EncryptionKey).To(HaveLen(caddyassets.AcmeStorageEncryptionKeyLen))
		g.Expect(got.AcmeStorage.Validate("caddy.acmeStorage")).To(Succeed())
	})
}

// End to end through CaddyResource: the resolved store reaches the rendered
// Caddyfile prefix, the credentials reach the Secret, and no reference string
// reaches the cluster.
func TestCaddyResource_ResolvesCertificateStoreReferences(t *testing.T) {
	g := NewGomegaWithT(t)

	mocks := NewSimpleContainerMocks()
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		desc := api.ResourceDescriptor{
			Name: "caddy",
			Type: k8s.ResourceTypeCaddy,
			Config: api.Config{Config: &k8s.CaddyResource{
				KubernetesConfig: &k8s.KubernetesConfig{Kubeconfig: "apiVersion: v1\nkind: Config\n"},
				CaddyConfig:      &k8s.CaddyConfig{AcmeStorage: refStore()},
			}},
		}
		stack := api.Stack{Name: "root", Server: api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{
			Resources: map[string]api.PerEnvResourcesDescriptor{"staging": {Resources: map[string]api.ResourceDescriptor{
				"caddy": desc,
			}}},
		}}}
		_, err := CaddyResource(ctx, stack, api.ResourceInput{
			Descriptor:  &desc,
			StackParams: &api.StackParams{StackName: "root", Environment: "staging"},
		}, pApi.ProvisionParams{
			Log:             logger.New(),
			ComputeContext:  pApi.NewComputeContextCollector(context.Background(), logger.New(), "root", "staging"),
			ResourceOutputs: acmeBucketOutputs(),
		})
		return err
	}, sdk.WithMocks("test", "test", mocks))
	g.Expect(err).ToNot(HaveOccurred())

	mocks.mu.Lock()
	defer mocks.mu.Unlock()
	everything := fmt.Sprint(mocks.inputs)
	g.Expect(everything).ToNot(ContainSubstring("${resource:"), "a reference reached the cluster unresolved")
	g.Expect(everything).To(ContainSubstring("bucket acme-staging-4f2a"))
	g.Expect(everything).To(ContainSubstring("endpoint https://storage.yandexcloud.net"))

	secrets := fmt.Sprint(mocks.inputs["kubernetes:core/v1:Secret"])
	g.Expect(secrets).To(ContainSubstring("YCNresolvedsecret"))
	g.Expect(secrets).To(ContainSubstring("YCAJEresolvedaccess"))
	g.Expect(secrets).To(ContainSubstring(testEncryptionKey))
}
