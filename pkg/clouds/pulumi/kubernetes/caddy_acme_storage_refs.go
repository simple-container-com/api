// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"strings"

	"github.com/pkg/errors"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/simple-container-com/api/pkg/api"
	caddyassets "github.com/simple-container-com/api/pkg/clouds/caddy"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// unknownUntilApplyEndpoint stands in for an endpoint reference that has no value
// during a preview. A URL, because Validate refuses an endpoint without a scheme.
const unknownUntilApplyEndpoint = "https://unknown-until-apply.invalid"

// resolveCaddyAcmeStorageRefs returns the Caddy config with every
// `${resource:<name>.<key>}` in its certificate store replaced by the sibling output
// it names, so a store can point at a bucket resource of the same parent stack
// instead of at secrets an operator copied out of that bucket's outputs by hand.
//
// Resolved to plain strings, not carried as Outputs, because everything downstream —
// Validate, the rendered `storage s3` block, CredentialEnv — is string-shaped and
// runs before the apply. That is sound for the producers that matter: a plugin-owned
// bucket's outputs were harvested as concrete values when it was provisioned, and a
// k3s sibling's are known on apply.
//
// The config is copied, never edited in place: it is the descriptor's own pointer, and
// a resolved credential written back into it would reach anything that marshals the
// descriptor later.
//
// During a preview a value that is not known yet (the bucket is being created in this
// very update) becomes a stand-in that passes Validate, as resolveBackupValue does for
// the postgres backup. On apply the same miss is an error naming the field.
func resolveCaddyAcmeStorageRefs(ctx *sdk.Context, cfg *k8s.CaddyConfig, params pApi.ProvisionParams) (*k8s.CaddyConfig, error) {
	if cfg == nil || cfg.AcmeStorage == nil {
		return cfg, nil
	}
	store := *cfg.AcmeStorage
	resolved := false
	for _, f := range []struct {
		name  string
		value *string
	}{
		{"bucket", &store.Bucket},
		{"endpoint", &store.Endpoint},
		{"region", &store.Region},
		{"accessKey", &store.AccessKey},
		{"secretKey", &store.SecretKey},
		{"encryptionKey", &store.EncryptionKey},
	} {
		ref, isRef, err := api.ParseResourceRef(*f.value)
		if err != nil {
			return nil, errors.Wrapf(err, "caddy.acmeStorage.%s", f.name)
		}
		if !isRef {
			continue
		}
		value, known, err := awaitAcmeStorageRef(ctx, ref, params)
		if err != nil {
			return nil, errors.Wrapf(err, "caddy.acmeStorage.%s", f.name)
		}
		if !known {
			if !ctx.DryRun() {
				return nil, errors.Errorf("caddy.acmeStorage.%s: %s has no value", f.name, ref)
			}
			value = previewStandIn(f.name, ref)
		}
		*f.value = value
		resolved = true
	}
	if !resolved {
		return cfg, nil
	}
	out := *cfg
	out.AcmeStorage = &store
	return &out, nil
}

// awaitAcmeStorageRef reads one reference. `known` is false when the value does not
// exist yet, which only a preview may tolerate.
func awaitAcmeStorageRef(ctx *sdk.Context, ref api.ResourceRef, params pApi.ProvisionParams) (string, bool, error) {
	out, err := pApi.ResolveResourceRef(ref, params.ResourceOutputs)
	if err != nil {
		if ctx.DryRun() {
			return "", false, nil
		}
		return "", false, err
	}
	res, err := internals.UnsafeAwaitOutput(ctx.Context(), out)
	if err != nil {
		return "", false, errors.Wrapf(err, "resolve %s", ref)
	}
	value, _ := res.Value.(string)
	if !res.Known || value == "" {
		return "", false, nil
	}
	return value, true, nil
}

// previewStandIn is what a field shows in a preview while its reference is unknown:
// the reference itself where any string is valid, and a shape Validate accepts where
// it is not (a URL for the endpoint, exactly 32 bytes for the encryption key).
func previewStandIn(field string, ref api.ResourceRef) string {
	switch field {
	case "endpoint":
		return unknownUntilApplyEndpoint
	case "encryptionKey":
		return strings.Repeat("x", caddyassets.AcmeStorageEncryptionKeyLen)
	}
	return "<unknown until apply: " + ref.String() + ">"
}
