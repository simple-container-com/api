// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_secrets

import (
	"github.com/spf13/cobra"

	"github.com/simple-container-com/api/pkg/api/secrets"
)

func NewAllowCmd(sCmd *secretsCmd) *cobra.Command {
	var (
		forceAllow bool
		showDiff   bool
	)

	cmd := &cobra.Command{
		Use:   "allow",
		Short: "Allow public key to read secrets",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseInteractiveUnderAgent(cmd, "--force", forceAllow); err != nil {
				return err
			}
			diff := secrets.WithDiffDisplay(diffDisplayFor(showDiff))
			// Reveal secrets first to ensure we're working with the latest state
			if err := sCmd.Root.Provisioner.Cryptor().DecryptAll(forceAllow, diff); err != nil {
				return err
			}
			// Several keys may be granted in one go — the documented form. Each
			// grant re-encrypts the whole registry, so they cannot be batched.
			for _, pubKey := range args {
				if err := sCmd.Root.Provisioner.Cryptor().AddPublicKey(pubKey, forceAllow, diff); err != nil {
					return err
				}
			}
			return nil
		},
	}
	// Granting a key means revealing every registry file and re-encrypting it, so
	// both halves reach ensureDiffAcceptable. A grant never changes file CONTENT —
	// only who can decrypt it — so any diff on this path is pre-existing worktree
	// drift, and printing its lines put private keys on the terminal and in CI
	// logs for no decision the operator was making. By default the prompt now
	// names the drifted files and their changed-line counts only; --show-diff
	// restores the line-by-line plaintext, and --force accepts without either.
	cmd.Flags().BoolVarP(&forceAllow, "force", "F", forceAllow,
		"Accept secret file changes without printing a diff or prompting (default: false)")
	cmd.Flags().BoolVar(&showDiff, "show-diff", showDiff,
		"Print the changed lines of drifted secret files in plaintext, not just their names (default: false)")
	return cmd
}
