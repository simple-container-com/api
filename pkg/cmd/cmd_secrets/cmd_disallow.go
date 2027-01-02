// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_secrets

import (
	"github.com/samber/lo"
	"github.com/spf13/cobra"

	"github.com/simple-container-com/api/pkg/api/secrets"
	"github.com/simple-container-com/api/pkg/cmd/root_cmd"
)

func NewDisallowCmd(sCmd *secretsCmd) *cobra.Command {
	var (
		forceDisallow bool
		showDiff      bool
	)

	cmd := &cobra.Command{
		Use:   "disallow",
		Short: "Disallow public key to read secrets",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseInteractiveUnderAgent(cmd, "--force", forceDisallow); err != nil {
				return err
			}
			cryptor := sCmd.Root.Provisioner.Cryptor()
			// Check the whole request before revealing files or removing any keys.
			for _, pubKey := range args {
				if err := secrets.ValidatePublicKeyRemoval(cryptor.PublicKey(), pubKey); err != nil {
					return err
				}
			}
			if err := secrets.ValidateRemovalTargets(cryptor.GetKnownPublicKeys(), args); err != nil {
				return err
			}
			diff := secrets.WithDiffDisplay(diffDisplayFor(showDiff))
			// Reveal secrets first to ensure we're working with the latest state
			if err := cryptor.DecryptAll(forceDisallow, diff); err != nil {
				return err
			}
			// Several keys may be revoked in one go — the documented form. Each
			// revocation re-encrypts the whole registry, so they cannot be batched.
			for _, pubKey := range args {
				if err := cryptor.RemovePublicKey(pubKey, forceDisallow, diff); err != nil {
					return err
				}
			}
			return nil
		},
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) != 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			if err := sCmd.Root.Init(root_cmd.IgnoreAllErrors); err == nil {
				return lo.MapToSlice(sCmd.Root.Provisioner.Cryptor().GetSecretFiles().Secrets, func(key string, _ secrets.EncryptedSecrets) string {
					return key
				}), cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
	}
	// Revoking a key reveals and re-encrypts every registry file exactly like
	// `allow` does, and changes content just as little, so it gets the same
	// files-only default: names and changed-line counts, no plaintext.
	// --show-diff prints the lines; --force accepts without either.
	cmd.Flags().BoolVarP(&forceDisallow, "force", "F", forceDisallow,
		"Accept secret file changes without printing a diff or prompting (default: false)")
	cmd.Flags().BoolVar(&showDiff, "show-diff", showDiff,
		"Print the changed lines of drifted secret files in plaintext, not just their names (default: false)")
	return cmd
}
