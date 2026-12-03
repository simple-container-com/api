// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"

	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	scPlugin "github.com/simple-container-com/api/pkg/plugin"
	scpluginv1 "github.com/simple-container-com/api/pkg/plugin/proto/v1"
)

// A key the plugin declared provision-only never crosses to its ComputeProcess,
// neither in component_raw nor in inputs; the keys its consumer hook reads do.
func TestComputeProcessorSidecar_DropsProvisionOnlyFields(t *testing.T) {
	RegisterTestingT(t)
	withActiveSession(t)
	const typ = "sc-test-notifier"
	api.RegisterComponentProvisionOnlyFields(typ, []string{"operatorPassword"})
	t.Cleanup(func() { api.UnregisterComponentProvisionOnlyFields(typ) })

	stub := &stubComputeProcessClient{resp: &scpluginv1.ComputeProcessResponse{}}
	sidecar := (&preEnginePluginBundle{}).makeComputeProcessorSidecar(
		scPlugin.NewClientWithStub(stub), "sc-component-notifier", typ,
	)
	cfg := &api.PluginFieldConfig{TypeName: typ, Raw: map[string]any{
		"signingKey":       "signing-key-value",
		"operatorPassword": "${secret:sc-notifier-operator-password}",
	}}

	err := sdk.RunErr(func(ctx *sdk.Context) error {
		_, err := sidecar(ctx, api.Stack{Name: "consumer"},
			api.ResourceInput{
				Descriptor:  &api.ResourceDescriptor{Type: typ, Name: "sc-notifier", Config: api.Config{Config: cfg}},
				StackParams: &api.StackParams{Environment: "staging"},
			},
			newCapturingCollector(), pApi.ProvisionParams{Log: logger.New()})
		return err
	}, sdk.WithMocks("project", "stack", &refMocks{}))
	Expect(err).ToNot(HaveOccurred())

	Expect(stub.gotReq).ToNot(BeNil())
	var raw map[string]any
	Expect(json.Unmarshal(stub.gotReq.GetComponentRaw(), &raw)).To(Succeed())
	Expect(raw).To(HaveKeyWithValue("signingKey", "signing-key-value"))
	Expect(raw).NotTo(HaveKey("operatorPassword"))
	Expect(stub.gotReq.GetInputs()).To(HaveKey("signingKey"))
	Expect(stub.gotReq.GetInputs()).NotTo(HaveKey("operatorPassword"))
	Expect(cfg.Raw).To(HaveKey("operatorPassword"), "the parent's config must not change")
}
