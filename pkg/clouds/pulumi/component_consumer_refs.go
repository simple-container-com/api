// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"

	"github.com/pkg/errors"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

// resolveConsumerResourceRefs replaces whole-string `${resource:<name>.<key>}`
// references in a component's consumer-view raw config with the sibling
// output they name, when that output is already known.
//
// A component's ComputeProcess runs on the SC host while Pulumi is still
// planning, so a reference that names a sibling (for example the k3s cluster's
// kubeconfig, which a registration tunnel needs) would otherwise reach the
// plugin as a literal. An output that is still unknown (a resource created in
// this very update during a preview) stays literal — the plugin sees the same
// thing it saw before and must treat it as "not available yet". A reference to
// a resource that was not provisioned before this one is left alone as well:
// the dispatch path already reports that case against the provisioned config.
func resolveConsumerResourceRefs(ctx context.Context, raw []byte, outs pApi.ResourcesOutputs) ([]byte, error) {
	if len(raw) == 0 || len(outs) == 0 {
		return raw, nil
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, errors.Wrap(err, "decode component raw config")
	}
	changed := false
	var walk func(v any) (any, error)
	walk = func(v any) (any, error) {
		switch t := v.(type) {
		case string:
			ref, isRef, err := api.ParseResourceRef(t)
			if err != nil || !isRef {
				return t, nil
			}
			if _, ok := outs[ref.ResourceName]; !ok {
				return t, nil
			}
			out, err := pApi.ResolveResourceRef(ref, outs)
			if err != nil {
				return t, nil
			}
			res, err := internals.UnsafeAwaitOutput(ctx, sdk.Output(out))
			if err != nil {
				return nil, errors.Wrapf(err, "resolve %s", ref)
			}
			s, _ := res.Value.(string)
			if !res.Known || s == "" {
				return t, nil
			}
			changed = true
			return s, nil
		case map[string]any:
			for k, e := range t {
				n, err := walk(e)
				if err != nil {
					return nil, err
				}
				t[k] = n
			}
			return t, nil
		case []any:
			for i, e := range t {
				n, err := walk(e)
				if err != nil {
					return nil, err
				}
				t[i] = n
			}
			return t, nil
		}
		return v, nil
	}
	if _, err := walk(doc); err != nil {
		return nil, err
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(doc)
}
