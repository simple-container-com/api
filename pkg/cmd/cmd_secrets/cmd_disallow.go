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
	var forceDisallow bool

	cmd := &cobra.Command{
		Use:   "disallow",
		Short: "Disallow public key to read secrets",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseInteractiveUnderAgent(cmd, "--force", forceDisallow); err != nil {
				return err
			}
			// Reveal secrets first to ensure we're working with the latest state
			if err := sCmd.Root.Provisioner.Cryptor().DecryptAll(forceDisallow); err != nil {
				return err
			}
			// Several keys may be revoked in one go — the documented form. Each
			// revocation re-encrypts the whole registry, so they cannot be batched.
			for _, pubKey := range args {
				if err := sCmd.Root.Provisioner.Cryptor().RemovePublicKey(pubKey, forceDisallow); err != nil {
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
	// `allow` does, so the same plaintext diff + [Y/N] prompt is on the path.
	// --force accepts those changes without printing or prompting.
	cmd.Flags().BoolVarP(&forceDisallow, "force", "F", forceDisallow,
		"Accept secret file changes without printing a diff or prompting (default: false)")
	return cmd
}
