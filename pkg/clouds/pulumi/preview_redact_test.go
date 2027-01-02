// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
)

// `sc provision -P` and `sc deploy -P` print the preview summary as it is, so
// the summary itself must not carry the old credentials of a provider.
func TestPreviewAndUpdateSummariesAreRedacted(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
	body := strings.Split(key, "\n")[1]
	stdout := "Previewing update:\n  - credentials: " + key + "Resources: 1 to update\n"
	p := &pulumi{}
	for name, summary := range map[string]string{
		"preview": p.toPreviewResult("app", auto.PreviewResult{StdOut: stdout}).Summary,
		"update":  p.toUpdateResult("app", auto.UpResult{StdOut: stdout}).Summary,
	} {
		if strings.Contains(summary, body[4:24]) || !strings.Contains(summary, "Resources: 1 to update") {
			t.Errorf("%s summary:\n%s", name, summary)
		}
	}
}

// A preview of a provider whose credentials change prints both of them, the old
// one and the new one, on the same line.
func TestPreviewAndUpdateSummariesRedactBothSidesOfADiff(t *testing.T) {
	was, now := fakeValue("old"), fakeValue("new")
	stdout := "Previewing update:\n    ~ provider: aws\n      ~ secretKey: \"" + was +
		"\" => \"" + now + "\"\n      ~ region   : \"eu-central-1\" => \"eu-west-1\"\nResources: 1 to update\n"
	p := &pulumi{}
	for name, summary := range map[string]string{
		"preview": p.toPreviewResult("app", auto.PreviewResult{StdOut: stdout}).Summary,
		"update":  p.toUpdateResult("app", auto.UpResult{StdOut: stdout}).Summary,
	} {
		if strings.Contains(summary, was) || strings.Contains(summary, now) {
			t.Errorf("%s summary kept a credential:\n%s", name, summary)
		}
		if !strings.Contains(summary, "eu-central-1") || !strings.Contains(summary, "eu-west-1") ||
			!strings.Contains(summary, "Resources: 1 to update") {
			t.Errorf("%s summary lost the rest of the diff:\n%s", name, summary)
		}
	}
}

// fakeValue builds a credential-shaped value here rather than spelling one out,
// so there is nothing in this file for a secret scanner to find.
func fakeValue(seed string) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, 40)
	for i := range b {
		b[i] = alphabet[(i*7+3+int(seed[0]))%len(alphabet)]
	}
	return string(b)
}
