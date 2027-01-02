// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"

	"github.com/simple-container-com/api/pkg/api/logger/color"
)

// The set of safe-to-replace types lives in `pkg/api` (see
// safe_to_replace.go) so both `pkg/stackread` and this package can
// consume it without an import cycle: stackread merges each plugin's
// `scpluginv1.SchemaResponse.safe_to_replace_types` advertisement
// there via `api.RegisterSafeToReplaceType`. The distinction stays
// STATEFUL vs STATELESS: stateful resources (MongoCluster, Atlas
// Project, DNS Record, databases, buckets) MUST NOT be replaced;
// stateless/immutable-revision resources (ECS task definition, …)
// are additive replaces. See
// forge/docs/roadmap/items/sc-safe-to-replace-via-plugin-schema.md.

// remoteCommandType is pulumi-command's SSH command resource — the
// thing every vm / k3s provision is built out of.
const remoteCommandType = "command:remote:Command"

// localCommandType is the same provider's deploy-runner command: a shell
// execution on the machine running `sc`, not on a managed host. SC builds
// them for docker build/push, image scanning, registry login and the vm
// ingress image ship; a plugin builds them for things like
// `aws s3 sync <dir> s3://<bucket>` on a static-website path.
const localCommandType = "command:local:Command"

// commandDeleteInput is the pulumi-command input holding the script
// run when the resource goes away. Its presence is the ONLY thing
// that makes replacing a remote command destructive.
const commandDeleteInput = "delete"

// isStatelessCommand reports whether this step is of a pulumi-command
// resource — local or remote — that will destroy nothing.
//
// Why this is not a `safeToReplaceTypes` entry. That allowlist is
// per-TYPE, and neither command type is uniformly safe: a
// command carrying a `delete` script runs that script against a live
// machine when it is replaced (pulumi-command replaces as
// create-then-delete), which is a real teardown and exactly what the
// guard is for. SC's k3s uninstall
// (pkg/clouds/pulumi/k3s/cluster.go's uninstallOnDestroy) and the vm
// ingress teardown (pkg/clouds/pulumi/vm/caddy.go) are both that
// shape. So the question is per-RESOURCE, not per-type, and the
// answer is in the inputs.
//
// Why the exemption is needed at all. SC nonces its commands: every
// install / readiness / read command gets the run timestamp in its
// `triggers` via pulumiVm.TriggersForGuardedChange or
// TriggersForRead, deliberately, so a host whose k3s was stopped out
// of band is repaired rather than reported as "no changes" (the
// scripts are idempotent and carry their own args-marker guard —
// k3s's installer answers an unchanged config with "already running
// as k3s with the requested configuration"). A replace on every run
// is therefore the NORMAL shape of a vm or k3s provision, not a rare
// event to wave through. Live-caught 2026-11-08 on a 3-node k3s
// stand: the second `sc provision` refused outright, naming nine
// resources — six k3s commands and three per-host readiness gates —
// every one of them a nonce-only trigger diff with `keys=[]`, so the
// guard's own explanation ("a changed REPLACE-forcing input") did not
// even apply. Nothing in the fleet could re-provision a vm stack.
//
// The failure direction when inputs cannot be read. Engine step
// events populate Inputs, but if that ever stops being true (or a
// delete script arrives as a secret placeholder rather than a
// string) a remote command becomes exempt rather than guarded. That
// is the chosen direction: a remote command holds no cloud object at
// the other end of its id — the id is a random suffix on the
// resource name — so the guard was never protecting state here, only
// the delete script. A non-string value is treated as present
// precisely because it is not provably empty.
// Why BOTH command types, added 2026-11-09. `command:local:Command`
// has the identical `delete` input (pulumi-command sdk v1.2.1,
// local/command.go:477) and the identical replace semantics, so every
// sentence above applies to it unchanged — but it was not covered, so
// a local command was guarded whether or not it could destroy
// anything. That blocked a landing deploy whose plugin re-runs an
// `aws s3 sync` (idempotent, no delete script) when its credentials
// change.
//
// The tempting fix was to put `command:local:Command` on the
// safe-to-replace allowlist. That is wrong for exactly the reason
// this function exists: SC itself builds local commands for docker
// build/push, scan barriers, registry login and the vm ingress ship,
// and a type-level entry would wave through a local command that DOES
// carry a delete script. The question stays per-RESOURCE.
func isStatelessCommand(meta apitype.StepEventMetadata) bool {
	if meta.Type != remoteCommandType && meta.Type != localCommandType {
		return false
	}
	// Both sides matter: the old state is what gets deleted, and the new
	// state is what a subsequent destroy would run. (For a local command
	// "deleted" means the script runs on the deploy runner rather than
	// over SSH — the blast radius differs, the reasoning does not.)
	return !hasCommandDelete(meta.Old) && !hasCommandDelete(meta.New)
}

// hasCommandDelete reports whether a step's resource state declares a
// non-empty `delete` script.
func hasCommandDelete(state *apitype.StepEventStateMetadata) bool {
	if state == nil {
		return false
	}
	value, ok := state.Inputs[commandDeleteInput]
	if !ok {
		return false
	}
	script, ok := value.(string)
	if !ok {
		return true
	}
	return strings.TrimSpace(script) != ""
}

// providerRefKey is the replace-forcing "key" the engine names when what
// changed is not a property of the resource at all but which provider
// instance serves it.
const providerRefKey = "provider"

// pulumiUnknownValue is the engine's placeholder for a value it cannot
// compute during a preview, mirroring
// `pulumi/sdk/go/common/resource/plugin.UnknownStringValue`. Hardcoded
// rather than imported: that package pulls the whole plugin host into a
// file that otherwise needs only apitype, and the constant is part of
// Pulumi's wire format — it has not changed since the sentinel was
// introduced and cannot, since every provider SDK in every language
// hardcodes it too. The test pins it against the SDK's own copy.
const pulumiUnknownValue = "04da6b54-80e4-46f7-96ec-b56ff0331ba9"

// isUnknownProviderIDOnly reports whether this replace exists only
// because the engine does not yet know its provider's ID — a preview
// artifact, not a decision.
//
// The shape, measured on the 3-VPS fleet stand (2026-11-09) rather than
// inferred. A provider reference is `<urn>::<id>`, and for all seven
// Kubernetes resources the guard refused:
//
//	keys    = [provider]
//	oldProv = urn:…:providers:kubernetes::smoke-caddy--staging-caddy-kubeprovider::d85914e8-7282-41fc-82a9-ae3d49f014a6
//	newProv = urn:…:providers:kubernetes::smoke-caddy--staging-caddy-kubeprovider::04da6b54-80e4-46f7-96ec-b56ff0331ba9
//
// Identical URN; the new ID is the unknown sentinel. Nothing is being
// re-pointed at a different provider — the engine simply cannot name the
// ID of a provider that is itself in the plan, so it conservatively
// reports every dependent as a replace. The apply then computes the real
// diff and does not replace them: in the same stand's successful run the
// provider's own step was `refresh` then **`update`**, while its preview
// had planned create-replacement / replace / delete-replaced.
//
// Why a type allowlist is the wrong fix here, and why this had to be its
// own predicate. The seven resources were a Namespace, a Deployment, a
// Service, a ServiceAccount, a PodDisruptionBudget, a ClusterRole and a
// ClusterRoleBinding. Several of those replace genuinely destructively —
// a Service loses its ClusterIP and, where the cluster has one, its
// load-balancer address; a Namespace cascades to everything inside it.
// Exempting them by TYPE to get a provision through would blind the
// guard to exactly the faults it was written for. The honest exemption
// is not about what the resources are, it is about the fact that no
// input of theirs changed.
//
// Why this is not rare. SC nonces every read command on purpose (see
// pulumiVm.TriggersForRead), so a k3s stack's kubeconfig read is
// replaced on every provision; any provider configured from its stdout
// therefore has an unknown credential at preview, and every resource
// under that provider shows up here. Without this predicate the second
// and every subsequent `sc provision` of a k3s + Caddy stack is refused,
// naming resources the apply would only update.
//
// Both halves of the condition are load-bearing. A differing URN is a
// genuine re-pointing — a resource moved to another cluster's provider —
// and stays guarded. A known-but-different ID is a provider that really
// was replaced, and stays guarded. Only "same provider, ID not yet
// computed" is waved through, and only when `provider` is the sole
// replace-forcing key: a step that also changed a real input is still
// that input's replace.
func isUnknownProviderIDOnly(meta apitype.StepEventMetadata) bool {
	if len(meta.Keys) != 1 || meta.Keys[0] != providerRefKey {
		return false
	}
	if meta.Old == nil || meta.New == nil {
		return false
	}
	oldURN, oldID, ok := splitProviderRef(meta.Old.Provider)
	if !ok {
		return false
	}
	newURN, newID, ok := splitProviderRef(meta.New.Provider)
	if !ok {
		return false
	}
	// oldID != "" keeps this from exempting a step whose old provider was
	// itself never created; that is a different situation and the Old.ID
	// check in isDestructiveReplace already covers the resource, but the
	// provider reference deserves the same scepticism.
	return oldURN == newURN && oldID != "" && newID == pulumiUnknownValue
}

// splitProviderRef splits a Pulumi provider reference `<urn>::<id>` into
// its two halves. The URN itself contains `::` as a field separator, so
// the split is on the LAST occurrence — splitting on the first would
// return a fragment of the URN as the id and make the comparison above
// accidentally true for unrelated providers.
func splitProviderRef(ref string) (urn, id string, ok bool) {
	idx := strings.LastIndex(ref, "::")
	if idx < 0 {
		return "", "", false
	}
	return ref[:idx], ref[idx+2:], true
}

// envAllowDestructiveReplace is the operator-level escape hatch for
// S4 of `cloudflare-plugin-wrong-zone`. Setting it to a truthy value
// (`1` / `true` / `yes`, case-insensitive) in the deploy environment
// lets a preview with input-driven destructive replaces proceed.
//
// The name is explicit on purpose: a `SC_` prefix keeps it in the
// same namespace as every other SC runtime switch (and makes it grep-
// able), and `DESTRUCTIVE_REPLACE` is the phrase the error message
// below names — an operator who sees the message and searches the
// repo lands here. Keep this name stable across releases; renaming
// silently disables every operator's current workaround.
const envAllowDestructiveReplace = "SC_ALLOW_DESTRUCTIVE_REPLACE"

// destructiveReplacesAllowed is the single parse site for
// envAllowDestructiveReplace so a truthy-value typo (e.g. `TRUE` vs
// `true`) does not silently fall through to "blocked". Mirrors Go's
// strconv.ParseBool allow-list.
func destructiveReplacesAllowed() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envAllowDestructiveReplace))) {
	case "1", "t", "true", "y", "yes", "on":
		return true
	}
	return false
}

// destructiveCause distinguishes the two shapes the guard catches.
//
// It exists because the operator-facing advice is completely different
// and conflating them produced a message that was simply false for one
// of them: a replace is "an input you changed forces a new object at
// the same URN", while a rename-driven delete has no changed input and
// no replace at all — the resource's NAME moved, so the engine is
// dropping the old object and building an unrelated new one.
type destructiveCause int

const (
	// causeInputReplace is the original shape: OpReplace on a resource
	// that exists in the world. Zero value on purpose — every existing
	// construction site keeps meaning what it meant.
	causeInputReplace destructiveCause = iota
	// causeRename is a standalone OpDelete of a live resource in a plan
	// that also creates the same type under a different name. See
	// renameDrivenDeletes.
	causeRename
	// causeVersionBump is a rename whose two names are identical except
	// for one number that went up. It is reported to the operator but
	// does NOT fail the preview — see isVersionBumpRename.
	causeVersionBump
)

// destructiveReplaceError is the sentinel preview returns when it
// detected one or more steps that would destroy a live resource. It
// carries the full list so the caller (and the error message the
// operator sees) can name every URN and why each one is flagged, not
// just the first one.
type destructiveReplaceError struct {
	Replaces []destructiveReplace
}

// Error renders an operator-facing multi-line message. Format is
// stable so an operator who grep-matches on the message's prefix
// (e.g. "input-driven destructive replace") in a CI log parser does
// not break across releases.
func (e *destructiveReplaceError) Error() string {
	// Sort by URN so the message is deterministic — map iteration or
	// event-arrival order would otherwise make the same deploy log
	// different across runs for diffing.
	all := append([]destructiveReplace(nil), e.Replaces...)
	sort.Slice(all, func(i, j int) bool { return all[i].URN < all[j].URN })

	var replaces, renames []destructiveReplace
	for _, r := range all {
		// Anything that is not an input-driven replace is a rename of some
		// kind, and renames have their own section. A version bump should
		// have been filtered out before it ever reached the error (see
		// destructiveReplaceError), but if it does arrive — the escape hatch
		// path, a future caller — it must not be described as an input the
		// operator changed.
		if r.Cause != causeInputReplace {
			renames = append(renames, r)
			continue
		}
		replaces = append(replaces, r)
	}

	var b strings.Builder
	if len(replaces) > 0 {
		e.writeReplaces(&b, replaces)
	}
	if len(renames) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		e.writeRenames(&b, renames)
	}
	return strings.TrimRight(b.String(), "\n")
}

// writeReplaces renders the input-driven-replace section. Its first
// line is the part CI log parsers match on; keep the prefix stable.
func (e *destructiveReplaceError) writeReplaces(b *strings.Builder, replaces []destructiveReplace) {
	fmt.Fprintf(b,
		"input-driven destructive replace: preview would destroy %d live resource(s) by re-pointing them at new objects. "+
			"This is the no-destroy invariant failing — a changed REPLACE-forcing input (zone id, region, immutable name, …) "+
			"would drop the existing resource and create a new one at the same URN but pointing elsewhere.\n",
		len(replaces))
	// The message used to stop at "if the replace is intentional, set the
	// variable". An operator reading that has no way to tell a genuine catch
	// from a resource type whose replace never loses anything, so the honest
	// answer in both cases was to set the variable — which is how an escape
	// hatch stops being read. Give them the question to ask instead, and the
	// file where a false positive gets fixed for everyone.
	fmt.Fprintf(b,
		"For each resource below, ask what the replace actually loses. If the answer is nothing — the whole "+
			"content comes from your config on every apply, or the provider keeps the old revision — then the "+
			"TYPE belongs on the allowlist in pkg/api/safe_to_replace.go (or its plugin's "+
			"`safe_to_replace_types`), and fixing it there fixes it for every stack. If the answer is data you "+
			"cannot regenerate, this is the catch the guard exists for: do not proceed. %s=1 is for a replace "+
			"you have reviewed and genuinely intend, one deploy at a time.\n",
		envAllowDestructiveReplace)
	for _, r := range replaces {
		// An empty key list used to render as `keys=[]`, which reads as
		// "no inputs changed" directly under a sentence blaming a changed
		// input — and that combination cost an hour on 2026-11-08. The
		// engine leaves Keys (and DetailedDiff) empty for a provider that
		// forces replacement without naming a property, pulumi-command's
		// `triggers` among them, so say that instead of printing a hole.
		// The message PREFIX above is the stable part for CI grepping; this
		// line is diagnostics.
		if len(r.Keys) == 0 {
			fmt.Fprintf(b, "  - %s (%s): the provider named no replace-forcing key — check the resource's `triggers`\n", r.URN, r.Type)
			continue
		}
		fmt.Fprintf(b, "  - %s (%s): keys=[%s]\n", r.URN, r.Type, strings.Join(r.Keys, ", "))
	}
}

// writeRenames renders the rename-driven-delete section. Its first
// line carries its OWN stable prefix rather than reusing the replace
// one: there is no input and no replace here, so an operator (or a log
// parser) matching "input-driven destructive replace" would be reading
// a false statement. This condition is new, so no existing parser
// matches it today and nothing breaks by giving it a distinct prefix.
func (e *destructiveReplaceError) writeRenames(b *strings.Builder, renames []destructiveReplace) {
	fmt.Fprintf(b,
		"destructive delete by rename: preview would DELETE %d live resource(s) while creating a "+
			"differently-named resource of the same type. Pulumi matches resources by NAME, so this is not a "+
			"replace the engine can reconcile: a name built from a config value that changed (a domain, a "+
			"bucket, a stack name) produces an independent create plus an independent delete, and the delete "+
			"destroys the live object.\n",
		len(renames))
	// The single most useful instruction, because the usual cause is not a
	// deliberate rename at all. Live-caught 2026-11-09 on api's own release
	// deploy: `dist.simple-container.com-record` was planned for deletion
	// alongside the creation of `-record`, because the domain reached the
	// registrar empty. The new name is where that shows.
	fmt.Fprintf(b,
		"Read the NEW name first. An empty or truncated segment in it (`-record`, `--bucket`, a name that is "+
			"just a suffix) means a config value arrived empty and the live resource is about to be deleted "+
			"for nothing — fix the value, do not proceed. If you did intend the rename, the resource will be "+
			"re-created from config under the new name and %s=1 lets this deploy through; if the resource "+
			"holds data you cannot regenerate, move it deliberately instead.\n",
		envAllowDestructiveReplace)
	for _, r := range renames {
		fmt.Fprintf(b, "  - %s (%s): would be DELETED; the plan creates %s instead\n", r.URN, r.Type, r.NewURN)
	}
}

// destructiveReplaceErrorFrom returns a non-nil sentinel when the
// tracker caught any replaces AND the operator did not opt in. Keeps
// the preview call sites one-liner-free.
func destructiveReplaceErrorFrom(replaces []destructiveReplace) error {
	if len(replaces) == 0 {
		return nil
	}
	if destructiveReplacesAllowed() {
		return nil
	}
	return &destructiveReplaceError{Replaces: replaces}
}

// digitRunRe matches one run of decimal digits. Used to compare two
// resource names digit-run by digit-run.
var digitRunRe = regexp.MustCompile(`[0-9]+`)

// versionBumpSentinel stands in for a digit run while the two names'
// non-numeric skeletons are compared. One sentinel per run regardless of
// the run's length, so `key-v9` and `key-v10` compare as the same shape.
const versionBumpSentinel = "\x00"

// firstVersionBumpSuffix is the only suffix an UNVERSIONED name may gain
// and still be read as a bump: an unsuffixed name is v1 by convention, so
// its first rotation is `-v2`. `-v3` appearing on an unsuffixed name is
// not a first bump — something else renamed the resource — and stays
// guarded.
const firstVersionBumpSuffix = "-v2"

// versionSuffixRe matches a trailing `-vN`, the suffix the first-bump rule
// requires the OLD name not to have. An already-versioned name is handled
// by the digit-run path instead (`-v2` to `-v3`).
var versionSuffixRe = regexp.MustCompile(`-v[0-9]+$`)

// versionTailRe matches a name that ENDS in digits, with or without the
// `v` marker: `…-key-v2` and `…-key-2` both count, because several plugins
// name their versioned resources the bare way. A digit anywhere else in
// the name is part of an identifier — see the bumpedAt check in
// isVersionBumpRename for why that distinction is load-bearing.
var versionTailRe = regexp.MustCompile(`[0-9]$`)

// isVersionBumpRename reports whether a rename is a credential rotation
// done by versioning the resource's name — `…::ci-key-v1` becoming
// `…::ci-key-v2`, or an unsuffixed `…::ci-key` gaining `-v2`.
//
// Why this is exempt from the guard. A credential whose resource name carries its version is rotated by
// typing the next number, and Pulumi matches by name, so the plan is an
// independent create of v2 plus an independent delete of v1 — exactly the
// rename shape the guard refuses. In practice that meant every key
// rotation needed SC_ALLOW_DESTRUCTIVE_REPLACE=1, which switches the guard
// off for the WHOLE deploy: to rotate one key the operator had to stop
// checking every other resource in the stack, on the deploy where checking
// mattered most. An escape hatch that has to be used routinely is not an
// escape hatch.
//
// Why the shape is safe to read as deliberate. The accidental rename this
// guard was written for is a name segment that arrived EMPTY — api's own
// `dist.simple-container.com-record` became `-record` because the domain
// reached the registrar empty (2026-11-09). A missing value renders as
// nothing, never as "the same name with 2 where 1 was": a number only goes
// up because somebody typed it. Both halves are load-bearing, so a
// DECREASE stays guarded (that is a rollback to a name that may still hold
// the old object) and so does a change in any other part of the name.
//
// Why the TYPE is checked as well as the name. The name's shape alone
// cannot tell a rotated key from `data-bucket-1` becoming
// `data-bucket-2`, where the delete takes the data with it. Reporting
// that on the console and proceeding was the first answer, and it is not
// good enough: CI logs are read after the delete, not before it. So the
// exemption now needs BOTH a bumped name and a type whose object the
// PROVIDER re-issues on create — see isRecreatableCredentialType. A type
// that merely HOLDS a credential somebody else supplied is not that, so a
// Secrets Manager secret stays refused. Everything
// else keeps the refusal it had, which means a plugin type this rule has
// never heard of fails closed: the operator is asked to confirm, rather
// than told afterwards.
func isVersionBumpRename(resourceType, oldURN, newURN string) bool {
	if oldURN == newURN {
		return false
	}
	// Check the type first: it is the cheap half, and on a type that is not
	// safe to recreate the name's shape is not worth reading.
	if !isRecreatableCredentialType(resourceType) {
		return false
	}
	// The first bump: an unsuffixed name counts as v1, so `…-access-key`
	// gaining exactly `-v2` is a rotation. The digit-run comparison below
	// cannot see this — the two names have a different number of digit runs
	// — which is precisely the case that reached a real preview.
	if isFirstVersionBump(oldURN, newURN) {
		return true
	}
	oldRuns := digitRunRe.FindAllString(oldURN, -1)
	newRuns := digitRunRe.FindAllString(newURN, -1)
	if len(oldRuns) == 0 || len(oldRuns) != len(newRuns) {
		return false
	}
	if digitRunRe.ReplaceAllLiteralString(oldURN, versionBumpSentinel) !=
		digitRunRe.ReplaceAllLiteralString(newURN, versionBumpSentinel) {
		return false
	}
	bumped := 0
	bumpedAt := -1
	for i := range oldRuns {
		if oldRuns[i] == newRuns[i] {
			continue
		}
		// A run too long for an int is not a version; ParseInt failing keeps
		// the resource guarded rather than exempting it on a parse we could
		// not make.
		oldNum, oldErr := strconv.ParseInt(oldRuns[i], 10, 64)
		newNum, newErr := strconv.ParseInt(newRuns[i], 10, 64)
		if oldErr != nil || newErr != nil || newNum <= oldNum {
			return false
		}
		bumped++
		bumpedAt = i
	}
	// Exactly one number moved. Two or more is a different name that happens
	// to contain numbers, not a version bump.
	if bumped != 1 {
		return false
	}
	// And it moved in the VERSION position: the last digit run, at the very
	// end of the resource's own name. A digit anywhere else is part of an
	// identifier, not a version — `app1-access-key` → `app2-access-key` is
	// two different applications' keys, and exempting it would delete app1's
	// live credential on the way to creating app2's. The trailing run is the
	// last run of the whole URN precisely because the name ends in it.
	if bumpedAt != len(oldRuns)-1 || !versionTailRe.MatchString(resourceNameFromURN(newURN)) {
		return false
	}
	return true
}

// resourceNameFromURN returns the resource's own name — the last `::`
// segment. Everything before it is the stack, project and type, which may
// carry digits of their own that have nothing to do with a version.
func resourceNameFromURN(urn string) string {
	if i := strings.LastIndex(urn, "::"); i >= 0 {
		return urn[i+len("::"):]
	}
	return urn
}

// isFirstVersionBump reports whether newURN is oldURN with exactly `-v2`
// appended — the first rotation of a name that carries no version yet.
//
// This is the shape every credential starts in: a resource is named
// `<stack>-<role>-access-key` with no suffix, and the rotation that
// follows names it `…-access-key-v2`. The digit-run comparison cannot
// read it (the two names hold a different number of digit runs), so
// without this the FIRST rotation of every key in the estate is refused
// while every later one goes through — which is backwards, because the
// first one is the common case.
//
// It is deliberately exact rather than general: the remainder after the
// suffix must equal the old name byte for byte, so a name that already
// contains a version elsewhere (`example-v2-logos--prod-…-access-key`)
// is fine, while any other added number, `-v3` included, stays refused.
// An old name that already ends in `-vN` is not a first bump and is left
// to the digit-run path.
func isFirstVersionBump(oldURN, newURN string) bool {
	if versionSuffixRe.MatchString(oldURN) {
		return false
	}
	return strings.TrimSuffix(newURN, firstVersionBumpSuffix) == oldURN &&
		strings.HasSuffix(newURN, firstVersionBumpSuffix)
}

// credentialTypeSuffixes are the Pulumi type names whose object the
// PROVIDER generates on create, so losing the old one loses a credential
// that had to be re-issued anyway — the thing a rotation is doing on
// purpose.
//
// "Provider generates it" is the whole test for being on this list. A
// type whose value the operator supplies is NOT on it, however much its
// noun sounds like a credential: recreating one of those does not
// re-issue anything, it just drops whatever was put there by hand.
//
// That is why `Secret` and `Credential` are absent. A cloud Secrets
// Manager secret (`aws:secretsmanager/secret:Secret`,
// `gcp:secretmanager/secret:Secret`, `azure:keyvault/secret:Secret`,
// `kubernetes:core/v1:Secret`) is a CONTAINER whose value arrives from
// config or from an operator's hand; deleting one destroys the only copy
// of something nothing will regenerate, which is the opposite of a
// rotation. Those keep the refusal and the operator is asked. The absence
// is pinned by TestIsRecreatableCredentialType — it is a decision, not an
// oversight, so do not "complete" the list.
//
// The check is on the LAST segment of the type (`aws:iam/accessKey:AccessKey`
// → `AccessKey`) because that segment is the provider's own noun for what
// the resource is, and it is the only part stable enough to read: the
// module path differs per provider.
var credentialTypeSuffixes = []string{
	"AccessKey", "ApiKey", "Key", "Password", "Token",
}

// typeExclusionSubstrings are matched against the WHOLE type, lowercased,
// and veto the exemption regardless of the noun.
//
// `kms` is the one case where the noun lies outright: `aws:kms/key:Key`
// ends in `Key` and reads as a credential, but deleting a KMS key destroys
// every ciphertext encrypted under it — including, for an SC stack, the
// secrets provider's own key. `keyvault` and `vault` are the same class in
// another provider's spelling: `azure:keyvault/key:Key` is crypto material
// under which other things are encrypted, not a re-issuable credential.
//
// Matching the whole type rather than listing one provider's spelling is
// what makes `gcp:kms/cryptoKey:CryptoKey` fall out for free instead of
// being the next thing through the gap.
var typeExclusionSubstrings = []string{"kms", "keyvault", "vault"}

// isRecreatableCredentialType reports whether a type may take the
// version-bump exemption at all.
//
// It answers "does the PROVIDER re-issue this object when it creates
// it?". An access key, an API key, a password, a token: yes — the new one
// is the point of the rotation. A bucket, a database, an IAM user, a
// Secrets Manager secret: no, and those keep the refusal, so
// `data-bucket-1` → `data-bucket-2` still stops the preview.
//
// The exclusions are in typeExclusionSubstrings and the absences from
// credentialTypeSuffixes; both comments say why each one is there.
//
// A type this list has never seen is NOT exempt. That is the direction to
// be wrong in: an unknown plugin type gets today's refusal and the
// operator confirms it, instead of a delete that is reported after the
// fact.
//
// This is NOT api.IsSafeToReplace and must not be folded into it. That
// list says a type's replace destroys nothing, so the guard ignores it
// entirely; this one says a rename of a credential is worth reporting
// rather than refusing, which is a downgrade from fatal to warned and
// nothing more. A type may be on this list and still have every replace
// of it refused.
func isRecreatableCredentialType(resourceType string) bool {
	if resourceType == "" {
		return false
	}
	// Pulumi qualifies a child's type with its parents (`parent$child`); the
	// resource's own type is the last link.
	if i := strings.LastIndex(resourceType, "$"); i >= 0 {
		resourceType = resourceType[i+1:]
	}
	lowered := strings.ToLower(resourceType)
	for _, excluded := range typeExclusionSubstrings {
		if strings.Contains(lowered, excluded) {
			return false
		}
	}
	name := resourceType[strings.LastIndex(resourceType, ":")+1:]
	for _, suffix := range credentialTypeSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// splitVersionBumps separates the version-bump renames, which are
// reported, from everything else, which fails the preview.
func splitVersionBumps(all []destructiveReplace) (bumps, fatal []destructiveReplace) {
	for _, r := range all {
		if r.Cause == causeVersionBump {
			bumps = append(bumps, r)
			continue
		}
		fatal = append(fatal, r)
	}
	return bumps, fatal
}

// warnVersionBumpRenames tells the operator which live resources a version
// bump is about to delete. The deploy proceeds — that is the point of the
// exemption — but it proceeds out loud, because "the credential is re-issued
// on create" is only true of the resource: whatever CONSUMES the old
// credential is outside this plan and nothing here updates it.
func (p *pulumi) warnVersionBumpRenames(ctx context.Context, bumps []destructiveReplace) {
	for _, bump := range bumps {
		p.logger.Warn(ctx, "%s", color.YellowFmt(
			"version bump: %s (%s) will be DELETED and %s created in its place. "+
				"The names differ only by a version number that was added or raised, and the type is one whose "+
				"object is re-issued when it is created, so this is taken as a deliberate rotation and %s is not "+
				"required. Whatever still holds the OLD credential — a CI variable, a running task's environment, "+
				"a third party you gave it to — has to be moved to the new one. If the provider caps how many of "+
				"these can exist at once (an IAM user allows two access keys), the create half fails and the "+
				"deploy stops with the old one still live.",
			bump.URN, bump.Type, bump.NewURN, envAllowDestructiveReplace))
	}
}

// destructiveReplaceError drains the trackers, reports the version bumps
// and returns the sentinel for whatever is left. Every preview /
// provision / deploy call site goes through here, so the exemption and
// its warning cannot be wired into one path and forgotten in another.
func (p *pulumi) destructiveReplaceError(ctx context.Context) error {
	bumps, fatal := splitVersionBumps(p.drainDestructiveReplaces())
	p.warnVersionBumpRenames(ctx, bumps)
	return destructiveReplaceErrorFrom(fatal)
}

// helmChartChildMarker is the URN fragment of a resource a helm v4 Chart
// component created: `...:helm.sh/v4:Chart$kubernetes:core/v1:Service::name`.
const helmChartChildMarker = "kubernetes:helm.sh/v4:Chart$"

// recordUnresolvedStep counts the preview steps whose replace/delete verdict is
// an artifact of values the engine cannot compute before apply.
//
// Pulumi's preview summary counts them as real — "9 update, 11 delete, 37
// replace" for a plan whose apply is "update 9, replace 5" — and an operator
// reading it cannot tell noise from a genuine replace. The summary stays
// untouched; these counts ride alongside it in PreviewResult.Unresolved.
//
//   - A replace forced only by a provider whose ID is not yet known (see
//     isUnknownProviderIDOnly): the apply computes the real diff and does not
//     replace these.
//   - A delete of a helm chart's child, when the plan also holds such a replace.
//     The chart's provider is unknown, so the chart cannot be rendered at preview
//     and its children look removed; the apply renders it and updates them.
//     Without the unknown provider a chart child delete is a real removal, which
//     is why it is counted only alongside that evidence.
func (p *pulumi) recordUnresolvedStep(pre *apitype.ResourcePreEvent) {
	if pre == nil {
		return
	}
	meta := pre.Metadata
	switch meta.Op {
	case apitype.OpReplace:
		if meta.Old != nil && meta.Old.ID != "" && isUnknownProviderIDOnly(meta) {
			p.previewUnknownReplaces++
		}
	case apitype.OpDelete:
		if meta.Old != nil && meta.Old.ID != "" && strings.Contains(meta.URN, helmChartChildMarker) {
			p.previewChartChildDeletes++
		}
	}
}

// drainUnresolvedPreviewOps returns the counts recordUnresolvedStep gathered, keyed
// by the same operation names as PreviewResult.Operations, and clears them. Nil
// when nothing was unresolved.
func (p *pulumi) drainUnresolvedPreviewOps() map[string]int {
	replaces, deletes := p.previewUnknownReplaces, p.previewChartChildDeletes
	p.previewUnknownReplaces, p.previewChartChildDeletes = 0, 0
	out := map[string]int{}
	if replaces > 0 {
		out[string(apitype.OpReplace)] = replaces
	}
	if replaces > 0 && deletes > 0 {
		out[string(apitype.OpDelete)] = deletes
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
