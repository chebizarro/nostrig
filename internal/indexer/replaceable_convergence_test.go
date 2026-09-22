package indexer

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// TestReplaceableConvergenceLiveVsRebuildSameSecond feeds two revisions of one
// replaceable entity that share a created_at through BOTH the live fold and a
// full-history rebuild and asserts they select the same NIP-01 winner (lowest
// event id on the tie) and produce the same projection digest.
//
// Before nostrig-1lnx the tree was green precisely because no fixture did this:
// the live fold used replaceableEntityWins (lowest id) while the rebuild
// hand-rolled an ascending sort + last element (highest id), so a same-second
// pair resolved one way live and the other on rebuild -- a divergent
// ProjectionDigest and, on a generation swap, a silently flipped authorization
// outcome. The durable floor comparisons had the same inversion and could reject
// the NIP-01 winner as ReasonPolicyBelowFloor and wedge the repository.
//
// This test fails if ANY single site involved is reverted to highest-id-on-tie:
//   - processPolicy live fold (replaceableEntityWins)
//   - rebuildPolicyProjections winner selection
//   - policyFloorAllows (indexer) / sqlcore floorAtOrAbove (the durable floor)
//
// It ingests the higher-id revision FIRST so the floor is pinned to it, then the
// lower-id (NIP-01) winner: with the old highest-id floor ratchet the second
// ingest is rejected below floor and never becomes current.
func TestReplaceableConvergenceLiveVsRebuildSameSecond(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	idx, store := newTestIndexer(t, authorizer, nil, nil)
	ctx := context.Background()

	var owner gonostr.SecretKey
	owner[31] = 71
	var authorityA gonostr.SecretKey
	authorityA[31] = 72
	var authorityB gonostr.SecretKey
	authorityB[31] = 73
	repository := "30617:" + owner.Public().Hex() + ":manifest"

	// Two revisions of the same entity ("current"), same created_at, different
	// content (different coordination authority) so they have distinct event ids.
	const sameSecond = int64(10)
	revA := signedRepositoryPolicyEvent(t, repository, owner, sameSecond, authorityA.Public().Hex())
	revB := signedRepositoryPolicyEvent(t, repository, owner, sameSecond, authorityB.Public().Hex())
	if revA.ID.Hex() == revB.ID.Hex() {
		t.Fatal("test setup: the two revisions must have distinct event ids")
	}

	// NIP-01 keeps the LOWEST event id on an equal created_at.
	lower, higher := revA, revB
	if higher.ID.Hex() < lower.ID.Hex() {
		lower, higher = revB, revA
	}
	wantWinner := lower.ID.Hex()

	// Ingest the higher-id revision first so the floor is pinned to it, then the
	// lower-id NIP-01 winner. Both must apply; the second exercises the floor
	// gate that the pre-fix highest-id ratchet would have wedged.
	first, err := idx.Ingest(ctx, policyEnvelope(t, higher))
	if err != nil || first.Status != IngestApplied {
		t.Fatalf("higher-id ingest: status=%s err=%v", first.Status, err)
	}
	second, err := idx.Ingest(ctx, policyEnvelope(t, lower))
	if err != nil || second.Status != IngestApplied {
		t.Fatalf("lower-id (NIP-01 winner) ingest: status=%s err=%v (a highest-id floor ratchet rejects it below floor)", second.Status, err)
	}

	liveProjection, found := readPolicyProjection(t, store, repository)
	if !found {
		t.Fatal("live projection missing after ingest")
	}
	if liveProjection.EventID != wantWinner {
		t.Fatalf("live winner = %s, want lowest-id revision %s (highest-id-on-tie regression)", liveProjection.EventID, wantWinner)
	}
	liveFloor, found := readPolicyFloor(t, store, repository)
	if !found || liveFloor.EventID != wantWinner {
		t.Fatalf("live floor = %+v found=%v, want event id %s (floor must track the NIP-01 winner)", liveFloor, found, wantWinner)
	}
	liveDigest := liveProjection.ProjectionDigest

	// Now rebuild from the same retained inputs and require identical resolution.
	result, err := idx.RebuildRepository(ctx, repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}

	rebuiltProjection, found := readPolicyProjection(t, store, repository)
	if !found {
		t.Fatal("rebuilt projection missing")
	}
	if rebuiltProjection.EventID != wantWinner {
		t.Fatalf("rebuild winner = %s, want lowest-id revision %s (rebuild diverged from live fold)", rebuiltProjection.EventID, wantWinner)
	}
	if rebuiltProjection.ProjectionDigest != liveDigest {
		t.Fatalf("projection digest diverged: live=%s rebuild=%s", liveDigest, rebuiltProjection.ProjectionDigest)
	}
	rebuiltFloor, found := readPolicyFloor(t, store, repository)
	if !found || rebuiltFloor.EventID != wantWinner {
		t.Fatalf("rebuilt floor = %+v found=%v, want event id %s", rebuiltFloor, found, wantWinner)
	}
}

// TestFormulaConvergenceLiveVsRebuildSameSecond is the formula sibling of the
// policy convergence test above. Formula is a kind-30910 replaceable entity whose
// web mirror (projectEntity -> supersedes()) resolves a created_at tie to the
// LOWEST event id. This feeds two same-second, different-content revisions of one
// formula coordinate through BOTH the live fold and a full rebuild and asserts each
// selects the lowest-id (NIP-01) winner with an identical projection digest.
//
// It fails if EITHER the live processFormula fold OR the
// rebuildFormulaMoleculeGateProjections formula case is reverted to
// highest-id-on-tie. Unlike policy, no cross-generation guard or floor ratchet
// covers formulas, so a partial revert would otherwise activate a divergent digest
// silently; there is likewise no formula floor, so only the projection winner and
// digest are asserted (nostrig-9xac).
func TestFormulaConvergenceLiveVsRebuildSameSecond(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	idx, _ := newTestIndexer(t, authorizer, nil, nil)
	ctx := context.Background()

	const sameSecond = int64(10)
	key := indexstore.FormulaKey{Repository: testRepository, FormulaID: "build"}

	// Two revisions of the same formula coordinate (same author, same FormulaID,
	// same created_at) with different content, so they carry distinct event ids.
	revA := signedFormulaRevision(t, "Build A", sameSecond)
	revB := signedFormulaRevision(t, "Build B", sameSecond)
	if revA.ID.Hex() == revB.ID.Hex() {
		t.Fatal("test setup: the two revisions must have distinct event ids")
	}

	// NIP-01 keeps the LOWEST event id on an equal created_at.
	lower, higher := revA, revB
	if higher.ID.Hex() < lower.ID.Hex() {
		lower, higher = revB, revA
	}
	wantWinner := lower.ID.Hex()

	// Ingest the higher-id revision first, then the lower-id NIP-01 winner: with a
	// highest-id-on-tie regression the second ingest would not become current.
	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: higher}); err != nil {
		t.Fatalf("higher-id ingest: %v", err)
	}
	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: lower}); err != nil {
		t.Fatalf("lower-id (NIP-01 winner) ingest: %v", err)
	}

	liveRecord, found, err := idx.Formula(ctx, key)
	if err != nil || !found {
		t.Fatalf("live formula projection missing: found=%v err=%v", found, err)
	}
	if liveRecord.EventID != wantWinner {
		t.Fatalf("live winner = %s, want lowest-id revision %s (highest-id-on-tie regression)", liveRecord.EventID, wantWinner)
	}
	liveDigest := liveRecord.ProjectionDigest

	// Rebuild from the same retained inputs and require identical resolution.
	result, err := idx.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}

	rebuiltRecord, found, err := idx.Formula(ctx, key)
	if err != nil || !found {
		t.Fatalf("rebuilt formula projection missing: found=%v err=%v", found, err)
	}
	if rebuiltRecord.EventID != wantWinner {
		t.Fatalf("rebuild winner = %s, want lowest-id revision %s (rebuild diverged from live fold)", rebuiltRecord.EventID, wantWinner)
	}
	if rebuiltRecord.ProjectionDigest != liveDigest {
		t.Fatalf("projection digest diverged: live=%s rebuild=%s", liveDigest, rebuiltRecord.ProjectionDigest)
	}
}

// TestMoleculeConvergenceLiveVsRebuildSameRevision feeds two runs for one
// molecule-run coordinate at the SAME lifecycle revision but with different
// content through BOTH the live fold and a full rebuild and asserts they select
// the same run and projection digest (nostrig-38sr).
//
// Molecule-run resolution is a lifecycle-progression fold, not a replaceable
// created_at/id tie-break: content is pinned at a lifecycle revision and a
// same-revision content change is a molecule_plan_conflict the live
// processMoleculeRun fold rejects (docs/designs/formula-molecule-runtime-contract
// .md: "Molecule runs reject plan changes and non-monotonic lifecycle
// revisions"). The rebuild walk previously advanced its winner on a permissive
// '>=' lifecycle-revision comparison, so it climbed to the rejected same-revision
// run and a full rebuild converged on different molecule state than live ingest
// produced. Both folds now share moleculeRunSupersedes; this test fails if either
// site is reverted to a hand-rolled walk that accepts the same-revision loser.
func TestMoleculeConvergenceLiveVsRebuildSameRevision(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	idx, _ := newTestIndexer(t, authorizer, nil, nil)
	ctx := context.Background()

	const sameSecond = int64(10)
	key := indexstore.MoleculeRunKey{Repository: testRepository, RunID: "run-1"}

	// Two runs for the same coordinate at the same lifecycle revision with different
	// content (distinct instance keys), so they carry distinct event ids.
	revA := signedMoleculeRunRevision(t, "instance-a", sameSecond)
	revB := signedMoleculeRunRevision(t, "instance-b", sameSecond)
	if revA.ID.Hex() == revB.ID.Hex() {
		t.Fatal("test setup: the two revisions must have distinct event ids")
	}

	// The live fold keeps the first accepted run at a revision and rejects a later
	// same-revision content change, so the ascending-sorted rebuild converges on the
	// lowest-id run. Ingest the lower-id run first so it is the incumbent; the
	// higher-id run is the rejected conflict. A rebuild that walked forward with '>='
	// would instead climb to the higher id and diverge.
	lower, higher := revA, revB
	if higher.ID.Hex() < lower.ID.Hex() {
		lower, higher = revB, revA
	}
	wantWinner := lower.ID.Hex()

	first, err := idx.Ingest(ctx, SourceEnvelope{Event: lower})
	if err != nil || first.Status != IngestApplied {
		t.Fatalf("lower-id ingest: status=%s err=%v", first.Status, err)
	}
	second, err := idx.Ingest(ctx, SourceEnvelope{Event: higher})
	if err != nil {
		t.Fatalf("higher-id ingest: %v", err)
	}
	if second.Status != IngestRejected {
		t.Fatalf("higher-id same-revision run status = %s, want rejected (the live fold pins revision content)", second.Status)
	}

	liveRecord, found, err := idx.MoleculeRun(ctx, key)
	if err != nil || !found {
		t.Fatalf("live molecule projection missing: found=%v err=%v", found, err)
	}
	if liveRecord.EventID != wantWinner {
		t.Fatalf("live winner = %s, want first-ingested revision %s", liveRecord.EventID, wantWinner)
	}
	liveDigest := liveRecord.ProjectionDigest

	// Rebuild from the same retained inputs and require identical resolution.
	result, err := idx.RebuildRepository(ctx, testRepository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}

	rebuiltRecord, found, err := idx.MoleculeRun(ctx, key)
	if err != nil || !found {
		t.Fatalf("rebuilt molecule projection missing: found=%v err=%v", found, err)
	}
	if rebuiltRecord.EventID != wantWinner {
		t.Fatalf("rebuild winner = %s, want %s (rebuild diverged from the live molecule fold)", rebuiltRecord.EventID, wantWinner)
	}
	if rebuiltRecord.ProjectionDigest != liveDigest {
		t.Fatalf("projection digest diverged: live=%s rebuild=%s", liveDigest, rebuiltRecord.ProjectionDigest)
	}
}

func signedMoleculeRunRevision(t *testing.T, instanceKey string, createdAt int64) *gonostr.Event {
	t.Helper()
	run := protocol.MoleculeRunV1{
		Schema: protocol.SchemaMoleculeRunV1, Repository: testRepository, RunID: "run-1",
		InstanceKey: instanceKey, FormulaID: "formula", FormulaRevision: strings.Repeat("1", 64),
		ProtoDigest: strings.Repeat("2", 64), PlanDigest: strings.Repeat("3", 64),
		Category: protocol.FormulaCategoryWork, Mode: protocol.MoleculeModePersistent,
		Lifecycle: protocol.MoleculeLifecyclePreparing, LifecycleRevision: 1, CreatedAt: createdAt,
		RootTaskID: "task",
		Steps:      []protocol.MoleculeStepBindingV1{{StepKey: "root", TaskID: "task", Queue: "default", TemplateID: "template"}},
		Edges:      []protocol.MoleculeEdgeBindingV1{},
	}
	event, err := nip34.BuildMoleculeRunEntityEvent(run, time.Unix(createdAt, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign([32]byte{7}); err != nil {
		t.Fatal(err)
	}
	return event
}

func signedFormulaRevision(t *testing.T, name string, createdAt int64) *gonostr.Event {
	t.Helper()
	formula, err := protocol.CanonicalFormulaV1(protocol.FormulaV1{Schema: protocol.SchemaFormulaV1, FormulaID: "build", Name: name, Category: protocol.FormulaCategoryWork, Steps: []protocol.FormulaStepV1{{Key: "root", Title: "Root"}}}, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	event, err := nip34.BuildFormulaEntityEvent(formula, testRepository, time.Unix(createdAt, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign([32]byte{7}); err != nil {
		t.Fatal(err)
	}
	return event
}
