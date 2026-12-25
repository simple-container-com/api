// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package vm

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/pulumi/pulumi-command/sdk/go/command/remote"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
)

// The two helpers are the rule of nonce.go in executable form, and the packages above
// this one (k3s) have no pulumi mock fixture to assert their commands against — so
// this is the only place the distinction is checked for them.
func TestTriggerHelpers(t *testing.T) {
	RegisterTestingT(t)

	base := []sdk.Input{sdk.String("script"), sdk.String("host")}

	read := TriggersForRead(base...)
	Expect(read).To(HaveLen(len(base)+1), "TriggersForRead did not add the per-run nonce")
	Expect(read[len(read)-1]).To(Equal(sdk.String(RunNonce())))

	change := TriggersForChange(base...)
	Expect(change).To(HaveLen(len(base)))
	for _, got := range change {
		Expect(got).ToNot(Equal(sdk.String(RunNonce())),
			"TriggersForChange added a nonce, which makes every deploy a full redeploy")
	}

	// Neither helper may write into the caller's slice: a call site that builds its
	// base once and passes it to both would otherwise see the nonce appear in the
	// change triggers, which is the failure this file exists to prevent.
	Expect(base).To(HaveLen(2))

	// One value per process. Two reads that disagreed would mean two commands against
	// one machine belonging to different "runs".
	Expect(RunNonce()).To(Equal(RunNonce()))
	Expect(RunNonce()).ToNot(BeEmpty())
}

// PerRunStdin is what makes a command re-run without being replaced: the value moves
// per process, and it must never also be in the command's triggers.
func TestPerRunStdin(t *testing.T) {
	RegisterTestingT(t)

	Expect(PerRunStdin()).To(Equal(sdk.StringPtr(RunNonce())))
	Expect(TriggersForChange(sdk.String("x"))).ToNot(ContainElement(sdk.String(RunNonce())))
}

// IgnorePerRunStdinOnPreview is a no-op on an apply and ignoreChanges: ["stdin"] on a
// preview, and the apply half is the one worth pinning: an unconditional ignoreChanges
// would stop the kubeconfig from being re-read at all, which is the fault PerRunStdin
// exists to fix — a cluster whose certificates rotated exporting a credential that no
// longer authenticates, green.
//
// Asserted through the RegisterResource RPC, because a resource option leaves no trace
// in the resource's inputs.
func TestIgnorePerRunStdinOnPreview(t *testing.T) {
	RegisterTestingT(t)

	for _, tt := range []struct {
		name   string
		dryRun bool
		want   []string
	}{
		{name: "preview", dryRun: true, want: []string{"stdin"}},
		{name: "apply", dryRun: false, want: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			RegisterTestingT(t)

			mocks := &ignoreChangesMocks{}
			opts := []sdk.RunOption{sdk.WithMocks("project", "stack", mocks)}
			if tt.dryRun {
				opts = append(opts, func(ri *sdk.RunInfo) { ri.DryRun = true })
			}
			err := sdk.RunErr(func(ctx *sdk.Context) error {
				_, err := remote.NewCommand(ctx, "probe", &remote.CommandArgs{
					Connection: remote.ConnectionArgs{Host: sdk.String("203.0.113.10")},
					Create:     sdk.String("true"),
					Stdin:      PerRunStdin(),
				}, IgnorePerRunStdinOnPreview(ctx))
				return err
			}, opts...)
			Expect(err).To(BeNil())

			Expect(mocks.rpc).ToNot(BeNil(), "the mock monitor did not hand over the register call")
			Expect(mocks.rpc.GetIgnoreChanges()).To(Equal(tt.want))
		})
	}
}

type ignoreChangesMocks struct {
	rpc *pulumirpc.RegisterResourceRequest
}

func (m *ignoreChangesMocks) NewResource(args sdk.MockResourceArgs) (string, resource.PropertyMap, error) {
	if args.Name == "probe" {
		m.rpc = args.RegisterRPC
	}
	return args.Name + "-id", args.Inputs, nil
}

func (m *ignoreChangesMocks) Call(args sdk.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}
