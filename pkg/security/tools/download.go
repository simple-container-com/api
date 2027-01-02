// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package tools

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// maxDownloadSize bounds a download, since its checksum is only known at
	// the end. The largest pinned asset is about 150 MB.
	maxDownloadSize  = 512 << 20
	downloadTimeout  = 10 * time.Minute
	downloadAttempts = 3
)

// downloadRetryDelay is a variable so that tests don't have to wait.
var downloadRetryDelay = 2 * time.Second

// InstallPinned downloads a tool from its GitHub release, checks the file
// against the pinned SHA256 and only then unpacks it and makes it executable.
// The install directory is moved to the front of PATH.
//
// Only the versions in pinnedReleases can be installed. Any other version is
// refused, because there is no checksum to compare it with.
func InstallPinned(ctx context.Context, toolName, version string) error {
	url, asset, err := findAsset(toolName, version, runtime.GOOS+"/"+runtime.GOARCH)
	if err != nil {
		return err
	}

	installDir := resolveInstallDir()
	fmt.Fprintf(os.Stderr, "Installing %s %s to %s...\n", toolName, version, installDir)
	if err := installAsset(ctx, url, asset, toolName, installDir); err != nil {
		return err
	}

	pathMu.Lock()
	defer pathMu.Unlock()
	return os.Setenv("PATH", prependToPath(installDir, os.Getenv("PATH")))
}

// findAsset returns the download URL and the pinned file for a platform.
func findAsset(toolName, version, platform string) (string, releaseAsset, error) {
	release, ok := pinnedReleases[toolName]
	if !ok {
		return "", releaseAsset{}, fmt.Errorf("unknown tool: %s", toolName)
	}
	if version != release.version {
		return "", releaseAsset{}, fmt.Errorf("no pinned checksum for %s %s, only %s can be downloaded: install %s yourself or use the pinned version",
			toolName, version, release.version, version)
	}
	asset, ok := release.assets[platform]
	if !ok {
		return "", releaseAsset{}, fmt.Errorf("no %s download for %s", toolName, platform)
	}
	return fmt.Sprintf("https://github.com/%s/releases/download/v%s/%s", release.repo, version, asset.name), asset, nil
}

// installAsset downloads url, verifies it and installs the binary called
// command into installDir.
func installAsset(ctx context.Context, url string, asset releaseAsset, command, installDir string) error {
	tmpDir, err := os.MkdirTemp("", "sc-tool-")
	if err != nil {
		return fmt.Errorf("creating temp directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	downloaded := filepath.Join(tmpDir, "download")
	sum, err := downloadWithRetry(ctx, url, downloaded)
	if err != nil {
		return err
	}
	if sum != asset.sha256 {
		return fmt.Errorf("checksum mismatch for %s: expected SHA256 %s, got %s", url, asset.sha256, sum)
	}

	f, err := os.Open(downloaded)
	if err != nil {
		return err
	}
	defer f.Close()

	var binary io.Reader = f
	if strings.HasSuffix(asset.name, ".tar.gz") {
		if binary, err = findInTarGz(f, command); err != nil {
			return fmt.Errorf("unpacking %s: %w", asset.name, err)
		}
	}
	return writeExecutable(binary, filepath.Join(installDir, command))
}

// permanentError marks a download error that a retry cannot fix.
type permanentError struct{ error }

func downloadWithRetry(ctx context.Context, url, dest string) (string, error) {
	var lastErr error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		sum, err := download(ctx, url, dest)
		if err == nil {
			return sum, nil
		}
		lastErr = err
		var permanent permanentError
		if errors.As(err, &permanent) || attempt == downloadAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(attempt) * downloadRetryDelay):
		}
	}
	return "", fmt.Errorf("downloading %s: %w", url, lastErr)
}

// download writes url to dest and returns the hex SHA256 of what it wrote.
func download(ctx context.Context, url, dest string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", permanentError{err}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status %s", resp.Status)
		if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusRequestTimeout {
			return "", permanentError{err}
		}
		return "", err
	}

	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", permanentError{err}
	}
	defer out.Close()

	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(resp.Body, maxDownloadSize+1))
	if err != nil {
		return "", err
	}
	if n > maxDownloadSize {
		return "", permanentError{fmt.Errorf("larger than %d bytes", maxDownloadSize)}
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// findInTarGz returns a reader positioned at the file called name in the root
// of the archive.
func findInTarGz(r io.Reader, name string) (io.Reader, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	archive := tar.NewReader(gz)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("%s not found in the archive", name)
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag == tar.TypeReg && filepath.Clean(header.Name) == name {
			return archive, nil
		}
	}
}

// writeExecutable writes r next to dest and renames it into place, so that a
// failed or parallel install never leaves a partial binary behind.
func writeExecutable(r io.Reader, dest string) error {
	tmp, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+"-")
	if err != nil {
		return fmt.Errorf("installing to %s: %w", dest, err)
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	defer tmp.Close()

	if _, err := io.Copy(tmp, r); err != nil {
		return fmt.Errorf("writing %s: %w", dest, err)
	}
	if err := tmp.Chmod(0o755); err != nil {
		return fmt.Errorf("making %s executable: %w", dest, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", dest, err)
	}
	return os.Rename(tmp.Name(), dest)
}
