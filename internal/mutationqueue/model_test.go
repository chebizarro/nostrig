package mutationqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

const testRepository = "30617:14907326f89ebdfc9cfdabe17bd492aa48abbd59ad5d8cc25295760bdf0e5015:fleet-planning"

// newSignedEntry builds a real queue entry from a real ContextVM request and a
// real NIP-59 envelope. The queue's entire safety story rests on stored bytes
// matching stored identifiers, so tests that fabricate those bytes would prove
// nothing.
func newSignedEntry(t *testing.T, operation string, params map[string]any, createdAt time.Time) mutationqueue.Entry {
	t.Helper()
	return newSignedEntryFor(t, gonostr.Generate(), operation, params, createdAt)
}

func newSignedEntryFor(t *testing.T, secret gonostr.SecretKey, operation string,
	params map[string]any, createdAt time.Time) mutationqueue.Entry {
	t.Helper()

	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatalf("build signer: %v", err)
	}
	method, ok := taskfabric.MethodNameForCLIOperation(operation)
	if !ok {
		t.Fatalf("unknown CLI operation %q", operation)
	}
	recipient := gonostr.Generate().Public().Hex()
	request, err := nip34.BuildContextVMCommand(method, recipient, params, createdAt)
	if err != nil {
		t.Fatalf("build ContextVM command: %v", err)
	}
	outer, inner, err := cascontextvm.WrapEventNIP59(
		context.Background(), signer, recipient, request, cascontextvm.StoredGiftWrap)
	if err != nil {
		t.Fatalf("wrap ContextVM command: %v", err)
	}
	innerJSON, err := json.Marshal(inner)
	if err != nil {
		t.Fatalf("encode inner event: %v", err)
	}
	outerJSON, err := json.Marshal(outer)
	if err != nil {
		t.Fatalf("encode gift wrap: %v", err)
	}
	var decoded cascontextvm.Request
	if err := json.Unmarshal([]byte(inner.Content), &decoded); err != nil {
		t.Fatalf("decode ContextVM request: %v", err)
	}
	resource, err := mutationqueue.ResourceFor(operation, params)
	if err != nil {
		t.Fatalf("derive resource: %v", err)
	}
	base, _ := params["base_event_id"].(string)

	return mutationqueue.Entry{
		QueueID:             inner.ID.Hex(),
		CLIOperation:        operation,
		Method:              method,
		Repository:          testRepository,
		Resource:            resource,
		OriginalBaseEventID: base,
		CreatedAt:           createdAt.UTC(),
		SignerPubKey:        inner.PubKey.Hex(),
		InnerEventJSON:      innerJSON,
		GiftWrapEventJSON:   outerJSON,
		RequestEventID:      inner.ID.Hex(),
		PublishedEventID:    outer.ID.Hex(),
		CorrelationID:       strings.Trim(strings.TrimSpace(string(decoded.ID)), "\""),
		State:               mutationqueue.StatePending,
		Version:             1,
	}
}

func updateParams(taskID string) map[string]any {
	return map[string]any{
		"task_id":       taskID,
		"base_event_id": strings.Repeat("a", 64),
		"repo_addr":     testRepository,
		"description":   "written while offline",
	}
}

func TestValidEntryPassesValidation(t *testing.T) {
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_000_000, 0))
	if err := entry.Validate(); err != nil {
		t.Fatalf("a freshly built entry must validate: %v", err)
	}
}

// A queue file an operator or a bug edited must never be republished: the
// stored bytes are the request, so they have to prove their own identifier.
func TestEntryRejectsTamperedRequestBytes(t *testing.T) {
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_000_100, 0))
	var event map[string]any
	if err := json.Unmarshal(entry.InnerEventJSON, &event); err != nil {
		t.Fatalf("decode inner event: %v", err)
	}
	event["content"] = strings.Replace(event["content"].(string), "task-1", "task-9", 1)
	tampered, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("re-encode inner event: %v", err)
	}
	entry.InnerEventJSON = tampered
	if err := entry.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("tampered request bytes must fail integrity, got %v", err)
	}
}

func TestEntryRejectsIdentifierAndSignerMismatch(t *testing.T) {
	base := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_000_200, 0))
	other := newSignedEntry(t, "task-update", updateParams("task-2"), time.Unix(1_700_000_300, 0))

	for name, mutate := range map[string]func(mutationqueue.Entry) mutationqueue.Entry{
		"queue id": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.QueueID = other.QueueID
			e.RequestEventID = other.QueueID
			return e
		},
		"request id": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.RequestEventID = other.QueueID
			return e
		},
		"published id": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.PublishedEventID = other.PublishedEventID
			return e
		},
		"signer": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.SignerPubKey = other.SignerPubKey
			return e
		},
		"correlation": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.CorrelationID = "1"
			return e
		},
		"gift wrap": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.GiftWrapEventJSON = other.GiftWrapEventJSON
			return e
		},
		"method": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.Method = "task/close"
			return e
		},
		"operation": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.CLIOperation = "task-close"
			return e
		},
		"state": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.State = "queued"
			return e
		},
		"version": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.Version = 0
			return e
		},
		"repository": func(e mutationqueue.Entry) mutationqueue.Entry {
			e.Repository = ""
			return e
		},
	} {
		if err := mutate(base).Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
			t.Errorf("%s mismatch must fail integrity, got %v", name, err)
		}
	}
}

// State and its metadata are one fact. An entry that claims a state its data
// cannot support would let inspection report an outcome that never happened.
func TestStateMetadataMustSupportTheState(t *testing.T) {
	now := time.Unix(1_700_001_000, 0).UTC()
	base := newSignedEntry(t, "task-update", updateParams("task-1"), now)

	pendingWithACK := base
	pendingWithACK.ACK = &mutationqueue.Acknowledgement{ReceivedAt: now}
	if err := pendingWithACK.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Errorf("a pending entry must not carry an acknowledgement: %v", err)
	}

	materializedWithoutACK := base
	materializedWithoutACK.State = mutationqueue.StateMaterialized
	materializedWithoutACK.Materialization = &mutationqueue.MaterializationEvidence{At: now}
	if err := materializedWithoutACK.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Errorf("materialization without an acknowledgement must fail: %v", err)
	}

	materializedWithoutEvidence := base
	materializedWithoutEvidence.State = mutationqueue.StateMaterialized
	materializedWithoutEvidence.ACK = &mutationqueue.Acknowledgement{ReceivedAt: now}
	if err := materializedWithoutEvidence.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Errorf("materialization without local evidence must fail: %v", err)
	}

	conflictedWithoutError := base
	conflictedWithoutError.State = mutationqueue.StateConflicted
	if err := conflictedWithoutError.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Errorf("a conflicted entry requires error metadata: %v", err)
	}

	publishedClaimingMaterialization := base
	publishedClaimingMaterialization.State = mutationqueue.StatePublished
	publishedClaimingMaterialization.Materialization = &mutationqueue.MaterializationEvidence{At: now}
	if err := publishedClaimingMaterialization.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Errorf("a published entry must not claim materialization: %v", err)
	}
}

func TestClosedStateMachine(t *testing.T) {
	allowed := map[mutationqueue.State][]mutationqueue.State{
		mutationqueue.StatePending: {
			mutationqueue.StatePending, mutationqueue.StatePublished,
			mutationqueue.StateConflicted, mutationqueue.StateRejected,
		},
		mutationqueue.StatePublished: {
			mutationqueue.StatePublished, mutationqueue.StateMaterialized,
			mutationqueue.StateConflicted, mutationqueue.StateRejected,
		},
		mutationqueue.StateMaterialized: nil,
		mutationqueue.StateConflicted:   nil,
		mutationqueue.StateRejected:     nil,
	}
	all := []mutationqueue.State{
		mutationqueue.StatePending, mutationqueue.StatePublished,
		mutationqueue.StateMaterialized, mutationqueue.StateConflicted, mutationqueue.StateRejected,
	}
	for from, targets := range allowed {
		permitted := map[mutationqueue.State]bool{}
		for _, target := range targets {
			permitted[target] = true
		}
		for _, to := range all {
			if got := from.CanTransitionTo(to); got != permitted[to] {
				t.Errorf("%s -> %s = %v, want %v", from, to, got, permitted[to])
			}
		}
		if from.Terminal() != (len(targets) == 0) {
			t.Errorf("%s terminal = %v", from, from.Terminal())
		}
	}
	if mutationqueue.State("invented").CanTransitionTo(mutationqueue.StatePending) {
		t.Error("an unknown state must not transition anywhere")
	}
}

// Persisted diagnostics are rendered to operators and shipped in bug reports,
// so anything shaped like signer material must never survive into the file.
func TestSanitizeMessageRedactsAndBounds(t *testing.T) {
	redacted := mutationqueue.SanitizeMessage("publish failed for nsec1abcdefghijklmnop using relay")
	if strings.Contains(redacted, "nsec1") {
		t.Fatalf("secret material survived sanitisation: %q", redacted)
	}
	if !strings.Contains(redacted, "[redacted]") {
		t.Fatalf("expected a redaction marker, got %q", redacted)
	}
	if got := mutationqueue.SanitizeMessage("line\x00one\nline\ttwo"); got != "lineone line two" {
		t.Fatalf("control characters survived: %q", got)
	}
	long := mutationqueue.SanitizeMessage(strings.Repeat("x", 4000))
	if len([]rune(long)) > 401 {
		t.Fatalf("message was not bounded: %d runes", len([]rune(long)))
	}
	failure := mutationqueue.NewSafeError("remote_rejected", "policy", "denied\nby policy", time.Unix(1, 0))
	if failure.Message != "denied by policy" {
		t.Fatalf("safe error message = %q", failure.Message)
	}
}

func TestDocumentRejectsDuplicatesAndBrokenLineage(t *testing.T) {
	entry := newSignedEntry(t, "task-update", updateParams("task-1"), time.Unix(1_700_002_000, 0))
	duplicate := mutationqueue.Document{Schema: mutationqueue.SchemaV1, Entries: []mutationqueue.Entry{entry, entry}}
	if err := duplicate.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("duplicate queue ids must fail integrity, got %v", err)
	}

	replacement := newSignedEntry(t, "task-update", updateParams("task-1b"), time.Unix(1_700_002_100, 0))
	dangling := entry
	dangling.State = mutationqueue.StateConflicted
	dangling.LastError = &mutationqueue.SafeError{Code: "conflict", Message: "stale base", OccurredAt: time.Unix(1_700_002_050, 0)}
	dangling.SupersededBy = replacement.QueueID
	if err := (mutationqueue.Document{Schema: mutationqueue.SchemaV1, Entries: []mutationqueue.Entry{dangling}}).Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("a dangling supersede link must fail integrity, got %v", err)
	}

	oneWay := mutationqueue.Document{Schema: mutationqueue.SchemaV1, Entries: []mutationqueue.Entry{dangling, replacement}}
	if err := oneWay.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("a one-way rebase link must fail integrity, got %v", err)
	}

	linked := replacement
	linked.Rebases = []string{dangling.QueueID}
	if err := (mutationqueue.Document{Schema: mutationqueue.SchemaV1, Entries: []mutationqueue.Entry{dangling, linked}}).Validate(); err != nil {
		t.Fatalf("a two-way rebase link must validate: %v", err)
	}
}

func TestDocumentRejectsUnknownSchema(t *testing.T) {
	document := mutationqueue.Document{Schema: "manifest.mutation-queue.v9"}
	if err := document.Validate(); !errors.Is(err, mutationqueue.ErrIntegrity) {
		t.Fatalf("an unknown schema must fail integrity, got %v", err)
	}
}
