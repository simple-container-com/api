// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package secrets

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"testing"

	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

// TestFingerprintPublicKey pins the shape of the fingerprint `sc secrets
// allowed-keys` prints: it must equal what `ssh-keygen -lf` produces, because
// the whole point (incident 2027-01-01, postmortem item 12) is being able to
// cross-reference a retired key against authorized_keys and GitHub deploy-key
// listings without converting anything.
func TestFingerprintPublicKey(t *testing.T) {
	t.Run("rsa key reports fingerprint, type and bits", func(t *testing.T) {
		RegisterTestingT(t)

		privKey, err := rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).ToNot(HaveOccurred())
		sshPub, err := ssh.NewPublicKey(&privKey.PublicKey)
		Expect(err).ToNot(HaveOccurred())
		authorized := string(ssh.MarshalAuthorizedKey(sshPub))

		got, err := FingerprintPublicKey(authorized)
		Expect(err).ToNot(HaveOccurred())
		Expect(got.Type).To(Equal("ssh-rsa"))
		Expect(got.Bits).To(Equal(2048))
		Expect(got.Fingerprint).To(Equal(ssh.FingerprintSHA256(sshPub)))
		Expect(got.Fingerprint).To(HavePrefix("SHA256:"))
		Expect(got.Err).ToNot(HaveOccurred())
		Expect(got.String()).To(Equal("2048 " + got.Fingerprint + " (ssh-rsa)"))
	})

	t.Run("ed25519 key reports fingerprint, type and bits", func(t *testing.T) {
		RegisterTestingT(t)

		pub, _, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).ToNot(HaveOccurred())
		sshPub, err := ssh.NewPublicKey(pub)
		Expect(err).ToNot(HaveOccurred())

		got, err := FingerprintPublicKey(string(ssh.MarshalAuthorizedKey(sshPub)))
		Expect(err).ToNot(HaveOccurred())
		Expect(got.Type).To(Equal("ssh-ed25519"))
		Expect(got.Bits).To(Equal(256))
		Expect(got.Fingerprint).To(Equal(ssh.FingerprintSHA256(sshPub)))
	})

	// Registry keys are stored trimmed (TrimPubKey drops the comment), so the
	// fingerprint must not depend on the comment being there.
	t.Run("a trimmed key fingerprints the same as the full line", func(t *testing.T) {
		RegisterTestingT(t)

		full := anotherPubKey(t) + " someone@example.com"
		withComment, err := FingerprintPublicKey(full)
		Expect(err).ToNot(HaveOccurred())
		trimmed, err := FingerprintPublicKey(TrimPubKey(full))
		Expect(err).ToNot(HaveOccurred())

		Expect(trimmed.Fingerprint).To(Equal(withComment.Fingerprint))
		Expect(withComment.Comment).To(Equal("someone@example.com"))
		Expect(trimmed.Comment).To(BeEmpty())
		// The comment, when present, is shown: it is how a key is usually
		// recognised at a glance.
		Expect(withComment.String()).To(ContainSubstring("someone@example.com"))
	})

	// An unparseable recipient is exactly what an audit is looking for, so it
	// has to be reported rather than skipped or rendered as a blank row.
	t.Run("an unparseable key is reported, not hidden", func(t *testing.T) {
		RegisterTestingT(t)

		got, err := FingerprintPublicKey("ssh-rsa not-actually-base64")
		Expect(err).To(HaveOccurred())
		Expect(got.Err).To(HaveOccurred())
		Expect(got.Fingerprint).To(BeEmpty())
		// It still says what it claimed to be, which narrows the search.
		Expect(got.Type).To(Equal("ssh-rsa"))
		Expect(got.String()).To(Equal("unparseable ssh-rsa key"))
	})

	t.Run("an empty key does not panic", func(t *testing.T) {
		RegisterTestingT(t)

		got, err := FingerprintPublicKey("")
		Expect(err).To(HaveOccurred())
		Expect(got.Type).To(BeEmpty())
		Expect(got.String()).To(Equal("unparseable key"))
	})
}
