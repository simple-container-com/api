// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"testing"

	"github.com/simple-container-com/api/pkg/api"
)

// A plugin that owns a secrets-provider type builds the provider URL from the
// config in server.yaml, so the request has to carry it.
func TestSecretsProviderRequestCarriesTheConfig(t *testing.T) {
	const key = "awskms://alias/example?region=eu-central-1"

	for name, cfg := range map[string]any{
		"plugin field config": &api.PluginFieldConfig{TypeName: "aws-kms", Raw: map[string]any{"keyName": key, "provision": false}},
		"plain map":           map[string]any{"keyName": key},
	} {
		req := secretsProviderRequest("aws-kms", cfg)
		if got := req.GetSecretsProviderType(); got != "aws-kms" {
			t.Errorf("%s: type = %q", name, got)
		}
		if got := req.GetConfig()["keyName"].GetStringValue(); got != key {
			t.Errorf("%s: keyName = %q, want %q (config: %v)", name, got, key, req.GetConfig())
		}
	}
}

func TestSecretsProviderRequestWithoutConfig(t *testing.T) {
	req := secretsProviderRequest("passphrase", nil)
	if len(req.GetConfig()) != 0 {
		t.Errorf("want an empty config, got %v", req.GetConfig())
	}
}
