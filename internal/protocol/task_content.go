package protocol

import (
	"fmt"
	"sort"
	"strings"
)

// SchemaTaskContentV1 is the typed plaintext one sealed task field carries.
const SchemaTaskContentV1 = "manifest.task-content.v1"

// TaskContentV1 is the plaintext sealed inside a task field's SealedContentV1.
//
// The first six fields are not payload; they are the binding. NIP-44 v2 has no
// associated data and every record in one team and epoch is sealed under the
// same key, so without a binding a member could lift another member's
// ciphertext into an operation of their own. Task content needs one field more
// than memory content did: Field. Two prose fields of the SAME task in the same
// epoch are sealed under the same key, so a member could otherwise move a
// task's sealed `notes` into its `title` -- a splice entirely within one record
// that a (repository, task_id, team, epoch) binding would not notice.
type TaskContentV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	TaskID     string `json:"task_id"`
	Team       string `json:"team"`
	Epoch      uint64 `json:"epoch"`
	Field      string `json:"field"`
	Text       string `json:"text"`
}

// sealableTaskFields is the closed set of task fields whose value may be
// ciphertext. See docs/designs/task-content-encryption.md for the argument;
// the short version is that each is human prose, is merged last-writer-wins on
// a version reference that never inspects the value, and is read by nothing
// that must stay keyless.
//
// This is an allowlist and not a denylist on purpose. A new task field arrives
// plaintext and stays plaintext until someone makes the argument for it, which
// is the failure direction that loses no data and breaks no merge.
var sealableTaskFields = map[string]struct{}{
	"description":         {},
	"notes":               {},
	"acceptance_criteria": {},
	"blocker_description": {},
	"design":              {},
}

// taskFieldSealRefusals records WHY each non-sealable field is refused, so the
// reason lives beside the rule instead of only in a design document that can
// drift away from it. The rule test asserts every known field has exactly one
// of: membership in sealableTaskFields, or an entry here.
var taskFieldSealRefusals = map[string]string{
	// The field this work expected to seal and could not. See
	// docs/designs/task-content-encryption.md: title is REQUIRED by three
	// independent consumers, and the third is decisive. internal/taskmodel is
	// the frozen Beads-compatible projection, whose entire purpose is to be
	// read by tooling that knows nothing about Manifest and holds no epoch key.
	// A sealed title leaves it with no title to project, and every way out --
	// a placeholder, an omission, a hard failure -- is a change to a frozen
	// compatibility contract rather than a change to encryption.
	"title": "required by the keyless Beads-compatible projection, which has no epoch key",

	// Identity and authorization. The layer that decides who may act reads
	// these without any epoch key, and must keep being able to.
	"created_by": "authorization reads the actor without a key",
	"assignee":   "assignment routing and worker authorization read it without a key",
	"owner":      "authorization reads the owner without a key",

	// Coordinates. Other records resolve against these, and a reference no
	// keyless reader can follow is a reference to nothing.
	"issue_type":      "a closed typed vocabulary the coordinator branches on",
	"team_id":         "names the team whose key would seal it; sealing it is circular",
	"parent_id":       "a task coordinate the hierarchy resolves without a key",
	"cycle_id":        "a cycle coordinate velocity records resolve without a key",
	"duplicate_of":    "a task coordinate deduplication resolves without a key",
	"superseded_by":   "a task coordinate supersession resolves without a key",
	"template_id":     "template provenance a keyless reader verifies",
	"recurrence_rule": "a canonical rule a keyless scheduler must recompute",
	"project":         "a project coordinate resolved without a key",
	"epic":            "a task coordinate resolved without a key",
	"queue":           "routing the coordinator dispatches on",
	"branch":          "a forge coordinate the automation resolves without a key",

	// Typed non-prose. Sealing turns a value the scheduler compares into an
	// opaque blob, and there is no prose in it to protect.
	"priority":        "the scheduler orders on it",
	"estimate_points": "capacity and velocity arithmetic reads it",
	"created_at":      "typed time the coordinator orders on",
	"updated_at":      "typed time the coordinator orders on",
	"due_at":          "typed time scheduling and escalation read",
	"defer_until":     "typed time scheduling reads",
	"archived_at":     "typed time lifecycle reads",
	"recover_until":   "typed time lifecycle reads",
	"expires_at":      "typed time retention reads",
	"next_occurrence": "typed time recurrence reads",
	"pinned":          "a flag ordering reads",
	"hooked":          "a flag automation reads",
	"assignee_soft":   "materializer lifecycle flag, not prose",
}

// TaskFieldSealable reports whether a task field's value may be sealed.
func TaskFieldSealable(field string) bool {
	_, ok := sealableTaskFields[strings.TrimSpace(field)]
	return ok
}

// TaskFieldSealRefusal returns the recorded reason a field may not be sealed,
// and whether one is recorded.
func TaskFieldSealRefusal(field string) (string, bool) {
	reason, ok := taskFieldSealRefusals[strings.TrimSpace(field)]
	return reason, ok
}

// SealableTaskFields returns the closed sealable vocabulary, sorted.
func SealableTaskFields() []string {
	out := make([]string, 0, len(sealableTaskFields))
	for field := range sealableTaskFields {
		out = append(out, field)
	}
	sort.Strings(out)
	return out
}

// ValidateSealedTaskField checks everything about a sealed task field that can
// be checked without the key.
//
// The field check comes first and is the whole point: it is what stops a client
// sealing a value the merge, the router, or the authorization layer has to
// read. A relay holds no epoch key and still enforces it.
func ValidateSealedTaskField(field string, sealed *SealedContentV1) error {
	name := strings.TrimSpace(field)
	if !TaskFieldSealable(name) {
		if reason, ok := TaskFieldSealRefusal(name); ok {
			return fmt.Errorf("field %q may not be sealed: %s", name, reason)
		}
		return fmt.Errorf("field %q may not be sealed; sealable fields are %s",
			name, strings.Join(SealableTaskFields(), ", "))
	}
	if err := ValidateSealedContent(sealed); err != nil {
		return fmt.Errorf("sealed task field %q: %w", name, err)
	}
	return nil
}
