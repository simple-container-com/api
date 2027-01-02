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

// accessKeyType is the shape the incident actually had: an IAM access key
// whose Pulumi name carries the version the operator bumps to rotate it.
const accessKeyType = "aws:iam/accessKey:AccessKey"

func accessKeyURN(name string) string {
	return "urn:pulumi:infra--prod::forge::" + accessKeyType + "::" + name
}

// TestVersionBumpRename_IsNotFatal is incident 2027-01-01, postmortem item 7:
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
		URN:  accessKeyURN("forge-ci-key-v1"),
		Type: accessKeyType,
		Old:  &apitype.StepEventStateMetadata{ID: "AKIA-live-placeholder"},
	}})
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op:   apitype.OpCreate,
		URN:  accessKeyURN("forge-ci-key-v2"),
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
		Op: apitype.OpDelete, URN: accessKeyURN("forge-ci-key-v1"), Type: accessKeyType,
		Old: &apitype.StepEventStateMetadata{ID: "live"},
	}})
	p.recordPlanStep(&apitype.ResourcePreEvent{Metadata: apitype.StepEventMetadata{
		Op: apitype.OpCreate, URN: accessKeyURN("forge-ci-key-v2"), Type: accessKeyType,
	}})

	got := p.drainDestructiveReplaces()
	if len(got) != 1 {
		t.Fatalf("got %+v, want the bump recorded once", got)
	}
	if got[0].Cause != causeVersionBump {
		t.Errorf("cause = %v, want causeVersionBump", got[0].Cause)
	}
	if got[0].NewURN != accessKeyURN("forge-ci-key-v2") {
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
			Op: apitype.OpDelete, URN: accessKeyURN("forge-ci-key-v1"), Type: accessKeyType,
			Old: &apitype.StepEventStateMetadata{ID: "live"},
		},
		{Op: apitype.OpCreate, URN: accessKeyURN("forge-ci-key-v2"), Type: accessKeyType},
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
	if strings.Contains(msg, "forge-ci-key-v1") {
		t.Errorf("the version bump must not be reported as a fault:\n%s", msg)
	}
}

// isVersionBumpRename is the whole exemption, so its boundary is where the
// guard is either kept or quietly lost. Each negative case below is one
// mutation away from the exempt shape.
func TestIsVersionBumpRename(t *testing.T) {
	for _, tc := range []struct {
		name     string
		old, new string
		want     bool
	}{
		{
			name: "the version suffix went up",
			old:  accessKeyURN("forge-ci-key-v1"), new: accessKeyURN("forge-ci-key-v2"),
			want: true,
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
			old:  "urn:pulumi:infra2--prod::forge::t::key-v1", new: "urn:pulumi:infra2--prod::forge::t::key-v2",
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
			// empty, which can never look like a number going up.
			name: "an emptied name segment",
			old:  "urn:a::t::dist.simple-container.com-record", new: "urn:a::t::-record",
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
			// A type whose replace destroys data is exempt too — stated in
			// isVersionBumpRename's comment, pinned here so the trade-off is
			// a decision on the record rather than a surprise.
			name: "the rule reads the name, not the type",
			old:  "urn:a::aws:s3/bucket:Bucket::data-bucket-1", new: "urn:a::aws:s3/bucket:Bucket::data-bucket-2",
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isVersionBumpRename(tc.old, tc.new); got != tc.want {
				t.Errorf("isVersionBumpRename(%q, %q) = %v, want %v", tc.old, tc.new, got, tc.want)
			}
		})
	}
}

// The exemption is loud. A resource behind a bumped name can still hold data,
// and the operator's only signal is this line.
func TestWarnVersionBumpRenames_NamesBothSidesAndTheRisk(t *testing.T) {
	log := &recordingLogger{}
	p := &pulumi{logger: log}
	p.warnVersionBumpRenames(context.Background(), []destructiveReplace{{
		URN:    accessKeyURN("forge-ci-key-v1"),
		Type:   accessKeyType,
		Cause:  causeVersionBump,
		NewURN: accessKeyURN("forge-ci-key-v2"),
	}})

	warnings := linesAtLevel(log, "WARN")
	if len(warnings) != 1 {
		t.Fatalf("WARN lines = %+v, want exactly one", warnings)
	}
	for _, want := range []string{
		"forge-ci-key-v1", "forge-ci-key-v2", accessKeyType, "DELETED", "version bump",
		// The operator has to be able to tell that the guard was not simply
		// bypassed behind their back.
		envAllowDestructiveReplace,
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

func linesAtLevel(log *recordingLogger, level string) []string {
	var out []string
	for _, line := range log.lines {
		if line.level == level {
			out = append(out, line.text)
		}
	}
	return out
}
