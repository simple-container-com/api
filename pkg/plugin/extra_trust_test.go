// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

func withRUBundle(t *testing.T, exists bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca-certificates-ru.crt")
	if exists {
		if err := os.WriteFile(path, []byte("bundle"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prev := ruTrustBundle
	ruTrustBundle = path
	t.Cleanup(func() { ruTrustBundle = prev })
	t.Setenv("SSL_CERT_FILE", "")
	t.Setenv("SC_TRUST_RU_CA", "")
	return path
}

func TestEnsureExtraTrust_YandexGetsTheRUBundleAndChildrenInheritIt(t *testing.T) {
	RegisterTestingT(t)
	path := withRUBundle(t, true)

	Expect(ensureExtraTrust("yandex")).To(BeTrue())
	Expect(os.Getenv("SSL_CERT_FILE")).To(Equal(path))

	// Plugins and Pulumi providers are child processes; they only see the
	// bundle if it is in the environment they are spawned with.
	out, err := exec.Command("sh", "-c", `printf %s "$SSL_CERT_FILE"`).Output()
	Expect(err).NotTo(HaveOccurred())
	Expect(strings.TrimSpace(string(out))).To(Equal(path))
}

func TestEnsureExtraTrust_OtherPluginsKeepTheSystemStore(t *testing.T) {
	RegisterTestingT(t)
	withRUBundle(t, true)

	for _, name := range []string{"gcp", "aws", "cloudflare", "cloudru", "mongodb"} {
		Expect(ensureExtraTrust(name)).To(BeFalse(), name)
		Expect(os.Getenv("SSL_CERT_FILE")).To(BeEmpty(), name)
	}
}

func TestEnsureExtraTrust_OperatorSettingWins(t *testing.T) {
	RegisterTestingT(t)
	withRUBundle(t, true)
	t.Setenv("SSL_CERT_FILE", "/custom/bundle.pem")

	Expect(ensureExtraTrust("yandex")).To(BeFalse())
	Expect(os.Getenv("SSL_CERT_FILE")).To(Equal("/custom/bundle.pem"))
}

func TestEnsureExtraTrust_ExplicitOptInForAnyPlugin(t *testing.T) {
	RegisterTestingT(t)
	path := withRUBundle(t, true)
	t.Setenv("SC_TRUST_RU_CA", "true")

	Expect(ensureExtraTrust("gcp")).To(BeTrue())
	Expect(os.Getenv("SSL_CERT_FILE")).To(Equal(path))
}

func TestEnsureExtraTrust_NoBundleOutsideTheActionImage(t *testing.T) {
	RegisterTestingT(t)
	withRUBundle(t, false)

	// A local sc on a laptop has no bundle: pointing SSL_CERT_FILE at a missing
	// file would break every TLS call the plugin makes.
	Expect(ensureExtraTrust("yandex")).To(BeFalse())
	Expect(os.Getenv("SSL_CERT_FILE")).To(BeEmpty())
}
