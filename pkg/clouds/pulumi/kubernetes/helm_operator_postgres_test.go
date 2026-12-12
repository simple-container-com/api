// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	"github.com/simple-container-com/api/pkg/clouds/k8s"
)

func TestPostgresSchedulingSpec(t *testing.T) {
	if got := postgresSchedulingSpec(&k8s.HelmPostgresOperator{}); len(got) != 0 {
		t.Fatalf("empty config must add nothing, got %v", got)
	}
	got := postgresSchedulingSpec(&k8s.HelmPostgresOperator{
		Resources: &k8s.PostgresResources{
			Requests: &k8s.PostgresResourceList{CPU: "500m", Memory: "1Gi"},
			Limits:   &k8s.PostgresResourceList{Memory: "2Gi"},
		},
	})
	res := got["resources"].(map[string]any)
	if res["requests"].(map[string]any)["cpu"] != "500m" || res["requests"].(map[string]any)["memory"] != "1Gi" {
		t.Fatalf("requests wrong: %v", res)
	}
	if lim := res["limits"].(map[string]any); lim["memory"] != "2Gi" || len(lim) != 1 {
		t.Fatalf("limits wrong: %v", lim)
	}
}

func TestMergeHelmValues(t *testing.T) {
	user := k8s.HelmValues{
		"configKubernetes": map[string]any{"enable_pod_antiaffinity": true},
		"podLabels":        map[string]any{"team": "x"},
		"replicas":         2,
	}
	sc := map[string]any{
		"configKubernetes": map[string]any{"custom_pod_annotations": map[string]any{"a": "b"}},
		"podLabels":        map[string]any{"app": "pg"},
	}
	got := mergeHelmValues(user, sc)
	ck := got["configKubernetes"].(map[string]any)
	if ck["enable_pod_antiaffinity"] != true || ck["custom_pod_annotations"] == nil {
		t.Fatalf("configKubernetes not merged: %v", ck)
	}
	pl := got["podLabels"].(map[string]any)
	if pl["team"] != "x" || pl["app"] != "pg" {
		t.Fatalf("podLabels not merged: %v", pl)
	}
	if got["replicas"] != 2 {
		t.Fatalf("untouched key lost: %v", got)
	}
	if _, ok := user["configKubernetes"].(map[string]any)["custom_pod_annotations"]; ok {
		t.Fatal("input was mutated")
	}
}
