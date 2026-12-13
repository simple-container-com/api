// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"os"

	"github.com/pkg/errors"

	"github.com/pulumi/pulumi/pkg/v3/backend"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

//go:generate ../../../bin/mockery --name Pulumi --output ./mocks --filename pulumi_mock.go --outpkg pulumi_mocks --structname PulumiMock
type Pulumi interface {
	api.Provisioner
}

type pulumi struct {
	logger logger.Logger
	pubKey string

	preProvisionProgram       func(ctx *sdk.Context) error
	backend                   backend.Backend
	stackRef                  backend.StackReference
	secretsStackRef           backend.StackReference
	secretsProviderUrl        string
	secretsProviderPassphrase string
	registrar                 pApi.Registrar
	dnsPreference             *pApi.DnsPreference
	wsOpts                    []auto.LocalWorkspaceOption

	fieldConfigReader api.ProvisionerFieldConfigReaderFunc
	provisionerCfg    *ProvisionerConfig
	configFile        *api.ConfigFile
	project           *workspace.Project

	// preEnginePlugins is populated at the start of every api.Provisioner
	// entry point that reaches the backend — Provision/Deploy/Preview*/
	// Destroy* and, since the `diy URL  has an illegal prefix` fix,
	// Outputs/Cancel too — when stack.Server.Plugins is non-empty. The
	// pre-engine phase registers InitStateStore sidecars from these plugins'
	// Schemas, so SC's login flow picks them up transparently. The in-engine
	// phase (pluginSession, created inside provisionProgram) RE-USES these
	// plugin subprocesses rather than spawning twice. See
	// pkg/clouds/pulumi/plugin_preengine.go.
	preEnginePlugins *preEnginePluginBundle

	// destructiveReplaces is the input-driven-replacement tracker S4 of
	// `cloudflare-plugin-wrong-zone` implements: Pulumi's URN-level
	// no-destroy invariant catches a changed URN, but an unchanged URN
	// with a changed REPLACE-forcing input (zone_id on a cloudflare
	// Record, region on an aws Bucket, …) silently destroys the live
	// resource and re-creates one that points elsewhere. The tracker is
	// populated by processEvent as each ResourcePreEvent arrives during
	// preview; previewStack / previewChildStack fail the operation if
	// it is non-empty, naming the URN and the Keys that forced the
	// replace. Not thread-safe — the event goroutine is single-reader.
	destructiveReplaces []destructiveReplace

	// deleteCandidates and createdURNsByType are the rename half of the
	// same invariant, and they are separate from destructiveReplaces
	// because a rename cannot be judged from a single step. Pulumi
	// matches resources by NAME, so when a name derived from config
	// changes there is no replace to catch: the engine plans an
	// independent OpCreate of the new name and an independent OpDelete
	// of the old one, and only the two together reveal that a live
	// resource is being dropped. Both are accumulated across the whole
	// preview and correlated in drainDestructiveReplaces. Same
	// single-reader assumption as above.
	deleteCandidates  []renameDeleteCandidate
	createdURNsByType map[string][]string

	// previewUnknownReplaces counts replaces the engine planned only because a
	// provider's ID is unknown until apply, and previewChartChildDeletes counts
	// deletes of helm chart children. Both feed api.PreviewResult.Unresolved; see
	// unresolvedPreviewOps. Same single-reader assumption as above.
	previewUnknownReplaces   int
	previewChartChildDeletes int
}

func InitPulumiProvisioner(config api.Config, opts ...api.ProvisionerOption) (api.Provisioner, error) {
	res := &pulumi{
		logger: logger.New(),
	}
	for _, opt := range opts {
		if err := opt(res); err != nil {
			return nil, err
		}
	}
	return readProvisionerFields(config, res)
}

func readProvisionerFields(config api.Config, res *pulumi) (api.Provisioner, error) {
	if res.fieldConfigReader != nil {
		if pConfig, ok := config.Config.(*ProvisionerConfig); ok {
			if stateStorageCfg, err := res.fieldConfigReader(pConfig.StateStorage.Type, &pConfig.StateStorage.Config); err != nil {
				return res, errors.Wrapf(err, "failed to read state storage config")
			} else {
				pConfig.StateStorage.Config = stateStorageCfg
			}
			if secretsProviderCfg, err := res.fieldConfigReader(pConfig.SecretsProvider.Type, &pConfig.SecretsProvider.Config); err != nil {
				return res, errors.Wrapf(err, "failed to read secrets provider config")
			} else {
				pConfig.SecretsProvider.Config = secretsProviderCfg
			}
			config.Config = pConfig
		}
	}
	return res, nil
}

func (p *pulumi) SetConfigReader(f api.ProvisionerFieldConfigReaderFunc) {
	p.fieldConfigReader = f
}

func (p *pulumi) ProvisionStack(ctx context.Context, cfg *api.ConfigFile, stack api.Stack, params api.ProvisionParams) error {
	// Phase 1 of the plugin two-phase lifecycle — see Addendum C in
	// forge/docs/design/2026-10-24/sc-plugin-architecture/04-no-destroy-invariant.md.
	// Pre-engine: spawn plugins, register state-store sidecars BEFORE the
	// engine starts, so login flow can route to them.
	if err := p.loadPreEnginePlugins(ctx, stack); err != nil {
		return errors.Wrap(err, "pre-engine plugin load")
	}
	defer p.closePreEnginePlugins()
	p.grantPluginSecrets(stack, parentResources(stack))

	if err := p.createStackIfNotExists(ctx, cfg, stack); err != nil {
		return errors.Wrapf(err, "failed to create stack %q if not exists", stack.Name)
	}
	return p.provisionStack(ctx, cfg, stack, params)
}

// loadPreEnginePlugins is a no-op when stack has no plugins declared.
func (p *pulumi) loadPreEnginePlugins(ctx context.Context, stack api.Stack) error {
	return p.loadPreEnginePluginsVariant(ctx, stack, false)
}

// loadPreEnginePluginsForBackend is the cache-aware variant used by
// OutputsStack + CancelStack. See preEnginePluginBundle.LoadForBackend for
// the full contract — short version: plugins whose cached schema advertises
// neither state-store nor secrets-provider types are skipped (their sidecars
// don't contribute to backend open), and cache misses fall back to the full
// spawn (preserves the f306d4c2 correctness fix).
//
// Roadmap: forge/docs/roadmap/items/sc-plugin-stack-outputs-latency-full-schema-load.md.
func (p *pulumi) loadPreEnginePluginsForBackend(ctx context.Context, stack api.Stack) error {
	return p.loadPreEnginePluginsVariant(ctx, stack, true)
}

func (p *pulumi) loadPreEnginePluginsVariant(ctx context.Context, stack api.Stack, backendOnly bool) error {
	if len(stack.Server.Plugins) == 0 {
		return nil
	}
	b := newPreEnginePluginBundle(ctx, p.logger)
	var loadErr error
	if backendOnly {
		loadErr = b.LoadForBackend(ctx, stack.Server.Plugins)
	} else {
		loadErr = b.Load(ctx, stack.Server.Plugins)
	}
	if loadErr != nil {
		b.Close()
		return loadErr
	}
	if err := b.RegisterSidecars(); err != nil {
		b.Close()
		return errors.Wrap(err, "register plugin sidecars")
	}
	p.preEnginePlugins = b

	// SC Components parse-time validation (slice 1a of sc-components-platform).
	// Runs AFTER RegisterSidecars so ComponentResourceTypes +
	// ComponentAllowedOverrides reflect every loaded plugin's Schema. Validates
	// every resource declared as a Component (deployTo points at a real
	// template, image is a string, signingKey is ${secret:…}, no disallowed
	// override keys). Louder + earlier than failing at makeResourceSidecar
	// dispatch mid-provision.
	if err := api.ValidateComponentConfigs(&stack.Server, pApi.NewComponentConfigValidator()); err != nil {
		b.Close()
		return errors.Wrap(err, "validate SC component configs")
	}

	// If the provisioner's secrets-provider type is now owned by a plugin
	// sidecar, invoke it to resolve the pulumi provider URL / passphrase.
	// Sets p.secretsProviderUrl + p.secretsProviderPassphrase which
	// prepareStackForOperations consumes. Reads the provisioner config from
	// the stack descriptor directly — p.provisionerCfg isn't populated
	// until login() runs, which happens after this.
	if pCfg, ok := stack.Server.Provisioner.Config.Config.(*ProvisionerConfig); ok {
		if fn, ok := pApi.InitSecretsProviderFuncByType[pCfg.SecretsProvider.Type]; ok {
			url, passphrase, env, err := fn(ctx, p.logger)
			if err != nil {
				return errors.Wrapf(err, "plugin secrets-provider init for %q",
					pCfg.SecretsProvider.Type)
			}
			if url != "" {
				p.secretsProviderUrl = url
			}
			if passphrase != "" {
				p.secretsProviderPassphrase = passphrase
			}
			for k, v := range env {
				if err := os.Setenv(k, v); err != nil {
					p.logger.Warn(ctx, "set env %q from secrets-provider plugin: %v", k, err)
				}
			}
		}
	}
	return nil
}

func (p *pulumi) closePreEnginePlugins() {
	if p.preEnginePlugins != nil {
		p.preEnginePlugins.Close()
		p.preEnginePlugins = nil
	}
}

func (p *pulumi) SetPublicKey(pubKey string) {
	p.pubKey = pubKey
}

func (p *pulumi) DestroyParentStack(ctx context.Context, cfg *api.ConfigFile, parentStack api.Stack, params api.DestroyParams, preview bool) error {
	// Pre-engine plugin load — same as ProvisionStack. Destroy still needs the
	// state-storage sidecar in InitStateStoreFuncByType to find the backend.
	if err := p.loadPreEnginePlugins(ctx, parentStack); err != nil {
		return errors.Wrap(err, "pre-engine plugin load")
	}
	defer p.closePreEnginePlugins()
	p.grantPluginSecrets(parentStack, parentResources(parentStack))

	s, err := p.selectStack(ctx, cfg, parentStack)
	if err != nil {
		return errors.Wrapf(err, "failed to get parent stack %q", parentStack.Name)
	}
	// Pulumi's diy backend returns (nil, nil) from GetStack when the
	// checkpoint blob is gone — the "missing stack" contract preserved at
	// create_stack.go:76-78. For destroy, that matches the user's
	// "idempotent teardown" model: there is nothing to destroy, so log +
	// return nil. Before this guard the caller's `destroyStack` nil-
	// dereferenced `s.Ref()` at destroy.go:26 and panicked — live-caught
	// by sc-components on v2026.11.59 (slice 1d.7 smoke on backup-smoke-1d).
	if s == nil {
		p.logger.Info(ctx, "parent stack %q has no state — nothing to destroy", parentStack.Name)
		return nil
	}
	// Phase 1: pre-destroy hooks also fire on parent-stack destroy so
	// plugin-side cleanup runs symmetrically for infrastructure teardown,
	// not only child-stack deploys.
	return p.destroyStack(ctx, cfg, s, params, p.provisionProgram(parentStack, cfg), preview, p.parentPreDestroyHook(ctx, parentStack, params, preview))
}

func (p *pulumi) DestroyChildStack(ctx context.Context, cfg *api.ConfigFile, parentStack api.Stack, params api.DestroyParams, preview bool) error {
	if err := p.loadPreEnginePlugins(ctx, parentStack); err != nil {
		return errors.Wrap(err, "pre-engine plugin load")
	}
	defer p.closePreEnginePlugins()
	p.grantPluginSecrets(parentStack, consumerComponents(parentStack, params.Environment))

	_, err := p.selectStack(ctx, cfg, parentStack)
	if err != nil {
		return errors.Wrapf(err, "failed to get parent stack %q", parentStack.Name)
	}
	childStack := toChildStack(parentStack, params.StackParams)
	s, err := p.selectStack(ctx, cfg, childStack)
	if err != nil {
		return errors.Wrapf(err, "failed to get child stack %q", childStack.Name)
	}
	// Mirror of the DestroyParentStack guard — if the child's checkpoint
	// blob is gone, selectStack returns (nil, nil) by design and the
	// destroy is a no-op from the user's perspective. Without this guard
	// the `s.Ref().FullyQualifiedName()` call below nil-derefs.
	if s == nil {
		p.logger.Info(ctx, "child stack %q has no state — nothing to destroy", childStack.Name)
		return nil
	}
	program := p.deployStackProgram(childStack, params.StackParams, parentStack.Name, s.Ref().FullyQualifiedName().String())
	return p.destroyStack(ctx, cfg, s, params, program, preview, p.childPreDestroyHook(ctx, childStack, params, preview, func(fullRef string) (auto.OutputMap, error) {
		return p.readStackOutputs(ctx, fullRef)
	}))
}

func (p *pulumi) PreviewStack(ctx context.Context, cfg *api.ConfigFile, parentStack api.Stack, params api.ProvisionParams) (*api.PreviewResult, error) {
	if err := p.loadPreEnginePlugins(ctx, parentStack); err != nil {
		return nil, errors.Wrap(err, "pre-engine plugin load")
	}
	defer p.closePreEnginePlugins()
	p.grantPluginSecrets(parentStack, parentResources(parentStack))

	err := p.createStackIfNotExists(ctx, cfg, parentStack)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get parent stack %q", parentStack.Name)
	}
	return p.previewStack(ctx, cfg, parentStack, params)
}

func (p *pulumi) PreviewChildStack(ctx context.Context, cfg *api.ConfigFile, parentStack api.Stack, params api.DeployParams) (*api.PreviewResult, error) {
	if err := p.loadPreEnginePlugins(ctx, parentStack); err != nil {
		return nil, errors.Wrap(err, "pre-engine plugin load")
	}
	defer p.closePreEnginePlugins()
	p.grantPluginSecrets(parentStack, consumerComponents(parentStack, params.Environment))

	childStack, err := p.initChildStackForDeploy(ctx, cfg, parentStack, params)
	if err != nil {
		return nil, err
	}
	return p.previewChildStack(ctx, cfg, *childStack, params)
}

func (p *pulumi) initChildStackForDeploy(ctx context.Context, cfg *api.ConfigFile, parentStack api.Stack, params api.DeployParams) (*api.Stack, error) {
	_, err := p.selectStack(ctx, cfg, parentStack)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get parent stack %q", parentStack.Name)
	}
	childStack := toChildStack(parentStack, params.StackParams)
	if err = p.createStackIfNotExists(ctx, cfg, childStack); err != nil {
		return nil, errors.Wrapf(err, "failed to create stack %q if not exists", childStack.Name)
	}
	return &childStack, nil
}

func toChildStack(parentStack api.Stack, params api.StackParams) api.Stack {
	return parentStack.ChildStack(pApi.StackNameInEnv(params.StackName, params.Environment))
}

func (p *pulumi) DeployStack(ctx context.Context, cfg *api.ConfigFile, parentStack api.Stack, params api.DeployParams) error {
	// Same two-phase plugin bootstrap as ProvisionStack — see Addendum C of
	// 04-no-destroy-invariant.md. Plugins declared on the PARENT stack are
	// loaded before the engine; the inline deploy program (via pluginSession)
	// re-uses the same clients for in-engine resource dispatch.
	if err := p.loadPreEnginePlugins(ctx, parentStack); err != nil {
		return errors.Wrap(err, "pre-engine plugin load")
	}
	defer p.closePreEnginePlugins()
	p.grantPluginSecrets(parentStack, consumerComponents(parentStack, params.Environment))

	childStack, err := p.initChildStackForDeploy(ctx, cfg, parentStack, params)
	if err != nil {
		return err
	}
	return p.deployStack(ctx, cfg, *childStack, params)
}
