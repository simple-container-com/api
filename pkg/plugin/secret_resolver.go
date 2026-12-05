// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"context"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// SecretSource looks a secret up exactly as a ${secret:NAME} placeholder in
// the current deploy resolves it.
type SecretSource func(name string) (string, bool)

// SecretGrants is the per-deploy state behind ResolveSecret: where values
// come from and which resource names each plugin serves in this deploy.
// Core sets it once the deploy's stack is known; until then every call is
// denied.
type SecretGrants struct {
	mu     sync.RWMutex
	source SecretSource
	served map[string][]string
}

// Set replaces the source and the per-plugin resource names.
func (g *SecretGrants) Set(source SecretSource, served map[string][]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.source = source
	g.served = served
}

// Add grants more resource names to a plugin for the rest of the deploy.
func (g *SecretGrants) Add(pluginName string, resourceNames ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.served == nil {
		g.served = map[string][]string{}
	}
	g.served[pluginName] = append(g.served[pluginName], resourceNames...)
}

func (g *SecretGrants) lookup(pluginName, ref string) (allowed bool, value string, found bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for _, res := range g.served[pluginName] {
		if res != "" && strings.HasPrefix(ref, res+"-") {
			allowed = true
			break
		}
	}
	if !allowed || g.source == nil {
		return allowed, "", false
	}
	value, found = g.source(ref)
	return allowed, value, found
}

// ResolverFor returns the SecretResolver for one spawned plugin. The plugin
// is identified by the callback server instance this resolver is bound to,
// not by anything in the request. warn must never be passed a value.
func (g *SecretGrants) ResolverFor(pluginName string, warn func(format string, args ...any)) SecretResolver {
	return &pluginSecretResolver{plugin: pluginName, grants: g, warn: warn}
}

type pluginSecretResolver struct {
	plugin string
	grants *SecretGrants
	warn   func(format string, args ...any)
}

func (r *pluginSecretResolver) ResolveSecret(_ context.Context, req *scpluginv1.ResolveSecretRequest) (*scpluginv1.ResolveSecretResponse, error) {
	ref := req.GetSecretRef()
	allowed, value, found := r.grants.lookup(r.plugin, ref)
	if !allowed {
		if r.warn != nil {
			r.warn("plugin %q asked for secret %q, which is not named after a resource it serves in this deploy: denied", r.plugin, ref)
		}
		return nil, status.Errorf(codes.PermissionDenied, "plugin %q may not read secret %q", r.plugin, ref)
	}
	if !found {
		return nil, status.Errorf(codes.NotFound, "secret %q is not available to this deploy", ref)
	}
	return &scpluginv1.ResolveSecretResponse{Value: value}, nil
}
