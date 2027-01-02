// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
)

func TestSecretsProviderOfDeployment(t *testing.T) {
	RegisterTestingT(t)
	for name, tc := range map[string]struct {
		deployment string
		want       *stateSecretsProvider
	}{
		"empty":         {``, nil},
		"null":          {`null`, nil},
		"never saved":   {`{"manifest":{},"resources":[]}`, nil},
		"no type":       {`{"secrets_providers":{"type":""}}`, nil},
		"passphrase":    {`{"secrets_providers":{"type":"passphrase","state":{"salt":"v1:abc:def"}}}`, &stateSecretsProvider{Type: "passphrase", Salt: "v1:abc:def"}},
		"key service":   {`{"secrets_providers":{"type":"cloud","state":{"url":"awskms://alias/a?region=r","encryptedkey":"a2V5"}}}`, &stateSecretsProvider{Type: "cloud", URL: "awskms://alias/a?region=r", EncryptedKey: "a2V5"}},
		"other manager": {`{"secrets_providers":{"type":"service","state":{"project":"p"}}}`, &stateSecretsProvider{Type: "service"}},
	} {
		got, err := secretsProviderOfDeployment(json.RawMessage(tc.deployment))
		Expect(err).NotTo(HaveOccurred(), name)
		Expect(got).To(Equal(tc.want), name)
	}

	_, err := secretsProviderOfDeployment(json.RawMessage(`{"secrets_providers":`))
	Expect(err).To(HaveOccurred())
}

func TestStackSettingsFor(t *testing.T) {
	RegisterTestingT(t)
	passphrase := &stateSecretsProvider{Type: "passphrase", Salt: "v1:abc:def"}
	key := &stateSecretsProvider{Type: "cloud", URL: "awskms://alias/a", EncryptedKey: "a2V5"}

	Expect(stackSettingsFor(nil, "")).To(BeNil(), "new stack, passphrase configured")
	Expect(stackSettingsFor(nil, "awskms://alias/b")).To(Equal(&workspace.ProjectStack{SecretsProvider: "awskms://alias/b"}), "new stack, key configured")
	Expect(stackSettingsFor(passphrase, "")).To(Equal(&workspace.ProjectStack{EncryptionSalt: "v1:abc:def"}))
	Expect(stackSettingsFor(key, "awskms://alias/a")).To(Equal(&workspace.ProjectStack{SecretsProvider: "awskms://alias/a", EncryptedKey: "a2V5"}))

	// The state wins over the configuration: only its provider can decrypt it.
	Expect(stackSettingsFor(key, "awskms://alias/b")).To(Equal(&workspace.ProjectStack{SecretsProvider: "awskms://alias/a", EncryptedKey: "a2V5"}))
	Expect(stackSettingsFor(passphrase, "awskms://alias/b")).To(Equal(&workspace.ProjectStack{EncryptionSalt: "v1:abc:def"}))

	Expect(stackSettingsFor(&stateSecretsProvider{Type: "service"}, "")).To(BeNil(), "a manager this code does not know is left to the engine")
}

func TestSecretsProviderDiffers(t *testing.T) {
	RegisterTestingT(t)
	passphrase := &stateSecretsProvider{Type: "passphrase", Salt: "v1:abc:def"}
	key := &stateSecretsProvider{Type: "cloud", URL: "awskms://alias/a", EncryptedKey: "a2V5"}

	Expect(secretsProviderDiffers(nil, "awskms://alias/a", "")).To(BeEmpty())
	Expect(secretsProviderDiffers(passphrase, "", "secret")).To(BeEmpty())
	Expect(secretsProviderDiffers(key, "awskms://alias/a", "")).To(BeEmpty())
	Expect(secretsProviderDiffers(key, "", "")).To(BeEmpty(), "nothing configured")

	Expect(secretsProviderDiffers(key, "awskms://alias/b", "")).To(ContainSubstring("another key"))
	Expect(secretsProviderDiffers(passphrase, "awskms://alias/a", "")).To(ContainSubstring("passphrase provider"))
	Expect(secretsProviderDiffers(key, "", "secret")).To(ContainSubstring("names a passphrase"))
}
