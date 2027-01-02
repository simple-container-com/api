// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_secrets

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"

	"github.com/simple-container-com/api/pkg/api/secrets"
	"github.com/simple-container-com/api/pkg/cmd/root_cmd"
)

// listingCryptor serves a fixed recipient list to `sc secrets allowed-keys`.
type listingCryptor struct {
	secrets.Cryptor

	keys   []string
	ownKey string
}

func (c *listingCryptor) GetSecretFiles() secrets.EncryptedSecretFiles {
	files := secrets.EncryptedSecretFiles{Secrets: map[string]secrets.EncryptedSecrets{}}
	for _, key := range c.keys {
		files.Secrets[key] = secrets.EncryptedSecrets{}
	}
	return files
}

func (c *listingCryptor) PublicKey() string { return c.ownKey }

func testEd25519PubKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	Expect(err).ToNot(HaveOccurred())
	sshPub, err := ssh.NewPublicKey(pub)
	Expect(err).ToNot(HaveOccurred())
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
}

// TestAllowedKeysShowsFingerprints pins incident 2027-01-01, postmortem item 12:
// `sc secrets allowed-keys` printed bare base64 blobs, so answering "which
// repositories still trust this retired key?" meant eyeballing 400-character
// strings across every checkout. Each recipient now carries its OpenSSH SHA256
// fingerprint, which is greppable and matches `ssh-keygen -lf`.
func TestAllowedKeysShowsFingerprints(t *testing.T) {
	run := func(t *testing.T, cryptor secrets.Cryptor) string {
		t.Helper()
		sCmd := &secretsCmd{Root: &root_cmd.RootCmd{Provisioner: &fakeProvisioner{cryptor: cryptor}}}
		secretsCommand := &cobra.Command{Use: "secrets", SilenceUsage: true, SilenceErrors: true}
		secretsCommand.AddCommand(NewAllowedKeysCmd(sCmd))
		root := &cobra.Command{Use: "sc", SilenceUsage: true, SilenceErrors: true}
		root.AddCommand(secretsCommand)
		root.SetArgs([]string{"secrets", "allowed-keys"})
		out := &strings.Builder{}
		root.SetOut(out)
		root.SetErr(&strings.Builder{})

		Expect(root.Execute()).To(Succeed())
		return out.String()
	}

	t.Run("every key is listed with its fingerprint", func(t *testing.T) {
		RegisterTestingT(t)

		keyA := testEd25519PubKey(t)
		keyB := testEd25519PubKey(t)
		out := run(t, &listingCryptor{keys: []string{keyA, keyB}})

		for _, key := range []string{keyA, keyB} {
			fingerprint, err := secrets.FingerprintPublicKey(key)
			Expect(err).ToNot(HaveOccurred())
			Expect(out).To(ContainSubstring(fingerprint.Fingerprint))
			// The raw key stays, so existing scripts that copy it keep working.
			Expect(out).To(ContainSubstring(key))
		}
	})

	// A listing that reshuffles on every run cannot be diffed between repos or
	// between days, which is the main thing an audit does with it.
	t.Run("the listing is ordered deterministically", func(t *testing.T) {
		RegisterTestingT(t)

		keys := []string{testEd25519PubKey(t), testEd25519PubKey(t), testEd25519PubKey(t)}
		cryptor := &listingCryptor{keys: keys}

		first := run(t, cryptor)
		for i := 0; i < 5; i++ {
			Expect(run(t, cryptor)).To(Equal(first), "allowed-keys output must not depend on map order")
		}
	})

	t.Run("the current profile's own key is marked", func(t *testing.T) {
		RegisterTestingT(t)

		mine := testEd25519PubKey(t)
		theirs := testEd25519PubKey(t)
		out := run(t, &listingCryptor{keys: []string{mine, theirs}, ownKey: mine + " me@example.com"})

		mineFp, err := secrets.FingerprintPublicKey(mine)
		Expect(err).ToNot(HaveOccurred())
		theirsFp, err := secrets.FingerprintPublicKey(theirs)
		Expect(err).ToNot(HaveOccurred())

		Expect(out).To(ContainSubstring(mineFp.Fingerprint + " (ssh-ed25519) [this profile]"))
		Expect(out).ToNot(ContainSubstring(theirsFp.Fingerprint + " (ssh-ed25519) [this profile]"))
	})

	// A recipient sc cannot even parse is the strongest possible audit signal,
	// so the listing must not drop it or abort on it.
	t.Run("an unparseable recipient is still listed", func(t *testing.T) {
		RegisterTestingT(t)

		good := testEd25519PubKey(t)
		out := run(t, &listingCryptor{keys: []string{good, "ssh-rsa not-actually-base64"}})

		Expect(out).To(ContainSubstring("unparseable ssh-rsa key"))
		Expect(out).To(ContainSubstring("ssh-rsa not-actually-base64"))
		Expect(out).To(ContainSubstring(good))
	})
}
