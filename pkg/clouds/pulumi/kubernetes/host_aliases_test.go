// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/simple-container-com/api/pkg/clouds/k8s"
)

// Stacks that do not set cloudExtras.hostAliases must keep rendering a pod spec without any.
func TestToHostAliasArgsEmpty(t *testing.T) {
	assert.Nil(t, toHostAliasArgs(nil))
	assert.Nil(t, toHostAliasArgs([]k8s.HostAlias{}))
}

func TestToHostAliasArgsMapsEntries(t *testing.T) {
	res := toHostAliasArgs([]k8s.HostAlias{
		{IP: "149.154.167.220", Hostnames: []string{"api.telegram.org", "telegram.org"}},
		{IP: "10.0.0.5", Hostnames: []string{"db.internal"}},
	})
	require.Len(t, res, 2)
}
