// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/clouds/k8s"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

func TestPostgresSchedulingSpec(t *testing.T) {
	if got := postgresSchedulingSpec(&k8s.HelmPostgresOperator{}, "pg"); len(got) != 0 {
		t.Fatalf("empty config must add nothing, got %v", got)
	}
	got := postgresSchedulingSpec(&k8s.HelmPostgresOperator{
		Resources: &k8s.PostgresResources{
			Requests: &k8s.PostgresResourceList{CPU: "500m", Memory: "1Gi"},
			Limits:   &k8s.PostgresResourceList{Memory: "2Gi"},
		},
	}, "pg")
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

func TestPostgresBackup_Env(t *testing.T) {
	mocks := NewSimpleContainerMocks()
	outs := pApi.ResourcesOutputs{
		"bunker-pg-backups": &api.ResourceOutput{Ref: &api.PluginResourceOutput{
			PluginName: "yandex",
			Outputs: map[string]api.PluginOutputValue{
				"bucket-name":       {Value: "bunker-pg-backups--staging"},
				"bucket-endpoint":   {Value: "https://storage.yandexcloud.net"},
				"access-key-name":   {Value: "AK"},
				"access-key-secret": {Value: "SK", Secret: true},
			},
		}},
	}
	retain := 7
	cfg := &k8s.PostgresBackup{
		Bucket:          "${resource:bunker-pg-backups.bucket-name}",
		Endpoint:        "${resource:bunker-pg-backups.bucket-endpoint}",
		Region:          "ru-central1",
		AccessKeyID:     "${resource:bunker-pg-backups.access-key-name}",
		SecretAccessKey: "${resource:bunker-pg-backups.access-key-secret}",
		Schedule:        "0 2 * * *",
		Retain:          &retain,
	}
	var envs []any
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		var err error
		envs, _, err = postgresBackup(ctx, cfg, "pg--staging", "default", pApi.ProvisionParams{ResourceOutputs: outs})
		return err
	}, sdk.WithMocks("project", "stack", mocks))
	if err != nil {
		t.Fatal(err)
	}

	secrets := mocks.InputsFor("kubernetes:core/v1:Secret")
	if len(secrets) != 1 {
		t.Fatalf("want one credentials secret, got %d", len(secrets))
	}
	raw := secrets[0]["stringData"]
	if !raw.IsSecret() {
		t.Fatalf("stringData carrying the secret key must be marked secret")
	}
	sd := raw.SecretValue().Element.ObjectValue()
	if sd["AWS_ACCESS_KEY_ID"].StringValue() != "AK" || sd["AWS_SECRET_ACCESS_KEY"].StringValue() != "SK" {
		t.Fatalf("credentials not resolved from the bucket resource: %v", sd)
	}

	if len(envs) != 10 {
		t.Fatalf("want 10 env entries (3 base + endpoint + no-SSE + region + schedule + retain + 2 creds), got %d", len(envs))
	}
}

func TestPostgresSchedulingSpec_SpreadAcrossNodes(t *testing.T) {
	on, off := true, false
	if got := postgresSchedulingSpec(&k8s.HelmPostgresOperator{SpreadAcrossNodes: &off}, "pg"); len(got) != 0 {
		t.Fatalf("spreadAcrossNodes=false must add nothing, got %v", got)
	}
	got := postgresSchedulingSpec(&k8s.HelmPostgresOperator{SpreadAcrossNodes: &on}, "pg--staging")
	cs := got["topologySpreadConstraints"].([]any)
	if len(cs) != 1 {
		t.Fatalf("want one constraint, got %v", cs)
	}
	c := cs[0].(map[string]any)
	if c["topologyKey"] != "kubernetes.io/hostname" || c["whenUnsatisfiable"] != "DoNotSchedule" || c["maxSkew"] != 1 {
		t.Fatalf("constraint wrong: %v", c)
	}
	sel := c["labelSelector"].(map[string]any)["matchLabels"].(map[string]any)
	if sel["cluster-name"] != "pg--staging" {
		t.Fatalf("selector must target this cluster only: %v", sel)
	}
}
