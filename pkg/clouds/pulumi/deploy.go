// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger/color"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

func (p *pulumi) deployStack(ctx context.Context, cfg *api.ConfigFile, stack api.Stack, params api.DeployParams) error {
	s, err := p.validateStateAndGetStack(ctx)
	if err != nil {
		return err
	}
	// Plugin sessions attached by deployStackProgram live until the engine has
	// finished both the preview and the update below — see startPluginSession.
	defer closePluginSessions()
	p.logger.Info(ctx, "%s", color.GreenFmt("Deploying stack %q...", s.Ref().FullyQualifiedName()))
	parentStack := stack.Client.Stacks[params.Environment].ParentStack
	fullStackName := s.Ref().FullyQualifiedName().String()

	stackSource, err := p.prepareStackForOperations(ctx, s.Ref(), cfg, p.deployStackProgram(stack, params.StackParams, parentStack, fullStackName))
	if err != nil {
		return err
	}
	if err := checkRefreshCLI(stackSource.Workspace().PulumiVersion(), params.SkipRefresh); err != nil {
		return err
	}

	if !params.SkipPreview {
		p.logger.Info(ctx, "%s", color.GreenFmt("Preview stack %q...", stackSource.Name()))

		if params.DetailedDiff {
			p.logger.Info(ctx, "🔍 Diff enabled - showing granular changes for nested properties")
		}
		previewResult, err := stackSource.Preview(ctx, p.previewOptions(ctx, ActionContextPreview, params.DetailedDiff)...)
		if err != nil {
			return annotateNullSecretCheckpointError(err)
		}
		if err := destructiveReplaceErrorFrom(p.drainDestructiveReplaces()); err != nil {
			return err
		}
		p.logger.Info(ctx, "%s", color.GreenFmt("Preview summary: \n%s", p.toPreviewResult(stackSource.Name(), previewResult)))
	}
	p.logger.Info(ctx, "%s", color.GreenFmt("Updating stack %q...", stackSource.Name()))
	if timeoutDuration, err := time.ParseDuration(params.Timeouts.ExecutionTimeout); err == nil {
		p.logger.Info(ctx, "%s", color.YellowFmt("Setting timeout on whole execution %q...", timeoutDuration.String()))
		ctxWithTimeout, cancel := context.WithTimeout(ctx, timeoutDuration)
		ctx = ctxWithTimeout
		defer cancel()
	}

	// Read before Up: the outputs of the previous deploy say which
	// components the stack used until now.
	prevOutputs, err := stackSource.Outputs(ctx)
	if err != nil {
		p.logger.Debug(ctx, "read outputs of %q before update: %v", stackSource.Name(), err)
	}
	upRes, err := stackSource.Up(ctx, p.upOptions(ctx, ActionContextDeploy, params.SkipRefresh, params.DetailedDiff)...)
	if err != nil {
		return annotateNullSecretCheckpointError(err)
	}
	updateResult := p.toUpdateResult(stackSource.Name(), upRes)
	p.logger.Info(ctx, "%s", color.GreenFmt("Update summary: %s", updateResult.Brief()))
	p.logger.Debug(ctx, "Update output: \n%s", updateResult.Summary)
	p.releaseDroppedComponents(ctx, stack, params.StackParams, stackSource, droppedComponentUses(prevOutputs, upRes.Outputs), func(fullRef string) (auto.OutputMap, error) {
		return p.readStackOutputs(ctx, fullRef)
	})
	return nil
}

func (p *pulumi) deployStackProgram(stack api.Stack, params api.StackParams, parentStack string, fullStackName string) func(ctx *sdk.Context) error {
	return func(ctx *sdk.Context) error {
		// In-engine plugin session — the deploy twin of provisionProgram's.
		// initRegistrar below, and every plugin-owned resource in this program,
		// dispatches through a sidecar that needs the MonitorProxy address.
		// Teardown is NOT deferred here: deployStack defers
		// closePluginSessions, because the ApplyTWithContext at the bottom of
		// this func dispatches after the RunFunc has returned.
		if err := p.startPluginSession(ctx); err != nil {
			return err
		}

		stackClientDesc := stack.Client.Stacks[params.Environment]
		parentEnv, templateName := deployTemplateName(stack, params.Environment)
		if templateName == "" {
			return errors.Errorf("no template configured for stack %q in env %q", parentStack, params.Environment)
		}

		parentFullReference := pApi.ExpandStackReference(parentStack, p.provisionerCfg.Organization, p.configFile.ProjectName)
		parentNameOnly := pApi.CollapseStackReference(parentFullReference)

		// get template from parent
		templateRef := stackDescriptorTemplateName(parentFullReference, templateName)
		var stackDesc api.StackDescriptor
		stackDescYaml, err := pApi.GetValueFromStack[string](ctx, fmt.Sprintf("%s-template", parentFullReference), parentFullReference, templateRef, true)
		if err != nil {
			return errors.Wrapf(err, "failed to get template descriptpor for stack %q in %q", parentStack, params.Environment)
		}
		if stackDescYaml == "" {
			return errors.Errorf("no template descriptor for stack %q in %q, consider re-provisioning of parent stack", parentStack, params.Environment)
		}
		err = yaml.Unmarshal([]byte(stackDescYaml), &stackDesc)
		if err != nil {
			return errors.Wrapf(err, "failed to serialize template's %q descriptor", templateName)
		}

		stackDir := params.StackDir

		if stackDir == "" {
			// assuming stack's directory is related to stacks
			if params.StacksDir == "" {
				return errors.Errorf("either single stack's or all stacks directory must be specified")
			}
			stackDir = filepath.Join(params.StacksDir, params.StackName)
		}

		clientStackDesc, err := api.PrepareClientConfigForDeploy(ctx.Context(), stackDir, fullStackName, stackDesc, stackClientDesc)
		if err != nil {
			return errors.Wrapf(err, "failed to prepare client descriptor for deploy for stack %q in env %q", fullStackName, params.Environment)
		}

		dnsPreference := &pApi.DnsPreference{}
		if a, dnsAware := clientStackDesc.Config.Config.(api.DnsConfigAware); dnsAware {
			dnsPreference.BaseZone = a.OverriddenBaseZone()
		}
		// Thread the preference onto p so getProvisionParams can include it
		// in ProvisionParams.DnsPreference — the plugin-bus sidecar needs
		// it to resolve the active registrar's plugin coords for the
		// deploying stack's base zone (D8 PeerInvoke bridge).
		p.dnsPreference = dnsPreference
		if err = p.initRegistrar(ctx, stack, dnsPreference); err != nil {
			return errors.Wrapf(err, "failed to init registrar for stack %q in env %q", fullStackName, params.Environment)
		}

		uses := orderedUses(clientStackDesc.Config.Config)
		ctx.Export(usedComponentsOutput, sdk.ToStringArray(componentUses(stack, parentEnv, uses)))

		var dependsOnResourcesList []api.StackConfigDependencyResource
		if info, withDependsOnResources := clientStackDesc.Config.Config.(api.WithDependsOnResources); withDependsOnResources {
			dependsOnResourcesList = append(dependsOnResourcesList, info.DependsOnResources()...)
		}
		p.logger.Debug(ctx.Context(), "converted compose to cloud compose input: %q", clientStackDesc)

		collector := pApi.NewComputeContextCollector(ctx.Context(), p.logger, stack.Name, parentEnv)

		// A client stack provisions no siblings, so a `${resource:<cluster>.kubeconfig}`
		// reference inside a used resource (a database's Kubernetes provider, a
		// component's registration tunnel) is resolved from the parent's exports.
		usesOutputs, err := parentClusterOutputs(ctx, stack, parentEnv, parentFullReference, uses...)
		if err != nil {
			return errors.Wrapf(err, "failed to read parent cluster outputs for stack %q", stack.Name)
		}

		// for resources that are listed in "uses" for stack
		for _, resName := range uses {
			p.logger.Info(ctx.Context(), "stack uses resource %q from env %q", resName, parentEnv)
			if err := p.processResourceDependency(ctx, stack, params, dependencyResourceParams{
				resName: resName,
				resEnv:  parentEnv,

				stackDescriptor: clientStackDesc,
				collector:       collector,
				parentStackName: parentNameOnly,
				stackEnv:        params.Environment,
				parentStackRef:  parentFullReference,
				usesResource:    true,

				resourceOutputs: usesOutputs,
			}); err != nil {
				return errors.Wrapf(err, "failed to process used resource %q for stack %q", resName, stack.Name)
			}
		}
		// for resources that are listed in "dependencies" for stack
		for _, dependency := range dependsOnResourcesList {
			// in case we need to depend on resource from a stack within the specific environment
			dependencyEnv := lo.If(dependency.Env != nil, lo.FromPtr(dependency.Env)).Else(params.Environment)
			p.logger.Info(ctx.Context(), "stack depends on resource %q of stack %q from env %q", dependency.Resource, dependency.Owner, dependencyEnv)
			if err := p.processResourceDependency(ctx, stack, params, dependencyResourceParams{
				resName:       dependency.Resource, // name of the base resource
				resEnv:        parentEnv,           // environment where base resource is declared (in server.yaml)
				dependencyEnv: dependencyEnv,       // environment for which the resource is consumed (if differs from stack's env)

				stackDescriptor:   clientStackDesc,
				collector:         collector,
				parentStackName:   parentNameOnly,
				stackEnv:          params.Environment,
				parentStackRef:    parentFullReference,
				dependsOnResource: &dependency,
			}); err != nil {
				return errors.Wrapf(err, "failed to process dependency resource %q for stack %q", dependency.Resource, stack.Name)
			}
		}

		deployOut := sdk.ToArrayOutput(collector.Outputs()).ApplyTWithContext(ctx.Context(), func(args []any) (string, error) {
			// resolve resource-dependent client placeholders that have remained after initial resolve of basic values
			if err := collector.ResolvePlaceholders(&clientStackDesc.Config.Config); err != nil {
				p.logger.Error(ctx.Context(), "failed to resolve placeholders for secrets in stack %q in %q: %v", stack.Name, params.Environment, err)
				return "failure", errors.Wrapf(err, "failed to resolve placeholders for secrets in stack %q in %q", stack.Name, params.Environment)
			}

			resDesc := api.ResourceDescriptor{
				Type:   clientStackDesc.Type,
				Name:   fullStackName,
				Config: clientStackDesc.Config,
			}

			provisionParams, err := p.getProvisionParams(ctx, stack, resDesc, params.Environment, "", nil)
			if err != nil {
				p.logger.Error(ctx.Context(), "failed to init provision params for %q: %v", resDesc.Type, err)
				return "failure", errors.Wrapf(err, "failed to init provision params for %q", resDesc.Type)
			}
			provisionParams.ComputeContext = collector
			provisionParams.StackDescriptor = clientStackDesc
			provisionParams.ParentStack = &pApi.ParentInfo{
				StackName:     parentNameOnly,
				ParentEnv:     parentEnv,
				StackEnv:      params.Environment,
				FullReference: parentFullReference,
			}

			if fnc, ok := pApi.ProvisionFuncByType[resDesc.Type]; !ok {
				p.logger.Error(ctx.Context(), "unknown resource type %q", resDesc.Type)
				return "failure", errors.Errorf("unknown resource type %q", resDesc.Type)
			} else if _, err := fnc(ctx, stack, api.ResourceInput{
				Descriptor:  &resDesc,
				StackParams: &params,
			}, provisionParams); err != nil {
				p.logger.Error(ctx.Context(), "failed to provision stack %q in env %q: %v", fullStackName, params.Environment, err)
				return "failure", errors.Wrapf(err, "failed to provision stack %q in env %q", fullStackName, params.Environment)
			}
			return "success", nil
		})
		ctx.Export(fmt.Sprintf("%s-%s-outcome", params.StackName, params.Environment), deployOut)
		return nil
	}
}

// deployTemplateName resolves which parent template a client deploy targets,
// and the parent environment it is read from: the client.yaml `template:` when
// set, else the parent's `resources.<parentEnv>.template`. `parentEnv:` in
// client.yaml overrides the stack's own environment. The descriptor read under
// this name is what ComputeProcess's template_type is taken from, so the
// fallback applies there too.
func deployTemplateName(stack api.Stack, env string) (parentEnv, templateName string) {
	stackClientDesc := stack.Client.Stacks[env]
	parentEnv = env
	if stackClientDesc.ParentEnv != "" {
		parentEnv = stackClientDesc.ParentEnv
	}
	templateName = stack.Server.Resources.Resources[parentEnv].Template
	if stackClientDesc.Template != "" {
		templateName = stackClientDesc.Template
	}
	return parentEnv, templateName
}

type dependencyResourceParams struct {
	resName           string // name of the resource in parent stack
	resEnv            string // this is where the resource should be declared in parent stack
	dependencyEnv     string // dependency resource should be taken from this env (usually same as resEnv)
	collector         pApi.ComputeContextCollector
	stackDescriptor   *api.StackDescriptor
	parentStackName   string
	stackEnv          string
	parentStackRef    string
	dependsOnResource *api.StackConfigDependencyResource
	usesResource      bool
	// resourceOutputs are the sibling-resource outputs the used
	// resource's processor may read to find what it is wiring (the
	// deployed endpoint URL of a component, say). Set only on the
	// parent-stack `uses:` path, where the siblings have just been
	// provisioned in this same program; nil on the client-stack path,
	// which is the pre-existing behaviour.
	resourceOutputs pApi.ResourcesOutputs
}

func (p *pulumi) processResourceDependency(ctx *sdk.Context, stack api.Stack, params api.StackParams, dep dependencyResourceParams) error {
	// A resource the parent env only declares as an `inherit: <env>` placeholder
	// is provisioned, and its exports are keyed, by the env that owns it, so
	// everything below that reads the parent stack goes to that env. The
	// consumer's own env (dep.stackEnv) is untouched: it stays the tenant identity.
	depResource, ownerEnv, found := stack.Server.Resources.ResolveResource(dep.resEnv, dep.resName)
	if found && ownerEnv != dep.resEnv {
		p.logger.Info(ctx.Context(), "resource %q of env %q is inherited from env %q", dep.resName, dep.resEnv, ownerEnv)
		dep.resEnv = ownerEnv
	}
	resParentStackInfo := &pApi.ParentInfo{
		StackName:         dep.parentStackName,
		ParentEnv:         dep.resEnv,
		ResourceEnv:       dep.dependencyEnv,
		FullReference:     dep.parentStackRef,
		StackEnv:          dep.stackEnv,
		DependsOnResource: dep.dependsOnResource,
		UsesResource:      dep.usesResource,
	}
	parentStackParams := params.CopyForParentEnv(dep.resEnv)

	if depResource.Name == "" {
		depResource.Name = dep.resName
	}
	suffix := lo.If(dep.dependsOnResource != nil, lo.FromPtr(dep.dependsOnResource).Name).Else("")
	if fnc, ok := pApi.ComputeProcessorFuncByType[depResource.Type]; !ok {
		p.logger.Info(ctx.Context(), "could not find compute processor for resource %q of type %q, skipping...", dep.resName, depResource.Type)
		return nil
	} else if provisionParams, err := p.getProvisionParams(ctx, stack, depResource, dep.resEnv, suffix, dep.resourceOutputs); err != nil {
		p.logger.Warn(ctx.Context(), "failed to get provision params for resource %q of type %q in stack %q: %q", dep.resName, depResource.Type, stack.Name, err.Error())
		return nil
	} else {
		provisionParams.ParentStack = resParentStackInfo
		provisionParams.StackDescriptor = dep.stackDescriptor
		// Nil for a plugin-dispatched type, which owns its provider inside the
		// plugin's own pctx (see getProvisionParams, Addendum H) — there is no
		// core-side handle to wait on. AddDependency drops it; a nil left in
		// the dependency slice panics sdk.DependsOn at the next registration.
		dep.collector.AddDependency(provisionParams.Provider)
		provisionParams.ComputeContext = dep.collector
		provisionParams.ResourceOutputs = dep.resourceOutputs
		res, err := fnc(ctx, stack, api.ResourceInput{
			Descriptor:  &depResource,
			StackParams: parentStackParams,
		}, dep.collector, provisionParams)
		if err != nil {
			return errors.Wrapf(err, "failed to process compute context for resource %q of env %q", dep.resName, dep.resEnv)
		}
		if res == nil {
			return errors.Errorf("failed to process compute context for resource %q of env %q: result is empty", dep.resName, dep.resEnv)
		}
	}
	return nil
}

// orderedUses returns `uses:` in declaration order, deduplicated. Component
// resources read env emitted by siblings listed before them, so the walk
// must be deterministic.
func orderedUses(cfg any) []string {
	a, ok := cfg.(api.ResourceAware)
	if !ok {
		return nil
	}
	return lo.Uniq(a.Uses())
}
