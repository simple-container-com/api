// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package docker

import (
	"os"
	"path/filepath"
)

// effectiveTUFRoot is the cache cosign would use with no override: TUF_ROOT,
// else ~/.sigstore/root, else $TMPDIR/.sigstore/root. Mirrors securityPATHPrefix.
func effectiveTUFRoot() string {
	if v := os.Getenv("TUF_ROOT"); v != "" {
		return v
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".sigstore", "root")
}

// privateTUFRoot returns a TUF_ROOT env entry pointing at a private copy of
// the effective cache, and its cleanup. Same reason and fallback as
// securityPATHPrefix: on any error it returns no entry and cosign uses the
// original cache.
func privateTUFRoot() ([]string, func()) {
	noop := func() {}
	dir, err := os.MkdirTemp("", "sc-tuf.")
	if err != nil {
		return nil, noop
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	src := effectiveTUFRoot()
	if fi, err := os.Stat(src); err == nil && fi.IsDir() {
		if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
			cleanup()
			return nil, noop
		}
	}
	return []string{"TUF_ROOT=" + dir}, cleanup
}
