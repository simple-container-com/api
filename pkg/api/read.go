// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/pkg/errors"
)

// unknownTypeHint enriches an "unknown type" error with a plugin-aware
// hint whenever the token appears to be plugin-owned. Returns the empty
// string for tokens that fall into the Pulumi-style gRPC type-token
// shape (handled by the plugin fall-through) or that we have no
// knowledge of. The hint always ends with a link to the upgrade guide
// so an operator who has never heard of the plugin split can find out
// what changed.
func unknownTypeHint(typeToken string) string {
	if typeToken == "" {
		return ""
	}
	pluginRequirementsMu.Lock()
	req, known := pluginByType[typeToken]
	pluginRequirementsMu.Unlock()
	if known {
		return fmt.Sprintf(
			" — this is an out-of-tree SC plugin type owned by %q. "+
				"Declare it under `plugins:` in server.yaml:\n\n"+
				"plugins:\n  %s:\n    source:\n      type: %s\n      repository: %s\n      version: v<pick-a-release-tag>\n\n"+
				"See %s for the upgrade guide.",
			req.PluginName, req.PluginName, req.DefaultSource.Type,
			req.DefaultSource.Repository, UpgradingToPluginsDocsURL,
		)
	}
	return fmt.Sprintf(
		". If this is a plugin-owned type, declare it under `plugins:` "+
			"in server.yaml — see %s", UpgradingToPluginsDocsURL,
	)
}

const (
	ServerDescriptorFileName  = "server.yaml"
	SecretsDescriptorFileName = "secrets.yaml"
	ClientDescriptorFileName  = "client.yaml"
)

// ErrServerDescriptorInvalid tags the case where a stack's server.yaml EXISTS but
// could not be parsed or failed validation. It must never be conflated with
// "server.yaml is absent": ReadOpts.IgnoreServerMissing legitimately tolerates a
// client-only stack directory, but silently dropping a malformed or rejected
// server.yaml discards the only actionable diagnosis the operator will ever get
// and surfaces much later as a generic "provisioner is not set for stack %q".
// Same principle as scoped.ErrScopedIntegrity on the secrets path — a config we
// could not read is never treated as "simply absent". See ReadStacks.
var ErrServerDescriptorInvalid = errors.New("server descriptor exists but is invalid")

func ReadDescriptor[T any](filePath string, descriptor *T) (*T, error) {
	fileBytes, err := os.ReadFile(filePath)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read %s", filePath)
	}

	err = yaml.Unmarshal(fileBytes, descriptor)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to unmarshal %s", filePath)
	}
	return descriptor, nil
}

func MarshalDescriptor[T any](descriptor *T) ([]byte, error) {
	return yaml.Marshal(descriptor)
}

func UnmarshalDescriptor[T any](bytes []byte) (*T, error) {
	var descriptor T
	err := yaml.Unmarshal(bytes, &descriptor)
	if err != nil {
		return nil, err
	}
	return &descriptor, nil
}

func ReadServerDescriptor(path string) (*ServerDescriptor, error) {
	descriptor, err := ReadDescriptor(path, &ServerDescriptor{})
	if err != nil {
		return descriptor, errors.Wrapf(err, "failed to read server descriptor from %q", path)
	}
	if err := descriptor.ValidateSchemaVersion(); err != nil {
		return descriptor, errors.Wrapf(err, "server descriptor %q", path)
	}
	res, err := ReadServerConfigs(descriptor)
	if err != nil {
		return descriptor, errors.Wrapf(err, "failed to read server configs for %s", path)
	}

	return res, nil
}

func ReadSecretsDescriptor(path string) (*SecretsDescriptor, error) {
	descriptor, err := ReadDescriptor(path, &SecretsDescriptor{})
	if err != nil {
		return nil, err
	}
	res, err := ReadSecretsConfigs(descriptor)
	if err != nil {
		return descriptor, errors.Wrapf(err, "failed to read secret configs for %s", path)
	}

	return res, nil
}

func ReadClientDescriptor(path string) (*ClientDescriptor, error) {
	descriptor, err := ReadDescriptor(path, &ClientDescriptor{})
	if err != nil {
		return descriptor, errors.Wrapf(err, "failed to unmarshal %s", path)
	}
	for env, cfg := range descriptor.Stacks {
		if res, err := ConvertClientConfig(cfg); err != nil {
			return nil, errors.Wrapf(err, "failed to convert client config for env %q in %q", env, path)
		} else {
			descriptor.Stacks[env] = *res
		}
	}
	return descriptor, nil
}

func ReadSecretsConfigs(descriptor *SecretsDescriptor) (*SecretsDescriptor, error) {
	res := *descriptor

	if withAuth, err := DetectAuthType(&res); err != nil {
		return nil, err
	} else {
		res = *withAuth
	}
	return &res, nil
}

func DetectAuthType(descriptor *SecretsDescriptor) (*SecretsDescriptor, error) {
	for name, auth := range descriptor.Auth {
		if auth.IsInherited() {
			if len(auth.Type) > 0 {
				return descriptor, errors.Errorf("auth %q is inherited, but type %q is defined", name, auth.Type)
			}
			continue
		}
		processedAuth, err := DetectAuthProvider(&auth)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to detect auth type for %q", name)
		}
		descriptor.Auth[name] = *processedAuth
	}
	return descriptor, nil
}

// ParseAuthDescriptor reads one auth entry, written as the YAML that sits under its
// name in a secrets.yaml `auth:` map, and converts its config to the provider's
// type. A standalone entry has no parent to inherit from, so inherit is refused.
func ParseAuthDescriptor(text string) (AuthDescriptor, error) {
	var auth AuthDescriptor
	if err := yaml.Unmarshal([]byte(text), &auth); err != nil {
		return AuthDescriptor{}, errors.Wrap(err, "auth entry is not valid YAML")
	}
	if auth.IsInherited() {
		return AuthDescriptor{}, errors.New("auth entry cannot inherit here; give its type and config")
	}
	if auth.Type == "" {
		return AuthDescriptor{}, errors.New("auth entry has no type")
	}
	parsed, err := DetectAuthProvider(&auth)
	if err != nil {
		return AuthDescriptor{}, err
	}
	return *parsed, nil
}

func DetectAuthProvider(auth *AuthDescriptor) (*AuthDescriptor, error) {
	if fn, found := providerConfigMapping[auth.Type]; !found {
		return nil, errors.Errorf("unknown auth type %q", auth.Type)
	} else {
		var err error
		auth.Config, err = fn(&auth.Config)
		if err != nil {
			return nil, err
		}
	}
	return auth, nil
}

func ReadServerConfigs(descriptor *ServerDescriptor) (*ServerDescriptor, error) {
	if descriptor == nil {
		return nil, errors.Errorf("failed to read descriptor: reference is nil")
	}
	res := *descriptor

	if withProvisioner, err := DetectProvisionerType(&res); err != nil {
		return nil, err
	} else {
		res = *withProvisioner
	}

	if withSecrets, err := DetectSecretsType(&res); err != nil {
		return nil, err
	} else {
		res = *withSecrets
	}

	if withTemplates, err := DetectTemplatesType(&res); err != nil {
		return nil, err
	} else {
		res = *withTemplates
	}

	if withResources, err := DetectResourcesType(&res); err != nil {
		return nil, err
	} else {
		res = *withResources
	}

	if withCicd, err := DetectCiCdType(&res); err != nil {
		return nil, err
	} else {
		res = *withCicd
	}

	// Fool-protection: fail fast when a type token used in this stack
	// is owned by an out-of-tree plugin but no `plugins:` block declares
	// that plugin. Catches the bad upgrade path where SC core has
	// deleted an in-tree subtree and the operator hasn't yet pinned
	// its replacement plugin.
	if err := ValidatePluginRequirements(&res); err != nil {
		return nil, err
	}

	return &res, nil
}

func DetectCiCdType(descriptor *ServerDescriptor) (*ServerDescriptor, error) {
	if descriptor.CiCd.IsInherited() {
		return descriptor, nil
	}
	if descriptor.CiCd.Type == "" {
		return descriptor, nil // skip cicd
	}

	if fn, found := providerConfigMapping[descriptor.CiCd.Type]; !found {
		return nil, errors.Errorf("unknown cicd type %q", descriptor.CiCd.Type)
	} else {
		var err error
		descriptor.CiCd.Config, err = fn(&descriptor.CiCd.Config)
		if err != nil {
			return descriptor, err
		}
	}
	return descriptor, nil
}

func DetectResourcesType(descriptor *ServerDescriptor) (*ServerDescriptor, error) {
	if withRegistrar, err := DetectRegistrarType(&descriptor.Resources); err != nil {
		return nil, err
	} else {
		descriptor.Resources = *withRegistrar
	}
	if withResources, err := DetectPerStackResourcesType(&descriptor.Resources); err != nil {
		return nil, err
	} else {
		descriptor.Resources = *withResources
	}

	return descriptor, nil
}

func DetectPerStackResourcesType(p *PerStackResourcesDescriptor) (*PerStackResourcesDescriptor, error) {
	for stackName, resources := range p.Resources {
		if resources.IsInherited() {
			if len(resources.Resources) > 0 {
				return p, errors.Errorf("resources are inherited, but resources are defined for stack %q", stackName)
			}
			continue
		}
		for resourceName, resource := range resources.Resources {
			if resource.IsInherited() {
				// A placeholder may restate the type (ValidateResourceInherit checks it
				// matches the owner's) but never configures anything: the owner does.
				if resource.Config.Config != nil {
					return p, errors.Errorf("resource %q is inherited, but config is defined for stack %q: an `inherit:` placeholder carries nothing but the env it reuses", resourceName, stackName)
				}
				continue
			}
			fn, found := providerConfigMapping[resource.Type]
			if !found {
				// Plugin fall-through: types with a package:module:Type shape
				// (Pulumi gRPC type-token convention) are routed to SC plugins
				// at provision time. The config-tier skips strict validation
				// for them — the plugin's Schema RPC authoritatively declares
				// which types it owns. See
				// forge/docs/design/2026-10-24/sc-plugin-architecture/.
				if strings.Count(resource.Type, ":") >= 2 {
					resources.Resources[resourceName] = resource
					p.Resources[stackName] = resources
					continue
				}
				return nil, errors.Errorf("unknown type %q for resource %q%s", resource.Type, resourceName, unknownTypeHint(resource.Type))
			}
			var err error
			resource.Config, err = fn(&resource.Config)
			if err != nil {
				return nil, errors.Wrapf(err, "failed to read resource %q for stack %q", resourceName, stackName)
			}
			if withDepProviders, ok := resource.Config.Config.(WithDependencyProviders); ok {
				depProviders := withDepProviders.DependencyProviders()
				for name, authCfg := range depProviders {
					procAuthCfg, err := DetectAuthProvider(&authCfg)
					if err != nil {
						return nil, errors.Wrapf(err, "failed to detect auth type for dependency provider %q in resource %q for stack %q", name, resourceName, stackName)
					}
					depProviders[name] = *procAuthCfg
				}
			}
			resources.Resources[resourceName] = resource
		}
	}
	if err := p.ValidateResourceInherit(); err != nil {
		return nil, err
	}
	return p, nil
}

func DetectRegistrarType(p *PerStackResourcesDescriptor) (*PerStackResourcesDescriptor, error) {
	// inherited registrars are resolved later, an empty type means "not configured"
	skip := func(registrar RegistrarDescriptor) bool {
		return registrar.IsInherited() || registrar.Type == ""
	}
	// the bool reports whether the type is known at all, which decides whether an
	// unusable descriptor is returned alongside the error (as it always has been)
	detect := func(registrar RegistrarDescriptor) (RegistrarDescriptor, bool, error) {
		fn, found := providerConfigMapping[registrar.Type]
		if !found {
			// Plugin fall-through — same mechanism as the resource and
			// provisioner-field fall-throughs. A registrar type with `:`
			// prefix is handled by a pre-engine SC plugin's
			// ProvisionRegistrar RPC.
			if strings.Contains(registrar.Type, ":") {
				registrar.Config = pluginFieldConfig(registrar.Type, &registrar.Config)
				return registrar, true, nil
			}
			return registrar, false, errors.Errorf("unknown registrar type %q%s", registrar.Type, unknownTypeHint(registrar.Type))
		}
		config, err := fn(&registrar.Config)
		if err != nil {
			return registrar, true, err
		}
		registrar.Config = config
		return registrar, true, nil
	}

	if !skip(p.Registrar) {
		registrar, known, err := detect(p.Registrar)
		if !known {
			return nil, err
		} else if err != nil {
			return p, err
		}
		p.Registrar = registrar
	}
	for name, registrar := range p.Registrars {
		if skip(registrar) {
			continue
		}
		detected, known, err := detect(registrar)
		if !known {
			return nil, errors.Wrapf(err, "registrar %q", name)
		} else if err != nil {
			return p, errors.Wrapf(err, "registrar %q", name)
		}
		p.Registrars[name] = detected
	}
	return p, nil
}

func DetectTemplatesType(descriptor *ServerDescriptor) (*ServerDescriptor, error) {
	for name, tpl := range descriptor.Templates {
		if tpl.IsInherited() {
			continue
		}
		stackDescriptor, err := DetectTemplateType(tpl)
		if err != nil {
			return descriptor, err
		}
		descriptor.Templates[name] = *stackDescriptor
	}
	return descriptor, nil
}

func DetectTemplateType(tpl StackDescriptor) (*StackDescriptor, error) {
	if fn, found := providerConfigMapping[tpl.Type]; !found {
		return nil, errors.Errorf("unknown template type %q%s", tpl.Type, unknownTypeHint(tpl.Type))
	} else {
		stackDesc := tpl
		var err error
		stackDesc.Config, err = fn(&stackDesc.Config)
		return &stackDesc, err
	}
}

func DetectSecretsType(descriptor *ServerDescriptor) (*ServerDescriptor, error) {
	if descriptor.Secrets.IsInherited() {
		return descriptor, nil
	}
	if descriptor.Secrets.Type == "" { // skip secrets
		return descriptor, nil
	}

	if fn, found := providerConfigMapping[descriptor.Secrets.Type]; !found {
		return nil, errors.Errorf("unknown secrets type %q%s", descriptor.Secrets.Type, unknownTypeHint(descriptor.Secrets.Type))
	} else {
		var err error
		descriptor.Secrets.Config, err = fn(&descriptor.Secrets.Config)
		if err != nil {
			return descriptor, err
		}
	}
	return descriptor, nil
}

func DetectProvisionerType(descriptor *ServerDescriptor) (*ServerDescriptor, error) {
	if descriptor.Provisioner.IsInherited() {
		return descriptor, nil
	}
	if fn, found := providerConfigMapping[descriptor.Provisioner.Type]; !found {
		return nil, errors.Errorf("unknown provisioner type %q", descriptor.Provisioner.Type)
	} else {
		var err error
		descriptor.Provisioner.Config, err = fn(&descriptor.Provisioner.Config)
		if err != nil {
			return descriptor, err
		}
	}
	if fn, found := provisionerConfigMapping[descriptor.Provisioner.Type]; !found {
		return nil, errors.Errorf("unknown provisioner type %q", descriptor.Provisioner.Type)
	} else {
		var err error
		descriptor.Provisioner.provisioner, err = fn(
			descriptor.Provisioner.Config,
			WithFieldConfigReader(ReadProvisionerFieldConfig),
		)
		if err != nil {
			return descriptor, err
		}
	}
	return descriptor, nil
}

func ReadProvisionerFieldConfig(cType string, config *Config) (Config, error) {
	if fn, found := provisionerFieldConfigMapping[cType]; !found {
		// Plugin fall-through — same mechanism as DetectPerStackResourcesType
		// uses for resource types. A provisioner field type with a `:` prefix
		// (sc-plugin:name shape, or similar namespaced token) is routed to a
		// pre-engine SC plugin; the plugin's InitStateStore / InitSecretsProvider
		// RPC takes the raw config. See Addendum C in
		// forge/docs/design/2026-10-24/sc-plugin-architecture/
		// 04-no-destroy-invariant.md.
		if strings.Contains(cType, ":") {
			return pluginFieldConfig(cType, config), nil
		}
		return *config, errors.Errorf("unknown provisioner field config type %q", cType)
	} else {
		return fn(config)
	}
}

// pluginFieldConfig wraps a plugin-provided provisioner-field config in a
// passthrough struct that implements api.StateStorageConfig (and
// api.SecretsProviderConfig via the same interface subset Pulumi actually
// uses — see pkg/clouds/pulumi/login.go). The plugin's actual config lives
// in the inner `raw` field as deserialised YAML; InitStateStoreFunc proxies
// to the plugin which reads it. SC-core-side only needs url + credentials
// to configure the Pulumi workspace.
func pluginFieldConfig(cType string, config *Config) Config {
	raw, _ := config.Config.(map[string]any)
	return Config{Config: &PluginFieldConfig{
		TypeName:    cType,
		Raw:         raw,
		URL:         stringFromMap(raw, "url"),
		Credentials: stringFromMap(raw, "credentials"),
		ProjectID:   stringFromMap(raw, "projectId"),
		Provision:   boolFromMap(raw, "provision"),
	}}
}

func stringFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func boolFromMap(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

// PluginFieldConfig is the SC-core-side carrier for a provisioner-field
// config (state-storage or secrets-provider) that a plugin owns. Implements
// api.StateStorageConfig and api.AuthConfig minimally; the plugin itself
// has the authoritative view of its config via its own InitStateStore RPC.
type PluginFieldConfig struct {
	TypeName    string         `json:"type" yaml:"type"`
	Raw         map[string]any `json:"-" yaml:"-"`
	URL         string         `json:"url" yaml:"url"`
	Credentials string         `json:"credentials" yaml:"credentials"`
	ProjectID   string         `json:"projectId" yaml:"projectId"`
	Provision   bool           `json:"provision" yaml:"provision"`
}

func (p *PluginFieldConfig) ProviderType() string { return p.TypeName }

// Zones implements RegistrarZonesAware for a plugin-owned registrar.
//
// Without this, no registrar config that core holds as an OPAQUE
// PluginFieldConfig can report its zones — and in the SHIPPED binary
// that is every plugin-owned registrar, because `cmd/sc` links no
// plugin's Go module at all (plugins are reached over hashicorp/go-plugin
// gRPC). `declaredZones` (pkg/clouds/pulumi/registrars.go) therefore read
// no zones, `multiRegistrar.forDomain` could not match, and every domain
// fell through to whichever registrar is marked `default: true`.
//
// That is what broke the 2026-11-09 `.ru` landing: with Cloudflare as the
// fleet's default, `simple-forge.ru` routed to CLOUDFLARE, so
//
//   - the cloudflare plugin was asked to serve it and answered
//     `error retrieving zone ID for domain "simple-forge.ru": 0 found`;
//   - and `provisionDomainRegistrar` computed `regType = cloudflare`,
//     found that the YANDEX plugin does not serve that type, took its
//     early return, and the yandex plugin refused with `no yc-dns
//     registrar initialised that serves "simple-forge.ru"`.
//
// Fixed by this method; `.ru` deployed green on v2026.11.45 with both
// preview and deploy logging `initialising yandex registrar for zone
// "simple-forge.ru"` → `ready; main domain is "simple-forge.ru"`.
//
// A WARNING for anyone re-measuring this in a test. A test binary in
// `pkg/clouds/pulumi` sees `yc-dns` as a TYPED *yandex.RegistrarConfig,
// not as an opaque config, because a sibling test file
// (plugin_inputs_test.go) imports `sc-plugin-yandex/api` and that
// registers the typed decoder. The shipped binary does not:
//
//	go list -deps ./cmd/sc              | grep -c sc-plugin-yandex  -> 0
//	go list -deps -test ./pkg/clouds/pulumi | grep sc-plugin-yandex -> api
//
// So a local test can show this bug as already-fixed when production has
// it, which is exactly what happened mid-investigation and briefly cost
// this fix a wrongful retraction. Measure the import graph before trusting
// a Go type observed in a test.
//
// The information was never missing — `Raw` carries the operator's
// `zoneName:` verbatim. Nothing read it.
//
// Both spellings are accepted because both are in use: a single
// `zoneName:` (cloudflare, yc-dns) and a `zones:` list. A registrar that
// declares neither returns nil and keeps the old behaviour — it can
// still be the stack's only registrar, or its default.
func (p *PluginFieldConfig) Zones() []string {
	if p == nil || len(p.Raw) == 0 {
		return nil
	}
	var zones []string
	if zone := stringFromMap(p.Raw, "zoneName"); zone != "" {
		zones = append(zones, zone)
	}
	// A list value arrives as []any from the YAML decoder; []string only
	// if some caller built the map in Go. Accept both rather than depend
	// on which did.
	switch list := p.Raw["zones"].(type) {
	case []string:
		for _, zone := range list {
			if zone != "" {
				zones = append(zones, zone)
			}
		}
	case []any:
		for _, item := range list {
			if zone, ok := item.(string); ok && zone != "" {
				zones = append(zones, zone)
			}
		}
	}
	return zones
}

// CredentialsValue returns the string the placeholder resolver substitutes
// for `${auth:<name>}`. Two shapes:
//
//   - `.Credentials` is non-empty — a `credentials: "…"` key was declared
//     in YAML (state-storage / secrets-provider form) — return it verbatim.
//   - `.Credentials` is empty but `.Raw` has entries — this is an AUTH
//     block (aws-token, yc-service-account, cloudru-access-key, …). The
//     pre-A3 typed AuthConfig impls returned `api.AuthToString(r)` in this
//     case — a JSON serialisation of the whole struct — so a downstream
//     plugin decoding `credentials: "…"` could parse the full account
//     config. Mirror that here by marshalling Raw.
//
// Returns empty string only when there is genuinely no credential
// material to expand (ambient-credential path; UsesAmbientCredentials
// relies on this).
func (p *PluginFieldConfig) CredentialsValue() string {
	if p.Credentials != "" {
		return p.Credentials
	}
	if len(p.Raw) == 0 {
		return ""
	}
	// Omit the `type` key from the serialised auth blob — plugin-side
	// decoders unmarshal into their typed AccountConfig which does not
	// declare it, and an unknown JSON key either errors out (strict
	// decoders) or clutters the blob (lenient ones). The same trimming
	// is what api.AuthToString did for the pre-A3 typed structs.
	//
	// Coerce int/float values to strings along the way: YAML unmarshals
	// an unquoted `account: 123456789012` as a number, and the plugin's
	// typed AccountConfig has `Account string` — json.Unmarshal of a
	// JSON number into a string field errors with
	// "json: cannot unmarshal number into Go struct field AccountConfig.account
	// of type string". Live-caught on forge-runtime isolated verify
	// run 41728259367 (2026-11-03). AWS/YC/Cloudru auth fields are
	// string-typed on every typed AccountConfig struct, so coercing
	// numeric scalars to strings restores the lenient semantics the
	// pre-A3 typed unmarshal had (Go's encoding/yaml coerces numbers
	// into string fields silently; encoding/json does not).
	trimmed := make(map[string]any, len(p.Raw))
	for k, v := range p.Raw {
		if k == "type" {
			continue
		}
		trimmed[k] = coerceToStringIfScalarNumber(v)
	}
	b, err := json.Marshal(trimmed)
	if err != nil {
		return ""
	}
	return string(b)
}

// coerceToStringIfScalarNumber turns YAML-parsed numeric scalars into
// their string representation so a downstream json.Unmarshal into a
// string field doesn't fail. Preserves non-number types (bool, nested
// map/slice) unchanged — those decoders handle themselves. Nested maps
// are walked recursively because nested credential blocks (e.g. a
// config-under-config shape) carry the same hazard.
//
// Open class worth naming (breadcrumb, not a TODO — this function
// cannot close the class without the target's Go type): a `string`
// field whose content is itself structured — a stringified JSON object,
// an inline JSON array, a serialized map. Known instances:
//
//   - Number-as-string: fixed by the branches above after forge-conductor
//     isolated verify run 41728259367 (nested `accountId` numeric).
//   - Object-as-string: measured against sc-plugin-mws's
//     `AccountConfig.ServiceAccountAuthorizedKey` (verbatim authorized-key
//     JSON document), 2026-11-06. See
//     forge/docs/design/2026-11-01/plugin-extraction-playbook/ Trap 20.
//
// The timing is what makes it a trap, not the message. This coercer
// only ever runs on the OPAQUE path — `PluginFieldConfig.CredentialsValue()`
// is its sole caller, and `PluginFieldConfig` is produced only by
// `pluginOwnedWrappingDecoder` (`mapping.go`). So the numeric branches
// above are an opaque-path repair for leniency the TYPED path gets free
// from yaml.v3 (measured: `project: 123456789012` into a `string` field
// yields `err=<nil>, "123456789012"`).
//
// For structured content there is no repair available here: `Raw` is
// `map[string]any`, there is no string-typed field for core to reject
// against, and the nested object lands verbatim in the JSON handed to
// the plugin. It is refused plugin-side at `api.ConvertAuth` AFTER the
// state-store lock is taken and Pulumi has spun up, in a different
// process. That is the trap 19 class ("validation that stops running")
// concretised for fields the plugin never wrote.
//
// The typed path refuses the same tree at parse time but reports
// `line N: cannot unmarshal !!map into string` — no field name, and
// N indexes the marshalled intermediate (`map[string]any` → `yaml.Marshal`
// → `yaml.Unmarshal`, `mapping.go`) rather than the operator's file,
// so on a large auth tree it is an actively misleading locator. The
// opaque path's `AccountConfig.<field> of type string` message is
// strictly more useful for *identifying* the field, just not for
// knowing *when* to fix it.
//
// Mitigation anchor is plugin-side: the plugin's own raw-tree decode
// must call `Validate()` on the typed config as it decodes. Core
// cannot fix this here without knowing the target type, which this
// coercer runs before. Hence the breadcrumb.
func coerceToStringIfScalarNumber(v any) any {
	switch x := v.(type) {
	case int:
		return fmt.Sprintf("%d", x)
	case int32:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case float32:
		return fmt.Sprintf("%v", x)
	case float64:
		// Preserve integer-valued floats as integer strings
		// (`123` not `123.0`) — AWS account IDs are integer-looking
		// strings, and `123.0` doesn't round-trip through
		// AccountConfig.Account.
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%v", x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = coerceToStringIfScalarNumber(v)
		}
		return out
	default:
		return v
	}
}

func (p *PluginFieldConfig) ProjectIdValue() string {
	if p.ProjectID != "" {
		return p.ProjectID
	}
	// Auth-shape configs often carry account/projectId in Raw.
	if v := stringFromMap(p.Raw, "projectId"); v != "" {
		return v
	}
	return stringFromMap(p.Raw, "account")
}

func (p *PluginFieldConfig) StorageUrl() string { return p.URL }

// KeyUrl is the secrets-provider key reference. A plugin-owned provider used
// with `provision: false` names its key in `keyName` (the typed gcp-kms and
// aws-kms configs returned it from KeyUrl), so fall back to it when no `url`
// is set; otherwise login fails with "secrets provider key url is empty".
func (p *PluginFieldConfig) KeyUrl() string {
	if p.URL != "" {
		return p.URL
	}
	return stringFromMap(p.Raw, "keyName")
}
func (p *PluginFieldConfig) IsProvisionEnabled() bool { return p.Provision }
func (p *PluginFieldConfig) UsesAmbientCredentials() bool {
	return p.Credentials == "" && len(p.Raw) == 0
}

// DnsRecords implements api.RegistrarConfig for plugin-owned registrars
// (cloudflare, cloudru-dns, yc-dns, …). Reads the `dnsRecords` list out
// of the Raw map that pluginOwnedWrappingDecoder preserved — the plugin
// bus's RegistrarConfig type-assertion at
// pkg/clouds/pulumi/plugin_sidecars.go:382 required this method, and
// without it operator-declared `dnsRecords:` entries on a plugin-owned
// registrar were silently dropped on the wire. Live-caught 2026-11-03
// against sc-plugin-cloudflare v2026.11.02-8b9eb75: a navizon-infra
// server.yaml with four `dnsRecords:` entries completed `sc provision`
// as `Resources: 2 unchanged` and never emitted any
// `cloudflare:index/record:Record`.
//
// The `type` key is consulted first for the DnsRecord type field; a
// `proxied` key arrives from YAML as `bool` but the bus serialises the
// whole map through JSON, which keeps bools as bools in map[string]any,
// so no extra parsing is needed for this scalar — the map[string]any
// unmarshal path keeps them bool-typed.
func (p *PluginFieldConfig) DnsRecords() []DnsRecord {
	raw, ok := p.Raw["dnsRecords"]
	if !ok {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]DnsRecord, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rec := DnsRecord{
			Name:    stringFromMap(m, "name"),
			Type:    stringFromMap(m, "type"),
			Value:   stringFromMap(m, "value"),
			Proxied: boolFromMap(m, "proxied"),
		}
		if pr, ok := m["priority"]; ok {
			switch v := pr.(type) {
			case float64:
				p := int(v)
				rec.Priority = &p
			case int:
				p := v
				rec.Priority = &p
			case int64:
				p := int(v)
				rec.Priority = &p
			}
		}
		out = append(out, rec)
	}
	return out
}

// MarshalJSON merges the Raw map with the typed fields so the plugin bus
// (pkg/clouds/pulumi.serializeConfigToInputs → json.Marshal → gRPC
// InputValue tree) carries the full operator-declared config, not just
// the four typed slots.
//
// Two reasons this is needed. First, Raw holds operator-declared keys
// that have no typed slot — `bucketName` on state-storage, `keyName` on
// secrets-provider — and without merging them the plugin never sees
// them (`Raw` carries `json:"-"`). Second, the placeholder resolver
// (pkg/provisioner/placeholders) walks the typed fields BOTH as struct
// fields AND via the Raw map; both end up with resolved values post-
// Resolve. Merging in this order (Raw first, typed fields override)
// means a stray stale value in Raw is beaten by the typed field, so a
// re-run after an edit cannot ship pre-resolution data.
//
// Live-caught 2026-11-03 on forge-conductor isolated verify run
// 41680853191: plugin received `credentials: "${auth:aws}"` because
// json.Marshal(*PluginFieldConfig) only emitted the four typed fields,
// and the resolver's path to one of them was obstructed by an
// unexported ancestor. Merging via Raw sidesteps that walker-path
// fragility: whichever route the resolver takes, the plugin bus sees
// the resolved value.
func (p *PluginFieldConfig) MarshalJSON() ([]byte, error) {
	merged := map[string]any{}
	for k, v := range p.Raw {
		merged[k] = v
	}
	// Typed fields override Raw. Non-zero check matches the semantics the
	// receiving plugin expects: an unset credentials/url/projectId is
	// omitted entirely so the plugin's own default (ambient creds, etc.)
	// applies rather than being overridden by an empty string.
	if p.TypeName != "" {
		merged["type"] = p.TypeName
	}
	if p.URL != "" {
		merged["url"] = p.URL
	}
	if p.Credentials != "" {
		merged["credentials"] = p.Credentials
	}
	if p.ProjectID != "" {
		merged["projectId"] = p.ProjectID
	}
	// Provision is a bool — merge it unconditionally; its zero (false) is
	// a legitimate value, and Raw may or may not carry it.
	if _, present := merged["provision"]; !present {
		merged["provision"] = p.Provision
	} else if p.Provision {
		// Only override when the typed field says true; false in the typed
		// slot is the zero value and should not clobber a Raw-declared
		// explicit true.
		merged["provision"] = true
	}
	return json.Marshal(merged)
}

// MarshalYAML mirrors MarshalJSON for the yaml.v3 path. Parent-stack
// provisioning (pkg/clouds/pulumi/provision.go) `yaml.Marshal`s each
// StackDescriptor into a Pulumi-exported secret the child deploy later
// reads back via `yaml.Unmarshal`. Without a MarshalYAML, the default
// struct-tag path honours `yaml:"-"` on Raw and emits only the four
// typed slots — operator-declared keys that have no typed counterpart
// (`accountId`, `bucketName`, `zoneName`, …) silently disappear from
// the state, and the child deploy dials the plugin with an empty
// `accountId` → `ToPagesConfig` → `accountId is empty`.
//
// Live-caught 2026-11-03 on navizon's cloudflare-static-website
// isolated-stack child deploy. Diagnosed by navizon session; same
// merge semantics as MarshalJSON.
func (p *PluginFieldConfig) MarshalYAML() (interface{}, error) {
	merged := map[string]any{}
	for k, v := range p.Raw {
		merged[k] = v
	}
	if p.TypeName != "" {
		merged["type"] = p.TypeName
	}
	if p.URL != "" {
		merged["url"] = p.URL
	}
	if p.Credentials != "" {
		merged["credentials"] = p.Credentials
	}
	if p.ProjectID != "" {
		merged["projectId"] = p.ProjectID
	}
	if _, present := merged["provision"]; !present {
		merged["provision"] = p.Provision
	} else if p.Provision {
		merged["provision"] = true
	}
	return merged, nil
}
