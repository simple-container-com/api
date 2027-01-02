// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package cmd_secrets

import (
	"github.com/simple-container-com/api/pkg/api/secrets"
)

// diffDisplayFor turns a command's --show-diff flag into a display mode for the
// interactive guard.
//
// The default is files-only for `allow`/`disallow` because neither command
// changes secret file CONTENT — they change the recipient list. Any diff they
// show is therefore pre-existing worktree drift, and the operator's decision is
// "is this worktree the state I want re-encrypted?", which the file names and
// changed-line counts answer. Printing the lines answered a question nobody
// asked and put plaintext — private keys included — on the terminal, in
// scrollback, and in CI logs (incident 2027-01-01, postmortem item 11).
//
// Note this is about what is PRINTED, not about whether the prompt happens: the
// [Y/N] confirmation still runs in both modes. --force is the flag that skips
// the guard altogether.
func diffDisplayFor(showDiff bool) secrets.DiffDisplay {
	if showDiff {
		return secrets.DiffLines
	}
	return secrets.DiffFilesOnly
}
