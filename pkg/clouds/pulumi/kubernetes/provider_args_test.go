// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	. "github.com/onsi/gomega"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func TestStackProviderArgs_UpsertsExistingObjects(t *testing.T) {
	RegisterTestingT(t)
	args := stackProviderArgs(sdk.String("kubeconfig"))
	Expect(args.UpsertExistingObjects).To(Equal(sdk.BoolPtr(true)))
	Expect(args.EnableServerSideApply).To(Equal(sdk.BoolPtr(true)))
}
