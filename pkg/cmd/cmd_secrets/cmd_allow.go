// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_secrets

import (
	"github.com/spf13/cobra"
)

func NewAllowCmd(sCmd *secretsCmd) *cobra.Command {
	var forceAllow bool

	cmd := &cobra.Command{
		Use:   "allow",
		Short: "Allow public key to read secrets",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseInteractiveUnderAgent(cmd, "--force", forceAllow); err != nil {
				return err
			}
			// Reveal secrets first to ensure we're working with the latest state
			if err := sCmd.Root.Provisioner.Cryptor().DecryptAll(forceAllow); err != nil {
				return err
			}
			// Several keys may be granted in one go — the documented form. Each
			// grant re-encrypts the whole registry, so they cannot be batched.
			for _, pubKey := range args {
				if err := sCmd.Root.Provisioner.Cryptor().AddPublicKey(pubKey, forceAllow); err != nil {
					return err
				}
			}
			return nil
		},
	}
	// Granting a key means revealing every registry file and re-encrypting it, so
	// both halves reach ensureDiffAcceptable: any file whose worktree copy differs
	// from its encrypted copy gets its plaintext printed line by line — private
	// keys included — before the command blocks on "do you accept changes [Y/N]?".
	// --force accepts those changes without printing or prompting.
	cmd.Flags().BoolVarP(&forceAllow, "force", "F", forceAllow,
		"Accept secret file changes without printing a diff or prompting (default: false)")
	return cmd
}
