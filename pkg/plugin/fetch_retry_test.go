// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/pkg/errors"

	"github.com/simple-container-com/api/pkg/api"
)

// zeroFetchBackoff removes the sleep from the retry loop for the duration of a
// test. Without it every retry case pays real wall-clock seconds.
func zeroFetchBackoff(t *testing.T) {
	t.Helper()
	base, max := fetchBaseBackoff, fetchMaxBackoff
	fetchBaseBackoff, fetchMaxBackoff = 0, 0
	t.Cleanup(func() { fetchBaseBackoff, fetchMaxBackoff = base, max })
}

// withReleaseBase points release-asset URL construction at a test server, so
// the tests drive the real resolveExpectedSHA / resolveGithubRelease rather
// than a re-implementation of their URL shape.
func withReleaseBase(t *testing.T, base string) {
	t.Helper()
	prev := githubReleaseBase
	githubReleaseBase = base
	t.Cleanup(func() { githubReleaseBase = prev })
}

// TestRetryableStatus pins the classification table. The 500 case is the
// regression this file exists for: forge-conductor deploy run 46750309865
// (2026-12-01) failed outright on a single
// `HTTP 500: server descriptor exists but is invalid` fetching
// sc-plugin-yandex v2026.11.26-c19d25f, whose assets were all `state:
// uploaded` and which returned HTTP 200 / 167,780,514 bytes on four probes
// moments later.
func TestRetryableStatus(t *testing.T) {
	RegisterTestingT(t)

	for _, code := range []int{500, 502, 503, 504, 429, 599} {
		Expect(retryableStatus(code)).To(BeTrue(), "HTTP %d should be retryable", code)
	}
	// 404 must stay fast-fail: it is how a mis-pinned version reports itself,
	// and burning four attempts on it turns an instant diagnosis into a slow
	// one. 401/403 is a visibility problem that waiting cannot fix.
	for _, code := range []int{400, 401, 403, 404, 410, 422, 200, 301} {
		Expect(retryableStatus(code)).To(BeFalse(), "HTTP %d should NOT be retryable", code)
	}
}

func TestRetryableFetchError(t *testing.T) {
	RegisterTestingT(t)

	Expect(retryableFetchError(nil)).To(BeFalse())

	// Transport blips — no status code, because the response never completed.
	Expect(retryableFetchError(syscall.ECONNRESET)).To(BeTrue(), "connection reset")
	Expect(retryableFetchError(syscall.ECONNREFUSED)).To(BeTrue(), "connection refused")
	Expect(retryableFetchError(syscall.EPIPE)).To(BeTrue(), "broken pipe")
	Expect(retryableFetchError(os.ErrDeadlineExceeded)).To(BeTrue(), "i/o timeout")
	// Wrapped the way net/http actually delivers them.
	Expect(retryableFetchError(errors.Wrap(syscall.ECONNRESET, "Get \"https://x\""))).To(BeTrue())
	Expect(retryableFetchError(&net.OpError{Op: "read", Err: syscall.ECONNRESET})).To(BeTrue())

	// A temporary resolver failure is worth retrying; a positive NXDOMAIN is
	// not — the host does not exist and sleeping will not create it.
	Expect(retryableFetchError(&net.DNSError{Err: "server misbehaving", IsTemporary: true})).To(BeTrue())
	Expect(retryableFetchError(&net.DNSError{Err: "no such host", IsNotFound: true})).To(BeFalse())

	// Not transport failures at all.
	Expect(retryableFetchError(errors.New("plugin SHA256 mismatch"))).To(BeFalse())
	Expect(retryableFetchError(os.ErrPermission)).To(BeFalse())
}

func TestRetryAfterHeader(t *testing.T) {
	RegisterTestingT(t)

	mk := func(v string) *http.Response {
		h := http.Header{}
		if v != "" {
			h.Set("Retry-After", v)
		}
		return &http.Response{Header: h}
	}

	d, ok := retryAfter(mk("3"))
	Expect(ok).To(BeTrue())
	Expect(d).To(Equal(3 * time.Second))

	// Clamped: GitHub's secondary rate limit can advertise a minute or more,
	// and a deploy holding a Pulumi state lock should fail and be re-run
	// rather than sit on it.
	d, ok = retryAfter(mk("600"))
	Expect(ok).To(BeTrue())
	Expect(d).To(Equal(fetchRetryAfterCap))

	// An unparseable or absent value must not read as "retry immediately".
	_, ok = retryAfter(mk("Wed, 21 Oct 2026 07:28:00 GMT"))
	Expect(ok).To(BeFalse())
	_, ok = retryAfter(mk(""))
	Expect(ok).To(BeFalse())
	_, ok = retryAfter(nil)
	Expect(ok).To(BeFalse())
}

func TestFetchBackoffIsBoundedAndJittered(t *testing.T) {
	RegisterTestingT(t)

	base, max := fetchBaseBackoff, fetchMaxBackoff
	t.Cleanup(func() { fetchBaseBackoff, fetchMaxBackoff = base, max })
	fetchBaseBackoff, fetchMaxBackoff = time.Second, 8*time.Second

	for attempt := 1; attempt <= 10; attempt++ {
		for range 50 {
			d := fetchBackoff(attempt)
			Expect(d).To(BeNumerically(">", 0), "attempt %d must not collapse to zero", attempt)
			Expect(d).To(BeNumerically("<=", fetchMaxBackoff), "attempt %d must stay capped", attempt)
		}
	}

	// A zeroed base disables sleeping entirely — this is what the tests rely
	// on, so it is worth pinning rather than assuming.
	fetchBaseBackoff = 0
	Expect(fetchBackoff(3)).To(BeZero())
}

// TestDownloadFileRetriesTransientStatus is the end-to-end regression: two
// 500s then a 200, and the caller sees a complete file rather than an error.
func TestDownloadFileRetriesTransientStatus(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "plugin-binary-bytes")
	}))
	defer srv.Close()

	dst := filepath.Join(t.TempDir(), "bin")
	Expect(downloadFile(srv.URL, dst)).To(Succeed())
	Expect(atomic.LoadInt32(&hits)).To(Equal(int32(3)), "should have retried twice then succeeded")

	got, err := os.ReadFile(dst)
	Expect(err).ToNot(HaveOccurred())
	Expect(string(got)).To(Equal("plugin-binary-bytes"))
}

func TestDownloadFileGivesUpAfterMaxAttempts(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	err := downloadFile(srv.URL, filepath.Join(t.TempDir(), "bin"))
	Expect(err).To(HaveOccurred())
	Expect(atomic.LoadInt32(&hits)).To(Equal(int32(maxFetchAttempts)))
	// The reported error must still name the original status, so an operator
	// reads "re-run this" and not "go re-pin a version".
	Expect(err.Error()).To(ContainSubstring("HTTP 502"))
	Expect(err.Error()).To(ContainSubstring(fmt.Sprintf("failed after %d attempts", maxFetchAttempts)))
}

// TestDownloadFileDoesNotRetry404 guards the other half of the contract. A
// mis-pinned version must fail on the FIRST attempt.
func TestDownloadFileDoesNotRetry404(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	err := downloadFile(srv.URL, filepath.Join(t.TempDir(), "bin"))
	Expect(err).To(HaveOccurred())
	Expect(atomic.LoadInt32(&hits)).To(Equal(int32(1)), "404 must fail fast, not burn the retry budget")
	Expect(err.Error()).To(ContainSubstring("HTTP 404"))
	Expect(errors.Is(err, errReleaseAssetNotFound)).To(BeTrue())
}

// TestDownloadFileLeavesNoPartialFileOnFailure matters because the caller
// hashes whatever is at dst: a truncated body left behind would be hashed and
// reported as a SHA mismatch, which reads as a supply-chain alarm rather than
// the network error it actually was.
func TestDownloadFileLeavesNoPartialFileOnFailure(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Promise more than we deliver, then hang up: io.Copy fails with
		// ErrUnexpectedEOF partway through.
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, 16))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = c.Close()
		}
	}))
	defer srv.Close()

	dst := filepath.Join(t.TempDir(), "bin")
	err := downloadFile(srv.URL, dst)
	Expect(err).To(HaveOccurred())
	_, statErr := os.Stat(dst)
	Expect(os.IsNotExist(statErr)).To(BeTrue(), "a partial download must not be left on disk")
}

func TestHTTPGetRetriesTransientStatus(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, "deadbeef  sc-plugin-echo-linux-amd64\n")
	}))
	defer srv.Close()

	body, err := httpGet(srv.URL)
	Expect(err).ToNot(HaveOccurred())
	Expect(string(body)).To(ContainSubstring("deadbeef"))
	Expect(atomic.LoadInt32(&hits)).To(Equal(int32(2)))
}

// TestResolveExpectedSHARefusesInconclusiveFetch is the integrity half of this
// change, and the reason it is not merely a resilience fix.
//
// Before: ANY error fetching sha256sums.txt — including a 500 — returned
// ("", nil), i.e. "this release publishes no checksum". resolveGithubRelease
// then skipped verification entirely and cached whatever bytes came back. So a
// transient server error silently downgraded supply-chain verification at
// precisely the moment the network was known to be misbehaving.
//
// After: only a positive 404 means "absent". Everything else propagates.
func TestResolveExpectedSHARefusesInconclusiveFetch(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	spec := api.PluginSpec{Source: &api.PluginSource{
		Type:       "github-release",
		Repository: "simple-container-com/sc-plugin-echo",
		Version:    "v1.0.0",
	}}

	// A 500 on the checksum sidecar must NOT be read as "no checksum
	// published". This is the branch that silently skipped verification.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	withReleaseBase(t, srv.URL)

	sha, err := resolveExpectedSHA(spec, "sc-plugin-echo-linux-amd64")
	Expect(err).To(HaveOccurred(), "an inconclusive checksum fetch must not be swallowed")
	Expect(sha).To(BeEmpty())
	Expect(err.Error()).To(ContainSubstring("refusing to skip the integrity check"))

	// A genuine 404 is the one case allowed to proceed unverified (D10): some
	// releases legitimately publish no sha256sums.txt.
	nf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer nf.Close()
	withReleaseBase(t, nf.URL)

	sha, err = resolveExpectedSHA(spec, "sc-plugin-echo-linux-amd64")
	Expect(err).ToNot(HaveOccurred(), "a positive 404 stays tolerated")
	Expect(sha).To(BeEmpty())

	// And the happy path still parses the matching line.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "aaaa  ../some-other-binary\nbbbb  sc-plugin-echo-linux-amd64\n")
	}))
	defer ok.Close()
	withReleaseBase(t, ok.URL)

	sha, err = resolveExpectedSHA(spec, "sc-plugin-echo-linux-amd64")
	Expect(err).ToNot(HaveOccurred())
	Expect(sha).To(Equal("bbbb"))
}

// TestResolveGithubReleaseRecoversFromTransientBlip drives the whole public
// path — checksum sidecar, binary download, SHA verification, cache write —
// against a server that 500s once on each asset. This is the deploy-level
// regression: before this change either 500 aborted the deploy outright.
func TestResolveGithubReleaseRecoversFromTransientBlip(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	const body = "plugin-binary-bytes"
	sum := sha256.Sum256([]byte(body))
	binName := binaryName(&api.PluginSource{Repository: "simple-container-com/sc-plugin-echo"})

	var sumHits, binHits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "sha256sums.txt"):
			if atomic.AddInt32(&sumHits, 1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), binName)
		case strings.HasSuffix(r.URL.Path, binName):
			if atomic.AddInt32(&binHits, 1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			fmt.Fprint(w, body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	withReleaseBase(t, srv.URL)

	spec := api.PluginSpec{Source: &api.PluginSource{
		Type:       "github-release",
		Repository: "simple-container-com/sc-plugin-echo",
		Version:    "v1.0.0",
	}}

	path, err := resolveGithubRelease(spec, t.TempDir())
	Expect(err).ToNot(HaveOccurred(), "a single 500 on each asset must not fail the resolve")
	Expect(atomic.LoadInt32(&sumHits)).To(Equal(int32(2)))
	Expect(atomic.LoadInt32(&binHits)).To(Equal(int32(2)))

	got, err := os.ReadFile(path)
	Expect(err).ToNot(HaveOccurred())
	Expect(string(got)).To(Equal(body))

	// The cached binary must be executable — it is about to be fork/exec'd.
	info, err := os.Stat(path)
	Expect(err).ToNot(HaveOccurred())
	Expect(info.Mode().Perm() & 0o100).ToNot(BeZero())
}

// TestResolveGithubReleaseStillRefusesASHAMismatch guards against the retry
// work having weakened verification: a wrong checksum is fatal, not retried.
func TestResolveGithubReleaseStillRefusesASHAMismatch(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	binName := binaryName(&api.PluginSource{Repository: "simple-container-com/sc-plugin-echo"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "sha256sums.txt") {
			fmt.Fprintf(w, "%s  %s\n", "00"+strings.Repeat("ff", 31), binName)
			return
		}
		fmt.Fprint(w, "bytes-that-do-not-match")
	}))
	defer srv.Close()
	withReleaseBase(t, srv.URL)

	_, err := resolveGithubRelease(api.PluginSpec{Source: &api.PluginSource{
		Type:       "github-release",
		Repository: "simple-container-com/sc-plugin-echo",
		Version:    "v1.0.0",
	}}, t.TempDir())
	Expect(err).To(MatchError(ContainSubstring("SHA256 mismatch")))
}

// TestDoWithRetryReportsFirstRetryableError pins the error-selection rule. A
// later attempt can fail for an incidental reason; losing the original status
// is what sends an operator off to re-pin a version that was never wrong.
func TestDoWithRetryReportsFirstRetryableError(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	var n int
	err := doWithRetry("fetch thing", func() (bool, time.Duration, error) {
		n++
		if n == 1 {
			return true, 0, errors.New("HTTP 500 the original cause")
		}
		return true, 0, errors.New("HTTP 404 incidental later failure")
	})
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).To(ContainSubstring("the original cause"))
	Expect(err.Error()).ToNot(ContainSubstring("incidental later failure"))
	Expect(n).To(Equal(maxFetchAttempts))
}

func TestDoWithRetryStopsOnNonRetryable(t *testing.T) {
	RegisterTestingT(t)
	zeroFetchBackoff(t)

	var n int
	err := doWithRetry("fetch thing", func() (bool, time.Duration, error) {
		n++
		return false, 0, errors.New("mis-pinned version")
	})
	Expect(err).To(MatchError(ContainSubstring("mis-pinned version")))
	Expect(n).To(Equal(1))
	// A non-retryable error is returned verbatim, with no "after N attempts"
	// decoration that would misdescribe what happened.
	Expect(err.Error()).ToNot(ContainSubstring("attempts"))
}
