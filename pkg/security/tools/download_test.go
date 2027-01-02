// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package tools

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"
)

func TestPinnedReleasesMatchVersions(t *testing.T) {
	RegisterTestingT(t)

	Expect(pinnedReleases).To(HaveLen(4))
	for _, tool := range NewToolRegistry().ListTools() {
		release, ok := pinnedReleases[tool.Name]
		Expect(ok).To(BeTrue(), "%s has no pinned release", tool.Name)
		Expect(release.version).To(Equal(tool.MinVersion),
			"%s: update the checksums in pinnedReleases together with the version", tool.Name)

		seen := map[string]bool{}
		for _, platform := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"} {
			asset, ok := release.assets[platform]
			Expect(ok).To(BeTrue(), "%s has no asset for %s", tool.Name, platform)
			Expect(asset.sha256).To(MatchRegexp("^[0-9a-f]{64}$"))
			Expect(seen[asset.sha256]).To(BeFalse(), "%s: checksum of %s is listed twice", tool.Name, platform)
			seen[asset.sha256] = true
			if strings.HasSuffix(asset.name, ".tar.gz") {
				Expect(asset.name).To(ContainSubstring("_" + release.version + "_"))
			}
		}
	}
}

func TestFindAsset(t *testing.T) {
	RegisterTestingT(t)

	url, asset, err := findAsset("grype", DefaultGrypeVersion, "linux/arm64")
	Expect(err).ToNot(HaveOccurred())
	Expect(url).To(Equal("https://github.com/anchore/grype/releases/download/v" + DefaultGrypeVersion + "/" + asset.name))
	Expect(asset.name).To(Equal("grype_" + DefaultGrypeVersion + "_linux_arm64.tar.gz"))

	for _, tt := range []struct{ tool, version, platform, want string }{
		{"unknown-tool", "1.2.3", "linux/amd64", "unknown tool"},
		{"cosign", DefaultCosignVersion, "windows/amd64", "no cosign download for windows/amd64"},
		{"grype", "0.116.0", "linux/amd64", "no pinned checksum for grype 0.116.0"},
		{"cosign", "latest", "linux/amd64", "no pinned checksum"},
		{"cosign", "v" + DefaultCosignVersion, "linux/amd64", "no pinned checksum"},
		{"cosign", "1.0; rm -rf /", "linux/amd64", "no pinned checksum"},
		{"cosign", "", "linux/amd64", "no pinned checksum"},
	} {
		_, _, err := findAsset(tt.tool, tt.version, tt.platform)
		Expect(err).To(MatchError(ContainSubstring(tt.want)), "findAsset(%q, %q, %q)", tt.tool, tt.version, tt.platform)
	}
}

func TestInstallAsset(t *testing.T) {
	RegisterTestingT(t)

	binary := []byte("#!/bin/sh\necho new\n")
	archive := tarGz(t, map[string]string{"LICENSE": "text", "grype": string(binary)})
	otherArchive := tarGz(t, map[string]string{"LICENSE": "text", "sub/grype": "nested"})

	tests := []struct {
		name    string
		asset   string
		served  []byte
		sha256  string
		wantErr string
	}{
		{name: "plain binary", asset: "grype-linux-amd64", served: binary, sha256: sum(binary)},
		{name: "archive", asset: "grype.tar.gz", served: archive, sha256: sum(archive)},
		{name: "wrong checksum, plain binary", asset: "grype-linux-amd64", served: []byte("changed"), sha256: sum(binary), wantErr: "checksum mismatch"},
		{name: "wrong checksum, archive", asset: "grype.tar.gz", served: otherArchive, sha256: sum(archive), wantErr: "checksum mismatch"},
		{name: "binary missing from the archive", asset: "grype.tar.gz", served: otherArchive, sha256: sum(otherArchive), wantErr: "grype not found in the archive"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			RegisterTestingT(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(tt.served)
			}))
			defer server.Close()

			// An older copy is already there: it must survive a failed install.
			installDir := t.TempDir()
			dest := filepath.Join(installDir, "grype")
			Expect(os.WriteFile(dest, []byte("old"), 0o600)).To(Succeed())

			err := installAsset(context.Background(), server.URL, releaseAsset{tt.asset, tt.sha256}, "grype", installDir)

			content, readErr := os.ReadFile(dest)
			Expect(readErr).ToNot(HaveOccurred())
			info, statErr := os.Stat(dest)
			Expect(statErr).ToNot(HaveOccurred())
			if tt.wantErr != "" {
				Expect(err).To(MatchError(ContainSubstring(tt.wantErr)))
				Expect(string(content)).To(Equal("old"))
				Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
			} else {
				Expect(err).ToNot(HaveOccurred())
				Expect(content).To(Equal(binary))
				Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o755)))
			}

			entries, readErr := os.ReadDir(installDir)
			Expect(readErr).ToNot(HaveOccurred())
			Expect(entries).To(HaveLen(1), "no temporary files may be left behind")
		})
	}
}

func TestDownloadRetries(t *testing.T) {
	RegisterTestingT(t)

	oldDelay := downloadRetryDelay
	downloadRetryDelay = time.Millisecond
	defer func() { downloadRetryDelay = oldDelay }()

	tests := []struct {
		name         string
		statuses     []int
		wantRequests int
		wantErr      string
	}{
		{"server error, then success", []int{503, 200}, 2, ""},
		{"server error every time", []int{503, 503, 503}, 3, "503"},
		{"not found is final", []int{404, 200}, 1, "404"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			RegisterTestingT(t)
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.statuses[requests])
				requests++
				_, _ = w.Write([]byte("body"))
			}))
			defer server.Close()

			got, err := downloadWithRetry(context.Background(), server.URL, filepath.Join(t.TempDir(), "file"))
			Expect(requests).To(Equal(tt.wantRequests))
			if tt.wantErr != "" {
				Expect(err).To(MatchError(ContainSubstring(tt.wantErr)))
				return
			}
			Expect(err).ToNot(HaveOccurred())
			Expect(got).To(Equal(sum([]byte("body"))))
		})
	}
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	archive := tar.NewWriter(gz)
	for name, content := range files {
		Expect(archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg})).To(Succeed())
		_, err := archive.Write([]byte(content))
		Expect(err).ToNot(HaveOccurred())
	}
	Expect(archive.Close()).To(Succeed())
	Expect(gz.Close()).To(Succeed())
	return buf.Bytes()
}
