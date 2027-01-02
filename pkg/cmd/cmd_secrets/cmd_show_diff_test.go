// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_secrets

import (
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"

	"github.com/simple-container-com/api/pkg/api/secrets"
	"github.com/simple-container-com/api/pkg/cmd/root_cmd"
)

// TestPublicKeyCommandsHidePlaintextByDefault pins the command-layer half of
// the plaintext-diff fix: `sc secrets allow` and `disallow`
// must not print plaintext by DEFAULT. Neither command changes file content, so
// any diff they show is pre-existing worktree drift; the operator needs to know
// which files drifted, not what is in them.
//
// It checks BOTH halves of each command — the reveal (DecryptAll) and the
// re-encryption (Add/RemovePublicKey) run the guard independently, so a display
// mode that reached only one of them would still leak.
func TestPublicKeyCommandsHidePlaintextByDefault(t *testing.T) {
	const key = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC one@example.com"

	run := func(t *testing.T, args ...string) *recordingCryptor {
		t.Helper()
		cryptor := &recordingCryptor{currentKey: testEd25519PubKey(t), knownKeys: []string{key}}
		sCmd := &secretsCmd{Root: &root_cmd.RootCmd{Provisioner: &fakeProvisioner{cryptor: cryptor}}}
		secretsCommand := &cobra.Command{Use: "secrets", SilenceUsage: true, SilenceErrors: true}
		secretsCommand.AddCommand(NewAllowCmd(sCmd), NewDisallowCmd(sCmd))
		root := &cobra.Command{Use: "sc", SilenceUsage: true, SilenceErrors: true}
		root.AddCommand(secretsCommand)
		root.SetArgs(append([]string{"secrets"}, args...))
		root.SetOut(&strings.Builder{})
		root.SetErr(&strings.Builder{})

		Expect(root.Execute()).To(Succeed())
		return cryptor
	}

	t.Run("allow hides content on both halves", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		cryptor := run(t, "allow", key)
		Expect(cryptor.decryptAllDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffFilesOnly}))
		Expect(cryptor.addedDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffFilesOnly}))
	})

	t.Run("disallow hides content on both halves", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		cryptor := run(t, "disallow", key)
		Expect(cryptor.decryptAllDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffFilesOnly}))
		Expect(cryptor.removedDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffFilesOnly}))
	})

	// The escape hatch: an operator who genuinely wants to read the drifted
	// lines can still ask for them, on both halves.
	t.Run("--show-diff opts back in to the lines", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		cryptor := run(t, "allow", "--show-diff", key)
		Expect(cryptor.decryptAllDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffLines}))
		Expect(cryptor.addedDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffLines}))

		cryptor = run(t, "disallow", "--show-diff", key)
		Expect(cryptor.decryptAllDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffLines}))
		Expect(cryptor.removedDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffLines}))
	})

	// Every key in a multi-key grant gets the same treatment, not just the
	// first: each one re-encrypts the registry and runs the guard again.
	t.Run("every key in a multi-key grant hides content", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		const key2 = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC two@example.com"
		cryptor := run(t, "allow", key, key2)
		Expect(cryptor.addedDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffFilesOnly, secrets.DiffFilesOnly}))
	})

	// --force short-circuits the guard before it prints anything, so the display
	// mode is moot — but it must not accidentally flip back to lines.
	t.Run("--force still carries the files-only default", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		cryptor := run(t, "allow", "--force", key)
		Expect(cryptor.addedForce).To(Equal([]bool{true}))
		Expect(cryptor.addedDisplay).To(Equal([]secrets.DiffDisplay{secrets.DiffFilesOnly}))
	})
}

// TestDiffDisplayFor pins the flag-to-mode mapping on its own, so a reader does
// not have to infer the default from a cobra wiring test.
func TestDiffDisplayFor(t *testing.T) {
	RegisterTestingT(t)

	Expect(diffDisplayFor(false)).To(Equal(secrets.DiffFilesOnly))
	Expect(diffDisplayFor(true)).To(Equal(secrets.DiffLines))
}

// TestPublicKeyCommandsDeclareShowDiff keeps the flag discoverable: it is the
// only way back to the old output, so it has to be in --help, and it must not
// steal -F or any other existing shorthand.
func TestPublicKeyCommandsDeclareShowDiff(t *testing.T) {
	RegisterTestingT(t)

	for _, newCmd := range []func(*secretsCmd) *cobra.Command{NewAllowCmd, NewDisallowCmd} {
		cmd := newCmd(&secretsCmd{})
		flag := cmd.Flags().Lookup("show-diff")
		Expect(flag).ToNot(BeNil(), "%s has no --show-diff flag", cmd.Use)
		Expect(flag.Shorthand).To(BeEmpty(), "%s --show-diff must not take a shorthand", cmd.Use)
		Expect(flag.DefValue).To(Equal("false"), "%s --show-diff must default to off", cmd.Use)
		Expect(cmd.Flags().Lookup("force").Shorthand).To(Equal("F"))
	}
}
