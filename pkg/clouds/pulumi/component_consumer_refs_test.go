// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"
	"testing"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
)

type stubSibling map[string]sdk.StringOutput

func (s stubSibling) OutputValue(key string) (sdk.StringOutput, bool) { v, ok := s[key]; return v, ok }
func (s stubSibling) PublishedOutputKeys() []string                   { return nil }

func TestResolveConsumerResourceRefs(t *testing.T) {
	outs := pApi.ResourcesOutputs{
		"cluster": &api.ResourceOutput{Ref: stubSibling{"kubeconfig": sdk.String("apiVersion: v1").ToStringOutput()}},
	}
	raw := []byte(`{"registrationKubeconfig":"${resource:cluster.kubeconfig}","other":"${resource:missing.x}","n":{"l":["${resource:cluster.kubeconfig}","plain"]}}`)
	got, err := resolveConsumerResourceRefs(context.Background(), raw, outs)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	if m["registrationKubeconfig"] != "apiVersion: v1" {
		t.Errorf("not resolved: %v", m["registrationKubeconfig"])
	}
	if m["other"] != "${resource:missing.x}" {
		t.Errorf("unknown sibling must stay literal: %v", m["other"])
	}
	l := m["n"].(map[string]any)["l"].([]any)
	if l[0] != "apiVersion: v1" || l[1] != "plain" {
		t.Errorf("nested: %v", l)
	}
}

func TestResolveConsumerResourceRefsNoop(t *testing.T) {
	raw := []byte(`{"a":"b"}`)
	got, err := resolveConsumerResourceRefs(context.Background(), raw, nil)
	if err != nil || string(got) != string(raw) {
		t.Fatalf("%s %v", got, err)
	}
}
