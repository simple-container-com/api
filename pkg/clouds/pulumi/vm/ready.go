// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package vm

import (
	"fmt"
	"strings"

	"github.com/pkg/errors"

	"github.com/pulumi/pulumi-command/sdk/go/command/remote"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	pApi "github.com/simple-container-com/api/pkg/clouds/pulumi/api"
	"github.com/simple-container-com/api/pkg/clouds/vm"
)

const (
	// cloudInitWaitAttempts × cloudInitWaitInterval = 600s. Long enough for a cold
	// boot plus `get.docker.com` over a slow link; short enough that a cloud-init
	// that died reports within the patience of one deploy.
	cloudInitWaitAttempts = 120
	cloudInitWaitInterval = 5
)

// ensureReady gates everything downstream on the machine actually being able to run
// a deploy. There are exactly two modes, and which one applies is a property of the
// driver, not of the cloud:
//
//   - a machine SC created runs cloud-init, so readiness is waiting for the marker
//     file cloud-init writes last;
//   - a machine the operator created has already booted, so readiness is checking
//     the preconditions and creating SC's directories — never installing anything on
//     a host SC does not own.
//
// Why a gate at all: SSH answers before a machine SC created has finished booting. A
// deploy that waits only for SSH fails intermittently on a half-built host — success
// reported before readiness, the same class of fault as a green YC deploy with zero
// revisions (vm-matrix.md §3.1, §3.4).
//
// What this gate deliberately does NOT check is docker. Readiness here is a property
// of the MACHINE, and a k3s node is a perfectly ready machine with no docker on it
// (k3s brings its own containerd). The docker and compose-v2 preconditions moved to
// the compose path — composePreflightScript, run as its first step — which is both
// where they are actually required and the only place that knows they will be. Before
// that split, a byo host declared for a k3s cluster failed its vm readiness check on
// `docker is not installed`, and the k3s install never ran: it DependsOn this gate.
// Live-caught on the first smoke, 2026-10-18.
func ensureReady(ctx *sdk.Context, input api.ResourceInput, cfg *vm.VmConfig, h HostFacts, drv Driver, params pApi.ProvisionParams) (*remote.Command, error) {
	script := readinessScript(drv.Capabilities().CloudInit, h.User)

	cmd, err := remote.NewCommand(ctx, input.ToResName(h.Name+"-ready"), &remote.CommandArgs{
		Connection: ConnectionArgs(h),
		Create:     sdk.String(script),
		// Update, same value as Create, for the reason every command in
		// compose_stack.go sets it: without it pulumi-command turns an input change
		// into a REPLACEMENT, performed as delete-then-create. Harmless while the
		// triggers never moved; with a per-run nonce below it would mean this
		// resource is replaced on every single deploy, and the resources that
		// DependsOn it would be reading a gate that Pulumi is in the middle of
		// recreating.
		Update: sdk.String(script),
		// Without Triggers the command does not re-run once it has succeeded, and a
		// later `sc deploy` reports green having checked nothing — including against
		// a host that was rebuilt in the meantime.
		//
		// The host identity and the script are here to make the trigger set READ as
		// what "ready" means, but none of them is what makes the command re-run:
		// every one is invariant between two deploys of the same stack, so the four
		// of them together behaved exactly like no triggers at all. runNonce is the
		// element that moves. This is a read-only command — it asserts preconditions
		// and creates two directories idempotently — so running it on every deploy
		// costs one SSH round-trip and is the whole point (nonce.go).
		//
		// The per-run value rides in Stdin and not in the triggers (PerRunStdin): a
		// trigger is replaceOnChanges, so a nonce there replaced this gate, and the
		// install of every k3s node DependsOn it, on every provision.
		Stdin: PerRunStdin(),
		Triggers: TriggersForChange(
			h.Address,
			sdk.String(h.User),
			sdk.Int(h.Port),
			sdk.String(script),
		),
		// Logging and AddPreviousOutputInEnv: the output of a readiness check is
		// harmless, but every command in this package shares the same defaults, and
		// the ones that follow (env files, k3s join tokens, kubeconfig) are not.
		// Setting them uniformly means a new command inherits the safe shape instead
		// of relying on whoever adds it to remember.
		Logging:                remote.LoggingNone.ToLoggingPtrOutput(),
		AddPreviousOutputInEnv: sdk.Bool(false),
	}, sdk.DependsOn(h.DependsOn))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to create readiness check for host %q of vm %q", h.Name, input.Descriptor.Name)
	}
	params.Log.Info(ctx.Context(), "vm %q waits for host %q to become ready (cloud-init: %t)",
		input.Descriptor.Name, h.Name, drv.Capabilities().CloudInit)
	return cmd, nil
}

// readinessScript is the remote half of the gate.
func readinessScript(cloudInit bool, user string) string {
	if cloudInit {
		// `cloud-init status --long` on stderr is the only thing that distinguishes
		// "did not finish in time" from "cloud-init failed". Without it the next
		// person debugging this is guessing (vm-matrix.md §3.4).
		return strings.Join([]string{
			fmt.Sprintf(`for i in $(seq 1 %d); do [ -f %s ] && exit 0; sleep %d; done`,
				cloudInitWaitAttempts, vm.CloudInitDoneMarker, cloudInitWaitInterval),
			fmt.Sprintf(`echo "cloud-init did not finish in %ds" >&2`, cloudInitWaitAttempts*cloudInitWaitInterval),
			`sudo cloud-init status --long >&2 || true`,
			`exit 1`,
		}, "; ")
	}

	// The byo mode. Each check names what the operator has to go and do, because
	// this runs against a machine SC did not build and cannot fix: the alternative
	// to a specific message is `exit 1` from a remote command, which tells them
	// nothing.
	//
	// Only what every use of the machine needs: passwordless sudo, and SC's own
	// directories. Anything a particular workload needs is that workload's preflight
	// (see the doc comment on ensureReady).
	return strings.Join([]string{
		`set -eu`,
		fail(`sudo -n true >/dev/null 2>&1`,
			fmt.Sprintf("user %q needs passwordless sudo to create %s and %s", user, vm.ConfigDir, vm.StateDir)),
		// Created, not assumed: these are SC's own directories on a host SC does not
		// own, and 0750 keeps rendered env files out of reach of other accounts.
		fmt.Sprintf(`sudo install -d -m 0750 -o %s -g %s %s %s`, user, user, vm.ConfigDir, vm.StateDir),
		`echo ready`,
	}, "\n")
}

// fail turns a check into a guard that explains itself on stderr.
func fail(check, message string) string {
	return fmt.Sprintf(`%s || { echo %q >&2; exit 1; }`, check, message)
}
