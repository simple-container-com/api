// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"fmt"

	"github.com/pkg/errors"
	"github.com/samber/lo"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/docker"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// ownerRegistryName spells the registry's name the way its provider exported it:
// suffixed with the env that declares the real resource, which is not parentEnv when
// parentEnv only holds an `inherit: <env>` placeholder.
func ownerRegistryName(resources api.PerStackResourcesDescriptor, parentEnv, registryResource string) (string, error) {
	_, ownerEnv, found := resources.ResolveResource(parentEnv, registryResource)
	if !found {
		return "", errors.Errorf("registry resource %q is not declared in env %q of the parent stack (directly or through `inherit`)", registryResource, parentEnv)
	}
	return fmt.Sprintf("%s--%s", registryResource, ownerEnv), nil
}

// resolveRegistryResource reads the login of the container-registry resource a
// `kubernetes-cloudrun` template names. A client stack reads it from the parent
// stack's outputs, off the env that actually provisions the registry: the resource
// may be an `inherit: <env>` placeholder in the consumer's parent env, and exports are
// keyed by the owner. A Component deployed in the cluster-owning stack reads it from
// the sibling resource's outputs instead.
func resolveRegistryResource(ctx *sdk.Context, stack api.Stack, input api.ResourceInput, params pApi.ProvisionParams, registryResource string) (docker.RegistryCredentials, error) {
	if params.ParentStack == nil {
		creds, err := ReadRegistryFromSibling(input.ToResName(registryResource), registryResource, params.ResourceOutputs)
		switch {
		case err == nil:
			return creds, nil
		case ctx.DryRun():
			// A registry created by this very update has published nothing yet.
			params.Log.Warn(ctx.Context(), "registry %q has not published its login yet (preview): %v", registryResource, err)
			return docker.RegistryCredentials{DockerRegistryURL: lo.ToPtr("registry.preview.invalid/" + registryResource)}, nil
		default:
			return creds, errors.Wrapf(err, "registry %q for component %q", registryResource, input.Descriptor.Name)
		}
	}

	parentEnv := params.ParentStack.ParentEnv
	if parentEnv == "" {
		parentEnv = input.StackParams.Environment
	}
	registryName, err := ownerRegistryName(stack.Server.Resources, parentEnv, registryResource)
	if err != nil {
		return docker.RegistryCredentials{}, err
	}
	suffix := lo.If(params.ParentStack.DependsOnResource != nil, "--"+lo.FromPtr(params.ParentStack.DependsOnResource).Name).Else("")
	fullParentReference := params.ParentStack.FullReference
	params.Log.Info(ctx.Context(), "Getting registry %q from parent stack %q (%q)", registryName, fullParentReference, suffix)
	creds, err := ReadRegistryFromParent(registryName, func(outName string, secret bool) (string, error) {
		return pApi.GetValueFromStack[string](ctx,
			fmt.Sprintf("%s%s-%s", registryName, suffix, outName),
			fullParentReference, outName, secret)
	})
	if err != nil {
		return creds, errors.Wrapf(err, "registry %q for stack %q", registryResource, input.StackParams.StackName)
	}
	return creds, nil
}

// ReadRegistryFromParent assembles the registry credentials a parent stack's
// container-registry resource published. read is GetValueFromStack with its stack
// reference bound; it is a parameter so the rules below are testable without a
// Pulumi engine.
//
// GetValueFromStack returns the zero value and NO error for an output that does not
// exist, so every emptiness check here is the only thing standing between a
// misspelled or not-yet-provisioned registry and an image tagged "/app:latest".
func ReadRegistryFromParent(registryName string, read func(outName string, secret bool) (string, error)) (docker.RegistryCredentials, error) {
	var creds docker.RegistryCredentials

	get := func(outName string, secret bool) (string, error) {
		v, err := read(outName, secret)
		if err != nil {
			return "", errors.Wrapf(err, "failed to read output %q", outName)
		}
		return v, nil
	}

	urlOut := ToRegistryUrlExport(registryName)
	url, err := get(urlOut, false)
	if err != nil {
		return creds, err
	}
	if url == "" {
		return creds, errors.Errorf("output %q is empty in the parent stack: either `registryResource` is named differently from the registry resource, or the registry's provider does not export it (see the registry output contract in pkg/clouds/pulumi/kubernetes/names.go), or it has not been provisioned yet", urlOut)
	}
	creds.DockerRegistryURL = &url

	// Credentials are optional as a pair, the way RegistryRequiresAuth reads them: a
	// registry that needs none exports neither. One without the other is a provider
	// bug, reported here instead of as a 401 at image-pull time.
	pushUser, pushPass, err := readPair(get, ToRegistryUsernameExport(registryName), ToRegistryPasswordExport(registryName))
	if err != nil {
		return creds, err
	}
	creds.DockerRegistryUsername, creds.DockerRegistryPassword = pushUser, pushPass

	pullUser, pullPass, err := readPair(get, ToRegistryPullUsernameExport(registryName), ToRegistryPullPasswordExport(registryName))
	if err != nil {
		return creds, err
	}
	creds.DockerRegistryPullUsername, creds.DockerRegistryPullPassword = pullUser, pullPass

	return creds, nil
}

// readPair reads a username (plain) and password (secret) output. Both or neither.
func readPair(get func(string, bool) (string, error), userOut, passOut string) (*string, *string, error) {
	user, err := get(userOut, false)
	if err != nil {
		return nil, nil, err
	}
	pass, err := get(passOut, true)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case user == "" && pass == "":
		return nil, nil, nil
	case user == "" || pass == "":
		return nil, nil, errors.Errorf("outputs %q and %q must be exported together: one is set and the other is empty", userOut, passOut)
	}
	return &user, &pass, nil
}

// ReadRegistryFromSibling is ReadRegistryFromParent for a registry the SAME stack
// provisions (a Component's template, which has no parent stack to read from). The
// registry's provider published its login contract on the resource's outputs, under
// the same names it exports on the stack root; a registry owned by a plugin that
// predates publishing them reads as "output ... is empty", not as a zero credential.
func ReadRegistryFromSibling(registryName, resourceName string, outs map[string]*api.ResourceOutput) (docker.RegistryCredentials, error) {
	pluginOut, err := api.PluginOutputsOf(outs, resourceName)
	if err != nil {
		return docker.RegistryCredentials{}, err
	}
	return ReadRegistryFromParent(registryName, func(outName string, _ bool) (string, error) {
		if _, found := pluginOut.Lookup(outName); !found {
			return "", nil
		}
		return pluginOut.StringOf(outName)
	})
}
