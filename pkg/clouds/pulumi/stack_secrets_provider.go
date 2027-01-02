// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"

	"github.com/pkg/errors"

	"github.com/pulumi/pulumi/pkg/v3/backend"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
)

const (
	stateSecretsPassphrase = "passphrase"
	stateSecretsCloud      = "cloud"
)

// stateSecretsProvider is the secrets provider a saved stack is encrypted with.
type stateSecretsProvider struct {
	Type string
	// Salt is set for a passphrase.
	Salt string
	// URL and EncryptedKey are set for a key service.
	URL          string
	EncryptedKey string
}

// secretsProviderOfDeployment reads the secrets provider from an exported
// deployment. It returns nil for a stack that was never saved with one.
func secretsProviderOfDeployment(deployment json.RawMessage) (*stateSecretsProvider, error) {
	if len(deployment) == 0 {
		return nil, nil
	}
	var doc struct {
		SecretsProviders *struct {
			Type  string `json:"type"`
			State struct {
				Salt         string `json:"salt"`
				URL          string `json:"url"`
				EncryptedKey string `json:"encryptedkey"`
			} `json:"state"`
		} `json:"secrets_providers"`
	}
	if err := json.Unmarshal(deployment, &doc); err != nil {
		return nil, err
	}
	if doc.SecretsProviders == nil || doc.SecretsProviders.Type == "" {
		return nil, nil
	}
	return &stateSecretsProvider{
		Type:         doc.SecretsProviders.Type,
		Salt:         doc.SecretsProviders.State.Salt,
		URL:          doc.SecretsProviders.State.URL,
		EncryptedKey: doc.SecretsProviders.State.EncryptedKey,
	}, nil
}

// stackSettingsFor returns the local stack settings that make the engine use
// the secrets provider of the state. For a stack without one it returns the
// configured key service, and nil when there is nothing to set.
func stackSettingsFor(inState *stateSecretsProvider, configuredURL string) *workspace.ProjectStack {
	switch {
	case inState == nil && configuredURL != "":
		return &workspace.ProjectStack{SecretsProvider: configuredURL}
	case inState == nil:
		return nil
	case inState.Type == stateSecretsPassphrase && inState.Salt != "":
		return &workspace.ProjectStack{EncryptionSalt: inState.Salt}
	case inState.Type == stateSecretsCloud && inState.URL != "":
		return &workspace.ProjectStack{SecretsProvider: inState.URL, EncryptedKey: inState.EncryptedKey}
	}
	return nil
}

// secretsProviderDiffers says how the state differs from the configuration,
// or returns "" when they agree or the stack has no provider yet.
func secretsProviderDiffers(inState *stateSecretsProvider, configuredURL, configuredPassphrase string) string {
	if inState == nil {
		return ""
	}
	switch {
	case configuredURL != "" && inState.Type != stateSecretsCloud:
		return "the state is encrypted with a " + inState.Type + " provider, the configuration names a key service"
	case configuredURL != "" && inState.URL != configuredURL:
		return "the state is encrypted with another key than the configured one"
	case configuredURL == "" && configuredPassphrase != "" && inState.Type != stateSecretsPassphrase:
		return "the state is encrypted with a " + inState.Type + " provider, the configuration names a passphrase"
	}
	return ""
}

// useSecretsProviderOfState points the workspace at the secrets provider the
// stack is already encrypted with. It only reads the state.
//
// When the configuration names another provider, the read still uses the one
// in the state: that is what can decrypt it. The next provision or deploy
// moves the stack.
func (p *pulumi) useSecretsProviderOfState(ctx context.Context, ref backend.StackReference, stackSource auto.Stack) error {
	if p.backend == nil {
		return nil
	}
	name := ref.FullyQualifiedName().String()
	s, err := p.backend.GetStack(ctx, ref)
	if err != nil {
		return errors.Wrapf(err, "failed to get stack %q", name)
	}
	var inState *stateSecretsProvider
	if s != nil {
		deployment, err := p.backend.ExportDeployment(ctx, s)
		if err != nil {
			return errors.Wrapf(err, "failed to read the state of stack %q", name)
		}
		if deployment != nil {
			if inState, err = secretsProviderOfDeployment(deployment.Deployment); err != nil {
				return errors.Wrapf(err, "failed to read the secrets provider of stack %q", name)
			}
		}
	}
	if diff := secretsProviderDiffers(inState, p.secretsProviderUrl, p.secretsProviderPassphrase); diff != "" {
		p.logger.Warn(ctx, "stack %q: %s. This run reads the state as it is and does not change it; the next provision or deploy moves the stack to the configured provider", name, diff)
	}
	settings := stackSettingsFor(inState, p.secretsProviderUrl)
	if settings == nil {
		return nil
	}
	if err := stackSource.Workspace().SaveStackSettings(ctx, name, settings); err != nil {
		return errors.Wrapf(err, "failed to set the secrets provider of stack %q", name)
	}
	return nil
}
