// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package logger

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// testKeys returns real private keys in the PEM forms a credential can carry.
func testKeys(t *testing.T) map[string]string {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	openssh, err := ssh.MarshalPrivateKey(edKey, "")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"pkcs8 (service-account JSON)": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
		"rsa":                          string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})),
		"ec":                           string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})),
		"openssh":                      string(pem.EncodeToMemory(openssh)),
	}
}

// fragments are pieces of the key body; none may survive redaction.
func fragments(key string) []string {
	var out []string
	for _, line := range strings.Split(key, "\n") {
		if len(line) >= 24 && !strings.HasPrefix(line, "-----") {
			out = append(out, line[4:24])
		}
	}
	return out
}

func serviceAccountJSON(key string) string {
	b, _ := json.Marshal(map[string]string{
		"type":           "service_account",
		"client_email":   "deployer@project.iam.gserviceaccount.com",
		"private_key_id": "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c",
		"private_key":    key,
	})
	return string(b)
}

func TestRedactRemovesPrivateKeysInEveryEncoding(t *testing.T) {
	for kind, key := range testKeys(t) {
		saJSON := serviceAccountJSON(key)
		escapedOnce, _ := json.Marshal(saJSON)
		diffLine := fmt.Sprintf("      - private_key                : %q\n      - private_key_id             : \"0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c\"\n", key)
		summary, _ := json.Marshal(map[string]string{"stackName": "organization/app/app--staging", "summary": "Previewing update:\n" + diffLine})
		for encoding, text := range map[string]string{
			"raw PEM":                        "credentials:\n" + key + "done",
			"service-account JSON":           saJSON,
			"JSON inside a JSON string":      string(escapedOnce),
			"Pulumi diff line":               diffLine,
			"preview summary logged as JSON": string(summary),
			"cut off before END":             "x " + key[:len(key)/2],
		} {
			got := Redact(text)
			for _, frag := range fragments(key) {
				if strings.Contains(got, frag) {
					t.Errorf("%s / %s: key material %q survived:\n%s", kind, encoding, frag, got)
					break
				}
			}
			if strings.Contains(got, "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c") {
				t.Errorf("%s / %s: private_key_id survived", kind, encoding)
			}
			if !strings.Contains(got, redacted) {
				t.Errorf("%s / %s: no redaction marker:\n%s", kind, encoding, got)
			}
		}
	}
}

// Public keys, fingerprints and ordinary output are left alone.
func TestRedactLeavesOtherTextAlone(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, _ := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	pub := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))
	for _, text := range []string{
		pub,
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGfakefakefakefakefakefakefakefakefake user@host",
		"client_email: deployer@project.iam.gserviceaccount.com",
		"Terraform is using this identity: deployer@project.iam.gserviceaccount.com",
		"Resources: 3 to update, 12 unchanged",
		"commit 0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c",
	} {
		if got := Redact(text); got != text {
			t.Errorf("changed:\n%s\n->\n%s", text, got)
		}
	}
}

// The logger is the one path every SC log line takes.
func TestLoggerRedactsWhatItPrints(t *testing.T) {
	key := testKeys(t)["pkcs8 (service-account JSON)"]
	out := captureStdout(t, func() {
		New().Info(context.Background(), "Preview summary: \n%s", serviceAccountJSON(key))
	})
	for _, frag := range fragments(key) {
		if strings.Contains(out, frag) {
			t.Fatalf("the logger printed key material:\n%s", out)
		}
	}
	if !strings.Contains(out, "Preview summary") || !strings.Contains(out, "deployer@project.iam.gserviceaccount.com") {
		t.Errorf("the rest of the line was lost:\n%s", out)
	}
}

func TestRedactingWriter(t *testing.T) {
	key := testKeys(t)["rsa"]
	var buf bytes.Buffer
	n, err := RedactingWriter(&buf).Write([]byte("Error: " + key))
	if err != nil || n != len("Error: "+key) {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if strings.Contains(buf.String(), fragments(key)[0]) || !strings.HasPrefix(buf.String(), "Error: ") {
		t.Errorf("got:\n%s", buf.String())
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// The shapes reviewers found leaking: base64 keys and credentials, PGP blocks,
// key tails without their BEGIN line, multiply escaped ids and CRLF keys.
func TestRedactRemovesOtherShapes(t *testing.T) {
	key := testKeys(t)["rsa"]
	lines := strings.Split(strings.TrimSpace(key), "\n")
	tail := strings.Join(lines[len(lines)-4:], "\n")
	pgp := "-----BEGIN PGP PRIVATE KEY BLOCK-----\n\n" + strings.Join(lines[1:len(lines)-1], "\n") + "\n-----END PGP PRIVATE KEY BLOCK-----\n"
	saJSON := serviceAccountJSON(key)
	twice, _ := json.Marshal(saJSON)
	thrice, _ := json.Marshal(string(twice))
	for name, text := range map[string]string{
		"kubeconfig client-key-data":   "users:\n- name: admin\n  user:\n    client-key-data: " + b64(key) + "\n",
		"quoted client-key-data diff":  fmt.Sprintf("      - client-key-data: %q\n", b64(key)),
		"base64 after an escaped \\n":  `kubeconfig: "users:\n    client-key-data:\n` + b64(key) + `"`,
		"base64 service-account JSON":  "credentials: " + b64(saJSON),
		"PGP block":                    pgp,
		"tail without BEGIN":           "    ...\n" + tail + "\n",
		"escaped tail without BEGIN":   strings.ReplaceAll("...\n"+tail, "\n", `\n`),
		"twice-escaped tail":           strings.ReplaceAll("...\n"+tail, "\n", `\\n`),
		"tail in a line diff":          "  ~ value: (\n      ...\n    - " + strings.ReplaceAll(tail, "\n", "\n    - ") + "\n    )\n",
		"line cut mid-way":             "  + private_key: \"" + strings.Join(lines[:6], "\n") + "\n" + lines[6][:40] + "...\"\n",
		"JSON escaped three times":     string(thrice),
		"CRLF line endings":            strings.ReplaceAll(key, "\n", "\r\n"),
		"Pulumi error with the stdout": "failed to run update: exit status 255\ncode: 255\nstdout: Previewing update:\n  ~ credentials: " + fmt.Sprintf("%q", saJSON) + "\nstderr: \n",
	} {
		got := Redact(text)
		// Base64 never contains the PEM body verbatim, so look for its own slices.
		frags := append(fragments(key), b64(key)[100:130], b64(saJSON)[300:330])
		for _, frag := range frags {
			if strings.Contains(got, frag) {
				t.Errorf("%s: key material %q survived:\n%s", name, frag, got)
				break
			}
		}
		if strings.Contains(got, "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c") {
			t.Errorf("%s: private_key_id survived:\n%s", name, got)
		}
	}
}

// Redaction removes the key and nothing after it.
func TestRedactKeepsTheTextAroundKeys(t *testing.T) {
	keys := testKeys(t)
	a, b := keys["rsa"], keys["ec"]
	for name, tc := range map[string]struct{ text, keep string }{
		"between two keys":         {a + "\nResources: 3 to update\n" + b, "Resources: 3 to update"},
		"after a cut-off key":      {"  + private_key: \"" + a[:len(a)/2] + "...\n  ~ image: \"app:v2\"\nResources: 3 to update", `~ image: "app:v2"` + "\nResources: 3 to update"},
		"after a BEGIN in a hint":  {"expected -----BEGIN RSA PRIVATE KEY----- header\nResources: 3 to update\nurl=https://x", "header\nResources: 3 to update\nurl=https://x"},
		"after an escaped cut key": {strings.ReplaceAll(a[:len(a)/2], "\n", `\n`) + `...", "image": "app:v2"`, `", "image": "app:v2"`},
	} {
		got := Redact(tc.text)
		if !strings.Contains(got, tc.keep) {
			t.Errorf("%s: lost %q:\n%s", name, tc.keep, got)
		}
		if !strings.Contains(got, redacted) {
			t.Errorf("%s: nothing redacted:\n%s", name, got)
		}
	}
}

// Base64 that is not a private key (a CA certificate, an image digest) stays.
func TestRedactLeavesOtherBase64Alone(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, _ := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	ca := b64(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pubDER})))
	for _, text := range []string{
		"certificate-authority-data: " + ca,
		"client-certificate-data: " + b64(strings.Repeat("not a key ", 30)),
	} {
		if got := Redact(text); got != text {
			t.Errorf("changed:\n%s\n->\n%s", text, got)
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestRedactingWriterReportsShortWrites(t *testing.T) {
	if _, err := RedactingWriter(shortWriter{}).Write([]byte("hello")); err == nil {
		t.Error("a short write was reported as complete")
	}
}

// A provider's configuration reaches a log inside a traced gRPC call. Its
// credential fields must not survive, in any shape such a message renders them
// in. The values are AWS's own documented example key id and a made-up secret.
func TestRedactRemovesCredentialFields(t *testing.T) {
	const (
		keyID  = "AKIAIOSFODNN7EXAMPLE"
		secret = "wJalrXUtnFEMIfakeK7MDENGbPxRfiCYfakeKEY"
	)
	for name, text := range map[string]string{
		"JSON":          `{"region":"eu-central-1","accessKey":"` + keyID + `","secretKey":"` + secret + `"}`,
		"escaped JSON":  `resp: {\"accessKey\":\"` + keyID + `\",\"secretKey\":\"` + secret + `\",\"region\":\"eu-central-1\"}`,
		"YAML":          "provider:\n  accessKey: " + keyID + "\n  secretKey: " + secret + "\n  region: eu-central-1\n",
		"environment":   "AWS_ACCESS_KEY_ID=" + keyID + " AWS_SECRET_ACCESS_KEY=" + secret + " AWS_REGION=eu-central-1",
		"protobuf text": `fields {key: "accessKey" value {string_value: "` + keyID + `"}} fields {key: "secretKey" value {string_value: "` + secret + `"}}`,
		"pulumi diff":   "      - accessKey  : \"" + keyID + "\"\n      - secretKey  : \"" + secret + "\"\n",
	} {
		got := Redact(text)
		if strings.Contains(got, keyID) {
			t.Errorf("%s: the key id survived:\n%s", name, got)
		}
		if strings.Contains(got, secret) {
			t.Errorf("%s: the secret key survived:\n%s", name, got)
		}
		if !strings.Contains(got, redacted) {
			t.Errorf("%s: no redaction marker:\n%s", name, got)
		}
	}
}

// The other credential words, and the fields that only look like one. A type
// token names a resource rather than holding a value, and a pulumi log line is
// full of them, so redacting one would cost real diagnostic information.
func TestRedactCredentialWordsAndLookalikes(t *testing.T) {
	for name, text := range map[string]string{
		"password":      "password: hunter2fake",
		"api key":       `{"api_key":"fake-0123456789"}`,
		"session token": "sessionToken: FAKEsessiontokenvalue",
		"client secret": "client_secret=fake-client-secret-value",
		"credentials":   "credentials: fake-credential-value",
		"token":         "token: fakeFAKEtoken0123456789",
	} {
		if got := Redact(text); !strings.Contains(got, redacted) {
			t.Errorf("%s: not redacted:\n%s", name, got)
		}
	}
	for _, text := range []string{
		"tokens: 2",
		`{"region":"eu-central-1","version":"6.66.2"}`,
		"urn:pulumi:infra--prod::example::aws:iam/accessKey:AccessKey::app-key will be DELETED",
		"aws:iam/accessKey:AccessKey (aws:iam/accessKey:AccessKey)",
		"cloudflare:index/apiToken:ApiToken::scoped-token",
		"Resources: 3 to update, 12 unchanged",
	} {
		if got := Redact(text); got != text {
			t.Errorf("changed:\n%s\n->\n%s", text, got)
		}
	}
}

// A value can reach a log with no key name beside it: a message built by
// interpolating a protobuf value renders as a list of the values alone. Only
// the AWS access key id has a shape of its own, so it is the only one caught
// that way — the secret key beside it is not, which is why a trace nobody
// asked for is not printed at all.
func TestRedactRemovesBareAWSAccessKeyID(t *testing.T) {
	const keyID = "AKIAIOSFODNN7EXAMPLE"
	for _, text := range []string{
		"resp: " + keyID + ",wJalrXUtnFEMIfakeK7MDENGbPxRfiCYfakeKEY,eu-central-1",
		"assumed role ASIAIOSFODNN7EXAMPLE",
	} {
		got := Redact(text)
		if strings.Contains(got, "IOSFODNN7EXAMPLE") {
			t.Errorf("the key id survived:\n%s", got)
		}
		if !strings.Contains(got, redacted) {
			t.Errorf("no redaction marker:\n%s", got)
		}
	}
	// A word that merely starts the same way is not a key id.
	for _, text := range []string{"AKIASHORT", "action AKIA", "ASIAIOSFODNN7EXAMPLEEXTRA"} {
		if got := Redact(text); got != text {
			t.Errorf("changed:\n%s\n->\n%s", text, got)
		}
	}
}

// Every line the logger prints goes through Redact, so a caller that redacted
// its own input first must not end up with a mangled marker.
func TestRedactIsIdempotent(t *testing.T) {
	key := testKeys(t)["rsa"]
	for _, text := range []string{
		`{"accessKey":"AKIAIOSFODNN7EXAMPLE","secretKey":"wJalrXUtnFEMIfakeK7MDENGbPxRfiCYfakeKEY"}`,
		"password: hunter2fake",
		`fields {key: "secretKey" value {string_value: "fakeSECRETvalue"}}`,
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMIfakeK7MDENGbPxRfiCYfakeKEY",
		serviceAccountJSON(key),
		"credentials:\n" + key + "done",
	} {
		once := Redact(text)
		if twice := Redact(once); twice != once {
			t.Errorf("redacting twice changed the line:\n%s\n->\n%s", once, twice)
		}
	}
}
