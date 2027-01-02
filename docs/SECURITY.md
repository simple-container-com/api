# Security Policy

Simple Container (`sc`) is an OSS supply-chain tool that runs in consumer
CI/CD and provisions cloud resources in customer accounts. A vulnerability
in this codebase can propagate downstream to every consumer, so we treat
all reports as high priority.

## Supported versions

### Support scope (OSPS-DO-04.01)

`sc` ships **production calver releases on every merge to `main`** via
[`.github/workflows/push.yaml`][push]. Each release is supported for
security fixes **until the next calver release ships**. There is no
LTS branch model; the supported version moves continuously.

| Version | Supported for security fixes |
|---|---|
| Latest `vYYYY.M.x` published at <https://github.com/simple-container-com/api/releases> | ✅ Active support |
| Previous `vYYYY.M.x` on the same month line | ✅ Best-effort back-port for HIGH/CRIT only; SLA per [`DEPENDENCIES.md`](DEPENDENCIES.md) "Remediation thresholds" |
| Older releases | ❌ No patches; see EOL policy below |

### End-of-life policy (OSPS-DO-05.01)

A release becomes **EOL the moment a newer `vYYYY.M.x` ships**. The
practical implication is:

- Older releases receive **no security updates** going forward —
  including HIGH/CRITICAL fixes.
- The only supported upgrade path is to the latest calver release.
- Consumers MUST pin to a specific release tag (or a SHA) and update
  at least monthly via Dependabot or the equivalent in
  [`integrail/devops/.github/actions/install-sc`][install-sc].
- This policy is intentional: SC has fewer than five active
  maintainers, and an LTS branch model would dilute attention on the
  active head. Continuous-release calver with reproducible verified
  artifacts (Phase 2 cosign + SLSA L3) is the supported posture.

If a consumer has a regulatory or contractual constraint that
prevents a monthly update cadence, contact the maintainers via the
channels in this document before pinning to an older release; we may
be able to coordinate a privately-supported branch on a case-by-case
basis (not covered by this public policy).

## Reporting a vulnerability

**Do not file a public issue.** Use one of these channels in order of
preference:

1. **[GitHub Security Advisory][gsa]** — preferred. Private to maintainers,
   integrates with CVE issuance and the GitHub-side fix workflow.
2. **Email** `security@simple-container.com` (group alias) **or**
   `creed@simple-container.com` (direct to maintainer) if you can't use
   GitHub Security Advisories.

Please include:

- A description of the issue and the security impact you observed.
- The exact `sc` version (or commit SHA) affected.
- Reproduction steps or a proof of concept where possible.
- Whether you've shared the report with any third party.

We aim to acknowledge within **3 working days** and to ship a fix or
mitigation within **30 days** for HIGH/CRITICAL findings, **90 days**
for MEDIUM, longer for LOW. We'll keep you updated and credit you in
the advisory unless you ask to remain anonymous.

## Public disclosure cadence

Once a fix has shipped in a tagged release on `main`, the
corresponding GitHub Security Advisory is **published** (made
publicly readable + registered in GitHub's public advisory database +
CVE assigned where appropriate). Default coordinated-disclosure
window: **90 days** from acknowledgement. Earlier publication when:

- The CVE is already public elsewhere (e.g., an upstream-dep CVE that
  GitHub Advisory Database picks up before our fix lands).
- The reporter requests public disclosure earlier.
- Active exploitation in the wild is observed.

We do not maintain a separate "embargo" mechanism beyond the GHSA flow
— if you need a longer private window, say so when filing the
advisory and we'll coordinate.

Past advisories (once any are published) appear at:
https://github.com/simple-container-com/api/security/advisories

## Out of scope

These are intentionally outside the scope of this policy because they
sit in the *consumer's* infrastructure, not in this codebase:

- Vulnerabilities in the consumer's cloud account (IAM misconfig, etc.)
  caused by how they *use* `sc`. Reach out to the relevant cloud
  provider or to the consumer.
- Vulnerabilities in third-party tools `sc` invokes (`pulumi`, `cosign`,
  `syft`, `trivy`, `grype`, `gcloud`, `kubectl`). Report those upstream.
- The Caddy / cloud-helpers / kubectl Docker images' *upstream* OS
  packages — we re-roll on each release and the deferred CVE log is
  documented in PRs at merge time.

## Hardening posture

The repository is hardened against the relevant supply-chain risks
covered by CIS, OWASP CICD Top 10, SLSA, NIST SSDF, and the OpenSSF
Scorecard. Current control status is tracked in the hardening pipeline
(image scan, SBOM, Semgrep, Dependabot, secret scan run on every PR
and merge). For details on the threat model and the controls that
ship with each release, see the PR history.

## Cryptographic primitives

`sc` uses **only** primitives from the Go standard library and a small
set of audited libraries (`cosign`, `sigstore-go`). We avoid rolling
our own crypto. The local security-scan cache uses HMAC-SHA256 with a
32-byte random per-cache key for tamper detection.

## Artifact signing and verification (Phase 2)

Every release produces signed, attested artifacts published to Docker
Hub and `dist.simple-container.com`. Consumers can verify before use.

That promise is enforced in the release workflow, not merely intended:
if an SBOM, a signature or a provenance attestation is missing for any
image or tarball, the release build fails and nothing is published.
The individual attestation steps stay soft so that one failure does not
mask the others, and a gate step at the end of each job reports every
missing piece at once and then exits non-zero.

"Nothing is published" is literal on both paths. A tarball is uploaded
only after its gate passes. An image is built and pushed to a
throwaway `:ci-<run>-<attempt>` tag, because cosign signs by digest and
needs the manifest in the registry first; the release tags (`:latest`,
`:<version>`) are applied by a separate promote step that runs only
after the gate passes, and the throwaway tag is removed afterwards.
Promotion republishes the signed manifest unchanged, so a release tag
resolves to exactly the digest that was signed and verifying by tag
gives the same answer as verifying by digest. A blocked release
therefore leaves no consumer-facing tag pointing at an unattested
image.

Break glass: the variable `ATTESTATION_SOFT_FAIL` degrades those gates
to warnings for the duration of a Sigstore or Rekor outage. Its value
must be an ISO-8601 UTC expiry date (`YYYY-MM-DD`); it stops applying
on that date whether or not anyone remembers to remove it, and any
other value, including the historical `true`, is rejected and does not
bypass. Every gate prints the variable's value on every run, pass or
fail, and a bypassed run writes `attestation-breakglass=<date>` to its
job summary. Note that `vars.*` resolves ORGANIZATION-level variables
as well as repository ones, so a variable of this name set on the
organization disables the gate in every repository that reads it;
setting it at either scope is restricted to repository and
organization admins. Branch previews and staging builds are not
releases and stay warn-only.

### Identity-regex contract

Cosign keyless signatures bind the signing identity to a GitHub
Actions OIDC subject. Consumers verify against one of two pinned
identities — **Production** or **Preview**; **do not mix them**. (This
section previously documented a Staging root and omitted Preview; the
live set is the table below, and it matches the trust roots
`verify-attestations.yml` actually exercises.)

| Trust root | Subject regex | Use for |
|---|---|---|
| **Production** | `^https://github\.com/simple-container-com/api/\.github/workflows/push\.yaml@refs/heads/main$` | `sc.sh` installs; production Docker images (`:latest`, `:YYYY.M.x`, `:aws-latest`, `:aws-YYYY.M.x`); release tarballs (`sc-…-vYYYY.M.x.tar.gz`) |
| **Preview** | `^https://github\.com/simple-container-com/api/\.github/workflows/branch-preview\.yaml@refs/heads/.+$` | Consumers who **knowingly opt in** to per-branch preview builds: `github-actions:<version>-preview.<sha>`, `cloud-helpers:aws-<version>-preview.<sha>`, and preview tarballs |
| OIDC issuer (both) | `https://token.actions.githubusercontent.com` | — |

**Retired 2026-10-20 — do not verify against it:** the former **Staging** root
`…/build-staging.yml@refs/heads/staging`. The `staging` branch had been dead since
2026-04-19 and preview builds cover the same need, so `build-staging.yml` was removed.
Nothing can be signed under that identity again. The `:staging` image tags remain on
Docker Hub frozen at their 2026-04-19 build, still verifiable against the retired
regex — but they will never be refreshed, so treat them as historical artifacts
rather than a channel.

If either workflow file is ever renamed, the regex above is
bumped in the same PR. This file is the canonical reference for
consumer-side verification.

### Verifying images

Always verify by digest, not tag — tags are mutable. SLSA build
provenance is verified via the GitHub-native `gh attestation verify`
because we publish provenance through `actions/attest-build-provenance@v4`
(a Sigstore bundle, not a raw `intoto.jsonl`).

```bash
IMG=docker.io/simplecontainer/github-actions
# Image tags do NOT carry a `v` prefix (only git tags + tarballs do):
#   simplecontainer/github-actions:YYYY.M.x
#   simplecontainer/cloud-helpers:aws-YYYY.M.x
DIGEST=$(crane digest "$IMG:YYYY.M.x")   # pin to the immutable digest
cosign verify "$IMG@$DIGEST" \
  --certificate-identity-regexp '^https://github\.com/simple-container-com/api/\.github/workflows/push\.yaml@refs/heads/main$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
cosign verify-attestation "$IMG@$DIGEST" --type cyclonedx \
  --certificate-identity-regexp '^https://github\.com/simple-container-com/api/\.github/workflows/push\.yaml@refs/heads/main$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify "oci://$IMG@$DIGEST" \
  --repo simple-container-com/api \
  --cert-identity-regex '^https://github\.com/simple-container-com/api/\.github/workflows/push\.yaml@refs/heads/main$' \
  --cert-oidc-issuer https://token.actions.githubusercontent.com
```

### Verifying tarballs

The CDN ships these sidecars next to every tarball:

- `<tarball>.sha256` — SHA-256 checksum
- `<tarball>.cosign-bundle` — cosign keyless bundle (cert + sig + Rekor entry)
- `<tarball>.sigstore.json` — SLSA build provenance (Sigstore bundle from `attest-build-provenance@v4`)

```bash
T="sc-linux-amd64-vYYYY.M.x.tar.gz"
curl -fLO "https://dist.simple-container.com/$T"{,.sha256,.cosign-bundle,.sigstore.json}
sha256sum -c "$T.sha256"
cosign verify-blob --bundle "$T.cosign-bundle" \
  --certificate-identity-regexp '^https://github\.com/simple-container-com/api/\.github/workflows/push\.yaml@refs/heads/main$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$T"
gh attestation verify "$T" --bundle "$T.sigstore.json" \
  --repo simple-container-com/api \
  --cert-identity-regex '^https://github\.com/simple-container-com/api/\.github/workflows/push\.yaml@refs/heads/main$' \
  --cert-oidc-issuer https://token.actions.githubusercontent.com
```

`sc.sh` runs the tarball steps automatically when `cosign` is on
`PATH` (`verify_sc_tarball` fetches the `.cosign-bundle` and aborts
extraction on verification failure). When `cosign` is absent it emits
a loud warning and proceeds with extraction; users that want
end-to-end supply-chain integrity should install cosign before
bootstrapping (https://docs.sigstore.dev/system_config/installation/).
`sc.sh` stops if the installed `cosign` is older than 2.6.5 (2.x) or
3.1.3 (3.x), because those releases may skip the signer identity check
(GHSA-fx35-mq7g-6g98). Use 2.6.6, 3.1.6 or newer for the image
attestation commands as well.
The commands above remain the manual / out-of-band verification path.

### Verifying sc.sh itself

`sc.sh` verifies the tarball it downloads, but a CDN compromise (or
bucket write that bypasses the publish workflow) could swap `sc.sh`
itself for a version whose `verify_sc_tarball` is stripped or
hard-coded to succeed. Consumers running `bash <(curl ... sc.sh)`
would then execute an unverified script, silently regressing the
in-script protection.

The publish workflow therefore signs `sc.sh` itself with the same
cosign keyless scheme used for the tarballs. The bundle ships next to
the script:

- `https://dist.simple-container.com/sc.sh`
- `https://dist.simple-container.com/sc.sh.cosign-bundle`

Identity matches the tarball identity (push.yaml@refs/heads/main), so
the same regex verifies both. Recommended pattern for consumers who
want the script itself verified before execution:

```bash
curl -fsSL https://dist.simple-container.com/sc.sh \
  -o sc.sh
curl -fsSL https://dist.simple-container.com/sc.sh.cosign-bundle \
  -o sc.sh.cosign-bundle
cosign verify-blob \
  --bundle sc.sh.cosign-bundle \
  --certificate-identity-regexp '^https://github\.com/simple-container-com/api/\.github/workflows/push\.yaml@refs/heads/main$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  sc.sh
bash sc.sh
```

Verification is signing-side only: the publish workflow hard-fails the
release if `cosign sign-blob` does not succeed for `sc.sh`, so a new
`sc.sh` is never uploaded without a matching `.cosign-bundle`. We
deliberately do NOT teach `sc.sh` to self-verify before executing —
the script doing so would be the same code an attacker would tamper
with. Verification has to happen out-of-band, in the consumer's
runner, before the script is invoked.

Consumers who cannot install cosign (e.g., minimal CI images) keep
working: the existing piped form (`bash <(curl ... sc.sh)`) still
works and still gives them the Phase 2c in-script tarball
verification. They simply don't gain the additional script-bytes
guarantee that the verify-then-bash pattern above provides.

#### Installing preview / branch-preview builds

Default `sc.sh` accepts only production-signed tarballs (signed by
`push.yaml@refs/heads/main`). Tarballs produced by
`branch-preview.yaml` carry a different OIDC identity (the feature
branch's own workflow run) and are rejected by default — even though
they ship to the same CDN with valid Sigstore bundles. Feature branches
lack `main`'s branch protection (required reviews, signed commits), so
extending trust to *every* branch is materially weaker than the strict
production posture. Preview installs therefore require **explicit pinning
to one named branch** — and, when possible, the exact commit SHA.

Minimum (branch-pinned):

```bash
SIMPLE_CONTAINER_TRUST_PREVIEW_BRANCH=feat/your-feature-branch \
SIMPLE_CONTAINER_VERSION=YYYY.M.D-pre.<sha>-preview.<sha> \
  bash <(curl -Ls https://dist.simple-container.com/sc.sh)
```

Recommended for CI (branch + commit SHA pin):

```bash
SIMPLE_CONTAINER_TRUST_PREVIEW_BRANCH=feat/your-feature-branch \
SIMPLE_CONTAINER_TRUST_PREVIEW_SHA=4cc1a03ca5c259a428e07d4f0bb8eb9120a6e2b7 \
SIMPLE_CONTAINER_VERSION=YYYY.M.D-pre.<sha>-preview.<sha> \
  bash <(curl -Ls https://dist.simple-container.com/sc.sh)
```

When `_BRANCH` is set, `verify_sc_tarball` widens the accepted identity
regex to also include `branch-preview.yaml@refs/heads/<that exact branch>`.
When `_SHA` is also set, `cosign verify-blob` is given
`--certificate-github-workflow-sha <sha>`, which the Sigstore certificate's
GitHub OIDC claim must match exactly — pinning the verification to a
specific commit rather than the mutable branch head.

Security properties preserved across both modes:

- Signature, Rekor log entry, OIDC issuer, and SHA-256 sidecar are all
  still verified end-to-end. The opt-in only changes which signer-workflow
  identities the regex permits.
- Branch name is validated against `^[A-Za-z0-9._/-]+$` and `..` /
  leading-slash / trailing-slash / `.lock`-suffix rejections before being
  interpolated into the regex. The `.` regex metachar is escaped to prevent
  e.g. `feat.foo` shadowing `feat/foo`.
- Production users default to strict. The previous `SIMPLE_CONTAINER_ALLOW_PREVIEW=1`
  shape (any branch) is intentionally **not** supported and fails loudly with
  a pointer to `_BRANCH`. There is no "trust all preview" mode.
- A loud stderr warning is printed on every invocation when preview mode is
  active so a forgotten `export` in shell config is visible, not silent.

The manual `cosign verify-blob` equivalent for preview tarballs (branch + SHA pin):

```bash
cosign verify-blob --bundle "$T.cosign-bundle" \
  --certificate-identity-regexp "^https://github\.com/simple-container-com/api/\.github/workflows/(push\.yaml@refs/heads/main|branch-preview\.yaml@refs/heads/$BRANCH)$" \
  --certificate-github-workflow-sha "$SHA" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$T"
```

### Composite-action consumers — pin to a release, or SHA-pin the image

`simple-container-com/api/.github/actions/{deploy-client-stack,
provision-parent-stack,destroy,cancel-stack}` are docker-action
wrappers. On `main` they pull `simplecontainer/github-actions:latest`
by **tag** at consume-time (the tag was `:staging` until #284). Tags
are mutable; the underlying image is signed but the GitHub Actions
runtime does not verify the signature before launching the container.

**Release tags and `release/<version>` branches carry the digest.**
The release pipeline rewrites these four `action.yml` files to
`simplecontainer/github-actions@sha256:<digest>` — the digest built
and signed by that release — commits the result on
`release/<version>`, and puts the release tag on that commit. So a
consumer who pins the action repository to a release tag gets an
immutable image with it:

```yaml
- uses: simple-container-com/api/.github/actions/deploy-client-stack@2027.1.2
```

The digest closes the image half, and only that half. A git tag is
itself mutable: anyone with push access can move `2027.1.2` onto a
different commit, and the action definition fetched at that tag — digest
line and all — moves with it. Two things address the remaining half. A
tag ruleset on the release tags that forbids updates and deletions is
the general fix, and it is an administrator setting rather than
something this pipeline can assert. For a consumer who wants the
strongest reference available today, pin the release commit itself:

```yaml
- uses: simple-container-com/api/.github/actions/deploy-client-stack@<release-commit-sha>
```

That SHA names the commit the release pipeline wrote on
`release/<version>`, which is deliberately not an ancestor of `main`;
the build provenance records the `main` commit it was built from.

**Consumers on `@main`, or on a branch, still float.** `main`'s tree
keeps the mutable tag, and note that `:latest` does not mean "built
from `main`": the promotion moves it to the newest *release* image,
so a `@main` consumer runs `main`'s action definition against the
previous release's image. Production pipelines should either move to
a release tag as above, or pin both ends by hand (see
`simple-container-com/actions` for the maintained variant of these
wrappers):

1. Pin the action ref by SHA, not `@main`.
2. Vendor the action.yml locally and replace
   `image: 'docker://simplecontainer/github-actions:latest'` with
   `image: 'docker://simplecontainer/github-actions@sha256:<digest>'`
   for the digest you have verified out-of-band with `cosign verify`.
3. Re-bump the digest on a documented cadence (we publish the
   current production digest in every release-notes entry).

A native `cosign verify` step inside the wrapper action is on the
roadmap; until then, **a release tag or a pinned digest is the only
consumer-side mitigation for the mutable-tag pull path**.

### Residual risk: CDN rollback

A network attacker who can rewrite responses from
`dist.simple-container.com` can serve an older, validly-signed,
still-vulnerable tarball when the consumer fetches the unversioned
`sc-os-arch.tar.gz` pointer. The signature still verifies (the older
build was legitimately signed at release time) but the binary is
known-vulnerable.

Mitigation in this phase: `sc.sh` (Phase-2 PR 2c) defaults to
fetching the **latest version** from a signed `version` manifest,
not the unversioned tarball. Consumers who set
`SIMPLE_CONTAINER_VERSION=YYYY.M.x` (bare; `sc.sh` adds the `v`
prefix itself when constructing the download URL) get the explicit
version they asked for; consumers who do not set it get the version
the manifest declares current.

This residual risk is closed by TUF/RSTUF in Phase 6.

[push]: ../.github/workflows/push.yaml
[install-sc]: https://github.com/simple-container-com/actions/tree/main/install-sc
[gsa]: https://github.com/simple-container-com/api/security/advisories/new
