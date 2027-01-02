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
	"github.com/simple-container-com/api/pkg/provisioner"
)

// Every `sc secrets` subcommand that can reach ensureDiffAcceptable needs a
// non-interactive escape hatch, because the interactive path prints the
// plaintext of each changed registry file — private keys included — and then
// blocks on a [Y/N] prompt. `allow` and `disallow` shipped without one for a
// while, which made them unusable from any non-TTY context (CI, a coding agent,
// a script) and leaked the values on the way to failing. These tests pin the
// flag onto every such command so the next one added cannot quietly omit it.
func TestDiffPromptingCommandsExposeForceFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func(*secretsCmd) *cobra.Command
	}{
		{name: "hide", new: NewHideCmd},
		{name: "reveal", new: NewRevealCmd},
		{name: "add", new: NewAddCmd},
		{name: "allow", new: NewAllowCmd},
		{name: "disallow", new: NewDisallowCmd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RegisterTestingT(t)

			flag := tc.new(&secretsCmd{}).Flags().Lookup("force")
			Expect(flag).ToNot(BeNil(), "%s must offer --force", tc.name)
			Expect(flag.Shorthand).To(Equal("F"), "%s must offer -F", tc.name)
			Expect(flag.DefValue).To(Equal("false"), "%s must default to interactive", tc.name)
		})
	}
}

// TestPublicKeyCommandsRequireAtLeastOneKey pins the argument validation on the
// two commands that dereference the key arguments directly: without it, a bare
// `sc secrets allow` panicked with an index-out-of-range instead of printing
// usage.
func TestPublicKeyCommandsRequireAtLeastOneKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "allow without a key", args: []string{"secrets", "allow"}},
		{name: "disallow without a key", args: []string{"secrets", "disallow"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RegisterTestingT(t)
			clearAgentEnv(t)

			sCmd := &secretsCmd{}
			secretsCommand := &cobra.Command{Use: "secrets", SilenceUsage: true, SilenceErrors: true}
			secretsCommand.AddCommand(NewAllowCmd(sCmd), NewDisallowCmd(sCmd))
			root := &cobra.Command{Use: "sc", SilenceUsage: true, SilenceErrors: true}
			root.AddCommand(secretsCommand)
			root.SetArgs(tc.args)
			root.SetOut(&strings.Builder{})
			root.SetErr(&strings.Builder{})

			// sCmd.Root is nil, so a missing Args check would panic in RunE
			// rather than return this error.
			err := root.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("requires at least 1 arg"))
		})
	}
}

// recordingCryptor records the public-key calls the command layer makes. The
// embedded nil interface gives it the rest of the (large) Cryptor method set;
// anything these commands are not supposed to touch panics loudly if reached.
type recordingCryptor struct {
	secrets.Cryptor

	currentKey        string
	knownKeys         []string
	decryptAllForce   []bool
	decryptAllDisplay []secrets.DiffDisplay
	added             []string
	addedForce        []bool
	addedDisplay      []secrets.DiffDisplay
	removed           []string
	removedForce      []bool
	removedDisplay    []secrets.DiffDisplay
}

func (c *recordingCryptor) PublicKey() string { return c.currentKey }

func (c *recordingCryptor) GetKnownPublicKeys() []string { return c.knownKeys }

// appliedDisplay resolves the options the command passed, the same way the
// cryptor does: DiffOption is an exported func type, so a test can fold it.
func appliedDisplay(opts []secrets.DiffOption) secrets.DiffDisplay {
	display := secrets.DiffLines
	for _, opt := range opts {
		opt(&display)
	}
	return display
}

func (c *recordingCryptor) DecryptAll(forceChanged bool, opts ...secrets.DiffOption) error {
	c.decryptAllForce = append(c.decryptAllForce, forceChanged)
	c.decryptAllDisplay = append(c.decryptAllDisplay, appliedDisplay(opts))
	return nil
}

func (c *recordingCryptor) AddPublicKey(pubKey string, forceChanged bool, opts ...secrets.DiffOption) error {
	c.added = append(c.added, pubKey)
	c.addedForce = append(c.addedForce, forceChanged)
	c.addedDisplay = append(c.addedDisplay, appliedDisplay(opts))
	return nil
}

func (c *recordingCryptor) RemovePublicKey(pubKey string, forceChanged bool, opts ...secrets.DiffOption) error {
	c.removed = append(c.removed, pubKey)
	c.removedForce = append(c.removedForce, forceChanged)
	c.removedDisplay = append(c.removedDisplay, appliedDisplay(opts))
	return nil
}

type fakeProvisioner struct {
	provisioner.Provisioner

	cryptor secrets.Cryptor
}

func (p *fakeProvisioner) Cryptor() secrets.Cryptor { return p.cryptor }

func TestDisallowRefusesCurrentKeyBeforeReveal(t *testing.T) {
	RegisterTestingT(t)
	clearAgentEnv(t)
	current := testEd25519PubKey(t)
	cryptor := &recordingCryptor{currentKey: current + " current"}
	sCmd := &secretsCmd{Root: &root_cmd.RootCmd{Provisioner: &fakeProvisioner{cryptor: cryptor}}}
	cmd := NewDisallowCmd(sCmd)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs([]string{"--force", testEd25519PubKey(t), current + " alias"})

	Expect(cmd.Execute()).To(MatchError(ContainSubstring("different key that stays allowed")))
	Expect(cryptor.decryptAllForce).To(BeEmpty())
	Expect(cryptor.removed).To(BeEmpty())
}

func TestDisallowRefusesInvalidRecipientsBeforeReveal(t *testing.T) {
	RegisterTestingT(t)
	current := testEd25519PubKey(t)
	other := testEd25519PubKey(t)
	for _, tc := range []struct {
		name string
		arg  string
		want string
	}{
		{"missing key", testEd25519PubKey(t) + " missing", "not found in secrets"},
		{"duplicate argument", other, "duplicate"},
		{"duplicate with another comment", other + " alias", "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RegisterTestingT(t)
			clearAgentEnv(t)
			cryptor := &recordingCryptor{currentKey: current, knownKeys: []string{current, other + " teammate"}}
			sCmd := &secretsCmd{Root: &root_cmd.RootCmd{Provisioner: &fakeProvisioner{cryptor: cryptor}}}
			cmd := NewDisallowCmd(sCmd)
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			cmd.SetArgs([]string{"--force", other, tc.arg})

			Expect(cmd.Execute()).To(MatchError(And(ContainSubstring(tc.want), ContainSubstring(tc.arg))))
			Expect(cryptor.decryptAllForce).To(BeEmpty())
			Expect(cryptor.removed).To(BeEmpty())
		})
	}
}

// TestPublicKeyCommandsActOnEveryKey pins the multi-key form the secrets guide
// documents (`sc secrets allow "key1" "key2"`). Both commands used to read
// args[0] only, so every key after the first was silently dropped — the command
// reported success while the teammate it named still could not read anything.
// It also pins that -F reaches the cryptor on BOTH halves of the operation: the
// reveal and the re-encryption each run ensureDiffAcceptable independently, so
// a force that covers only one of them still prints plaintext and still blocks.
func TestPublicKeyCommandsActOnEveryKey(t *testing.T) {
	RegisterTestingT(t)
	key1 := testEd25519PubKey(t) + " one@example.com"
	key2 := testEd25519PubKey(t) + " two@example.com"

	run := func(t *testing.T, args ...string) *recordingCryptor {
		t.Helper()
		cryptor := &recordingCryptor{currentKey: testEd25519PubKey(t), knownKeys: []string{key1, key2}}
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

	t.Run("allow grants every key", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		cryptor := run(t, "allow", "--force", key1, key2)
		Expect(cryptor.added).To(Equal([]string{key1, key2}))
		Expect(cryptor.addedForce).To(Equal([]bool{true, true}))
		Expect(cryptor.decryptAllForce).To(Equal([]bool{true}))
	})

	t.Run("disallow revokes every key", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		cryptor := run(t, "disallow", "-F", key1, key2)
		Expect(cryptor.removed).To(Equal([]string{key1, key2}))
		Expect(cryptor.removedForce).To(Equal([]bool{true, true}))
		Expect(cryptor.decryptAllForce).To(Equal([]bool{true}))
	})

	t.Run("a human session without -F stays interactive", func(t *testing.T) {
		RegisterTestingT(t)
		clearAgentEnv(t)

		cryptor := run(t, "allow", key1)
		Expect(cryptor.added).To(Equal([]string{key1}))
		Expect(cryptor.addedForce).To(Equal([]bool{false}))
		Expect(cryptor.decryptAllForce).To(Equal([]bool{false}))
	})
}
