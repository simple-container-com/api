// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
)

// A refresh or a destroy that changed nothing can come back without change
// counts. Turning that into a result must not panic.
func TestOperationResultsWithoutChangeCounts(t *testing.T) {
	p := &pulumi{}

	if got := p.toRefreshResult(auto.RefreshResult{}).Operations; len(got) != 0 {
		t.Errorf("refresh: want no operations, got %v", got)
	}
	if got := p.toDestroyResult(auto.DestroyResult{}).Operations; len(got) != 0 {
		t.Errorf("destroy: want no operations, got %v", got)
	}
	if got := p.toUpdateResult("s", auto.UpResult{}).Operations; len(got) != 0 {
		t.Errorf("update: want no operations, got %v", got)
	}
}

func TestOperationResultsKeepChangeCounts(t *testing.T) {
	p := &pulumi{}
	counts := map[string]int{"same": 3, "update": 1}
	summary := auto.UpdateSummary{ResourceChanges: &counts}

	for name, got := range map[string]map[string]int{
		"refresh": p.toRefreshResult(auto.RefreshResult{Summary: summary}).Operations,
		"destroy": p.toDestroyResult(auto.DestroyResult{Summary: summary}).Operations,
		"update":  p.toUpdateResult("s", auto.UpResult{Summary: summary}).Operations,
	} {
		if got["same"] != 3 || got["update"] != 1 || len(got) != 2 {
			t.Errorf("%s: want %v, got %v", name, counts, got)
		}
	}
}
