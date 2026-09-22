package nostr

import (
	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
)

// Kind numbers used across the task fabric.
//
// The first three are sourced from the generated cascadia-go registry. The
// NIP-34 git kinds are not in that registry, so they are sourced from the
// vendored gonostr fork's typed constants rather than hand-copied by value:
// the fork is the single source of truth, and if a kind number changes there it
// changes here, so the two encodings can no longer drift.
//
// Each is converted to int rather than kept as gonostr.Kind so one symbol
// serves both as an event kind and, where the wire needs a decimal string, as
// an int -- the same reason, and the same technique, as the NIP-34 anchor in
// internal/protocol/kinds.go. Sites that read a raw gonostr.Event.Kind convert
// it to int at the boundary; sites that build one convert these back with
// gonostr.Kind(...).
const (
	KindContextVMIntent = cascadia.CAS_INTENT
	KindNamedList       = cascadia.NIP51_TASK_COLLECTION
	KindCanonicalState  = cascadia.CAS_CP_STATE

	KindRepositoryAnnouncement = int(gonostr.KindRepositoryAnnouncement)
	KindRepositoryState        = int(gonostr.KindRepositoryState)

	KindPatch         = int(gonostr.KindPatch)
	KindPullRequest   = int(gonostr.KindGitPullRequest)
	KindPRUpdate      = int(gonostr.KindGitPullRequestUpdate)
	KindIssue         = int(gonostr.KindIssue)
	KindStatusOpen    = int(gonostr.KindStatusOpen)
	KindStatusApplied = int(gonostr.KindStatusApplied)
	KindStatusClosed  = int(gonostr.KindStatusClosed)
	KindStatusDraft   = int(gonostr.KindStatusDraft)
)
