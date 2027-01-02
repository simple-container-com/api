// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package pulumi

import (
	"context"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"

	"github.com/simple-container-com/api/pkg/api/logger"
)

// accessKeyType is the shape this was written for: an IAM access key
// whose Pulumi name carries the version the operator bumps to rotate it.
const accessKeyType = "aws:iam/accessKey:AccessKey"

func accessKeyURN(name string) string {
	return "urn:pulumi:infra--prod::example::" + accessKeyType + "::" + name
}

// TestVersionBumpRename_IsNotFatal is the rotation case:
// rotating one key meant bumping the version in its resource name, which the
// rename guard read as a destructive delete — so the only way through was
// SC_ALLOW_DESTRUCTIVE_REPLACE=1, switching the guard off for every other
// resource in the same deploy.
func TestVersionBumpRename_IsNotFatal(t *testing.T) {
	// No opt-in: the whole point is that the bump goes through without one.
	t.Setenv(envAllowDestructiveReplace, "")

	p := &pulumi{logger: logger.New()}
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op:   apitype.OpDelete,
		URN:  accessKeyURN("example-ci-key-v1"),
		Type: accessKeyType,
		Old:  &apitype.StepEventStateMetadata{ID: "AKIA-live-placeholder"},
	}})
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op:   apitype.OpCreate,
		URN:  accessKeyURN("example-ci-key-v2"),
		Type: accessKeyType,
	}})

	if err := p.destructiveReplaceError(context.Background()); err != nil {
		t.Fatalf("a version bump must not need the escape hatch:\n%v", err)
	}
}

// The bump is classified, not dropped: the drain still reports it so the
// preview can tell the operator what is about to be deleted.
func TestVersionBumpRename_IsStillRecorded(t *testing.T) {
	p := &pulumi{}
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op: apitype.OpDelete, URN: accessKeyURN("example-ci-key-v1"), Type: accessKeyType,
		Old: &apitype.StepEventStateMetadata{ID: "live"},
	}})
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op: apitype.OpCreate, URN: accessKeyURN("example-ci-key-v2"), Type: accessKeyType,
	}})

	got := p.drainDestructiveReplaces()
	if len(got) != 1 {
		t.Fatalf("got %+v, want the bump recorded once", got)
	}
	if got[0].Cause != causeVersionBump {
		t.Errorf("cause = %v, want causeVersionBump", got[0].Cause)
	}
	if got[0].NewURN != accessKeyURN("example-ci-key-v2") {
		t.Errorf("NewURN = %q, want the v2 name", got[0].NewURN)
	}

	bumps, fatal := splitVersionBumps(got)
	if len(bumps) != 1 || len(fatal) != 0 {
		t.Fatalf("split: bumps=%+v fatal=%+v", bumps, fatal)
	}
}

// A version bump in the same plan as a genuine rename must not carry the
// rename through: the exemption is per-resource, and the other resource is
// still a live object about to be deleted for an unexplained reason.
func TestVersionBumpRename_DoesNotExcuseOtherRenames(t *testing.T) {
	t.Setenv(envAllowDestructiveReplace, "")
	const recordType = "cloudflare:index/record:Record"

	p := &pulumi{logger: logger.New()}
	for _, step := range []apitype.StepEventMetadata{
		{
			Op: apitype.OpDelete, URN: accessKeyURN("example-ci-key-v1"), Type: accessKeyType,
			Old: &apitype.StepEventStateMetadata{ID: "live"},
		},
		{Op: apitype.OpCreate, URN: accessKeyURN("example-ci-key-v2"), Type: accessKeyType},
		{
			// The 2026-11-09 shape: a domain arrived empty.
			Op: apitype.OpDelete, URN: "urn:a::" + recordType + "::dist.simple-container.com-record", Type: recordType,
			Old: &apitype.StepEventStateMetadata{ID: "live"},
		},
		{Op: apitype.OpCreate, URN: "urn:a::" + recordType + "::-record", Type: recordType},
	} {
		p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: step})
	}

	err := p.destructiveReplaceError(context.Background())
	if err == nil {
		t.Fatal("the empty-name rename must still fail the preview")
	}
	msg := err.Error()
	if !strings.Contains(msg, "-record") {
		t.Errorf("message must name the renamed record:\n%s", msg)
	}
	if strings.Contains(msg, "example-ci-key-v1") {
		t.Errorf("the version bump must not be reported as a fault:\n%s", msg)
	}
}

// isVersionBumpRename is the whole exemption, so its boundary is where the
// guard is either kept or quietly lost. Each negative case below is one
// mutation away from the exempt shape.
func TestIsVersionBumpRename(t *testing.T) {
	for _, tc := range []struct {
		name     string
		typ      string // defaults to accessKeyType
		old, new string
		want     bool
	}{
		{
			name: "the version suffix went up",
			old:  accessKeyURN("example-ci-key-v1"), new: accessKeyURN("example-ci-key-v2"),
			want: true,
		},
		{
			// The case that reached a real preview: the live name carries no
			// version at all, so its first rotation ADDS `-v2` and the two
			// names hold a different number of digit runs.
			name: "the first bump of an unversioned name",
			old:  accessKeyURN("example-blog-ses--prod-access-key"),
			new:  accessKeyURN("example-blog-ses--prod-access-key-v2"),
			want: true,
		},
		{
			// Same shape, and the base name already contains a `v2` in the
			// middle — the suffix rule must read the END of the name only.
			name: "a first bump of a name that already contains a version",
			old:  accessKeyURN("example-v2-logos--prod-writer-app-images-access-key"),
			new:  accessKeyURN("example-v2-logos--prod-writer-app-images-access-key-v2"),
			want: true,
		},
		{
			// A key rotated once already: this is the digit-run path.
			name: "the second bump",
			old:  accessKeyURN("example-blog-backups--prod-access-key-v2"),
			new:  accessKeyURN("example-blog-backups--prod-access-key-v3"),
			want: true,
		},
		{
			// An unversioned name is v1 by convention, so `-v2` is its next
			// version and `-v3` is not. Something else renamed this resource.
			name: "an unversioned name skipping to v3",
			old:  accessKeyURN("example-mailer-ses--prod-access-key"),
			new:  accessKeyURN("example-mailer-ses--prod-access-key-v3"),
			want: false,
		},
		{
			// Run lengths differ; the shape is still the same name.
			name: "nine to ten",
			old:  accessKeyURN("key-v9"), new: accessKeyURN("key-v10"),
			want: true,
		},
		{
			// No `v` marker needed — a bare trailing number is how several
			// plugins name their versioned resources.
			name: "a bare trailing number",
			old:  accessKeyURN("ci-key-1"), new: accessKeyURN("ci-key-2"),
			want: true,
		},
		{
			// Other numbers in the name (a stack's own digits) stay put.
			name: "one number moves, the rest do not",
			old:  "urn:pulumi:infra2--prod::example::" + accessKeyType + "::key-v1",
			new:  "urn:pulumi:infra2--prod::example::" + accessKeyType + "::key-v2",
			want: true,
		},
		{
			// A rollback points at a name whose old object may still exist;
			// it is deliberate but it is not a bump, so keep it guarded.
			name: "a decrease stays guarded",
			old:  accessKeyURN("key-v2"), new: accessKeyURN("key-v1"),
			want: false,
		},
		{
			// The accidental rename the guard exists for: the value arrived
			// empty, which can never look like a number going up. The type is
			// exempt-eligible here on purpose, so the NAME is what refuses it.
			name: "an emptied name segment",
			old:  accessKeyURN("dist.simple-container.com-access-key"),
			new:  accessKeyURN("-access-key"),
			want: false,
		},
		{
			name: "no numbers at all",
			old:  accessKeyURN("ci-key"), new: accessKeyURN("ci-key-new"),
			want: false,
		},
		{
			name: "the name changed as well as the number",
			old:  accessKeyURN("ci-key-v1"), new: accessKeyURN("deploy-key-v2"),
			want: false,
		},
		{
			// Two numbers moving is a different name that happens to contain
			// digits, not one version being bumped.
			name: "two numbers moved",
			old:  accessKeyURN("key-1-shard-1"), new: accessKeyURN("key-2-shard-2"),
			want: false,
		},
		{
			// One number moved, but not in the version position: these are two
			// different applications' keys, and app1's is live. The digit has
			// to be at the END of the name to read as a version.
			name: "a digit in the middle of the name is an identifier",
			old:  accessKeyURN("app1-access-key"), new: accessKeyURN("app2-access-key"),
			want: false,
		},
		{
			// Same rule with the digit in a middle segment rather than the
			// first one.
			name: "a bumped middle segment is not a version",
			old:  accessKeyURN("ci-shard1-access-key"), new: accessKeyURN("ci-shard2-access-key"),
			want: false,
		},
		{
			// The stack's own digits sit before the name and are not the
			// version either, so moving one is not a bump.
			name: "the stack name's digit moving is not a bump",
			old:  "urn:pulumi:infra1--prod::example::" + accessKeyType + "::ci-key-v2",
			new:  "urn:pulumi:infra2--prod::example::" + accessKeyType + "::ci-key-v2",
			want: false,
		},
		{
			// Same digits, different position.
			name: "a digit moved within the name",
			old:  accessKeyURN("key1x"), new: accessKeyURN("ke1yx"),
			want: false,
		},
		{
			name: "identical names",
			old:  accessKeyURN("key-v1"), new: accessKeyURN("key-v1"),
			want: false,
		},
		{
			// Not parseable as a version; fail closed rather than exempt on a
			// comparison we could not make.
			name: "a number too long to be a version",
			old:  accessKeyURN("key-v" + strings.Repeat("9", 40)),
			new:  accessKeyURN("key-v" + strings.Repeat("9", 39) + "8"),
			want: false,
		},
		{
			// The trade-off the exemption used to make and no longer does: a
			// bucket's delete takes the data with it, and a console warning
			// read after the fact is not consent.
			name: "a bucket bumped to v2 is still refused",
			typ:  "aws:s3/bucket:Bucket",
			old:  "urn:a::aws:s3/bucket:Bucket::data-bucket-1", new: "urn:a::aws:s3/bucket:Bucket::data-bucket-2",
			want: false,
		},
		{
			// The user is not the credential: deleting it drops its policies
			// and any other key attached to it.
			name: "an IAM user bumped to v2 is still refused",
			typ:  "aws:iam/user:User",
			old:  "urn:a::aws:iam/user:User::ci-user", new: "urn:a::aws:iam/user:User::ci-user-v2",
			want: false,
		},
		{
			name: "a database bumped to v2 is still refused",
			typ:  "mongodbatlas:index/cluster:Cluster",
			old:  "urn:a::mongodbatlas:index/cluster:Cluster::main-v1",
			new:  "urn:a::mongodbatlas:index/cluster:Cluster::main-v2",
			want: false,
		},
		{
			// The one type whose noun lies: it ends in `Key`, and deleting it
			// destroys every ciphertext under it — including this stack's own
			// secrets.
			name: "a KMS key is not a credential",
			typ:  "aws:kms/key:Key",
			old:  "urn:a::aws:kms/key:Key::sc-secrets-v1", new: "urn:a::aws:kms/key:Key::sc-secrets-v2",
			want: false,
		},
		{
			// A Secrets Manager secret ends in `Secret` and is not a
			// credential the provider issues: the value in it may have been
			// typed in by hand, and creating the new one does not put it
			// there. The delete would be the only copy.
			name: "a Secrets Manager secret is a container, not a credential",
			typ:  "aws:secretsmanager/secret:Secret",
			old:  "urn:a::aws:secretsmanager/secret:Secret::app-db-password",
			new:  "urn:a::aws:secretsmanager/secret:Secret::app-db-password-v2",
			want: false,
		},
		{
			// Same shape once the rotation is already under way, which is the
			// version the digit-run path reads.
			name: "a second bump of a Secrets Manager secret is refused too",
			typ:  "aws:secretsmanager/secret:Secret",
			old:  "urn:a::aws:secretsmanager/secret:Secret::app-db-password-v2",
			new:  "urn:a::aws:secretsmanager/secret:Secret::app-db-password-v3",
			want: false,
		},
		{
			name: "the same KMS case in another provider",
			typ:  "gcp:kms/cryptoKey:CryptoKey",
			old:  "urn:a::gcp:kms/cryptoKey:CryptoKey::sc-secrets-v1",
			new:  "urn:a::gcp:kms/cryptoKey:CryptoKey::sc-secrets-v2",
			want: false,
		},
		{
			// A type nobody has classified gets the refusal, not the
			// exemption: the operator is asked before the delete.
			name: "an unknown plugin type fails closed",
			typ:  "someplugin:index/thing:Thing",
			old:  "urn:a::someplugin:index/thing:Thing::thing-v1",
			new:  "urn:a::someplugin:index/thing:Thing::thing-v2",
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ := tc.typ
			if typ == "" {
				typ = accessKeyType
			}
			if got := isVersionBumpRename(typ, tc.old, tc.new); got != tc.want {
				t.Errorf("isVersionBumpRename(%q, %q, %q) = %v, want %v", typ, tc.old, tc.new, got, tc.want)
			}
		})
	}
}

// The type half of the rule, exercised directly: the name-shape tests above
// all use one type, and this is where a new suffix or a new exclusion is
// pinned.
func TestIsRecreatableCredentialType(t *testing.T) {
	for _, tc := range []struct {
		typ  string
		want bool
	}{
		{accessKeyType, true},
		{"aws:iam/accessKey:AccessKey", true},
		{"cloudflare:index/apiToken:ApiToken", true},
		{"random:index/randomPassword:RandomPassword", true},
		{"gcp:serviceaccount/key:Key", true},
		{"mongodbatlas:index/apiKey:ApiKey", true},
		// The exclusions.
		{"aws:kms/key:Key", false},
		{"gcp:kms/cryptoKey:CryptoKey", false},
		{"aws:s3/bucket:Bucket", false},
		{"aws:iam/user:User", false},
		{"mongodbatlas:index/cluster:Cluster", false},
		{"aws:rds/instance:Instance", false},
		{"", false},
		// A secret store holds a credential, it does not issue one: the value
		// inside can be typed in by hand and NOTHING regenerates it on create,
		// so recreating the container destroys the only copy. Every provider's
		// spelling of this must stay refused.
		{"aws:secretsmanager/secret:Secret", false},
		{"aws:secretsmanager/secretVersion:SecretVersion", false},
		{"gcp:secretmanager/secret:Secret", false},
		{"azure:keyvault/secret:Secret", false},
		{"kubernetes:core/v1:Secret", false},
		{"some:index/thing:ServiceCredential", false},
		// A Key Vault key is KMS under another name — other things are
		// encrypted under it, so it is not a credential being re-issued.
		{"azure:keyvault/key:Key", false},
		{"vault:generic/secret:Secret", false},
		// A child type is qualified with its parents; the resource's own type
		// is the last link, and that is what must be read.
		{"aws:iam/user:User$aws:iam/accessKey:AccessKey", true},
		{"aws:iam/user:User$aws:s3/bucket:Bucket", false},
		{"aws:iam/user:User$aws:secretsmanager/secret:Secret", false},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			if got := isRecreatableCredentialType(tc.typ); got != tc.want {
				t.Errorf("isRecreatableCredentialType(%q) = %v, want %v", tc.typ, got, tc.want)
			}
		})
	}
}

// Two keys rotated in one stack is the ordinary case — the preview that
// prompted this had four — and it is where pairing a delete with the FIRST
// create of its type breaks: A-v1 gets paired with B-v2, which is not a
// version bump of anything, and the whole preview is refused. Event order
// is not the operator's to control, so both orders must pass.
func TestVersionBumpRename_TwoKeysInOnePlan(t *testing.T) {
	deletes := []string{
		"example-blog-ses--prod-access-key",
		"example-mailer-ses--prod-access-key",
	}
	creates := []string{
		"example-blog-ses--prod-access-key-v2",
		"example-mailer-ses--prod-access-key-v2",
	}

	for _, tc := range []struct {
		name    string
		creates []string
	}{
		{name: "creates in the same order as the deletes", creates: creates},
		{name: "creates in the opposite order", creates: []string{creates[1], creates[0]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(envAllowDestructiveReplace, "")

			p := &pulumi{logger: logger.New()}
			for _, name := range deletes {
				p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
					Op: apitype.OpDelete, URN: accessKeyURN(name), Type: accessKeyType,
					Old: &apitype.StepEventStateMetadata{ID: "live"},
				}})
			}
			for _, name := range tc.creates {
				p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
					Op: apitype.OpCreate, URN: accessKeyURN(name), Type: accessKeyType,
				}})
			}

			got := p.drainDestructiveReplaces()
			if len(got) != len(deletes) {
				t.Fatalf("got %+v, want one record per deleted key", got)
			}
			// Each delete must be paired with ITS OWN new key, not with the
			// other rotation's.
			for _, r := range got {
				if r.Cause != causeVersionBump {
					t.Errorf("%s: cause = %v, want causeVersionBump (paired with %s)", r.URN, r.Cause, r.NewURN)
				}
				if r.NewURN != r.URN+"-v2" {
					t.Errorf("%s paired with %s, want its own -v2 name", r.URN, r.NewURN)
				}
			}
		})
	}
}

// The exemption is loud. The resource's replacement is re-issued, but whatever
// holds the old credential is outside the plan, and the operator's only signal
// is this line.
func TestWarnVersionBumpRenames_NamesBothSidesAndTheRisk(t *testing.T) {
	log := &recordingLogger{}
	p := &pulumi{logger: log}
	p.warnVersionBumpRenames(context.Background(), []destructiveReplace{{
		URN:    accessKeyURN("example-ci-key-v1"),
		Type:   accessKeyType,
		Cause:  causeVersionBump,
		NewURN: accessKeyURN("example-ci-key-v2"),
	}})

	warnings := linesAtLevel(log, "WARN")
	if len(warnings) != 1 {
		t.Fatalf("WARN lines = %+v, want exactly one", warnings)
	}
	for _, want := range []string{
		"example-ci-key-v1", "example-ci-key-v2", accessKeyType, "DELETED", "version bump",
		// The operator has to be able to tell that the guard was not simply
		// bypassed behind their back.
		envAllowDestructiveReplace,
		// What the exemption does NOT do for them.
		"OLD credential",
		// The two-key cap is the way this fails in practice, and it fails
		// mid-deploy rather than at preview.
		"two access keys",
	} {
		if !strings.Contains(warnings[0], want) {
			t.Errorf("warning does not contain %q:\n%s", want, warnings[0])
		}
	}
}

// Nothing to warn about must produce no output — a deploy with no renames
// should not print an empty version-bump section.
func TestWarnVersionBumpRenames_QuietWithNothingToSay(t *testing.T) {
	log := &recordingLogger{}
	p := &pulumi{logger: log}
	p.warnVersionBumpRenames(context.Background(), nil)
	if warnings := linesAtLevel(log, "WARN"); len(warnings) != 0 {
		t.Errorf("WARN lines = %+v, want none", warnings)
	}
}

// The preview this was reported from, end to end: four access keys in one
// stack, each going from an unversioned name to `-v2`, refused with
// "destructive delete by rename" and no way through but the deploy-wide
// switch. With the exemption it must pass with no opt-in at all.
func TestVersionBumpRename_FourUnversionedKeysInOnePlan(t *testing.T) {
	t.Setenv(envAllowDestructiveReplace, "")

	names := []string{
		"example-blog-ses--prod-access-key",
		"example-mailer-ses--prod-access-key",
		"example-site--prod-writer-app-images-access-key",
		"example-v2-logos--prod-writer-app-images-access-key",
	}

	p := &pulumi{logger: logger.New()}
	for _, name := range names {
		p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
			Op: apitype.OpDelete, URN: accessKeyURN(name), Type: accessKeyType,
			Old: &apitype.StepEventStateMetadata{ID: "live"},
		}})
		p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
			Op: apitype.OpCreate, URN: accessKeyURN(name + "-v2"), Type: accessKeyType,
		}})
	}

	if err := p.destructiveReplaceError(context.Background()); err != nil {
		t.Fatalf("four key rotations in one stack must not need the escape hatch:\n%v", err)
	}
}

// The type predicate above is the unit; this is the behaviour the operator
// sees. A Secrets Manager secret renamed to `-v2` must fail the preview and
// be named in the error, because the value inside it is not re-issued on
// create and the delete takes the only copy.
func TestVersionBumpRename_SecretsManagerSecretStaysBlocked(t *testing.T) {
	t.Setenv(envAllowDestructiveReplace, "")
	const secretType = "aws:secretsmanager/secret:Secret"
	secretURN := func(name string) string {
		return "urn:pulumi:infra--prod::example::" + secretType + "::" + name
	}

	p := &pulumi{logger: logger.New()}
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op: apitype.OpDelete, URN: secretURN("app-db-password"), Type: secretType,
		Old: &apitype.StepEventStateMetadata{ID: "live"},
	}})
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op: apitype.OpCreate, URN: secretURN("app-db-password-v2"), Type: secretType,
	}})

	err := p.destructiveReplaceError(context.Background())
	if err == nil {
		t.Fatal("renaming a Secrets Manager secret must still fail the preview")
	}
	if !strings.Contains(err.Error(), "app-db-password") {
		t.Errorf("the error must name the secret it is about to delete:\n%v", err)
	}
}

// isRecreatableCredentialType is the whole type half of the rule, so a
// suffix added to it widens the exemption across every provider at once.
// This pins the absences that are decisions rather than omissions.
func TestCredentialTypeSuffixesDoNotIncludeSecretStores(t *testing.T) {
	for _, banned := range []string{"Secret", "Credential", "SecretVersion", "Certificate"} {
		for _, suffix := range credentialTypeSuffixes {
			if suffix == banned {
				t.Errorf("credentialTypeSuffixes contains %q: a type whose value is supplied "+
					"rather than issued by the provider must keep the refusal", banned)
			}
		}
	}
}

func linesAtLevel(log *recordingLogger, level string) []string {
	var out []string
	for _, line := range log.lines {
		if line.level == level {
			out = append(out, line.text)
		}
	}
	return out
}
