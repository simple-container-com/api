// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"context"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pkg/errors"

	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// legacyUnwiredSecret is how cores released before ResolveSecret was
// implemented answered it (codes.Unknown).
const legacyUnwiredSecret = "ResolveSecret is not wired on this SC core"

// ResolveSecret asks SC core for a secret of the current deploy. A plugin
// may only read names that start with "<resourceName>-" for a resource it
// serves in this deploy; anything else is a PermissionDenied error.
// found is false when the deploy cannot open the name, when SC core is too
// old to serve ResolveSecret, or when the header carries no SCCore endpoint.
// Never log the value.
func ResolveSecret(ctx context.Context, header *scpluginv1.RequestHeader, ref string) (value string, found bool, err error) {
	if header.GetSccoreAddress() == "" {
		return "", false, nil
	}
	c, err := NewPeerClient(ctx, nil, header)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = c.Close() }()
	return c.ResolveSecret(ctx, ref)
}

// ResolveSecret is ResolveSecret over an already open PeerClient.
func (c *PeerClient) ResolveSecret(ctx context.Context, ref string) (value string, found bool, err error) {
	resp, err := c.stub.ResolveSecret(ctx, &scpluginv1.ResolveSecretRequest{RunToken: c.runToken, SecretRef: ref})
	switch status.Code(err) {
	case codes.OK:
		return resp.GetValue(), true, nil
	case codes.NotFound, codes.Unimplemented:
		return "", false, nil
	case codes.Unknown:
		if strings.Contains(status.Convert(err).Message(), legacyUnwiredSecret) {
			return "", false, nil
		}
	}
	return "", false, errors.Wrapf(err, "resolve secret %q", ref)
}
