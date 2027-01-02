// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_deploy

import (
	"context"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"go.uber.org/atomic"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/cmd/cmd_provision"
	"github.com/simple-container-com/api/pkg/cmd/root_cmd"
	"github.com/simple-container-com/api/pkg/provisioner"
)

// previewProvisioner answers `sc deploy --preview` and records whether the real
// deploy was ever asked for.
type previewProvisioner struct {
	provisioner.Provisioner

	deployed bool
}

func (p *previewProvisioner) Preview(_ context.Context, _ api.DeployParams) (*api.PreviewResult, error) {
	return &api.PreviewResult{
		StackName:  "payments",
		Summary:    "1 change",
		Operations: map[string]int{"update": 1},
	}, nil
}

func (p *previewProvisioner) Deploy(_ context.Context, _ api.DeployParams) error {
	p.deployed = true
	return nil
}

// TestDeployPreviewIsTitled is the deploy half of incident 2027-01-01,
// postmortem item 7. `sc deploy -P` is the command people actually reach for,
// and its output used to differ from a real deploy's only by what it did NOT
// print at the end.
func TestDeployPreviewIsTitled(t *testing.T) {
	run := func(t *testing.T, p *previewProvisioner, args ...string) string {
		t.Helper()
		// The deploy path reads IsCanceled after the provisioner returns, so
		// Params has to be there even though nothing cancels in this test.
		rootCmd := &root_cmd.RootCmd{
			Params:      &root_cmd.Params{IsCanceled: atomic.NewBool(false)},
			Provisioner: p,
		}
		cmd := NewDeployCmd(rootCmd)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs(args)
		out := &strings.Builder{}
		cmd.SetOut(out)
		cmd.SetErr(&strings.Builder{})

		Expect(cmd.Execute()).To(Succeed())
		return out.String()
	}

	t.Run("a preview says nothing was applied", func(t *testing.T) {
		RegisterTestingT(t)

		p := &previewProvisioner{}
		out := run(t, p, "--preview", "-s", "payments", "-e", "staging")

		Expect(p.deployed).To(BeFalse(), "a preview must not deploy")
		Expect(strings.Count(out, cmd_provision.PreviewTitle)).To(Equal(2),
			"expected the title above and below the summary, got:\n%s", out)
		Expect(out).To(ContainSubstring("re-run `sc deploy` without --preview/-P to apply it"))
		Expect(out).To(ContainSubstring("=== Stack: payments"))
	})

	t.Run("a real deploy is not titled as a preview", func(t *testing.T) {
		RegisterTestingT(t)

		p := &previewProvisioner{}
		out := run(t, p, "-s", "payments", "-e", "staging")

		Expect(p.deployed).To(BeTrue())
		Expect(out).ToNot(ContainSubstring(cmd_provision.PreviewTitle))
	})
}
