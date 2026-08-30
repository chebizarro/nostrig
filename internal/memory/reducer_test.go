package memory_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/memory"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestReducerConvergesAcrossArrivalPermutations(t *testing.T) {
	fixture := newMemoryFixture(t)
	root := fixture.event(t, 10, nil, fixture.remember("root"))
	left := fixture.event(t, 20, []string{root.ID.Hex()}, fixture.remember("left"))
	right := fixture.event(t, 20, []string{root.ID.Hex()}, fixture.remember("right"))
	orders := [][]*gonostr.Event{
		{root, left, right}, {root, right, left}, {left, root, right},
		{left, right, root}, {right, root, left}, {right, left, root},
	}
	var wantSnapshot, wantBasis []byte
	for index, order := range orders {
		reducer := fixture.reducer(t)
		for _, event := range order {
			result := reducer.Apply(event)
			if result.Status != memory.ApplyApplied && result.Status != memory.ApplyPendingParent {
				t.Fatalf("order %d apply %s: %#v", index, event.ID.Hex(), result)
			}
		}
		snapshot, err := reducer.Snapshot(fixture.policy, fixture.policyEventID)
		if err != nil {
			t.Fatal(err)
		}
		basis, err := reducer.ExportReplayBasis()
		if err != nil {
			t.Fatal(err)
		}
		snapshotRaw, _ := json.Marshal(snapshot)
		basisRaw, _ := json.Marshal(basis)
		if index == 0 {
			wantSnapshot, wantBasis = snapshotRaw, basisRaw
			continue
		}
		if !bytes.Equal(snapshotRaw, wantSnapshot) || !bytes.Equal(basisRaw, wantBasis) {
			t.Fatalf("order %d diverged\nsnapshot=%s\nwant=%s\nbasis=%s\nwant=%s", index, snapshotRaw, wantSnapshot, basisRaw, wantBasis)
		}
	}
}

func TestReducerDuplicateAndConflictingEventReuse(t *testing.T) {
	fixture := newMemoryFixture(t)
	event := fixture.event(t, 10, nil, fixture.remember("body"))
	reducer := fixture.reducer(t)
	if got := reducer.Apply(event); got.Status != memory.ApplyApplied {
		t.Fatalf("initial apply: %#v", got)
	}
	if got := reducer.Apply(event); got.Status != memory.ApplyDuplicate || got.CurrentChanged {
		t.Fatalf("duplicate apply: %#v", got)
	}
	tampered := *event
	tampered.Content = strings.Replace(event.Content, `"body":"body"`, `"body":"other"`, 1)
	if got := reducer.Apply(&tampered); got.Status != memory.ApplyRejected || got.RejectionCode != memory.RejectionConflictingEventReuse {
		t.Fatalf("conflicting reuse: %#v", got)
	}
}

func TestReducerCausalDescendantBeatsAncestorTimestamp(t *testing.T) {
	fixture := newMemoryFixture(t)
	root := fixture.event(t, 100, nil, fixture.remember("ancestor"))
	child := fixture.event(t, 5, []string{root.ID.Hex()}, fixture.remember("descendant"))
	reducer := fixture.reducer(t)
	if got := reducer.Apply(root); got.Status != memory.ApplyApplied {
		t.Fatalf("root: %#v", got)
	}
	if got := reducer.Apply(child); got.Status != memory.ApplyApplied {
		t.Fatalf("child: %#v", got)
	}
	snapshot, err := reducer.Snapshot(fixture.policy, fixture.policyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Body != "descendant" || snapshot.WinnerEventID != child.ID.Hex() || snapshot.UpdatedAt != 5 {
		t.Fatalf("causal descendant did not win: %#v", snapshot)
	}
}

func TestReducerForgetBlocksStaleRememberAndCausalRememberRecreates(t *testing.T) {
	fixture := newMemoryFixture(t)
	root := fixture.event(t, 10, nil, fixture.remember("root"))
	forget := fixture.event(t, 20, []string{root.ID.Hex()}, fixture.forget())
	stale := fixture.event(t, 100, []string{root.ID.Hex()}, fixture.remember("stale"))
	reducer := fixture.reducer(t)
	for _, event := range []*gonostr.Event{stale, root, forget} {
		result := reducer.Apply(event)
		if result.Status != memory.ApplyApplied && result.Status != memory.ApplyPendingParent {
			t.Fatalf("apply %s: %#v", event.ID.Hex(), result)
		}
	}
	tombstone, err := reducer.Snapshot(fixture.policy, fixture.policyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if !tombstone.Deleted || tombstone.WinnerEventID != forget.ID.Hex() || tombstone.Body != "" || tombstone.Sensitivity != "" {
		t.Fatalf("forget did not produce a content-free tombstone: %#v", tombstone)
	}

	recreate := fixture.event(t, 30, []string{forget.ID.Hex()}, fixture.remember("recreated"))
	if got := reducer.Apply(recreate); got.Status != memory.ApplyApplied {
		t.Fatalf("recreate: %#v", got)
	}
	current, err := reducer.Snapshot(fixture.policy, fixture.policyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Deleted || current.Body != "recreated" || current.WinnerEventID != recreate.ID.Hex() {
		t.Fatalf("causal recreation failed: %#v", current)
	}
}

func TestReducerPendingReleaseAndReplayBasisRoundTrip(t *testing.T) {
	fixture := newMemoryFixture(t)
	root := fixture.event(t, 10, nil, fixture.remember("root"))
	child := fixture.event(t, 20, []string{root.ID.Hex()}, fixture.remember("child"))
	reducer := fixture.reducer(t)
	pending := reducer.Apply(child)
	if pending.Status != memory.ApplyPendingParent || len(pending.MissingParents) != 1 || pending.MissingParents[0] != root.ID.Hex() {
		t.Fatalf("pending result: %#v", pending)
	}
	if _, err := reducer.Snapshot(fixture.policy, fixture.policyEventID); err == nil {
		t.Fatal("pending-only reducer produced a snapshot")
	}
	if applied := reducer.Apply(root); applied.Status != memory.ApplyApplied || !applied.CurrentChanged {
		t.Fatalf("parent release: %#v", applied)
	}
	snapshot, err := reducer.Snapshot(fixture.policy, fixture.policyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Body != "child" || snapshot.WinnerEventID != child.ID.Hex() {
		t.Fatalf("pending child was not released: %#v", snapshot)
	}
	basis, err := reducer.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := memory.Restore(snapshot, &basis)
	if err != nil {
		t.Fatal(err)
	}
	restoredSnapshot, err := restored.Snapshot(fixture.policy, fixture.policyEventID)
	if err != nil {
		t.Fatal(err)
	}
	restoredBasis, err := restored.ExportReplayBasis()
	if err != nil {
		t.Fatal(err)
	}
	wantSnapshot, _ := json.Marshal(snapshot)
	gotSnapshot, _ := json.Marshal(restoredSnapshot)
	wantBasis, _ := json.Marshal(basis)
	gotBasis, _ := json.Marshal(restoredBasis)
	if !bytes.Equal(wantSnapshot, gotSnapshot) || !bytes.Equal(wantBasis, gotBasis) {
		t.Fatalf("restore changed canonical state\nsnapshot=%s\nwant=%s\nbasis=%s\nwant=%s", gotSnapshot, wantSnapshot, gotBasis, wantBasis)
	}

	bounded, err := memory.Restore(snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundedSnapshot, err := bounded.Snapshot(fixture.policy, fixture.policyEventID)
	if err != nil {
		t.Fatal(err)
	}
	if boundedSnapshot.Completeness != protocol.MemoryCompletenessBoundedIncomplete || !boundedSnapshot.MissingSeedProvenance {
		t.Fatalf("snapshot-only restore was not downgraded: %#v", boundedSnapshot)
	}
	later := fixture.event(t, 30, []string{child.ID.Hex()}, fixture.remember("later"))
	if got := bounded.Apply(later); got.Status != memory.ApplyRejected || got.RejectionCode != memory.RejectionMissingSeedProvenance {
		t.Fatalf("snapshot-only reducer accepted incremental operation: %#v", got)
	}
}

type memoryFixture struct {
	signer        gonostr.SecretKey
	repository    string
	policy        string
	policyEventID string
	memoryID      string
}

func newMemoryFixture(t *testing.T) memoryFixture {
	t.Helper()
	signer := gonostr.Generate()
	repository := "30617:" + signer.Public().Hex() + ":memory-reducer-tests"
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + signer.Public().Hex() + ":" + d
	identity := protocol.MemoryAppendPayload{Key: "facts", Scope: protocol.MemoryScopePersonal, Owner: signer.Public().Hex()}
	memoryID, err := memory.ID(repository, identity)
	if err != nil {
		t.Fatal(err)
	}
	return memoryFixture{signer: signer, repository: repository, policy: policy, policyEventID: strings.Repeat("2", 64), memoryID: memoryID}
}

func (fixture memoryFixture) reducer(t *testing.T) *memory.Reducer {
	t.Helper()
	reducer, err := memory.New(fixture.repository, fixture.memoryID)
	if err != nil {
		t.Fatal(err)
	}
	return reducer
}

func (fixture memoryFixture) remember(body string) protocol.MemoryAppendPayload {
	return protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		MemoryID: fixture.memoryID, Key: "facts", Scope: protocol.MemoryScopePersonal,
		Owner: fixture.signer.Public().Hex(), Body: body, Tags: []string{"fact"},
		Sensitivity: protocol.MemorySensitivityInternal,
	}
}

func (fixture memoryFixture) forget() protocol.MemoryAppendPayload {
	return protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionForget,
		MemoryID: fixture.memoryID, Key: "facts", Scope: protocol.MemoryScopePersonal,
		Owner: fixture.signer.Public().Hex(),
	}
}

func (fixture memoryFixture) event(t *testing.T, createdAt int64, parents []string, payload protocol.MemoryAppendPayload) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: fixture.repository, Policy: fixture.policy, PolicyEventID: fixture.policyEventID,
		Parents: append([]string(nil), parents...), Value: raw,
	}
	event, err := manifestnostr.BuildManifestOperationEvent(operation, time.Unix(createdAt, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(fixture.signer); err != nil {
		t.Fatal(err)
	}
	return event
}
