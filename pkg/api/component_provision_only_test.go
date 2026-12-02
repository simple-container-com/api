// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package api

import (
	"testing"

	. "github.com/onsi/gomega"
)

func TestConsumerView(t *testing.T) {
	RegisterTestingT(t)
	const typ = "sc-test-consumer-view"
	RegisterComponentProvisionOnlyFields(typ, []string{"operatorPassword", ""})
	t.Cleanup(func() { UnregisterComponentProvisionOnlyFields(typ) })

	cfg := &PluginFieldConfig{TypeName: typ, Raw: map[string]any{
		"signingKey":       "${secret:k}",
		"operatorPassword": "${secret:p}",
	}}
	res := ResourceDescriptor{Type: typ, Name: "n", Config: Config{Config: cfg}}

	view := ConsumerView(res)
	Expect(view.Config.Config.(*PluginFieldConfig).Raw).To(Equal(map[string]any{"signingKey": "${secret:k}"}))
	Expect(cfg.Raw).To(HaveKey("operatorPassword"), "the original must not change")

	other := ResourceDescriptor{Type: "undeclared", Config: Config{Config: cfg}}
	Expect(ConsumerView(other).Config.Config).To(BeIdenticalTo(cfg))
}
