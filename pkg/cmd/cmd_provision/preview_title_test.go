// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_provision

import (
	"context"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/cmd/root_cmd"
	"github.com/simple-container-com/api/pkg/provisioner"
)

// previewProvisioner answers the preview call and records whether the real
// thing was ever asked for.
type previewProvisioner struct {
	provisioner.Provisioner

	provisioned bool
}

func (p *previewProvisioner) PreviewProvision(_ context.Context, _ api.ProvisionParams) ([]*api.PreviewResult, error) {
	return []*api.PreviewResult{{
		StackName:  "infra",
		Summary:    "2 changes",
		Operations: map[string]int{"update": 2},
	}}, nil
}

func (p *previewProvisioner) Provision(_ context.Context, _ api.ProvisionParams) error {
	p.provisioned = true
	return nil
}

// TestProvisionPreviewIsTitled pins incident 2027-01-01, postmortem item 7: a
// preview's output reads almost exactly like an apply's, so one was mistaken
// for the other while the account was being cleaned up. Both ends of the
// output must now say which it was.
func TestProvisionPreviewIsTitled(t *testing.T) {
	run := func(t *testing.T, p *previewProvisioner, args ...string) string {
		t.Helper()
		cmd := NewProvisionCmd(&root_cmd.RootCmd{Provisioner: p})
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs(args)
		out := &strings.Builder{}
		cmd.SetOut(out)
		cmd.SetErr(&strings.Builder{})

		Expect(cmd.Execute()).To(Succeed())
		return out.String()
	}

	t.Run("a preview says nothing was applied, at the top and the bottom", func(t *testing.T) {
		RegisterTestingT(t)

		p := &previewProvisioner{}
		out := run(t, p, "--preview")

		Expect(p.provisioned).To(BeFalse(), "a preview must not provision")
		Expect(strings.Count(out, PreviewTitle)).To(Equal(2),
			"expected the title above the summary and again below it, got:\n%s", out)
		// The banner has to come before the per-stack summary, which is what a
		// reader who only sees the top of the output will be looking at.
		Expect(strings.Index(out, PreviewTitle)).To(BeNumerically("<", strings.Index(out, "=== Stack: infra")))
		// And it has to name the way out of preview mode.
		Expect(out).To(ContainSubstring("re-run `sc provision` without --preview/-P to apply it"))
		// The stack summary itself is unchanged.
		Expect(out).To(ContainSubstring("=== Stack: infra"))
		Expect(out).To(ContainSubstring("update: 2"))
		Expect(out).To(ContainSubstring("2 changes"))
	})

	// The inverse matters just as much: a real provision must not claim that
	// nothing was applied.
	t.Run("a real provision is not titled as a preview", func(t *testing.T) {
		RegisterTestingT(t)

		p := &previewProvisioner{}
		out := run(t, p)

		Expect(p.provisioned).To(BeTrue())
		Expect(out).ToNot(ContainSubstring(PreviewTitle))
	})
}

// TestPrintPreviewFooterNamesTheCommand keeps the footer usable from deploy and
// destroy, which re-run under a different verb.
func TestPrintPreviewFooterNamesTheCommand(t *testing.T) {
	RegisterTestingT(t)

	for _, verb := range []string{"provision", "deploy", "destroy"} {
		out := &strings.Builder{}
		PrintPreviewFooter(out, verb)
		Expect(out.String()).To(ContainSubstring(PreviewTitle))
		Expect(out.String()).To(ContainSubstring("`sc " + verb + "`"))
	}
}

// TestFprintPreviewReportsUnresolved guards the detail the preview title sits
// on top of: an operation count the engine cannot confirm until apply is
// labelled as such rather than read as a definite change.
func TestFprintPreviewReportsUnresolved(t *testing.T) {
	RegisterTestingT(t)

	out := &strings.Builder{}
	FprintPreview(out, &api.PreviewResult{
		StackName:  "infra",
		Summary:    "3 changes",
		Operations: map[string]int{"replace": 3},
		Unresolved: map[string]int{"replace": 2},
	})

	Expect(out.String()).To(ContainSubstring("replace: 3 (of which 2 unconfirmed until apply)"))
}
