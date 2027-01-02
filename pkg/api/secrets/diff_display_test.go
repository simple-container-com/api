// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package secrets

import (
	"testing"

	. "github.com/onsi/gomega"
)

// TestResolveDiffDisplay pins the default: a caller that passes no option gets
// the line-by-line diff, so every pre-existing call site keeps its behaviour.
func TestResolveDiffDisplay(t *testing.T) {
	RegisterTestingT(t)

	Expect(resolveDiffDisplay()).To(Equal(DiffLines))
	Expect(resolveDiffDisplay(WithDiffDisplay(DiffFilesOnly))).To(Equal(DiffFilesOnly))
	Expect(resolveDiffDisplay(WithDiffDisplay(DiffLines))).To(Equal(DiffLines))
	// A nil option is ignored rather than panicking: options are built from
	// flags, and a conditional builder can legitimately yield nil.
	Expect(resolveDiffDisplay(nil, WithDiffDisplay(DiffFilesOnly))).To(Equal(DiffFilesOnly))
	// Last option wins, so a caller can layer a default under an override.
	Expect(resolveDiffDisplay(WithDiffDisplay(DiffFilesOnly), WithDiffDisplay(DiffLines))).To(Equal(DiffLines))
}

// TestEnsureDiffAcceptable_FilesOnlyHidesContent drives the renderer directly:
// in files-only mode the file name and the changed-line counts are shown and
// the content is not, while the confirmation still happens.
func TestEnsureDiffAcceptable_FilesOnlyHidesContent(t *testing.T) {
	RegisterTestingT(t)

	const secretValue = "PRIVATE_KEY: leaked-plaintext-value-0000"

	t.Run("files-only prints counts, never the lines", func(t *testing.T) {
		RegisterTestingT(t)
		c, _, writer, reader, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()
		ci := c.(*cryptor)

		err := ci.ensureDiffAcceptable("stacks/common/secrets.yaml",
			[]byte("values:\n  OLD_KEY: old-plaintext-value\n"),
			[]byte("values:\n  "+secretValue+"\n"),
			false, DiffFilesOnly)
		Expect(err).ToNot(HaveOccurred())

		out := writer.String()
		Expect(out).ToNot(ContainSubstring(secretValue))
		Expect(out).ToNot(ContainSubstring("old-plaintext-value"))
		// What the operator DOES get: which file drifted and by how much.
		Expect(out).To(ContainSubstring("stacks/common/secrets.yaml"))
		Expect(out).To(ContainSubstring("+1"))
		Expect(out).To(ContainSubstring("-1"))
		Expect(out).To(ContainSubstring("--show-diff"))
		// The prompt is about the display, not the confirmation: drift still
		// has to be accepted.
		Expect(out).To(ContainSubstring("do you accept changes"))
		Expect(reader.calls).To(BeNumerically(">", 0))
	})

	t.Run("files-only still honours a refusal", func(t *testing.T) {
		RegisterTestingT(t)
		c, _, _, _, cleanup := grantTestCryptor(t, "N")
		defer cleanup()
		ci := c.(*cryptor)

		err := ci.ensureDiffAcceptable("stacks/common/secrets.yaml",
			[]byte("old\n"), []byte("new\n"), false, DiffFilesOnly)
		Expect(err).To(MatchError(ContainSubstring("not accepted")))
	})

	t.Run("files-only says nothing when nothing changed", func(t *testing.T) {
		RegisterTestingT(t)
		c, _, writer, reader, cleanup := grantTestCryptor(t, "N")
		defer cleanup()
		ci := c.(*cryptor)

		Expect(ci.ensureDiffAcceptable("stacks/common/secrets.yaml",
			[]byte("same\n"), []byte("same\n"), false, DiffFilesOnly)).To(Succeed())
		Expect(writer.String()).To(BeEmpty())
		Expect(reader.calls).To(Equal(0))
	})

	t.Run("files-only respects skipCheck", func(t *testing.T) {
		RegisterTestingT(t)
		c, _, writer, reader, cleanup := grantTestCryptor(t, "N")
		defer cleanup()
		ci := c.(*cryptor)

		Expect(ci.ensureDiffAcceptable("stacks/common/secrets.yaml",
			[]byte("old\n"), []byte("new\n"), true, DiffFilesOnly)).To(Succeed())
		Expect(writer.String()).To(BeEmpty())
		Expect(reader.calls).To(Equal(0))
	})
}

// TestAddPublicKey_FilesOnlyHidesPlaintext is the end-to-end half: the option
// has to survive AddPublicKey -> encryptChanged -> ensureDiffAcceptable, not
// just render correctly when called directly. Incident 2027-01-01, postmortem
// item 11 — `sc secrets allow` dumped every drifted registry file's plaintext.
func TestAddPublicKey_FilesOnlyHidesPlaintext(t *testing.T) {
	RegisterTestingT(t)

	t.Run("grant reports the file without its content", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, writer, reader, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()
		divergeWorktree(t, workDir, writer, reader)

		pubKey := anotherPubKey(t)
		Expect(c.AddPublicKey(pubKey, false, WithDiffDisplay(DiffFilesOnly))).To(Succeed())

		out := writer.String()
		Expect(out).ToNot(ContainSubstring(leakedLine))
		Expect(out).To(ContainSubstring("stacks/common/secrets.yaml"))
		Expect(out).To(ContainSubstring("do you accept changes"))
		Expect(reader.calls).To(BeNumerically(">", 0))
		// The grant still happened.
		Expect(c.GetKnownPublicKeys()).To(ContainElement(pubKey))
	})

	// The unforced, un-optioned path is what `sc secrets add`/`reveal`/`hide`
	// use, and they are about file content — they must keep printing it.
	t.Run("no option keeps printing the lines", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, writer, reader, cleanup := grantTestCryptor(t, "Y")
		defer cleanup()
		divergeWorktree(t, workDir, writer, reader)

		Expect(c.AddPublicKey(anotherPubKey(t), false)).To(Succeed())
		Expect(writer.String()).To(ContainSubstring(leakedLine))
	})
}

// TestRemovePublicKey_FilesOnlyHidesPlaintext is the `sc secrets disallow`
// counterpart.
func TestRemovePublicKey_FilesOnlyHidesPlaintext(t *testing.T) {
	RegisterTestingT(t)

	c, workDir, writer, reader, cleanup := grantTestCryptor(t, "Y")
	defer cleanup()

	pubKey := anotherPubKey(t)
	Expect(c.AddPublicKey(pubKey, true)).To(Succeed())
	divergeWorktree(t, workDir, writer, reader)

	Expect(c.RemovePublicKey(pubKey, false, WithDiffDisplay(DiffFilesOnly))).To(Succeed())

	out := writer.String()
	Expect(out).ToNot(ContainSubstring(leakedLine))
	Expect(out).To(ContainSubstring("stacks/common/secrets.yaml"))
	Expect(reader.calls).To(BeNumerically(">", 0))
	Expect(c.GetKnownPublicKeys()).ToNot(ContainElement(pubKey))
}

// TestDecryptAll_FilesOnlyHidesPlaintext covers the OTHER half of a grant: both
// commands reveal before re-encrypting, and the reveal runs the guard on its own
// — a files-only option that covered only the re-encryption would still leak.
func TestDecryptAll_FilesOnlyHidesPlaintext(t *testing.T) {
	RegisterTestingT(t)

	c, workDir, writer, reader, cleanup := grantTestCryptor(t, "Y")
	defer cleanup()
	divergeWorktree(t, workDir, writer, reader)

	Expect(c.DecryptAll(false, WithDiffDisplay(DiffFilesOnly))).To(Succeed())

	out := writer.String()
	Expect(out).ToNot(ContainSubstring(leakedLine))
	Expect(out).To(ContainSubstring("stacks/common/secrets.yaml"))
	Expect(reader.calls).To(BeNumerically(">", 0))
}
