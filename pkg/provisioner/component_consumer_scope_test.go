// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package provisioner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
)

// A parent Component resource whose config holds the secret the consumer hook
// reads (signingKey) next to provision-only ones: an operator password and an
// alert channel token.
const componentType = "sc-test-notifier"

const componentResource = `    staging:
      template: stack-per-app
      resources:
        sc-notifier:
          type: sc-test-notifier
          config:
            signingKey: "${secret:sc-notifier-signing-key}"
            operatorPassword: "${secret:sc-notifier-operator-password}"
            channels:
              telegram:
                token: "${secret:pulumi-alerts-tg-key}"
`

func newComponentConsumerWorkspace(t *testing.T, recipient string, entries map[string]string) scopedWorkspace {
	t.Helper()
	api.RegisterPluginOwnedType(componentType, api.PluginOwnedKindResource, "sc-component-test")
	w := newScopedWorkspace(t, recipient, entries)
	server := strings.Replace(scopedParentServer, "    staging:\n      template: stack-per-app\n      resources: {}\n", componentResource, 1)
	Expect(server).NotTo(Equal(scopedParentServer))
	client := strings.Replace(scopedClient, "      runs: [api]\n      env:\n        APP_KEY: \"${secret:staging-app-key}\"",
		"      runs: [api]\n      uses: [sc-notifier]\n      env:\n        APP_KEY: \"${secret:staging-app-key}\"", 1)
	Expect(client).NotTo(Equal(scopedClient))
	Expect(os.WriteFile(filepath.Join(w.parentDir, "server.yaml"), []byte(server), 0o644)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(w.root, ".sc", "stacks", "app", "client.yaml"), []byte(client), 0o644)).To(Succeed())
	return w
}

func consumerScope(extra map[string]string) map[string]string {
	m := map[string]string{
		"auth:gcloud":     ambientGcloudAuth,
		"staging-app-key": "s3cr3t",
		"STATE_BUCKET":    "state-bucket",
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func declareProvisionOnly(t *testing.T, fields ...string) {
	t.Helper()
	api.RegisterComponentProvisionOnlyFields(componentType, fields)
	t.Cleanup(func() { api.UnregisterComponentProvisionOnlyFields(componentType) })
}

func componentRaw(s *api.Stack) map[string]any {
	res := s.Server.Resources.Resources["staging"].Resources["sc-notifier"]
	cfg, ok := res.Config.Config.(*api.PluginFieldConfig)
	Expect(ok).To(BeTrue(), "config is %T", res.Config.Config)
	return cfg.Raw
}

// The consumer scope holds only what the component's consumer hook reads. The
// plugin declared the rest provision-only, so the deploy must not demand it.
func Test_Deploy_ScopedOnly_ComponentProvisionOnlySecretsAreNotRequired(t *testing.T) {
	RegisterTestingT(t)
	declareProvisionOnly(t, "operatorPassword", "channels")
	rec, key := scopeKey(t)
	w := newComponentConsumerWorkspace(t, rec, consumerScope(map[string]string{
		"sc-notifier-signing-key": "signing-key-value",
	}))
	t.Setenv("SC_KEY_APP_STAGING", key)

	got, err := w.deploy(t, nil, "staging")
	Expect(err).NotTo(HaveOccurred())
	Expect(got).NotTo(BeNil())
	Expect(componentRaw(got)).To(HaveKeyWithValue("signingKey", "signing-key-value"))
}

// What the consumer hook reads stays required: a scope without the signing key
// still fails before Pulumi, naming only that secret.
func Test_Deploy_ScopedOnly_ComponentConsumerSecretStillRequired(t *testing.T) {
	RegisterTestingT(t)
	declareProvisionOnly(t, "operatorPassword", "channels")
	rec, key := scopeKey(t)
	w := newComponentConsumerWorkspace(t, rec, consumerScope(nil))
	t.Setenv("SC_KEY_APP_STAGING", key)

	got, err := w.deploy(t, nil, "staging")
	Expect(errors.Is(err, ErrUnresolvedPlaceholders)).To(BeTrue(), "err = %v", err)
	Expect(err.Error()).To(ContainSubstring("${secret:sc-notifier-signing-key}"))
	Expect(err.Error()).NotTo(ContainSubstring("operator-password"))
	Expect(err.Error()).NotTo(ContainSubstring("pulumi-alerts-tg-key"))
	Expect(got).To(BeNil())
}

// A plugin that declares nothing keeps today's behaviour: every placeholder of
// a used resource must resolve.
func Test_Deploy_ScopedOnly_UndeclaredComponentRequiresEverySecret(t *testing.T) {
	RegisterTestingT(t)
	rec, key := scopeKey(t)
	w := newComponentConsumerWorkspace(t, rec, consumerScope(map[string]string{
		"sc-notifier-signing-key": "signing-key-value",
	}))
	t.Setenv("SC_KEY_APP_STAGING", key)

	got, err := w.deploy(t, nil, "staging")
	Expect(errors.Is(err, ErrUnresolvedPlaceholders)).To(BeTrue(), "err = %v", err)
	Expect(err.Error()).To(ContainSubstring("${secret:sc-notifier-operator-password}"))
	Expect(err.Error()).To(ContainSubstring("${secret:pulumi-alerts-tg-key}"))
	Expect(got).To(BeNil())
}
