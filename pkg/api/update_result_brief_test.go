// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"strings"
	"testing"
)

func TestUpdateResultBriefOmitsEngineOutput(t *testing.T) {
	r := &UpdateResult{
		StackName:  "svc--staging",
		Summary:    strings.Repeat("engine-output-line\n", 100000),
		Operations: map[string]int{"same": 45, "update": 1},
	}
	got := r.Brief()
	if strings.Contains(got, "engine-output-line") {
		t.Fatalf("Brief leaked the engine output (%d bytes)", len(got))
	}
	if want := `{"stackName":"svc--staging","operations":{"same":45,"update":1}}`; got != want {
		t.Fatalf("Brief() = %s, want %s", got, want)
	}
	if !strings.Contains(r.String(), "engine-output-line") {
		t.Fatal("String() must keep the full summary for callers that need it")
	}
}
