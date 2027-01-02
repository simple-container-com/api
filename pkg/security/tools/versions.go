// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package tools

// Canonical pinned versions for the external security tools SC installs and
// version-gates.
//
// registry.go uses each as both the install target and the minimum acceptable
// version, and pkg/security/scan derives its scanner pins from the same
// constants. Before this was centralized the two disagreed — the registry
// floor sat at grype 0.106.0 / trivy 0.68.2 while the scanners pinned 0.111.0 /
// 0.70.0 — so a bump in one place silently left the other behind.
//
// Bump here to upgrade everywhere, together with the checksums in
// pinnedReleases below. Per-scan overrides remain available via
// ScanToolConfig.Version and the SC_GRYPE_VERSION / SC_TRIVY_VERSION env vars,
// but SC only downloads the versions pinned here: any other version has to be
// installed beforehand.
const (
	// DefaultCosignVersion is at least 3.1.6, which fixes GHSA-8984-84r5-8mvx
	// (`cosign verify` accepted an image that only had an attestation) and
	// GHSA-m887-h3mp-ww97 (`verify-attestation` could check the predicate type
	// on a different payload than the signed one).
	DefaultCosignVersion = "3.1.7"
	DefaultSyftVersion   = "1.51.0"
	DefaultGrypeVersion  = "0.117.0"
	DefaultTrivyVersion  = "0.74.0"
)

// releaseAsset is one downloadable file of a release.
type releaseAsset struct {
	name   string // file name on the release page
	sha256 string // hex SHA256 of that file
}

// pinnedRelease holds the checksums of one tool version.
type pinnedRelease struct {
	version string                  // the version the checksums belong to
	repo    string                  // GitHub owner/name
	assets  map[string]releaseAsset // keyed by GOOS/GOARCH
}

// pinnedReleases lists everything SC may download. The checksums come from the
// checksums file of each release, whose Sigstore signature was verified first.
//
// version is written out instead of using the constants above, so that bumping
// a constant without its checksums fails the tests.
var pinnedReleases = map[string]pinnedRelease{
	"cosign": {
		version: "3.1.7",
		repo:    "sigstore/cosign",
		assets: map[string]releaseAsset{
			"linux/amd64":  {"cosign-linux-amd64", "51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe"},
			"linux/arm64":  {"cosign-linux-arm64", "c84ae4e7cf6e53144927a255cc74f160d737d916332d2e78eec681ec33b90977"},
			"darwin/amd64": {"cosign-darwin-amd64", "95e7b4de8ede9874d7e3550e80ba792341490fa6ad33b8dd704dec9fa86943b6"},
			"darwin/arm64": {"cosign-darwin-arm64", "b631fe3891235e5359c0564b789b958862b36cb16ef476954caac7e57c150522"},
		},
	},
	"syft": {
		version: "1.51.0",
		repo:    "anchore/syft",
		assets: map[string]releaseAsset{
			"linux/amd64":  {"syft_1.51.0_linux_amd64.tar.gz", "2a2e837a2c8d59ec9af5472ee22d3b04ee463c4e44476ecf993fd1e5ab6ebc7f"},
			"linux/arm64":  {"syft_1.51.0_linux_arm64.tar.gz", "6c0466811541ea03add5213a60a1562f0851e4c0b0ecfdee1a694a9455285900"},
			"darwin/amd64": {"syft_1.51.0_darwin_amd64.tar.gz", "cddf9a044145caf0a1a3194d00d1dd51a1666f4814f2919cdb4768a0c062ad95"},
			"darwin/arm64": {"syft_1.51.0_darwin_arm64.tar.gz", "4f37f4c7fefce0a68e4cf71ba3f5f9829a99e65d89b29f7ee41b8c2c10ea8c59"},
		},
	},
	"grype": {
		version: "0.117.0",
		repo:    "anchore/grype",
		assets: map[string]releaseAsset{
			"linux/amd64":  {"grype_0.117.0_linux_amd64.tar.gz", "38525dab1e06f162ebaa02f94d82d1f807076b011a44180cf2777edf1a7b9c26"},
			"linux/arm64":  {"grype_0.117.0_linux_arm64.tar.gz", "935f628bdf9331ffdd946931ea5fdb50045d3970ba52670cbeb44a88f127291b"},
			"darwin/amd64": {"grype_0.117.0_darwin_amd64.tar.gz", "312ed375dcda6d8893b4ca5d517371fef1a50062ebb0b0dbe6bdb4ac2fb57c57"},
			"darwin/arm64": {"grype_0.117.0_darwin_arm64.tar.gz", "bfcefa3f3b1690d9c77d847841b32ebd6106ab0e0e32f810924707e704d53584"},
		},
	},
	"trivy": {
		version: "0.74.0",
		repo:    "aquasecurity/trivy",
		assets: map[string]releaseAsset{
			"linux/amd64":  {"trivy_0.74.0_Linux-64bit.tar.gz", "2ae6fe3ee734b7fdf11335663e18c75ea12dccc76062f09f164a3b0f8be4371a"},
			"linux/arm64":  {"trivy_0.74.0_Linux-ARM64.tar.gz", "b94ce1976bbf3c15b514b605ee88be7c6d94a29be2302847ff01cb794d47aad5"},
			"darwin/amd64": {"trivy_0.74.0_macOS-64bit.tar.gz", "472816f6888dda689d075c30254d4210b4d1035acf365aa72332f584c2f60485"},
			"darwin/arm64": {"trivy_0.74.0_macOS-ARM64.tar.gz", "1caada5e0e2091909357c7525d3aa76f4b660b13821bc143b190c7483e31cc11"},
		},
	},
}
