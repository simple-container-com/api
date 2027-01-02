// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_provision

import (
	"fmt"
	"io"
	"os"

	"github.com/pkg/errors"
	"github.com/spf13/cobra"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/api/logger/color"
	"github.com/simple-container-com/api/pkg/cmd/root_cmd"
)

type provisionCmd struct {
	Root    *root_cmd.RootCmd
	Preview bool
	Params  api.ProvisionParams
}

func NewProvisionCmd(rootCmd *root_cmd.RootCmd) *cobra.Command {
	// provisionEnv captures -e/--environment on `sc provision`. A parent
	// stack is not per-env, so this flag has no runtime effect — but
	// every recipe written from a deploy/destroy example reaches for -e
	// and used to see "unknown shorthand flag: 'e' in -e" (sc-cli-unattended-gaps,
	// 2026-10-24). Accepting it with a clear sentence is more useful
	// than silently ignoring it: the caller learns parent stacks are not
	// per-env before the next deploy fails for a different reason.
	var provisionEnv string
	pCmd := provisionCmd{
		Root: rootCmd,
		Params: api.ProvisionParams{
			DetailedDiff: true, // Enable detailed diff by default for better visibility
		},
	}
	cmd := &cobra.Command{
		Use:   "provision",
		Short: "Provisions stacks defined in stacks directory",
		RunE: func(cmd *cobra.Command, args []string) error {
			if provisionEnv != "" {
				return errors.Errorf("--environment / -e is not applicable to `sc provision`: parent stacks are not per-env. "+
					"Drop the flag; `sc provision -s %s` provisions every env declared under that stack's resources.", pCmd.Params.Stacks)
			}
			if pCmd.Preview {
				res, err := pCmd.Root.Provisioner.PreviewProvision(cmd.Context(), pCmd.Params)
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				PrintPreviewHeader(out)
				for _, pRes := range res {
					FprintPreview(out, pRes)
				}
				PrintPreviewFooter(out, "provision")
				return nil
			}
			return pCmd.Root.Provisioner.Provision(cmd.Context(), pCmd.Params)
		},
	}
	cmd.Flags().BoolVarP(&pCmd.Preview, "preview", "P", pCmd.Preview, "Preview instead of provision (dry-run)")
	cmd.Flags().StringVarP(&provisionEnv, "environment", "e", "", "Not applicable to `sc provision` — parent stacks are not per-env. Rejected with a clear error if set, so a recipe copied from `sc deploy` surfaces the mismatch before the deploy")
	RegisterProvisionFlags(cmd, &pCmd.Params)
	return cmd
}

func RegisterProvisionFlags(cmd *cobra.Command, p *api.ProvisionParams) {
	cmd.Flags().StringVarP(&p.Profile, "profile", "p", p.Profile, "Use profile (default: 'default')")
	cmd.Flags().StringSliceVarP(&p.Stacks, "stacks", "s", []string{}, "Stacks to provision (default: all)")
	cmd.Flags().StringVarP(&p.StacksDir, "dir", "d", p.StacksDir, "Root directory for stack configurations (default: .sc/stacks)")
	cmd.Flags().BoolVarP(&p.SkipRefresh, "skip-refresh", "R", p.SkipRefresh, "Skip the refresh inside the update")
	cmd.Flags().BoolVarP(&p.SkipPreview, "skip-preview", "S", p.SkipPreview, "Skip preview before provision")
	cmd.Flags().BoolVarP(&p.DetailedDiff, "diff", "D", p.DetailedDiff, "Show detailed diff with granular changes for nested properties (e.g., redisConfigs)")
	cmd.Flags().BoolVar(&p.DetailedDiff, "detailed-diff", p.DetailedDiff, "Alias for --diff")
	_ = cmd.Flags().MarkHidden("detailed-diff") // Hide the alias from help output

	cmd.Flags().StringVarP(&p.Timeouts.PreviewTimeout, "preview-timeout", "M", p.Timeouts.PreviewTimeout, "Timeout on preview operations (in Go's duration format, e.g. `20m`)")
	cmd.Flags().StringVarP(&p.Timeouts.ExecutionTimeout, "execution-timeout", "O", p.Timeouts.ExecutionTimeout, "Timeout on whole command execution (in Go's duration format, e.g. `20m`)")
	cmd.Flags().StringVarP(&p.Timeouts.DeployTimeout, "timeout", "T", p.Timeouts.DeployTimeout, "Timeout on deploy/provision operations (in Go's duration format, e.g. `20m`)")
}

// PreviewTitle heads every preview, and says in so many words that the run
// changed nothing.
//
// Incident 2027-01-01, postmortem item 7: a preview's output reads almost
// exactly like an apply's — same stack headings, same operation counts — so
// during the incident a preview was mistaken for a completed change and the
// real one was never run. The banner and the closing line make the difference
// visible without reading the operation table.
const PreviewTitle = "PREVIEW, nothing applied"

// PrintPreviewHeader writes the preview banner. It is deliberately the first
// thing printed, before any stack summary, so it survives a scrolled terminal
// read from the top.
func PrintPreviewHeader(out io.Writer) {
	fmt.Fprintln(out, "================================")
	fmt.Fprintln(out, color.YellowFmt(PreviewTitle))
	fmt.Fprintln(out, "================================")
	fmt.Fprintln(out, "Summary:")
}

// PrintPreviewFooter repeats the message under the summary, where a reader who
// scrolled to the end of a long operation table actually is. verb names the
// command to re-run ("provision", "deploy", "destroy").
func PrintPreviewFooter(out io.Writer, verb string) {
	fmt.Fprintln(out, color.YellowFmt("%s — re-run `sc %s` without --preview/-P to apply it", PreviewTitle, verb))
}

// PrintPreview writes one stack's preview to stdout. Kept for callers outside
// a cobra command; anything holding a command should use FprintPreview with
// cmd.OutOrStdout() so the output can be captured.
func PrintPreview(pRes *api.PreviewResult) {
	FprintPreview(os.Stdout, pRes)
}

func FprintPreview(out io.Writer, pRes *api.PreviewResult) {
	fmt.Fprintln(out, "=== Stack: "+pRes.StackName)
	for op, cnt := range pRes.Operations {
		if unresolved := pRes.Unresolved[op]; unresolved > 0 {
			fmt.Fprintf(out, "    %s: %d (of which %d unconfirmed until apply)\n", op, cnt, unresolved)
			continue
		}
		fmt.Fprintf(out, "    %s: %d\n", op, cnt)
	}
	fmt.Fprintln(out, pRes.Summary)
}
