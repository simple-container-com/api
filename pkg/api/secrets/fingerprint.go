// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package secrets

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"golang.org/x/crypto/ssh"
)

// KeyFingerprint describes one recipient of the registry in the terms an
// operator can actually act on.
//
// Why this exists (incident 2027-01-01, postmortem item 12): `sc secrets
// allowed-keys` printed the raw base64 key blob and nothing else. When a key is
// retired, the question is "which repositories still trust it?", and answering
// that meant eyeballing 400-character blobs across every checkout. A SHA256
// fingerprint is short, greppable, and is the same string `ssh-keygen -lf`
// prints, so it can be cross-referenced against GitHub's deploy-key and
// authorized_keys listings without a conversion step.
type KeyFingerprint struct {
	// Type is the SSH key algorithm, e.g. "ssh-rsa" or "ssh-ed25519".
	Type string
	// Fingerprint is the OpenSSH SHA256 fingerprint ("SHA256:<base64>"), or the
	// empty string when the key could not be parsed.
	Fingerprint string
	// Bits is the key size in bits, or 0 when it is not known.
	Bits int
	// Comment is the alias/comment that came with the key, if any. Registry keys
	// are stored trimmed (see TrimPubKey), so this is usually empty.
	Comment string
	// Err is set when the key could not be parsed. The key is still listed —
	// an unparseable recipient is exactly the kind of thing an audit needs to
	// see, not something to hide behind a silent skip.
	Err error
}

// FingerprintPublicKey parses an SSH public key in authorized_keys form and
// summarises it. A parse failure is returned in both the error and the
// KeyFingerprint's Err field so a caller listing many keys can report the bad
// one inline instead of aborting the whole listing.
func FingerprintPublicKey(pubKey string) (KeyFingerprint, error) {
	trimmed := strings.TrimSpace(pubKey)
	parsed, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmed))
	if err != nil {
		wrapped := errors.Wrapf(err, "failed to parse public key")
		return KeyFingerprint{Type: keyTypeOf(trimmed), Comment: comment, Err: wrapped}, wrapped
	}
	return KeyFingerprint{
		Type:        parsed.Type(),
		Fingerprint: ssh.FingerprintSHA256(parsed),
		Bits:        publicKeyBits(parsed),
		Comment:     comment,
	}, nil
}

// keyTypeOf reports the algorithm field of an authorized_keys line without
// parsing the key data, so an unparseable key still says what it claims to be.
func keyTypeOf(pubKey string) string {
	if fields := strings.Fields(pubKey); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

// publicKeyBits returns the key size where ssh exposes it. x/crypto/ssh has no
// generic accessor, so this goes through the CryptoPublicKey escape hatch that
// every built-in key type implements; anything unrecognised reports 0 rather
// than guessing.
func publicKeyBits(pub ssh.PublicKey) int {
	cryptoKey, ok := pub.(ssh.CryptoPublicKey)
	if !ok {
		return 0
	}
	switch key := cryptoKey.CryptoPublicKey().(type) {
	case *rsa.PublicKey:
		return key.N.BitLen()
	case *ecdsa.PublicKey:
		return key.Curve.Params().BitSize
	case ed25519.PublicKey:
		return len(key) * 8
	default:
		return 0
	}
}

// String renders the fingerprint the way `ssh-keygen -lf` does — bits, then
// fingerprint, then type — so it can be compared by eye with that tool's
// output. An unparseable key says so instead of printing a blank fingerprint.
func (f KeyFingerprint) String() string {
	if f.Err != nil {
		if f.Type != "" {
			return "unparseable " + f.Type + " key"
		}
		return "unparseable key"
	}
	parts := make([]string, 0, 4)
	if f.Bits > 0 {
		parts = append(parts, strconv.Itoa(f.Bits))
	}
	parts = append(parts, f.Fingerprint)
	if f.Comment != "" {
		parts = append(parts, f.Comment)
	}
	parts = append(parts, "("+f.Type+")")
	return strings.Join(parts, " ")
}
