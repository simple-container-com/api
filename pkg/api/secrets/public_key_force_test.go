// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package secrets

import (
	"fmt"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	"github.com/simple-container-com/api/pkg/api/secrets/ciphers"
	"github.com/simple-container-com/api/pkg/api/tests/testutil"
)

// recordingWriter captures everything written to the console so a test can
// assert on what a command would have shown the operator — in particular that
// plaintext secret lines never appear.
type recordingWriter struct {
	sb strings.Builder
}

func (w *recordingWriter) Print(args ...interface{})   { fmt.Fprint(&w.sb, args...) }
func (w *recordingWriter) Println(args ...interface{}) { fmt.Fprintln(&w.sb, args...) }
func (w *recordingWriter) String() string              { return w.sb.String() }
func (w *recordingWriter) reset()                      { w.sb.Reset() }

// countingReader answers the confirmation prompt and counts how many times it
// was asked. A forced call must never ask at all.
type countingReader struct {
	reply string
	calls int
}

func (r *countingReader) ReadLine() (string, error)     { r.calls++; return r.reply, nil }
func (r *countingReader) ReadPassword() (string, error) { r.calls++; return r.reply, nil }

// leakedLine is written into the worktree copy of a registered secret file so
// the encrypted copy and the worktree copy disagree. ensureDiffAcceptable
// prints the differing lines verbatim, so finding this string in the console
// output means the plaintext leaked.
const leakedLine = "  PRIVATE_KEY: leaked-plaintext-value-0000"

// grantTestCryptor builds a cryptor over a throwaway repo with one registered
// secret file, returning its workdir plus the console writer and confirmation
// reader so a test can assert on what was printed and whether anything was
// asked. Call divergeWorktree to put the repo into the state in which
// `sc secrets allow`/`disallow` used to dump plaintext and block on a prompt.
func grantTestCryptor(t *testing.T, reply string) (Cryptor, string, *recordingWriter, *countingReader, func()) {
	t.Helper()

	workDir, cleanup, err := testutil.CopyTempProject("testdata/repo")
	Expect(err).ToNot(HaveOccurred())

	writer := &recordingWriter{}
	reader := &countingReader{reply: reply}

	c, err := NewCryptor(
		workDir,
		withGitDir("gitdir"),
		WithKeysFromScConfig("local-key-files"),
		WithConsoleWriter(writer),
		WithConfirmationReader(reader),
	)
	Expect(err).ToNot(HaveOccurred())

	// Register the file with force so the registration itself neither prints a
	// diff nor prompts — only the grant under test may do that.
	Expect(c.AddFile("stacks/common/secrets.yaml", true)).To(Succeed())

	writer.reset()
	reader.calls = 0

	return c, workDir, writer, reader, cleanup
}

// divergeWorktree rewrites the registered secret file so its worktree copy no
// longer matches the encrypted copy, which is what makes the next encrypt or
// decrypt produce a diff to confirm. Each call writes a distinct value, so it
// re-diverges a repo that a previous forced call has already re-encrypted.
func divergeWorktree(t *testing.T, workDir string, writer *recordingWriter, reader *countingReader) {
	t.Helper()
	Expect(os.WriteFile(
		path.Join(workDir, "stacks/common/secrets.yaml"),
		[]byte("values:\n"+leakedLine+"\n"+fmt.Sprintf("  NONCE: %d\n", time.Now().UnixNano())),
		0o600,
	)).To(Succeed())
	writer.reset()
	reader.calls = 0
}

// anotherPubKey returns a freshly generated public key, standing in for the
// teammate's key being granted or revoked.
func anotherPubKey(t *testing.T) string {
	t.Helper()
	_, pub, err := ciphers.GenerateKeyPair(2048)
	Expect(err).ToNot(HaveOccurred())
	marshalled, err := ciphers.MarshalPublicKey(pub)
	Expect(err).ToNot(HaveOccurred())
	return TrimPubKey(string(marshalled))
}

// TestAddPublicKey_ForceSkipsDiffAndPrompt pins both halves of the `sc secrets
// allow` contract: unforced it still prints the plaintext diff and asks (the
// long-standing behaviour, kept for humans), forced it does neither.
func TestAddPublicKey_ForceSkipsDiffAndPrompt(t *testing.T) {
	RegisterTestingT(t)

	t.Run("unforced prints the plaintext and prompts", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, writer, reader, cleanup := grantTestCryptor(t, "N")
		defer cleanup()
		divergeWorktree(t, workDir, writer, reader)

		err := c.AddPublicKey(anotherPubKey(t), false)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("diff is not acceptable"))
		Expect(writer.String()).To(ContainSubstring(leakedLine))
		Expect(writer.String()).To(ContainSubstring("do you accept changes"))
		Expect(reader.calls).To(BeNumerically(">", 0))
	})

	t.Run("forced neither prints the plaintext nor prompts", func(t *testing.T) {
		RegisterTestingT(t)
		// The reply is "N": were the prompt still reachable the call would fail,
		// so a success here also proves nothing asked.
		c, workDir, writer, reader, cleanup := grantTestCryptor(t, "N")
		defer cleanup()
		divergeWorktree(t, workDir, writer, reader)

		pubKey := anotherPubKey(t)
		Expect(c.AddPublicKey(pubKey, true)).To(Succeed())
		Expect(writer.String()).ToNot(ContainSubstring(leakedLine))
		Expect(writer.String()).ToNot(ContainSubstring("do you accept changes"))
		Expect(reader.calls).To(Equal(0))

		// The grant still happened: the key can now decrypt the registry.
		Expect(c.GetKnownPublicKeys()).To(ContainElement(pubKey))
	})
}

// TestRemovePublicKey_ForceSkipsDiffAndPrompt is the `sc secrets disallow`
// counterpart of TestAddPublicKey_ForceSkipsDiffAndPrompt.
func TestRemovePublicKey_ForceSkipsDiffAndPrompt(t *testing.T) {
	RegisterTestingT(t)

	t.Run("unforced prints the plaintext and prompts", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, writer, reader, cleanup := grantTestCryptor(t, "N")
		defer cleanup()

		pubKey := anotherPubKey(t)
		Expect(c.AddPublicKey(pubKey, true)).To(Succeed())
		divergeWorktree(t, workDir, writer, reader)

		err := c.RemovePublicKey(pubKey, false)
		Expect(err).To(HaveOccurred())
		Expect(writer.String()).To(ContainSubstring(leakedLine))
		Expect(writer.String()).To(ContainSubstring("do you accept changes"))
		Expect(reader.calls).To(BeNumerically(">", 0))
	})

	t.Run("forced neither prints the plaintext nor prompts", func(t *testing.T) {
		RegisterTestingT(t)
		c, workDir, writer, reader, cleanup := grantTestCryptor(t, "N")
		defer cleanup()

		pubKey := anotherPubKey(t)
		Expect(c.AddPublicKey(pubKey, true)).To(Succeed())
		divergeWorktree(t, workDir, writer, reader)

		Expect(c.RemovePublicKey(pubKey, true)).To(Succeed())
		Expect(writer.String()).ToNot(ContainSubstring(leakedLine))
		Expect(writer.String()).ToNot(ContainSubstring("do you accept changes"))
		Expect(reader.calls).To(Equal(0))
		Expect(c.GetKnownPublicKeys()).ToNot(ContainElement(pubKey))
	})
}
