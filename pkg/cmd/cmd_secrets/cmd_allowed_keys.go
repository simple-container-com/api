// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_secrets

import (
	"fmt"
	"sort"

	"github.com/spf13/cobra"

	"github.com/simple-container-com/api/pkg/api/secrets"
)

func NewAllowedKeysCmd(sCmd *secretsCmd) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "allowed-keys",
		Short: "List public keys allowed to decrypt secrets",
		Long: "List public keys allowed to decrypt secrets, each with its OpenSSH " +
			"SHA256 fingerprint. The fingerprint is the same string `ssh-keygen -lf` " +
			"prints, so a retired key can be searched for across repositories and " +
			"cross-referenced with GitHub's deploy-key listings.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cryptor := sCmd.Root.Provisioner.Cryptor()
			ownKey := secrets.TrimPubKey(cryptor.PublicKey())

			// Map iteration order is random; an audit listing that reshuffles on
			// every run cannot be diffed between repos or between days.
			pubKeys := make([]string, 0, len(cryptor.GetSecretFiles().Secrets))
			for pubKey := range cryptor.GetSecretFiles().Secrets {
				pubKeys = append(pubKeys, pubKey)
			}
			sort.Strings(pubKeys)

			for _, pubKey := range pubKeys {
				// A key that fails to parse is still listed, with the failure
				// spelled out: an unreadable recipient is a finding, not a row
				// to silently drop.
				fingerprint, _ := secrets.FingerprintPublicKey(pubKey)
				line := fingerprint.String()
				if pubKey == ownKey {
					line += " [this profile]"
				}
				// Writes go through the command's writer (stdout by default) so
				// the listing can be captured and asserted on.
				out := cmd.OutOrStdout()
				fmt.Fprintln(out, line)
				fmt.Fprintln(out, pubKey)
				fmt.Fprintln(out)
			}
			return nil
		},
	}
	return cmd
}
