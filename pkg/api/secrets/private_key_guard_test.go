// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package secrets

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	stderrors "errors"
	"os"
	"path"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

// rsaKeyPair returns a PKCS#1 PEM private key and its authorized_keys public
// half — the shape a deploy key takes when somebody pastes one into a secrets
// file.
func rsaKeyPair(t *testing.T) (privPEM string, pubKey string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	Expect(err).ToNot(HaveOccurred())
	privPEM = string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
	sshPub, err := ssh.NewPublicKey(&key.PublicKey)
	Expect(err).ToNot(HaveOccurred())
	return privPEM, TrimPubKey(string(ssh.MarshalAuthorizedKey(sshPub)))
}

// ed25519KeyPair returns an OpenSSH-format private key and its public half.
func ed25519KeyPair(t *testing.T) (privPEM string, pubKey string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	Expect(err).ToNot(HaveOccurred())
	block, err := ssh.MarshalPrivateKey(priv, "")
	Expect(err).ToNot(HaveOccurred())
	sshPub, err := ssh.NewPublicKey(pub)
	Expect(err).ToNot(HaveOccurred())
	return string(pem.EncodeToMemory(block)), TrimPubKey(string(ssh.MarshalAuthorizedKey(sshPub)))
}

// indentPEM renders a PEM the way a YAML block scalar does — every line
// indented under its key — which is how a private key actually appears inside a
// secrets.yaml.
func indentPEM(privPEM string) string {
	lines := strings.Split(strings.TrimRight(privPEM, "\n"), "\n")
	for i, line := range lines {
		lines[i] = "    " + line
	}
	return strings.Join(lines, "\n")
}

// TestFindRecipientPrivateKeys drives the detector directly: it must recognise
// the forms a private key takes inside a YAML secrets file, and it must not
// cry wolf over a private key that is NOT a recipient of this registry.
//
// Incident 2027-01-01, postmortem item 3: a private key stored inside the
// registry it unlocks escalates every other recipient into that key, and
// revoking the recipient later does nothing about the copy in the blob and in
// Git history.
func TestFindRecipientPrivateKeys(t *testing.T) {
	t.Run("a bare PEM private key of a recipient is found", func(t *testing.T) {
		RegisterTestingT(t)

		privPEM, pubKey := rsaKeyPair(t)
		matches := findRecipientPrivateKeys("stacks/common/secrets.yaml", []byte(privPEM), []string{pubKey})

		Expect(matches).To(HaveLen(1))
		Expect(matches[0].FilePath).To(Equal("stacks/common/secrets.yaml"))
		Expect(matches[0].KeyType).To(Equal("ssh-rsa"))
		fingerprint, err := FingerprintPublicKey(pubKey)
		Expect(err).ToNot(HaveOccurred())
		Expect(matches[0].Fingerprint).To(Equal(fingerprint.Fingerprint))
	})

	// The form this actually takes in the field: `deployKey: |` with the PEM
	// indented beneath it. pem.Decode cannot read indented bodies, so without
	// the de-indenting pass the guard would miss every real-world case.
	t.Run("a YAML block scalar is found", func(t *testing.T) {
		RegisterTestingT(t)

		privPEM, pubKey := ed25519KeyPair(t)
		content := "values:\n  DEPLOY_KEY: |\n" + indentPEM(privPEM) + "\n  OTHER: value\n"

		matches := findRecipientPrivateKeys("stacks/common/secrets.yaml", []byte(content), []string{pubKey})
		Expect(matches).To(HaveLen(1))
		Expect(matches[0].KeyType).To(Equal("ssh-ed25519"))
	})

	// The other common form: a double-quoted scalar with the newlines written
	// as the two characters \n.
	t.Run("an escaped-newline scalar is found", func(t *testing.T) {
		RegisterTestingT(t)

		privPEM, pubKey := rsaKeyPair(t)
		escaped := strings.ReplaceAll(strings.TrimRight(privPEM, "\n"), "\n", `\n`)
		content := "values:\n  DEPLOY_KEY: \"" + escaped + "\"\n"

		Expect(findRecipientPrivateKeys("f.yaml", []byte(content), []string{pubKey})).To(HaveLen(1))
	})

	// The whole point is "a recipient's key". An unrelated private key is
	// somebody else's problem — flagging it would train operators to ignore the
	// error, and they already have plenty of private keys in secrets files.
	t.Run("a private key that is not a recipient is ignored", func(t *testing.T) {
		RegisterTestingT(t)

		privPEM, _ := rsaKeyPair(t)
		_, otherRecipient := rsaKeyPair(t)

		Expect(findRecipientPrivateKeys("f.yaml", []byte(privPEM), []string{otherRecipient})).To(BeEmpty())
	})

	t.Run("a recipient's public key on its own is not a finding", func(t *testing.T) {
		RegisterTestingT(t)

		_, pubKey := rsaKeyPair(t)
		content := "values:\n  AUTHORIZED: " + pubKey + "\n"

		Expect(findRecipientPrivateKeys("f.yaml", []byte(content), []string{pubKey})).To(BeEmpty())
	})

	// "It is passphrase-protected" is not a defence when the passphrase lives in
	// the same secrets file. OpenSSH keeps the public half in cleartext inside
	// the container, so the match is still provable.
	t.Run("a passphrase-protected recipient key is still found", func(t *testing.T) {
		RegisterTestingT(t)

		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).ToNot(HaveOccurred())
		block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("hunter2"))
		Expect(err).ToNot(HaveOccurred())
		sshPub, err := ssh.NewPublicKey(pub)
		Expect(err).ToNot(HaveOccurred())
		pubKey := TrimPubKey(string(ssh.MarshalAuthorizedKey(sshPub)))

		matches := findRecipientPrivateKeys("f.yaml", pem.EncodeToMemory(block), []string{pubKey})
		Expect(matches).To(HaveLen(1))
		Expect(matches[0].KeyType).To(Equal("ssh-ed25519"))
	})

	t.Run("each offending key is reported once", func(t *testing.T) {
		RegisterTestingT(t)

		privPEM, pubKey := rsaKeyPair(t)
		// The same key in two of the renderings scanVariants produces; it must
		// not be counted twice.
		content := privPEM + "\nvalues:\n  COPY: |\n" + indentPEM(privPEM) + "\n"

		Expect(findRecipientPrivateKeys("f.yaml", []byte(content), []string{pubKey})).To(HaveLen(1))
	})

	t.Run("two different offending keys are both reported", func(t *testing.T) {
		RegisterTestingT(t)

		privA, pubA := rsaKeyPair(t)
		privB, pubB := ed25519KeyPair(t)

		matches := findRecipientPrivateKeys("f.yaml", []byte(privA+"\n"+privB), []string{pubA, pubB})
		Expect(matches).To(HaveLen(2))
	})

	t.Run("a registry with no recipients and junk content is safe", func(t *testing.T) {
		RegisterTestingT(t)

		privPEM, pubKey := rsaKeyPair(t)
		Expect(findRecipientPrivateKeys("f.yaml", []byte(privPEM), nil)).To(BeEmpty())
		Expect(findRecipientPrivateKeys("f.yaml", []byte("values:\n  A: b\n"), []string{pubKey})).To(BeEmpty())
		Expect(findRecipientPrivateKeys("f.yaml", nil, []string{pubKey})).To(BeEmpty())
		// An unparseable recipient cannot match anything, and must not panic.
		Expect(findRecipientPrivateKeys("f.yaml", []byte(privPEM), []string{"ssh-rsa nonsense"})).To(BeEmpty())
	})
}

// TestEncryptRefusesRecipientPrivateKey is the end-to-end half: the refusal has
// to happen on the real encrypt path, before anything is written, for every
// command that re-encrypts the registry.
func TestEncryptRefusesRecipientPrivateKey(t *testing.T) {
	// storeRecipientKey registers a teammate's public key, then writes that
	// teammate's PRIVATE key into the registered secret file — the exact
	// mistake the guard exists to catch.
	storeRecipientKey := func(t *testing.T, c Cryptor, workDir string) string {
		t.Helper()
		privPEM, pubKey := ed25519KeyPair(t)
		Expect(c.AddPublicKey(pubKey, true)).To(Succeed())
		Expect(os.WriteFile(
			path.Join(workDir, "stacks/common/secrets.yaml"),
			[]byte("values:\n  DEPLOY_KEY: |\n"+indentPEM(privPEM)+"\n"),
			0o600,
		)).To(Succeed())
		fingerprint, err := FingerprintPublicKey(pubKey)
		Expect(err).ToNot(HaveOccurred())
		return fingerprint.Fingerprint
	}

	t.Run("EncryptChanged refuses and names the fingerprint, not the key", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, writer, reader, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()

		fingerprint := storeRecipientKey(t, c, workDir)
		writer.reset()
		reader.calls = 0

		err := c.EncryptChanged(true, true)
		Expect(err).To(HaveOccurred())
		Expect(stderrors.Is(err, ErrRecipientPrivateKeyInRegistry)).To(BeTrue(),
			"error must wrap ErrRecipientPrivateKeyInRegistry, got: %v", err)
		Expect(err.Error()).To(ContainSubstring("stacks/common/secrets.yaml"))
		Expect(err.Error()).To(ContainSubstring(fingerprint))
		// The key material itself must never reach an error string or a log.
		Expect(err.Error()).ToNot(ContainSubstring("PRIVATE KEY"))
	})

	// `sc secrets allow` re-encrypts, so it has to refuse too — otherwise the
	// offending file is handed to one more recipient on the way past.
	t.Run("AddPublicKey refuses", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, _, _, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()

		storeRecipientKey(t, c, workDir)

		err := c.AddPublicKey(anotherPubKey(t), true)
		Expect(err).To(HaveOccurred())
		Expect(stderrors.Is(err, ErrRecipientPrivateKeyInRegistry)).To(BeTrue())
	})

	// --force skips the DIFF prompt, not this. A non-interactive caller is
	// exactly the one that would otherwise store the key unnoticed.
	t.Run("force does not bypass the refusal", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, _, _, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()

		storeRecipientKey(t, c, workDir)

		Expect(stderrors.Is(c.AddFile("stacks/common/secrets.yaml", true), ErrRecipientPrivateKeyInRegistry)).To(BeTrue())
	})

	// Removing the file from the registry must still work: it drops the path
	// before re-encrypting, so it is the remediation route the error suggests.
	t.Run("removing the file from the registry is still possible", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, _, _, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()

		storeRecipientKey(t, c, workDir)

		Expect(c.RemoveFile("stacks/common/secrets.yaml")).To(Succeed())
	})

	// The ordinary case must not regress: a registry with no recipient keys
	// inside it re-encrypts exactly as before.
	t.Run("an ordinary secrets file still encrypts", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, _, _, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()

		Expect(c.AddPublicKey(anotherPubKey(t), true)).To(Succeed())
		// A private key that belongs to nobody on the recipient list is fine.
		privPEM, _ := rsaKeyPair(t)
		Expect(os.WriteFile(
			path.Join(workDir, "stacks/common/secrets.yaml"),
			[]byte("values:\n  THIRD_PARTY_KEY: |\n"+indentPEM(privPEM)+"\n"),
			0o600,
		)).To(Succeed())

		Expect(c.EncryptChanged(true, true)).To(Succeed())
	})
}

// TestRevealWarnsAboutRecipientPrivateKey pins the other side of the trade-off:
// reveal WARNS where encryption refuses. Failing here would block the only way
// to inspect and remove an already-stored key, and by then the exposure has
// already happened.
func TestRevealWarnsAboutRecipientPrivateKey(t *testing.T) {
	RegisterTestingT(t)

	c, workDir, writer, reader, cleanup := grantTestCryptor(t, "Y")
	defer cleanup()

	// Store the key while it is not yet a recipient, so encryption allows it,
	// then grant it — the state a repo is in after the mistake was made on an
	// older sc build.
	privPEM, pubKey := ed25519KeyPair(t)
	Expect(os.WriteFile(
		path.Join(workDir, "stacks/common/secrets.yaml"),
		[]byte("values:\n  DEPLOY_KEY: |\n"+indentPEM(privPEM)+"\n"),
		0o600,
	)).To(Succeed())
	Expect(c.EncryptChanged(true, true)).To(Succeed())
	ci := c.(*cryptor)
	ci.secrets.Secrets[pubKey] = ci.secrets.Secrets[TrimPubKey(ci.currentPublicKey)]
	writer.reset()
	reader.calls = 0

	Expect(c.DecryptAll(true)).To(Succeed())

	fingerprint, err := FingerprintPublicKey(pubKey)
	Expect(err).ToNot(HaveOccurred())
	out := writer.String()
	Expect(out).To(ContainSubstring("WARNING"))
	Expect(out).To(ContainSubstring(fingerprint.Fingerprint))
	Expect(out).To(ContainSubstring("stacks/common/secrets.yaml"))
	// Fingerprints only, never the key.
	Expect(out).ToNot(ContainSubstring("PRIVATE KEY"))
}
