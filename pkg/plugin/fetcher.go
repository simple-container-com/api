// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
)

// DefaultCacheRoot is where SC caches fetched plugin binaries. Can be
// overridden per-call to ResolveBinaryPath; the default follows the
// Terraform-ish convention most operators already have in muscle memory.
const DefaultCacheRoot = "~/.sc/plugins"

// githubReleaseBase is the host prefix for release-asset downloads. A var, not
// a const, so tests can point the fetch at an httptest server and exercise the
// real resolveExpectedSHA / resolveGithubRelease code paths instead of
// re-implementing their URL construction. Never reassigned in production.
var githubReleaseBase = "https://github.com"

// releaseAssetURL builds the download URL for one asset of a pinned release.
func releaseAssetURL(repository, version, asset string) string {
	return fmt.Sprintf("%s/%s/releases/download/%s/%s", githubReleaseBase, repository, version, asset)
}

// ResolveBinaryPath resolves a PluginSpec to a concrete executable binary
// path on disk. Supported modes:
//
//   - spec.Path set → return it verbatim (dev / air-gapped operator path).
//   - spec.Source set with type "github-release" → download from
//     github.com/<repo>/releases/download/<version>/<binary>, verify
//     sha256, cache under cacheRoot/<repo>/<version>/, chmod +x, return.
//
// If spec.SHA256 is set, it is enforced. If not, the fetcher looks for
// a sha256sums.txt asset in the release and uses the matching entry.
//
// cacheRoot may begin with "~" and is expanded to the user's home dir.
func ResolveBinaryPath(spec api.PluginSpec, cacheRoot string) (string, error) {
	if spec.Path != "" {
		return expandHome(spec.Path)
	}
	if spec.Source == nil {
		return "", errors.New("plugin spec has neither path nor source")
	}
	switch spec.Source.Type {
	case "github-release":
		return resolveGithubRelease(spec, cacheRoot)
	default:
		return "", errors.Errorf("unknown plugin source type %q", spec.Source.Type)
	}
}

func resolveGithubRelease(spec api.PluginSpec, cacheRoot string) (string, error) {
	src := spec.Source
	if src.Repository == "" {
		return "", errors.New("plugin source.repository is empty")
	}
	if src.Version == "" {
		return "", errors.New("plugin source.version is empty (SC does not auto-resolve \"latest\" — pin a specific release)")
	}
	root, err := expandHome(cacheRoot)
	if err != nil {
		return "", err
	}
	binName := binaryName(src)
	cached := filepath.Join(root, src.Repository, src.Version, binName)

	// Resolve the expected sha256 — either from spec.SHA256 or from the
	// release's sha256sums.txt. We do this BEFORE checking the cache so a
	// cached-but-stale binary gets replaced.
	expectedSHA, err := resolveExpectedSHA(spec, binName)
	if err != nil {
		return "", err
	}

	if ok, _ := checkCached(cached, expectedSHA); ok {
		return cached, nil
	}

	if err := os.MkdirAll(filepath.Dir(cached), 0o755); err != nil {
		return "", errors.Wrap(err, "mkdir plugin cache")
	}

	// Download to a unique temp path, verify SHA, chmod, then os.Rename to
	// the final cached path. Reasons:
	//
	//   - **Concurrent downloads race on the final path.** Parallel test
	//     binaries (`go test ./...` runs packages in parallel by -p) both
	//     see a cache-miss and both write to the same `cached` filename.
	//     The second write truncates the first in-flight bytes; a third
	//     goroutine trying to `fork/exec` the half-written file gets
	//     ETXTBSY ("text file busy") on Linux. Live-caught on #568's CI
	//     (2026-11-08): sc-plugin-gcp's 230MB binary hit this reliably
	//     under parallel Test_Provision + TestScopeRegression_*.
	//
	//   - **os.Rename within one filesystem is atomic.** Two concurrent
	//     downloaders each land on their own `.tmp-<random>` path, finish
	//     writing + checksum + chmod there, then rename. The final file
	//     is complete at the instant it appears; any other goroutine
	//     either sees the old (or absent) file or the complete new one,
	//     never a torn write. Last-renamer wins, which is fine — both
	//     downloaders fetched the same release artifact by content hash.
	//
	//   - Keeping the SHA check + chmod on the temp path means no state
	//     ever leaks to the final path if something fails mid-flight.
	//     (The deferred `os.Remove(tmp)` cleans up the temp either way —
	//     after a successful rename it's a no-op; after an error it
	//     removes the partial download.)
	tmp, err := os.CreateTemp(filepath.Dir(cached), binName+".tmp-*")
	if err != nil {
		return "", errors.Wrap(err, "create temp plugin binary")
	}
	tmp.Close()
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	url := releaseAssetURL(src.Repository, src.Version, binName)
	if err := downloadFile(url, tmpPath); err != nil {
		return "", errors.Wrapf(err, "download %q", url)
	}

	got, err := fileSHA256(tmpPath)
	if err != nil {
		return "", err
	}
	if expectedSHA != "" && !strings.EqualFold(got, expectedSHA) {
		return "", errors.Errorf("plugin SHA256 mismatch for %s@%s/%s: want %s, got %s",
			src.Repository, src.Version, binName, expectedSHA, got)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return "", errors.Wrap(err, "chmod plugin binary")
	}
	if err := os.Rename(tmpPath, cached); err != nil {
		return "", errors.Wrap(err, "rename plugin binary into cache")
	}
	return cached, nil
}

// binaryName derives the per-platform binary filename inside a release:
//
//	sc-plugin-cloudflare-linux-amd64
//
// Overridable via spec.Source.BinaryName (template with {goos}/{goarch} if
// an operator pins a different naming convention).
func binaryName(src *api.PluginSource) string {
	if src.BinaryName != "" {
		s := src.BinaryName
		s = strings.ReplaceAll(s, "{goos}", runtime.GOOS)
		s = strings.ReplaceAll(s, "{goarch}", runtime.GOARCH)
		return s
	}
	// "simple-container-com/sc-plugin-cloudflare" → "sc-plugin-cloudflare".
	repoLeaf := src.Repository
	if idx := strings.LastIndex(repoLeaf, "/"); idx >= 0 {
		repoLeaf = repoLeaf[idx+1:]
	}
	return fmt.Sprintf("%s-%s-%s", repoLeaf, runtime.GOOS, runtime.GOARCH)
}

func resolveExpectedSHA(spec api.PluginSpec, binName string) (string, error) {
	if spec.SHA256 != "" {
		return strings.TrimSpace(spec.SHA256), nil
	}
	// Try to fetch sha256sums.txt from the release.
	url := releaseAssetURL(spec.Source.Repository, spec.Source.Version, "sha256sums.txt")
	body, err := httpGet(url)
	if err != nil {
		// A release that genuinely carries no sha256sums.txt answers 404, and
		// that stays tolerated: SC proceeds without the integrity check and
		// logs a WARN at spawn time (D10).
		//
		// Anything else is NOT read as "absent". A 500 or an exhausted retry
		// budget means we could not tell whether the release publishes a
		// checksum, and defaulting to "no checksum" there would silently
		// downgrade integrity verification exactly when the network is
		// misbehaving — the one moment a truncated or substituted binary is
		// most plausible. Same principle as api.ErrServerDescriptorInvalid: a
		// thing we failed to READ is never treated as a thing that is not
		// THERE. Re-run the deploy; a real blip clears inside the retry
		// budget above.
		if errors.Is(err, errReleaseAssetNotFound) {
			return "", nil
		}
		return "", errors.Wrapf(err, "resolve sha256sums.txt for %s@%s (refusing to skip the integrity check on an inconclusive fetch; re-run if this was transient)",
			spec.Source.Repository, spec.Source.Version)
	}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Lines look like: "<sha256>  <path>" — `path` may be "../sc-plugin-cloudflare-linux-amd64"
		// (what sha256sum writes when invoked from a subdir). Match on suffix.
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if strings.HasSuffix(fields[1], binName) || filepath.Base(fields[1]) == binName {
			return fields[0], nil
		}
	}
	return "", nil
}

func checkCached(path, expectedSHA string) (bool, error) {
	if _, err := os.Stat(path); err != nil {
		return false, err
	}
	if expectedSHA == "" {
		return true, nil
	}
	got, err := fileSHA256(path)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(got, expectedSHA), nil
}

// VerifySHA256 validates spec.SHA256 against the binary at spec.Path when a
// hash is configured. An empty hash is a warn-and-proceed (D10) — the smoke
// accepts this; production should treat it as an error. ResolveBinaryPath
// already checks the hash for github-release fetches on cache miss; this
// helper covers the path: mode where the operator points at a local binary.
func VerifySHA256(spec api.PluginSpec) error {
	if spec.SHA256 == "" {
		return nil
	}
	got, err := fileSHA256(spec.Path)
	if err != nil {
		return errors.Wrap(err, "hash plugin binary")
	}
	want := strings.TrimSpace(spec.SHA256)
	if !strings.EqualFold(got, want) {
		return errors.Errorf("plugin SHA256 mismatch: want %s, got %s", want, got)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// downloadFileHTTPTimeout bounds a single plugin binary download. Plugin
// binaries carry every cloud SDK a plugin depends on and run 180-280MB per
// platform-arch (sc-plugin-gcp is the current ceiling). GHA hosted runners
// see ~1-2 MB/s steady-state to GitHub releases on a cold download, so even
// the ceiling fits comfortably in 15 min. The old 5 min cutoff pinned us to
// a window that the 230MB sc-plugin-gcp binary brushed up against — CI
// e2e tests that re-fetch on every run hit `context deadline exceeded` even
// though the stream was making progress. Live-caught 2026-11-08 on api PR
// #568 (phase 5 of sc-plugin-gcp extraction): two consecutive reruns of
// TestScopeRegression_DamagedScopeFileFailsLintDeployAndReseal + Test_Provision
// timed out inside this call. See
// forge/docs/roadmap/items/sc-plugin-stack-outputs-latency-full-schema-load.md
// for the companion latency work (cache-aware load for read-only entries;
// this fix is orthogonal — about the first-ever fetch, not repeat lookups).
const downloadFileHTTPTimeout = 15 * time.Minute

// downloadFile fetches url into dst, retrying transient failures. See
// fetch_retry.go for what counts as transient and why.
//
// Each attempt re-creates dst from zero rather than resuming: a retry here
// follows either a non-200 (no body written) or a mid-stream error (a partial
// body that must not be kept), and the caller verifies the result by sha256
// anyway. Range-resume would add a correctness burden for no benefit at these
// sizes.
func downloadFile(url, dst string) error {
	client := &http.Client{Timeout: downloadFileHTTPTimeout}
	return doWithRetry(fmt.Sprintf("download %s", url), func() (bool, time.Duration, error) {
		resp, err := client.Get(url) //nolint:noctx // allow — tool-level call
		if err != nil {
			return retryableFetchError(err), 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			delay, _ := retryAfter(resp)
			return retryableStatus(resp.StatusCode), delay, statusError(url, resp.StatusCode)
		}
		f, err := os.Create(dst)
		if err != nil {
			// A local filesystem failure is not a transport blip.
			return false, 0, err
		}
		defer f.Close()
		if _, err := io.Copy(f, resp.Body); err != nil {
			// The stream died after the headers. Drop the partial file so a
			// retry — or a give-up — never leaves truncated bytes behind for
			// the checksum step to hash.
			_ = os.Remove(dst)
			return retryableFetchError(err), 0, err
		}
		return false, 0, nil
	})
}

func httpGet(url string) ([]byte, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	var body []byte
	err := doWithRetry(fmt.Sprintf("GET %s", url), func() (bool, time.Duration, error) {
		resp, err := client.Get(url) //nolint:noctx
		if err != nil {
			return retryableFetchError(err), 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			delay, _ := retryAfter(resp)
			return retryableStatus(resp.StatusCode), delay, statusError(url, resp.StatusCode)
		}
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			return retryableFetchError(err), 0, err
		}
		body = b
		return false, 0, nil
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

func expandHome(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
}
