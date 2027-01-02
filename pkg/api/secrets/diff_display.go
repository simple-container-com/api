// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package secrets

// DiffDisplay controls what the interactive guard (ensureDiffAcceptable) shows
// the operator when a secret file's worktree copy differs from its encrypted
// copy.
//
// Why this exists (incident 2027-01-01, postmortem item 11): `sc secrets allow`
// and `disallow` reveal and re-encrypt the WHOLE registry, so both halves reach
// the guard, and every file with worktree drift had its plaintext printed line
// by line — private keys included — before the command blocked on "do you
// accept changes [Y/N]?". Neither command changes file CONTENT at all: they
// change who can decrypt it. Printing the content was never part of the
// decision the operator was being asked to make, and it put secrets on a
// terminal, in a scrollback buffer, and in any CI log that ran the command.
type DiffDisplay int

const (
	// DiffLines prints every changed line before prompting. This is right for
	// the operations whose SUBJECT is file content — `sc secrets add`,
	// `reveal`, `hide` — where the lines are exactly what the operator is being
	// asked to accept, and where they have already chosen to handle plaintext.
	// It stays the zero value so every existing call site keeps its behaviour.
	DiffLines DiffDisplay = iota

	// DiffFilesOnly prints the file name and how many lines were added and
	// removed, then prompts. No secret content reaches the console. Right for
	// operations that change the RECIPIENT LIST rather than the content
	// (`allow`, `disallow`): the operator still learns that their worktree has
	// drifted and in which files — which is the thing the prompt protects
	// against — and can look at the lines themselves with `git diff` if they
	// want them.
	DiffFilesOnly
)

// DiffOption configures the guard for one operation.
type DiffOption func(*DiffDisplay)

// WithDiffDisplay selects what the guard prints. Omitted, the guard prints
// lines (DiffLines), which is what every pre-existing caller expects.
func WithDiffDisplay(d DiffDisplay) DiffOption {
	return func(target *DiffDisplay) {
		*target = d
	}
}

// resolveDiffDisplay folds the options into a display mode, defaulting to
// DiffLines.
func resolveDiffDisplay(opts ...DiffOption) DiffDisplay {
	display := DiffLines
	for _, opt := range opts {
		if opt != nil {
			opt(&display)
		}
	}
	return display
}
