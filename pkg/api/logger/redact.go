// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package logger

import (
	"encoding/base64"
	"io"
	"regexp"
	"strings"
)

// Private key material must never reach a log. It gets there without anyone
// asking: a cloud provider configured with a service-account key keeps that key
// as a plain input in Pulumi state, and the preview diff of a stack whose
// provider changes credentials prints the old input in full, private key
// included. GitHub masks only the secrets a workflow references, not values read
// from state, so the key would sit in the Actions log for anyone who can read it.
//
// The same holds for the rest of a provider's configuration. The engine and the
// language SDKs trace their own gRPC calls as diagnostics, and a message built
// by interpolating a request or a reply carries whatever configuration that
// call passed — an access key and a secret key among it. Redact therefore also
// replaces the value of a key whose name says it is a credential, wherever the
// message renders that pair. Every line the logger prints goes through here, so
// this covers each printer at once rather than one caller at a time. The
// renderings a key name alone does not reach are in redact_credentials.go.
var (
	// A PEM or PGP private key of any kind (PKCS#8, RSA, EC, OpenSSH, encrypted),
	// with real or escaped (\n, \\n) line breaks. A block cut off before its END
	// line is redacted up to the first text that cannot be part of a key body.
	privateKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----(?:(?s:.*?)-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|` + keyBody + `)`)
	// The end of a key whose BEGIN line was cut off, as a truncated message or a
	// diff that shows only the last lines of a changed value leaves it.
	privateKeyTail = regexp.MustCompile(`[A-Za-z0-9+/=]{16,}` + keyBody + keySep + `-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	// The id of a service-account key, as JSON (escaped any number of times) or
	// as a Pulumi diff renders it.
	privateKeyID = regexp.MustCompile(`(private_key_id(?:\\*")?\s*[:=]\s*(?:\\*")?)[0-9a-f]{40}`)
	// A long base64 run; it is redacted when it decodes to a private key or to
	// credentials that hold one (a kubeconfig client-key-data, a base64
	// service-account JSON). Base64 wrapped over several lines is not caught.
	base64Run = regexp.MustCompile(`[A-Za-z0-9+/]{100,}={0,2}`)
	// A configuration key whose value is a credential, in the renderings a
	// diagnostic carries it in: JSON (escaped any number of times), YAML, and
	// `key=value`.
	credentialField = regexp.MustCompile(`((?:^|[\s"'{,\[(])\s*(?:\\*")?[\w.-]*` + credentialWord + `\\*"?\s*[:=]\s*\\*"?)` + credentialValue)
	// The same key as a protobuf message renders it in text form, where the key
	// and its value are separate fields:
	// `fields {key: "accessKey" value {string_value: "..."}}`.
	credentialProtoField = regexp.MustCompile(`(key:\s*\\*"` + credentialWord + `\\*"[^"]{0,40}\\*")` + credentialValue)
	// An AWS access key id, which is recognisable on its own. A value that
	// reaches a log with no key name beside it is caught by nothing else, and a
	// message built by interpolating a protobuf message can render as a bare
	// list of its values. The secret key has no such shape, so the field rules
	// above are the only thing that catches it.
	awsAccessKeyID = regexp.MustCompile(`\b(?:A3T[A-Z0-9]|ABIA|ACCA|AGPA|AIDA|AIPA|AKIA|ANPA|ANVA|APKA|AROA|ASCA|ASIA)[0-9A-Z]{16}\b`)
)

const (
	// keySep is what separates the lines of a key body: whitespace, escaped line
	// breaks, and the quotes and diff markers Pulumi puts around lines.
	keySep = `(?:\s|\\+[rnt]|["+~|-])*`
	// keyBody is a run of base64 lines of key-like length.
	keyBody  = `(?:` + keySep + `[A-Za-z0-9+/=]{16,})*`
	redacted = "[redacted]"
	// credentialWord is a configuration key whose value is a credential. It is
	// matched case-insensitively and with an optional `_` or `-` between the
	// words, so accessKey, access_key, ACCESS-KEY and accessKeyId all match,
	// and a prefixed name such as AWS_SECRET_ACCESS_KEY with them. The key has
	// to start a token: a pulumi type token names a resource, not a value
	// (`aws:iam/accessKey:AccessKey` is a type, and its `/` keeps it out), and
	// a credential word only counts as a whole one — `tokens: 2` is a count.
	credentialWord = `(?i:(?:access|secret)[_-]?key(?:[_-]?id)?|api[_-]?key|session[_-]?token|token|password|passwd|private[_-]?key|client[_-]?secret|credentials?)`
	// credentialValue is the value that follows, up to the first character that
	// ends it in any of those renderings. Two characters cannot start one:
	// `[`, so that an already-redacted value reads as no value at all and
	// Redact stays idempotent (the logger redacts every line it prints, so a
	// caller that redacted its own input first must not get a mangled marker);
	// and `-`, which is how PEM armour starts, left to the key rules above.
	credentialValue = `(?:` + reference + `|[^\s"',;}\)\]\[\\-])` + valueTail
	// reference is a whole `${...}` reference. The closing brace is required:
	// read only as far as the brace, `${x}` and `${x}secret` look alike, and the
	// second one ends in a credential. An inner brace is not part of a
	// reference, so a nested one falls to the plain run below and is redacted
	// rather than kept: that costs a little readability in a diff, never a
	// secret.
	reference = `\$\{[^{}]*\}`
	// valueTail is the rest of a value, read as a sequence of references and
	// plain runs rather than as one run, because a `}` ends a value only when it
	// is not the brace of a reference inside it: `token=sk-${env:STAGE}secret`
	// is one value, and stopping at the brace handed back the secret behind it.
	// A run therefore gives up at a `$` and the reference is taken whole, with a
	// `$` that opens nothing matched on its own so that a password containing
	// one is still read to its end. Every other rendering of the end of a value
	// — whitespace, a quote, `, ; ) } ] \` — still ends it, so
	// `{token: ${x}secret, region: eu-central-1}` gives up the token and keeps
	// the region.
	valueTail = `(?:` + reference + `|\$|[^\s"',;}\)\]\[\\$]+)*`
)

// Redact returns s with private key material and credential values replaced.
func Redact(s string) string {
	s = privateKeyBlock.ReplaceAllString(s, "-----"+redacted+" PRIVATE KEY-----")
	s = privateKeyTail.ReplaceAllString(s, redacted+" -----END PRIVATE KEY-----")
	s = privateKeyID.ReplaceAllString(s, "${1}"+redacted)
	s = redactCredentials(s)
	s = redactFieldValue(credentialProtoField, s)
	s = redactFieldValue(credentialField, s)
	s = awsAccessKeyID.ReplaceAllString(s, redacted)
	return base64Run.ReplaceAllStringFunc(s, func(run string) string {
		if holdsPrivateKey(run) {
			return redacted
		}
		return run
	})
}

// holdsPrivateKey decodes run, also from the next three offsets in case the run
// starts with a letter of an escape such as \n.
func holdsPrivateKey(run string) bool {
	run = strings.TrimRight(run, "=")
	for skip := 0; skip < 4 && skip < len(run); skip++ {
		decoded, err := base64.RawStdEncoding.DecodeString(run[skip : skip+(len(run)-skip)/4*4])
		if err != nil {
			continue
		}
		if strings.Contains(string(decoded), "PRIVATE KEY") {
			return true
		}
	}
	return false
}

type redactingWriter struct{ w io.Writer }

// RedactingWriter wraps w so every write is passed through Redact. Each write is
// redacted on its own, so a key split across two writes is not caught: use it
// for messages written whole (cobra's error output), never for a stream.
func RedactingWriter(w io.Writer) io.Writer { return redactingWriter{w: w} }

func (r redactingWriter) Write(p []byte) (int, error) {
	s := Redact(string(p))
	n, err := io.WriteString(r.w, s)
	if err == nil && n < len(s) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
