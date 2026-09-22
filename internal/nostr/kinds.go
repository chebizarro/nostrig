package nostr

import cascadia "git.sharegap.net/cascadia/cascadia-go"

// Kind numbers used across the task fabric.
//
// The first three are sourced from the generated cascadia-go registry. The
// NIP-34 git kinds are deliberately not: cascadia-go does not carry them. They
// are hardcoded here as untyped integer literals, each with a trailing comment
// naming the vendored fork's gonostr.Kind constant it mirrors by value. The
// fork's typed constants remain the upstream source of truth; these are
// hand-copied duplicates, so the pin is documentation, not a reference that
// prevents drift. They stay untyped so one symbol serves both as an event kind
// and, where the wire needs a decimal string, as an int. Sourcing them from the
// fork's typed constants instead of copying by value is tracked in nostrig-tjbg.
const (
	KindContextVMIntent = cascadia.CAS_INTENT
	KindNamedList       = cascadia.NIP51_TASK_COLLECTION
	KindCanonicalState  = cascadia.CAS_CP_STATE

	KindRepositoryAnnouncement = 30617 // gonostr.KindRepositoryAnnouncement
	KindRepositoryState        = 30618 // gonostr.KindRepositoryState

	KindPatch         = 1617 // gonostr.KindPatch
	KindPullRequest   = 1618 // gonostr.KindGitPullRequest
	KindPRUpdate      = 1619 // gonostr.KindGitPullRequestUpdate
	KindIssue         = 1621 // gonostr.KindIssue
	KindStatusOpen    = 1630 // gonostr.KindStatusOpen
	KindStatusApplied = 1631 // gonostr.KindStatusApplied
	KindStatusClosed  = 1632 // gonostr.KindStatusClosed
	KindStatusDraft   = 1633 // gonostr.KindStatusDraft
)
