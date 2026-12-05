// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	. "github.com/onsi/gomega"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	scPlugin "github.com/simple-container-com/api/pkg/plugin"
	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// stubPreDestroyClient captures the PreDestroy request so the test can
// assert what crossed the plugin bus. The response is empty — PreDestroy
// is fire-and-forget on the wire, so there's nothing on the plugin side
// to assert except that the request packed the right payload.
type stubPreDestroyClient struct {
	scpluginv1.SCCloudPluginClient
	gotReq *scpluginv1.PreDestroyRequest
}

func (s *stubPreDestroyClient) PreDestroy(
	_ context.Context, req *scpluginv1.PreDestroyRequest, _ ...grpc.CallOption,
) (*scpluginv1.PreDestroyResponse, error) {
	s.gotReq = req
	return &scpluginv1.PreDestroyResponse{}, nil
}

// TestPreDestroySidecar_PacksStackOutputsClientDescriptorAndParams —
// the mongodb-shaped scenario: a cluster whose pre-destroy hook reads
// the deploying stack's `cloudExtras.mongoDbDestroyDatabase` flag off
// the per-env client descriptor, then enumerates outputs ending
// `-service-user` to drop each per-service DB.
//
// For the plugin extraction to carry that logic, the sidecar must pack
// all three onto the wire. This test asserts the request shape; a plugin
// then unmarshals back and runs the hook.
func TestPreDestroySidecar_PacksStackOutputsClientDescriptorAndParams(t *testing.T) {
	RegisterTestingT(t)

	stub := &stubPreDestroyClient{}
	sidecar := (&preEnginePluginBundle{}).makePreDestroySidecar(
		scPlugin.NewClientWithStub(stub), "sc-plugin-mongodb", nil,
	)

	// A per-env client descriptor with `cloudExtras.mongoDbDestroyDatabase`
	// set. The hook on the plugin side reads this to decide whether to drop.
	envDesc := api.StackClientDescriptor{
		Type: "cloud-compose",
		Config: api.Config{
			Config: map[string]any{
				"cloudExtras": map[string]any{
					"mongoDbDestroyDatabase": true,
				},
			},
		},
	}
	stack := api.Stack{
		Name: "backend",
		Client: api.ClientDescriptor{
			Stacks: map[string]api.StackClientDescriptor{
				"prod": envDesc,
			},
		},
	}
	params := api.DestroyParams{
		StackParams: api.StackParams{
			StackName:   "backend",
			Environment: "prod",
		},
		DestroySecretsStack: false,
	}

	// We can't easily construct a real auto.Stack in a unit test —
	// stackSource.Outputs() is where mongodb reads the service-user
	// outputs from. Pass the zero value; Outputs() will error, the
	// sidecar logs a warning, and stack_outputs lands empty. The other
	// two fields still get packed, which is what this test is about.
	sidecar(context.Background(), stack, params, auto.Stack{}, pApi.PreDestroyContext{}, logger.New())

	Expect(stub.gotReq).ToNot(BeNil())
	Expect(stub.gotReq.GetHeader().GetStackName()).To(Equal("backend"))
	Expect(stub.gotReq.GetHeader().GetEnvironment()).To(Equal("prod"))

	// The per-env client descriptor round-trips through JSON.
	Expect(stub.gotReq.GetClientDescriptorJson()).ToNot(BeEmpty(), "client descriptor must cross — mongodb reads cloudExtras off it")
	var decodedDesc api.StackClientDescriptor
	Expect(json.Unmarshal(stub.gotReq.GetClientDescriptorJson(), &decodedDesc)).To(Succeed())
	Expect(decodedDesc.Type).To(Equal("cloud-compose"))

	// DestroyParams round-trips.
	Expect(stub.gotReq.GetDestroyParamsJson()).ToNot(BeEmpty())
	var decodedParams api.DestroyParams
	Expect(json.Unmarshal(stub.gotReq.GetDestroyParamsJson(), &decodedParams)).To(Succeed())
	Expect(decodedParams.Environment).To(Equal("prod"))
	Expect(decodedParams.StackName).To(Equal("backend"))
}

// TestPreDestroySidecar_HandlesMissingEnvDescriptor — the sidecar must
// not panic when the deploying stack has no per-env entry for params.Environment
// (operator typo, or deploy against an env that never had a config).
// client_descriptor_json just stays empty on the wire; the plugin treats
// absent as "nothing to do".
func TestPreDestroySidecar_HandlesMissingEnvDescriptor(t *testing.T) {
	RegisterTestingT(t)

	stub := &stubPreDestroyClient{}
	sidecar := (&preEnginePluginBundle{}).makePreDestroySidecar(
		scPlugin.NewClientWithStub(stub), "sc-plugin-mongodb", nil,
	)

	stack := api.Stack{
		Name: "backend",
		Client: api.ClientDescriptor{
			Stacks: map[string]api.StackClientDescriptor{
				"staging": {Type: "cloud-compose"},
			},
		},
	}
	params := api.DestroyParams{
		StackParams: api.StackParams{Environment: "prod"},
	}

	sidecar(context.Background(), stack, params, auto.Stack{}, pApi.PreDestroyContext{}, logger.New())

	Expect(stub.gotReq).ToNot(BeNil())
	Expect(stub.gotReq.GetClientDescriptorJson()).To(BeEmpty(), "missing env must land as empty bytes, not a panic")
	// DestroyParams still packs even when the env lookup missed.
	Expect(stub.gotReq.GetDestroyParamsJson()).ToNot(BeEmpty())
}

type erroringPreDestroyClient struct {
	scpluginv1.SCCloudPluginClient
	err error
}

func (s *erroringPreDestroyClient) PreDestroy(
	_ context.Context, _ *scpluginv1.PreDestroyRequest, _ ...grpc.CallOption,
) (*scpluginv1.PreDestroyResponse, error) {
	return nil, s.err
}

// A plugin without a PreDestroy hook is normal and logs at debug; any other
// PreDestroy error still warns.
func TestPreDestroySidecar_UnimplementedIsDebugOtherErrorsWarn(t *testing.T) {
	RegisterTestingT(t)

	run := func(err error) []logLine {
		log := &recordingLogger{}
		sidecar := (&preEnginePluginBundle{}).makePreDestroySidecar(
			scPlugin.NewClientWithStub(&erroringPreDestroyClient{err: err}), "sc-plugin-cloudflare", nil,
		)
		sidecar(context.Background(), api.Stack{Name: "app"}, api.DestroyParams{}, auto.Stack{}, pApi.PreDestroyContext{}, log)
		return log.lines
	}
	find := func(lines []logLine, substr string) []string {
		var out []string
		for _, l := range lines {
			if strings.Contains(l.text, substr) {
				out = append(out, l.level)
			}
		}
		return out
	}

	unimpl := run(status.Error(codes.Unimplemented, "method PreDestroy not implemented"))
	Expect(find(unimpl, "has no PreDestroy hook")).To(Equal([]string{"DEBUG"}))
	Expect(find(unimpl, "not implemented")).To(BeEmpty())

	crashed := run(status.Error(codes.Unavailable, "plugin crashed"))
	Expect(find(crashed, "plugin crashed")).To(Equal([]string{"WARN"}))
	Expect(find(crashed, "has no PreDestroy hook")).To(BeEmpty())
}

func TestPreDestroySidecar_SendsProjectName(t *testing.T) {
	RegisterTestingT(t)
	stub := &stubPreDestroyClient{}
	sidecar := (&preEnginePluginBundle{}).makePreDestroySidecar(scPlugin.NewClientWithStub(stub), "sc-plugin-x", nil)
	stack := api.Stack{Name: "backend"}
	params := api.DestroyParams{StackParams: api.StackParams{StackName: "backend", Environment: "prod"}}
	sidecar(context.Background(), stack, params, auto.Stack{}, pApi.PreDestroyContext{Project: "backend-project"}, logger.New())
	Expect(stub.gotReq.GetHeader().GetProjectName()).To(Equal("backend-project"))
}

func TestStackProject_ZeroStackIsEmpty(t *testing.T) {
	RegisterTestingT(t)
	Expect(stackProject(context.Background(), auto.Stack{})).To(BeEmpty())
}
