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
	"sync"
	"testing"
	"time"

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
			// Not t.TempDir(): its path can exceed the 104-byte unix socket
			// limit on macOS.
			dir, err := os.MkdirTemp("", "sbom")
			Expect(err).ToNot(HaveOccurred())
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			sock := filepath.Join(dir, "d.sock")
			ln, err := net.Listen("unix", sock)
			Expect(err).ToNot(HaveOccurred())
			var (
				mu    sync.Mutex
				asked []string
			)
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/_ping") {
					w.Header().Set("Api-Version", "1.47")
					return
				}
				mu.Lock()
				asked = append(asked, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = w.Write([]byte(`{"Id":"sha256:abc"}`))
				} else {
					_, _ = w.Write([]byte(`{"message":"no such image"}`))
				}
			})}
			go func() { _ = srv.Serve(ln) }()
			defer func() { _ = srv.Close() }()
			t.Setenv("DOCKER_HOST", "unix://"+sock)
			t.Setenv("PATH", t.TempDir())

			Expect(NewSyftGenerator().source(context.Background(), testDigestRef)).To(Equal(tc.want + testDigestRef))
			mu.Lock()
			defer mu.Unlock()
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

// A daemon that accepts the connection and never answers must not hold up
// SBOM generation: the probe gives up and syft reads the registry.
func TestSyftSource_WedgedDaemonFallsBackToRegistry(t *testing.T) {
	RegisterTestingT(t)
	dir, err := os.MkdirTemp("", "sbom")
	Expect(err).ToNot(HaveOccurred())
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	Expect(err).ToNot(HaveOccurred())
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	old := daemonProbeTimeout
	daemonProbeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { daemonProbeTimeout = old })
	t.Setenv("DOCKER_HOST", "unix://"+sock)

	start := time.Now()
	Expect(NewSyftGenerator().source(context.Background(), testDigestRef)).To(Equal("registry:" + testDigestRef))
	Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
}

func TestSyftSource_MalformedDockerHostFallsBackToRegistry(t *testing.T) {
	RegisterTestingT(t)
	t.Setenv("DOCKER_HOST", "://not-a-host")
	Expect(NewSyftGenerator().source(context.Background(), testDigestRef)).To(Equal("registry:" + testDigestRef))
}

// The probe can say the daemon holds the image and the export still fail
// (an authz plugin, a full disk). The registry serves the same digest, so
// Generate must retry there instead of failing the deploy.
func TestGenerate_DaemonExportFailureRetriesRegistry(t *testing.T) {
	RegisterTestingT(t)
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'Version: 1.0.0'; exit 0; fi\n" +
		"echo \"$1\" >> " + calls + "\n" +
		"case \"$1\" in docker:*) echo 'export denied' >&2; exit 1;; esac\n" +
		"echo '{\"components\":[]}'\n"
	Expect(os.WriteFile(filepath.Join(bin, "syft"), []byte(script), 0o755)).To(Succeed())
	t.Setenv("PATH", bin)

	g := NewSyftGenerator()
	g.localImageExists = func(context.Context, string) bool { return true }
	_, err := g.Generate(context.Background(), testDigestRef, FormatCycloneDXJSON)
	Expect(err).ToNot(HaveOccurred())

	got, err := os.ReadFile(calls)
	Expect(err).ToNot(HaveOccurred())
	Expect(strings.Fields(string(got))).To(Equal([]string{"docker:" + testDigestRef, "registry:" + testDigestRef}))
}

// A remote daemon is never probed: the plain client would skip TLS or ssh
// setup the docker CLI honours, and a remote read-back saves nothing.
func TestSyftSource_RemoteDockerHostNotProbed(t *testing.T) {
	for _, host := range []string{"tcp://127.0.0.1:1", "ssh://user@host"} {
		RegisterTestingT(t)
		t.Setenv("DOCKER_HOST", host)
		Expect(localDockerHost(host)).To(BeFalse())
		Expect(NewSyftGenerator().source(context.Background(), testDigestRef)).To(Equal("registry:" + testDigestRef))
	}
	Expect(localDockerHost("")).To(BeTrue())
	Expect(localDockerHost("unix:///var/run/docker.sock")).To(BeTrue())
}
