// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package secrets

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"encoding/pem"
	"regexp"
	"sort"
	"strings"

	"github.com/pkg/errors"
	"github.com/samber/lo"
	"golang.org/x/crypto/ssh"

	"github.com/simple-container-com/api/pkg/api/logger/color"
)

// ErrRecipientPrivateKeyInRegistry is returned when a file being encrypted into
// the registry contains the PRIVATE half of a key that is allowed to decrypt
// that same registry.
//
// Why this is fatal (incident 2027-01-01, postmortem item 3): the registry's
// recipients are a flat list — any one of them can decrypt every file. Storing
// recipient B's private key inside a file that recipient A can read hands A the
// ability to impersonate B, and to keep doing so after B is removed from the
// recipient list, because A already has the key. It also survives the obvious
// remediation: revoking B's access with `sc secrets disallow` does nothing
// about the copy sitting in the encrypted blob and in Git history. The nesting
// is invisible in the YAML — it looks like any other value — so `sc` has to be
// the thing that notices.
var ErrRecipientPrivateKeyInRegistry = errors.New("recipient private key stored in the registry it opens")

// recipientPrivateKeyMatch records one offending key. It carries fingerprints
// only — never the key material, which must not reach a console, a log or an
// error string.
type recipientPrivateKeyMatch struct {
	// FilePath is the registry file holding the private key.
	FilePath string
	// Fingerprint is the SHA256 fingerprint shared by the private key found in
	// the file and the recipient it unlocks.
	Fingerprint string
	// KeyType is the SSH algorithm of the matched key, e.g. "ssh-ed25519".
	KeyType string
}

// findRecipientPrivateKeys reports every private key inside content whose public
// half is a recipient of this registry. recipients are the (trimmed) public keys
// from the secrets map.
//
// A private key inside a secrets.yaml is rarely a bare PEM file: it is usually
// a block scalar (every line indented under `key: |`) or a double-quoted scalar
// (newlines written as the two characters \n), and pem.Decode accepts neither.
// The blocks are therefore located by pattern and normalised before decoding,
// over both the raw content and its unescaped rendering.
func findRecipientPrivateKeys(filePath string, content []byte, recipients []string) []recipientPrivateKeyMatch {
	byFingerprint := recipientsByFingerprint(recipients)
	if len(byFingerprint) == 0 {
		return nil
	}

	seen := map[string]bool{}
	var matches []recipientPrivateKeyMatch
	for _, candidate := range scanVariants(string(content)) {
		for _, fingerprint := range privateKeyFingerprints(candidate) {
			keyType, isRecipient := byFingerprint[fingerprint]
			if !isRecipient || seen[fingerprint] {
				continue
			}
			seen[fingerprint] = true
			matches = append(matches, recipientPrivateKeyMatch{
				FilePath:    filePath,
				Fingerprint: fingerprint,
				KeyType:     keyType,
			})
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].Fingerprint < matches[j].Fingerprint })
	return matches
}

// recipientsByFingerprint maps each recipient's SHA256 fingerprint to its key
// type. Recipients that cannot be parsed are skipped here — they cannot match a
// private key either way, and `sc secrets allowed-keys` is where they get
// reported.
func recipientsByFingerprint(recipients []string) map[string]string {
	byFingerprint := make(map[string]string, len(recipients))
	for _, recipient := range recipients {
		fingerprint, err := FingerprintPublicKey(recipient)
		if err != nil {
			continue
		}
		byFingerprint[fingerprint.Fingerprint] = fingerprint.Type
	}
	return byFingerprint
}

// scanVariants renders content the ways a private key is plausibly embedded in
// a YAML secrets file, so the PEM scanner has a chance of seeing the body.
func scanVariants(content string) []string {
	// A double-quoted YAML scalar writes its newlines as the two characters \n,
	// which are not whitespace and so would survive into the base64 body.
	unescaped := strings.NewReplacer(`\r\n`, "\n", `\n`, "\n").Replace(content)
	if unescaped == content {
		return []string{content}
	}
	return []string{content, unescaped}
}

// pemBlockRe matches a PEM block wherever it sits — at the start of a line, or
// mid-line behind `DEPLOY_KEY: "`, with the body indented under a block scalar.
// pem.Decode itself insists on the markers starting their own lines, which no
// key embedded in a YAML value ever does, so the block is located here and
// handed to pem.Decode canonically (see canonicalPEM).
var pemBlockRe = regexp.MustCompile(`(?s)-----BEGIN ([A-Z0-9 ]+)-----(.*?)-----END [A-Z0-9 ]+-----`)

// pemBodyNoise is everything that can separate the base64 characters of an
// embedded body: indentation, line breaks, and the quotes of a YAML scalar.
var pemBodyNoise = strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "", `"`, "", "'", "")

// canonicalPEM rebuilds one matched block as a well-formed PEM file so
// pem.Decode can read it. The body is stripped of layout and re-wrapped; a body
// that was not base64 to begin with simply fails to decode and is skipped.
func canonicalPEM(keyType, body string) string {
	headers, base64Body := splitPEMHeaders(body)
	cleaned := pemBodyNoise.Replace(base64Body)

	var rebuilt strings.Builder
	rebuilt.WriteString("-----BEGIN " + keyType + "-----\n")
	for _, header := range headers {
		rebuilt.WriteString(header + "\n")
	}
	if len(headers) > 0 {
		rebuilt.WriteString("\n")
	}
	for len(cleaned) > 0 {
		line := cleaned
		if len(line) > 64 {
			line = line[:64]
		}
		cleaned = cleaned[len(line):]
		rebuilt.WriteString(line + "\n")
	}
	rebuilt.WriteString("-----END " + keyType + "-----\n")
	return rebuilt.String()
}

// pemHeaderRe matches a PEM header line (`Proc-Type: 4,ENCRYPTED`), which a
// traditional passphrase-protected key carries ahead of its body. Folding those
// into the base64 would turn the whole block into garbage, so they are kept.
var pemHeaderRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*: .*$`)

// splitPEMHeaders peels the header lines off the front of a block body.
func splitPEMHeaders(body string) (headers []string, rest string) {
	lines := strings.Split(strings.TrimLeft(body, "\r\n"), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if trimmed == "" {
			continue
		}
		if !pemHeaderRe.MatchString(trimmed) {
			return headers, strings.Join(lines[i:], "\n")
		}
		headers = append(headers, trimmed)
	}
	return headers, ""
}

// privateKeyFingerprints returns the SHA256 fingerprint of every private key it
// can find and parse in text. Keys it cannot parse are ignored rather than
// reported: this guard's job is to catch a key that really does open the
// registry, and a fingerprint is the only way to know that.
func privateKeyFingerprints(text string) []string {
	var fingerprints []string
	for _, match := range pemBlockRe.FindAllStringSubmatch(text, -1) {
		keyType := match[1]
		if !strings.Contains(keyType, "PRIVATE KEY") {
			continue
		}
		block, _ := pem.Decode([]byte(canonicalPEM(keyType, match[2])))
		if block == nil {
			continue
		}
		if fingerprint, ok := fingerprintOfPEMPrivateKey(block); ok {
			fingerprints = append(fingerprints, fingerprint)
		}
	}
	return fingerprints
}

// fingerprintOfPEMPrivateKey derives the public half of a private-key PEM block
// and fingerprints it.
//
// A passphrase-protected OpenSSH key still matches: its public half is stored in
// cleartext inside the container, and x/crypto/ssh hands it back on the
// PassphraseMissingError. That matters — "it is encrypted" is not a defence
// when the passphrase lives in the same secrets file.
func fingerprintOfPEMPrivateKey(block *pem.Block) (string, bool) {
	raw, err := ssh.ParseRawPrivateKey(pem.EncodeToMemory(block))
	if err != nil {
		var passphraseErr *ssh.PassphraseMissingError
		if errors.As(err, &passphraseErr) && passphraseErr.PublicKey != nil {
			return ssh.FingerprintSHA256(passphraseErr.PublicKey), true
		}
		return "", false
	}
	sshPub, err := sshPublicKeyOf(raw)
	if err != nil {
		return "", false
	}
	return ssh.FingerprintSHA256(sshPub), true
}

// sshPublicKeyOf derives the SSH public key of a parsed private key. It covers
// the algorithms ssh.ParseRawPrivateKey can return; anything else is an error
// rather than a silent pass.
func sshPublicKeyOf(raw any) (ssh.PublicKey, error) {
	switch key := raw.(type) {
	case *rsa.PrivateKey:
		return ssh.NewPublicKey(&key.PublicKey)
	case *ecdsa.PrivateKey:
		return ssh.NewPublicKey(&key.PublicKey)
	case ed25519.PrivateKey:
		return ssh.NewPublicKey(key.Public())
	case *ed25519.PrivateKey:
		return ssh.NewPublicKey(key.Public())
	default:
		return nil, errors.Errorf("unsupported private key type %T", raw)
	}
}

// recipientPrivateKeyError builds the fatal error for matches found while
// encrypting. It names the file and the fingerprint — enough to find and rotate
// the key — and never the key itself.
func recipientPrivateKeyError(matches []recipientPrivateKeyMatch) error {
	described := make([]string, 0, len(matches))
	for _, match := range matches {
		described = append(described, errors.Errorf(
			"%s holds the private key of recipient %s (%s)",
			match.FilePath, match.Fingerprint, match.KeyType,
		).Error())
	}
	return errors.Wrapf(ErrRecipientPrivateKeyInRegistry,
		"refusing to encrypt: %s. Any other recipient of this registry can read that "+
			"private key and keep using it after the key is revoked. Rotate the key and "+
			"store it outside the registry (or remove the file with `sc secrets delete <path>`)",
		strings.Join(described, "; "))
}

// warnRecipientPrivateKeys reports, without failing, that a revealed file holds
// a recipient's private key. See the call site in DecryptAll for why reveal
// warns where encryption refuses.
func (c *cryptor) warnRecipientPrivateKeys(filePath string, content []byte) {
	for _, match := range findRecipientPrivateKeys(filePath, content, lo.Keys(c.secrets.Secrets)) {
		c.consoleWriter.Println(color.RedFmt(
			"WARNING: %s holds the private key of recipient %s (%s), which can decrypt this same registry. "+
				"Every other recipient can read it, and revoking the recipient will not invalidate this copy. Rotate it.",
			match.FilePath, match.Fingerprint, match.KeyType,
		))
	}
}
