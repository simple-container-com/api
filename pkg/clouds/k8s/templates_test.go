// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package k8s

import (
	"testing"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"
)

func TestCloudrunTemplateValidateRegistry(t *testing.T) {
	RegisterTestingT(t)

	Expect((&CloudrunTemplate{}).ValidateRegistry()).To(Succeed())
	Expect((&CloudrunTemplate{RegistryResource: "reg"}).ValidateRegistry()).To(Succeed())

	inline := &CloudrunTemplate{RegistryResource: "reg"}
	inline.DockerRegistryURL = lo.ToPtr("cr.example.ru/x")
	Expect(inline.ValidateRegistry()).To(MatchError(ContainSubstring("mutually exclusive")))

	pull := &CloudrunTemplate{RegistryResource: "reg"}
	pull.DockerRegistryPullPassword = lo.ToPtr("p")
	Expect(pull.ValidateRegistry()).To(MatchError(ContainSubstring("mutually exclusive")))

	// Empty inline strings are unset, not a second source.
	empty := &CloudrunTemplate{RegistryResource: "reg"}
	empty.DockerRegistryURL = lo.ToPtr("")
	Expect(empty.ValidateRegistry()).To(Succeed())
}
