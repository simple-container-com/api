// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	. "github.com/onsi/gomega"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	scPlugin "github.com/simple-container-com/api/pkg/plugin"
	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// runComputeSidecar dispatches one ComputeProcess for a component resource with
// the given consumer descriptor and returns the request the plugin received.
func runComputeSidecar(t *testing.T, stackDesc *api.StackDescriptor) *scpluginv1.ComputeProcessRequest {
	t.Helper()
	withActiveSession(t)
	const typ = "sc-test-observatory"
	stub := &stubComputeProcessClient{resp: &scpluginv1.ComputeProcessResponse{}}
	sidecar := (&preEnginePluginBundle{}).makeComputeProcessorSidecar(
		scPlugin.NewClientWithStub(stub), "sc-component-observatory", typ,
	)
	err := sdk.RunErr(func(ctx *sdk.Context) error {
		_, err := sidecar(ctx, api.Stack{Name: "consumer"},
			api.ResourceInput{
				Descriptor: &api.ResourceDescriptor{Type: typ, Name: "sc-observatory", Config: api.Config{
					Config: &api.PluginFieldConfig{TypeName: typ, Raw: map[string]any{"signingKey": "k"}},
				}},
				StackParams: &api.StackParams{Environment: "staging"},
			},
			newCapturingCollector(), pApi.ProvisionParams{Log: logger.New(), StackDescriptor: stackDesc})
		return err
	}, sdk.WithMocks("project", "stack", &refMocks{}))
	Expect(err).ToNot(HaveOccurred())
	Expect(stub.gotReq).ToNot(BeNil())
	return stub.gotReq
}

// The consumer's template TYPE crosses as template_type; nothing else of the
// template descriptor does, since its config can hold resolved credentials.
func TestComputeProcessorSidecar_SendsTemplateTypeOnly(t *testing.T) {
	RegisterTestingT(t)
	const (
		credential = "TEMPLATE-CREDENTIAL-MUST-NOT-CROSS"
		projectID  = "template-project-must-not-cross"
		parentRef  = "template-parent-must-not-cross"
	)
	req := runComputeSidecar(t, &api.StackDescriptor{
		Type:        "gcp-gke-autopilot",
		ParentStack: parentRef,
		Config: api.Config{Config: map[string]any{
			"projectId":   projectID,
			"credentials": credential,
		}},
	})

	Expect(req.GetTemplateType()).To(Equal("gcp-gke-autopilot"))

	wire, err := protojson.Marshal(req)
	Expect(err).ToNot(HaveOccurred())
	for _, leak := range []string{credential, projectID, parentRef} {
		Expect(string(wire)).NotTo(ContainSubstring(leak), "template config %q reached the plugin", leak)
	}
}

// A ComputeProcess outside a client-stack deploy (a Component's own uses:
// wiring in the parent's provision) has no consumer template.
func TestComputeProcessorSidecar_NoStackDescriptorLeavesTemplateTypeEmpty(t *testing.T) {
	RegisterTestingT(t)
	Expect(runComputeSidecar(t, nil).GetTemplateType()).To(BeEmpty())
}

// template_type comes from the descriptor read under this name, so the parent's
// per-env template fallback reaches the plugin as well.
func TestDeployTemplateName(t *testing.T) {
	server := api.ServerDescriptor{Resources: api.PerStackResourcesDescriptor{Resources: map[string]api.PerEnvResourcesDescriptor{
		"staging":    {Template: "gke-template-ambient"},
		"production": {Template: "prod-template"},
	}}}
	for _, tc := range []struct {
		name         string
		client       api.StackClientDescriptor
		wantEnv      string
		wantTemplate string
	}{
		{name: "client.yaml without template: falls back to the parent env's", wantEnv: "staging", wantTemplate: "gke-template-ambient"},
		{name: "client.yaml template: wins", client: api.StackClientDescriptor{Template: "explicit"}, wantEnv: "staging", wantTemplate: "explicit"},
		{name: "parentEnv: picks the parent env's template", client: api.StackClientDescriptor{ParentEnv: "production"}, wantEnv: "production", wantTemplate: "prod-template"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RegisterTestingT(t)
			stack := api.Stack{
				Server: server,
				Client: api.ClientDescriptor{Stacks: map[string]api.StackClientDescriptor{"staging": tc.client}},
			}
			env, tpl := deployTemplateName(stack, "staging")
			Expect(env).To(Equal(tc.wantEnv))
			Expect(tpl).To(Equal(tc.wantTemplate))
		})
	}
}

// Plugins key per-project secrets and tenant binding on project_name, so the
// compute processor must carry the Pulumi project.
func TestComputeProcessorSidecar_SendsProjectName(t *testing.T) {
	RegisterTestingT(t)
	Expect(runComputeSidecar(t, nil).GetHeader().GetProjectName()).To(Equal("project"))
}
