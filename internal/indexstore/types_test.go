package indexstore

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestEnumStringStability(t *testing.T) {
	values := map[any]string{
		DispositionApplied:               "applied",
		DispositionPendingParent:         "pending_parent",
		DispositionAuthorizationPending:  "authorization_pending",
		DispositionCheckpointSelected:    "checkpoint_selected",
		DispositionCheckpointRetained:    "checkpoint_retained",
		DispositionRejectedAuthorization: "rejected_authorization",
		DispositionRejectedMaterializer:  "rejected_materializer",
		RejectStageRawBounds:             "raw_bounds",
		RejectStageNIP01ID:               "nip01_id",
		RejectStageNIP01Signature:        "nip01_signature",
		RejectStageProtocolStructure:     "protocol_structure",
		RejectStageProtocolVersion:       "protocol_version",
		RejectStageAdmissionInstant:      "admission_instant",
		ReasonFutureAdmissionInstant:     "future_admission_instant",
		RawEncodingExactRelayWire:        "exact_relay_wire",
		RawEncodingCanonicalNostrJSON:    "canonical_nostr_json",
		CompletenessComplete:             "complete",
		CompletenessStale:                "stale",
		CompletenessPendingParents:       "pending_parents",
		CompletenessBoundedIncomplete:    "bounded_incomplete",
	}
	for value, want := range values {
		if got := stringValue(value); got != want {
			t.Errorf("%T string = %q, want %q", value, got, want)
		}
	}
}

func stringValue(value any) string {
	encoded, _ := json.Marshal(value)
	return strings.Trim(string(encoded), `"`)
}

func TestCanonicalTaskRecordPermutationStable(t *testing.T) {
	id1 := strings.Repeat("1", 64)
	id2 := strings.Repeat("2", 64)
	key := TaskKey{Repository: "30617:owner:repo", TaskID: "task-1"}
	conflictA := ConflictRecord{
		Kind: materializer.ConflictScalar, Field: "title",
		WinnerEventID: id2, LoserEventID: id1,
		CanonicalJSON: json.RawMessage(`{"z":2,"a":1}`),
	}
	conflictB := ConflictRecord{
		Kind: materializer.ConflictSetElement, Field: "labels", ElementID: "bug",
		WinnerEventID: id1, LoserEventID: id2,
		CanonicalJSON: json.RawMessage(`{"value":[2,1]}`),
	}
	depA := DependencyRecord{Source: key, EdgeID: "edge-b", TargetTaskID: "task-3", Type: "blocks", CanonicalJSON: json.RawMessage(`{"target":"task-3","id":"edge-b"}`)}
	depB := DependencyRecord{Source: key, EdgeID: "edge-a", TargetTaskID: "task-2", Type: "blocks", CanonicalJSON: json.RawMessage(`{"id":"edge-a","target":"task-2"}`)}
	pendingA := PendingRecord{EventID: id2, Task: key, Reason: ReasonMissingParent, MissingParents: []string{id2, id1, id1}}
	pendingB := PendingRecord{EventID: id1, Task: key, Reason: ReasonMissingParent, MissingParents: []string{id2}}

	first := TaskRecord{
		Key: key, ProjectionGeneration: "generation-a", RowRevision: 3,
		CheckpointJSON:           json.RawMessage(`{"z":2,"a":{"y":2,"x":1}}`),
		ReplayBasisJSON:          json.RawMessage(`{"nodes":[],"version":"v1"}`),
		Frontier:                 []string{id2, id1, id1},
		Conflicts:                []ConflictRecord{conflictA, conflictB},
		Dependencies:             []DependencyRecord{depA, depB},
		Pending:                  []PendingRecord{pendingA, pendingB},
		MaterializerCompleteness: CompletenessPendingParents,
		ProtocolVersion:          "v3", MaterializerVersion: "m1",
	}
	second := first
	second.ProjectionGeneration = "generation-b"
	second.RowRevision = 99
	second.CheckpointJSON = json.RawMessage(`{"a":{"x":1,"y":2},"z":2}`)
	second.ReplayBasisJSON = json.RawMessage(`{"version":"v1","nodes":[]}`)
	second.Frontier = []string{id1, id2}
	second.Conflicts = []ConflictRecord{conflictB, conflictA}
	second.Dependencies = []DependencyRecord{depB, depA}
	second.Pending = []PendingRecord{pendingB, pendingA}

	gotFirst, err := CanonicalTaskRecord(first)
	if err != nil {
		t.Fatal(err)
	}
	gotSecond, err := CanonicalTaskRecord(second)
	if err != nil {
		t.Fatal(err)
	}
	if gotFirst.ProjectionRevision != gotSecond.ProjectionRevision {
		t.Fatalf("projection revisions differ: %s != %s", gotFirst.ProjectionRevision, gotSecond.ProjectionRevision)
	}
	if !reflect.DeepEqual(gotFirst.Frontier, []string{id1, id2}) {
		t.Fatalf("frontier not canonical: %#v", gotFirst.Frontier)
	}
	if !reflect.DeepEqual(gotFirst.Frontier, gotSecond.Frontier) ||
		!reflect.DeepEqual(gotFirst.Conflicts, gotSecond.Conflicts) ||
		!reflect.DeepEqual(gotFirst.Dependencies, gotSecond.Dependencies) ||
		!reflect.DeepEqual(gotFirst.Pending, gotSecond.Pending) {
		t.Fatal("canonical child projections differ by input order")
	}
	if gotFirst.PendingCount != 2 || !reflect.DeepEqual(gotFirst.Pending[1].MissingParents, []string{id1, id2}) {
		t.Fatalf("pending projection not canonical: %#v", gotFirst.Pending)
	}
}

func TestCanonicalTaskRecordCommentPermutationStable(t *testing.T) {
	key := TaskKey{Repository: "repo", TaskID: "task-comments"}
	firstID := strings.Repeat("1", 64)
	secondID := strings.Repeat("2", 64)
	first, err := NewCommentRecord(key, materializer.CommentRecord{
		ID: firstID, Mode: protocol.CommentModeComment, Creator: strings.Repeat("a", 64),
		CreatedAt: 2, CurrentRevisionID: firstID, Body: "first", Format: protocol.CommentFormatPlain, SortOrdinal: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewCommentRecord(key, materializer.CommentRecord{
		ID: secondID, Mode: protocol.CommentModeNote, Creator: strings.Repeat("b", 64),
		CreatedAt: 1, CurrentRevisionID: secondID, Body: "second", Format: protocol.CommentFormatPlain, SortOrdinal: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	firstRevision, err := NewCommentRevisionRecord(key, materializer.CommentRevision{
		CommentID: firstID, RevisionEventID: firstID, Action: protocol.CommentActionCreate,
		Mode: protocol.CommentModeComment, Signer: first.Creator, CreatedAt: 2,
		Body: "first", Format: protocol.CommentFormatPlain, RevisionOrdinal: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	secondRevision, err := NewCommentRevisionRecord(key, materializer.CommentRevision{
		CommentID: secondID, RevisionEventID: secondID, Action: protocol.CommentActionCreate,
		Mode: protocol.CommentModeNote, Signer: second.Creator, CreatedAt: 1,
		Body: "second", Format: protocol.CommentFormatPlain, RevisionOrdinal: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	one, err := CanonicalTaskRecord(TaskRecord{Key: key, Comments: []CommentRecord{first, second}, CommentRevisions: []CommentRevisionRecord{firstRevision, secondRevision}})
	if err != nil {
		t.Fatal(err)
	}
	two, err := CanonicalTaskRecord(TaskRecord{Key: key, Comments: []CommentRecord{second, first}, CommentRevisions: []CommentRevisionRecord{secondRevision, firstRevision}})
	if err != nil {
		t.Fatal(err)
	}
	if one.CommentsDigest != two.CommentsDigest || one.CommentRevisionsDigest != two.CommentRevisionsDigest || one.ProjectionRevision != two.ProjectionRevision {
		t.Fatalf("comment projection not permutation stable:\n%#v\n%#v", one, two)
	}
	if one.Comments[0].ID != secondID || len(one.CommentRevisions) != 2 {
		t.Fatalf("comment ordering = %#v revisions=%#v", one.Comments, one.CommentRevisions)
	}
	broken := firstRevision
	broken.CommentID = strings.Repeat("f", 64)
	if _, err := CanonicalTaskRecord(TaskRecord{Key: key, Comments: []CommentRecord{first}, CommentRevisions: []CommentRevisionRecord{broken}}); err == nil {
		t.Fatal("revision without current comment accepted")
	}
}

func TestCanonicalAuthorizationDecisionStable(t *testing.T) {
	decision := materializer.AuthorizationDecision{
		Outcome:      materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
	}
	firstJSON, firstDigest, err := CanonicalAuthorizationDecision(decision)
	if err != nil {
		t.Fatal(err)
	}
	secondJSON, secondDigest, err := CanonicalAuthorizationDecision(decision)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstJSON) != string(secondJSON) || firstDigest != secondDigest || firstDigest != DigestBytes(firstJSON) {
		t.Fatal("authorization decision encoding is not stable")
	}
}

func TestRejectedInputIdentityNeverUsesClaimedID(t *testing.T) {
	claimed := strings.Repeat("a", 64)
	one := RejectedInputRecord{RawDigest: DigestBytes([]byte("one")), ClaimedID: claimed}
	two := RejectedInputRecord{RawDigest: DigestBytes([]byte("two")), ClaimedID: claimed}
	if one.AuditKey() == claimed || two.AuditKey() == claimed {
		t.Fatal("rejected input key trusted the claimed event ID")
	}
	if one.AuditKey() == two.AuditKey() {
		t.Fatal("distinct raw inputs collided because they shared a claimed ID")
	}
}

func TestSortedUniqueStringsBoundaryIDs(t *testing.T) {
	if got, want := SortedUniqueStrings([]string{"b", "a", "b"}), []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sorted boundary IDs = %#v, want %#v", got, want)
	}
}
