// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package kubernetes

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/clouds/pulumi/db"
)

func TestInitImageOrDefault(t *testing.T) {
	RegisterTestingT(t)

	Expect(initImageOrDefault("")).To(Equal(db.DefaultInitImage))
	Expect(initImageOrDefault("cr.example/postgres:18-alpine")).To(Equal("cr.example/postgres:18-alpine"))
}
