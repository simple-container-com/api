// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package stackread

import (
	"testing"

	"github.com/simple-container-com/api/pkg/api"
	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

func TestRegisterSchemaTypes_ComponentProvisionOnlyFields(t *testing.T) {
	const typ = "stackread-test-component"
	t.Cleanup(func() { api.UnregisterComponentProvisionOnlyFields(typ) })

	registerSchemaTypes("sc-component-stackread-test", &scpluginv1.SchemaResponse{
		ComponentProvisionOnlyFields: map[string]*scpluginv1.StringList{
			typ: {Values: []string{"operatorPassword"}},
		},
	})

	if got := api.ComponentProvisionOnlyFields(typ); len(got) != 1 || got[0] != "operatorPassword" {
		t.Fatalf("provision-only fields for %q: got %v", typ, got)
	}
}
