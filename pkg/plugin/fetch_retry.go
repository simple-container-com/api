// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/pkg/errors"
)

// maxFetchAttempts bounds every HTTP call this package makes to a GitHub
// release — the plugin binary itself and its sha256sums.txt sidecar.
//
// Sized for an edge blip, not for an outage. GitHub serves release assets
// through a redirect to a signed, short-lived object-store URL, and both hops
// are observed to fail independently of the asset's existence: a 500 on the
// redirect, a 503/504 from the CDN, a mid-stream connection reset. Four
// attempts spanning ~15s of jittered backoff cleared every occurrence
// measured so far, while still failing fast enough that a genuinely missing
// pin does not stall a deploy for minutes.
const maxFetchAttempts = 4

// Backoff between fetch attempts. Jittered so a fleet-wide deploy — several
// stacks resolving the same plugin set at once — does not resynchronize on one
// retry schedule and recreate the contention it is backing off from. Vars, not
// consts, so tests can zero the delay instead of sleeping.
var (
	fetchBaseBackoff = time.Second
	fetchMaxBackoff  = 8 * time.Second
)

// errReleaseAssetNotFound tags a release asset that GitHub positively reports
// as absent (HTTP 404). It exists so a caller can tell "this release does not
// publish that file" apart from "we could not find out", which is the
// distinction resolveExpectedSHA needs in order to decide whether skipping the
// integrity check is safe.
var errReleaseAssetNotFound = errors.New("release asset not found")

// retryableStatus reports whether an HTTP status from a release-asset fetch is
// worth another attempt.
//
// 5xx is retried wholesale: the asset's existence is already settled by the
// time GitHub is answering at all, so a server-side code says nothing about
// the pin. This includes the 500 that motivated this code — a release whose
// assets are all `state: uploaded` and which fetches fine seconds later.
//
// 429 is retried because it is by definition temporary. The Retry-After header
// is honoured where present (see retryAfter).
//
// Every other 4xx is NOT retried. A 404 is the signal that the operator pinned
// a version or binary name that does not exist, and retrying it four times
// turns a clear, instant diagnosis into a slow one. 401/403 is a credentials
// or visibility problem on a private release — equally not fixed by waiting.
func retryableStatus(code int) bool {
	return code >= 500 || code == http.StatusTooManyRequests
}

// retryableFetchError reports whether a transport-level error is worth another
// attempt. These arrive with no status code at all because the response never
// completed: a DNS hiccup, a TLS handshake that died, a connection reset
// mid-stream on a 170MB body.
//
// net.Error.Timeout covers the i/o-timeout and handshake-timeout shapes.
// ECONNRESET and ECONNREFUSED are matched structurally via errors.As rather
// than by substring, so the classification does not drift with Go's error
// text. io.EOF / io.ErrUnexpectedEOF arrive wrapped by the http transport as
// a *url.Error, which errors.Is unwraps.
//
// context cancellation is deliberately NOT retryable — the caller asked to
// stop, and the deadline it set is not cleared by sleeping on it.
func retryableFetchError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var syscallErr syscall.Errno
	if errors.As(err, &syscallErr) {
		switch syscallErr {
		case syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.ECONNABORTED, syscall.EPIPE, syscall.EHOSTUNREACH, syscall.ENETUNREACH:
			return true
		}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		// A permanent NXDOMAIN is not worth retrying; a temporary resolver
		// failure is. net.DNSError distinguishes them.
		return dnsErr.IsTemporary || dnsErr.IsTimeout || !dnsErr.IsNotFound
	}
	return false
}

// statusError builds the error for a non-200 release-asset response, tagging a
// positive 404 with errReleaseAssetNotFound so callers can branch on "absent"
// without re-parsing the message.
func statusError(url string, code int) error {
	if code == http.StatusNotFound {
		return errors.Wrapf(errReleaseAssetNotFound, "GET %s: HTTP %d", url, code)
	}
	return errors.Errorf("GET %s: HTTP %d", url, code)
}

// retryAfter reads a Retry-After delay from a 429/503 response. Only the
// delta-seconds form is honoured: the HTTP-date form is rare from GitHub and
// an unparseable value must not be read as "retry immediately". Clamped to
// fetchRetryAfterCap so a hostile or mistaken header cannot park a deploy.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	raw := resp.Header.Get("Retry-After")
	if raw == "" {
		return 0, false
	}
	var secs int
	if _, err := fmt.Sscanf(raw, "%d", &secs); err != nil || secs < 0 {
		return 0, false
	}
	d := time.Duration(secs) * time.Second
	if d > fetchRetryAfterCap {
		d = fetchRetryAfterCap
	}
	return d, true
}

// fetchRetryAfterCap bounds an honoured Retry-After. GitHub's secondary rate
// limit can advertise a minute or more; a deploy that is already holding a
// Pulumi state lock should fail and be re-run rather than sit on it.
const fetchRetryAfterCap = 15 * time.Second

// fetchBackoff returns a jittered delay before the given attempt (1-based),
// capped at fetchMaxBackoff. Mirrors cosignBackoff in
// pkg/security/signing/rekor_retry.go — same exponential-with-full-jitter
// shape, so the two retry loops in this module behave alike.
func fetchBackoff(attempt int) time.Duration {
	if fetchBaseBackoff <= 0 {
		return 0
	}
	backoff := fetchBaseBackoff << (attempt - 1)
	if backoff <= 0 || backoff > fetchMaxBackoff {
		backoff = fetchMaxBackoff
	}
	return time.Duration(rand.Int63n(int64(backoff)) + 1)
}

// doWithRetry runs attempt until it succeeds, until it reports a
// non-retryable failure, or until maxFetchAttempts is spent.
//
// attempt returns (retryable, delay, err): delay is a server-advertised wait
// that overrides the computed backoff when non-zero. The retryable flag is the
// attempt's own classification — doWithRetry does not re-inspect the error,
// because only the caller knows whether a status code came from the binary
// fetch or from the checksum sidecar.
//
// The FIRST retryable error is reported on exhaustion, not the last. A later
// attempt can fail for an incidental reason (a truncated body, a different
// edge node answering 404 while the asset is mid-propagation), and losing the
// original 500 strands the operator: that status is what tells them to re-run
// rather than go re-pin a version that was never wrong.
func doWithRetry(what string, attempt func() (bool, time.Duration, error)) error {
	var firstRetryableErr error
	for i := 1; i <= maxFetchAttempts; i++ {
		retryable, delay, err := attempt()
		if err == nil {
			if i > 1 {
				fmt.Fprintf(os.Stderr, "%s succeeded on attempt %d/%d\n", what, i, maxFetchAttempts)
			}
			return nil
		}
		if !retryable {
			return err
		}
		if firstRetryableErr == nil {
			firstRetryableErr = err
		}
		if i == maxFetchAttempts {
			break
		}
		if delay <= 0 {
			delay = fetchBackoff(i)
		}
		// Logged to stderr so the retry trail lands in CI output. A deploy
		// that recovered on attempt 3 otherwise looks indistinguishable from
		// one that never hiccuped, and the blip rate is the thing an operator
		// needs in order to tell an edge problem from a config problem.
		fmt.Fprintf(os.Stderr, "Warning: %s failed (attempt %d/%d), retrying in %s: %v\n",
			what, i, maxFetchAttempts, delay.Round(time.Millisecond), err)
		time.Sleep(delay)
	}
	return errors.Wrapf(firstRetryableErr, "%s failed after %d attempts", what, maxFetchAttempts)
}
