// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"

	"github.com/simple-container-com/api/pkg/api"
)

func TestOperatorNamespaceNameMatchesTheNamespaceThatIsCreated(t *testing.T) {
	RegisterTestingT(t)
	input := api.ResourceInput{StackParams: &api.StackParams{Environment: "staging"}}

	// ensureNamespace creates the sanitized name, so the chart must target the same one.
	// The raw default is `operators--staging`, which does not exist on the cluster.
	Expect(operatorNamespaceName(input, "", nil)).To(Equal(sanitizeK8sName("operators--staging")))
	Expect(operatorNamespaceName(input, "", nil)).NotTo(ContainSubstring("--"))
	Expect(operatorNamespaceName(input, "databases", nil)).To(Equal("databases-staging"))
	Expect(operatorNamespaceName(input, "", lo.ToPtr("custom-ns"))).To(Equal("custom-ns"))
}
