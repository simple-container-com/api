// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package sbom

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

const testDigestRef = "registry.example/app@sha256:88a3fa17655840cbe33b8a6991098c51519cbacde47490f0abd25060829e2324"

func TestSyftSource(t *testing.T) {
	cases := []struct {
		name    string
		image   string
		inLocal bool
		want    string
	}{
		{"digest held by the daemon is read locally", testDigestRef, true, "docker:" + testDigestRef},
		{"digest the daemon lacks is read from the registry", testDigestRef, false, "registry:" + testDigestRef},
		{"a tag can name different content locally, so it is never read from the daemon", "registry.example/app:v1", true, "registry:registry.example/app:v1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			RegisterTestingT(t)
			g := NewSyftGenerator()
			g.localImageExists = func(context.Context, string) bool { return tc.inLocal }
			Expect(g.source(context.Background(), tc.image)).To(Equal(tc.want))
		})
	}
}

func TestSyftSource_NoDockerMeansRegistry(t *testing.T) {
	RegisterTestingT(t)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "absent.sock"))
	Expect(NewSyftGenerator().source(context.Background(), testDigestRef)).To(Equal("registry:" + testDigestRef))
}

// The probe must reach the daemon through the Engine API socket, with no
// docker binary on PATH, as inside the GitHub action image.
func TestSyftSource_DaemonAPIWithoutCLI(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"image held", http.StatusOK, "docker:"},
		{"image absent", http.StatusNotFound, "registry:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			RegisterTestingT(t)
			sock := filepath.Join(t.TempDir(), "d.sock")
			ln, err := net.Listen("unix", sock)
			Expect(err).ToNot(HaveOccurred())
			var asked []string
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/_ping") {
					w.Header().Set("Api-Version", "1.47")
					return
				}
				asked = append(asked, r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = w.Write([]byte(`{"Id":"sha256:abc"}`))
				} else {
					_, _ = w.Write([]byte(`{"message":"no such image"}`))
				}
			})}
			go func() { _ = srv.Serve(ln) }()
			defer srv.Close()
			t.Setenv("DOCKER_HOST", "unix://"+sock)
			t.Setenv("PATH", t.TempDir())

			Expect(NewSyftGenerator().source(context.Background(), testDigestRef)).To(Equal(tc.want + testDigestRef))
			Expect(asked).To(ContainElement(ContainSubstring("/images/" + testDigestRef + "/json")))
		})
	}
}

// Generate must hand syft the source that source() picked: a regression to a
// hardcoded registry: prefix downloads every freshly pushed image again.
func TestGenerate_PassesChosenSourceToSyft(t *testing.T) {
	for _, inLocal := range []bool{true, false} {
		RegisterTestingT(t)
		bin := t.TempDir()
		argsFile := filepath.Join(bin, "args")
		script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'Version: 1.0.0'; exit 0; fi\n" +
			"echo \"$@\" > " + argsFile + "\necho '{\"components\":[]}'\n"
		Expect(os.WriteFile(filepath.Join(bin, "syft"), []byte(script), 0o755)).To(Succeed())
		t.Setenv("PATH", bin)

		g := NewSyftGenerator()
		g.localImageExists = func(context.Context, string) bool { return inLocal }
		_, err := g.Generate(context.Background(), testDigestRef, FormatCycloneDXJSON)
		Expect(err).ToNot(HaveOccurred())

		got, err := os.ReadFile(argsFile)
		Expect(err).ToNot(HaveOccurred())
		prefix := "registry:"
		if inLocal {
			prefix = "docker:"
		}
		Expect(strings.Fields(string(got))[0]).To(Equal(prefix + testDigestRef))
	}
}
