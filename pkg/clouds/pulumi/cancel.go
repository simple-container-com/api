// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"

	"github.com/pkg/errors"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger/color"
)

func (p *pulumi) CancelStack(ctx context.Context, cfg *api.ConfigFile, stack api.Stack, params api.StackParams) error {
	// Same pre-engine load as OutputsStack and for the same reason — cancel
	// has to reach the backend to clear the lock, and a plugin-owned
	// state storage only has a URL once its sidecar has run InitStateStore.
	// Fixed alongside outputs rather than after its own incident: cancel is
	// what an operator reaches for when a deploy is already wedged, so it
	// failing with `diy URL  has an illegal prefix` lands at the worst
	// possible moment.
	// Cache-aware: only plugins whose cached schema advertises state-store or
	// secrets-provider types contribute to backend open. See the same comment
	// on OutputsStack (preview.go) and
	// forge/docs/roadmap/items/sc-plugin-stack-outputs-latency-full-schema-load.md.
	if err := p.loadPreEnginePluginsForBackend(ctx, stack); err != nil {
		return errors.Wrap(err, "pre-engine plugin load")
	}
	defer p.closePreEnginePlugins()

	if params.Environment != "" && params.StackName != "" {
		// As in deploy: the environments of a stack share the secrets provider of
		// the base stack. Without it, login provisions a new one for the child.
		if _, err := p.selectStack(ctx, cfg, stack); err != nil {
			return errors.Wrapf(err, "failed to get parent stack %q", stack.Name)
		}
		stack = toChildStack(stack, params)
	}
	_, err := p.selectStack(ctx, cfg, stack)
	if err != nil {
		return err
	}
	return p.cancelStack(ctx, cfg)
}

func (p *pulumi) cancelStack(ctx context.Context, cfg *api.ConfigFile) error {
	s, err := p.validateStateAndGetStack(ctx)
	if err != nil {
		return err
	}
	stackSource, err := p.prepareStackForOperations(ctx, s.Ref(), cfg, nil)
	if err != nil {
		return err
	}

	p.logger.Info(ctx, "%s", color.RedFmt("Canceling stack %q...", s.Ref().String()))
	err = stackSource.Cancel(ctx)
	if err != nil {
		return err
	}

	if p.secretsStackRef != nil {
		defer p.withPulumiPassphrase(ctx)()
		ssSource, err := auto.UpsertStackInlineSource(ctx, p.secretsStackRef.FullyQualifiedName().String(), cfg.ProjectName, nil)
		if err != nil {
			return err
		}
		p.logger.Info(ctx, "%s", color.RedFmt("Canceling stack %q...", ssSource.Name()))
		err = ssSource.Cancel(ctx)
		if err != nil {
			return err
		}
	}

	return nil
}
