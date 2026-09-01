package cliapp

import (
	"encoding/json"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"
)

// taskOperationPrefix is the CLI operation prefix for task-scoped mutations,
// as emitted by the method registry (task-create, task-close, ...).
const taskOperationPrefix = "task-"

// validateMutationACKPayload checks that a task acknowledgement carries a
// consistent revision.
//
// A task ACK's event_id and revision must be the same valid event ID: the
// revision is what a subsequent mutation bases itself on, so accepting an ACK
// without one would let a caller build the next mutation on nothing.
// Non-task operations have their own payload shapes and are not checked here.
//
// The prefix is the hyphenated CLI operation name ("task-close"), which is what
// the method registry actually emits; this gate previously tested for "task."
// and so never fired. Every task-* operation that reaches the mutation publish
// path is a task or comment mutation, and both carry event_id/revision.
func validateMutationACKPayload(operation string, raw json.RawMessage) error {
	if !strings.HasPrefix(operation, taskOperationPrefix) {
		return nil
	}
	var result struct {
		EventID  string `json:"event_id"`
		Revision string `json:"revision"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &result) != nil {
		return fmt.Errorf("malformed task ACK result")
	}
	if result.EventID == "" || result.Revision == "" || result.EventID != result.Revision {
		return fmt.Errorf("task ACK is missing a consistent event_id/revision")
	}
	if _, err := gonostr.IDFromHex(result.EventID); err != nil {
		return fmt.Errorf("task ACK contains an invalid revision: %w", err)
	}
	return nil
}

// evidenceIDsFromACK collects the evidence identifiers an acknowledgement
// reports, under any of the accepted key spellings.
func evidenceIDsFromACK(raw json.RawMessage) []string {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	var out []string
	for _, key := range []string{"evidence_id", "evidence_ids", "acceptance_evidence_ids"} {
		value, ok := body[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case string:
			out = append(out, typed)
		case []any:
			for _, item := range typed {
				out = append(out, fmt.Sprint(item))
			}
		}
	}
	return CleanStrings(out)
}
