package taskfabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// supersedeCASFixture walks task/supersede through the REAL preparation path:
// the real RelayLedger, the real materializer state, the real dependency
// validator, and the real grouped linked-mutation seam.
//
// It has to be a live fixture rather than a stub ledger. Every existing
// supersede test substitutes linkedTestLedger, which never computes a frontier
// at all -- against those, a change that dropped both tokens on the floor would
// still pass. The whole claim under test here is about what the coordinator
// compares against its own current frontiers, so the coordinator has to be real.
type supersedeCASFixture struct {
	*workflowAcceptanceFixture
	policy    dependency.Policy
	taskIDs   []string
	published map[string]*gonostr.Event
	// revisions tracks each task's material compatibility revision -- the hash
	// of its V2 projection, which is what base_event_id means and what stays
	// PUT across a V3-only write. The published canonical event's ID is a
	// different value: it is re-signed with a new timestamp on every write, so
	// it moves even when the projection does not, and using it here would make
	// every V3-only write look like a V2-visible one.
	revisions map[string]string
}

func newSupersedeCASFixture(t *testing.T) *supersedeCASFixture {
	t.Helper()
	base := newWorkflowAcceptanceFixture(t, protocol.WorkflowModeUnset)
	// Superseding is a protected transition, which the default mutation-only
	// decision refuses long before any CAS check is reached.
	base.ledger.MigrationAuthorization = materializer.AuthorizationDecision{
		Outcome: materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{
			materializer.CapabilityCoordination, materializer.CapabilityMutation,
			materializer.CapabilityProtectedTransition,
		},
	}
	// The compatibility policy does not carry a `supersedes` rule, and a
	// supersede's whole dependency delta is one supersedes edge, so the edge
	// would be refused by policy before the frontier check was reached.
	policy := dependency.CompatibilityPolicyV1(base.repository)
	policy.Relations = append(policy.Relations, dependency.RelationRule{
		Relation: dependency.RelationSupersedes, Acyclic: true,
		MissingTargetBehavior: dependency.MissingTargetAdvisory,
		AllowedGateModes:      []dependency.GateMode{dependency.GateNone},
	})
	// The revision is left empty so the validator derives the canonical one from
	// the document itself. A literal would be refused: a policy whose stated
	// revision does not hash to its content is exactly what ValidatePolicy
	// exists to reject.
	policy.Revision = ""

	f := &supersedeCASFixture{
		workflowAcceptanceFixture: base,
		policy:                    policy,
		published:                 map[string]*gonostr.Event{},
		revisions:                 map[string]string{},
	}
	f.ledger.DependencyValidator = &dependency.Validator{
		Source:   liveSupersedeGraphSource{fixture: f},
		Policies: acceptanceDependencyPolicy{policy: policy},
	}
	return f
}

// liveSupersedeGraphSource reports the dependency graph as it actually stands in
// the fixture's materializer state, including each task's CURRENT frontier
// digest.
//
// A frozen snapshot would defeat the test: the coordinator binds its dependency
// validation to the frontier it just read, so a snapshot with stale or invented
// digests would refuse every supersede for a reason that has nothing to do with
// the caller's tokens, and a snapshot that ignored frontiers entirely would
// admit every one.
type liveSupersedeGraphSource struct {
	fixture *supersedeCASFixture
}

func (s liveSupersedeGraphSource) Load(ctx context.Context, repository string) (dependency.GraphSnapshot, error) {
	snapshot := dependency.GraphSnapshot{
		Repository: repository, GenerationID: "generation-1",
		Completeness: indexstore.CompletenessComplete,
	}
	token := sha256.New()
	for _, id := range s.fixture.taskIDs {
		stored, err := s.fixture.ledger.MaterializerState.Load(ctx, repository, id)
		if err != nil {
			if errors.Is(err, ErrMaterializerStateNotFound) {
				continue
			}
			return dependency.GraphSnapshot{}, err
		}
		fold, err := stored.Restore()
		if err != nil {
			return dependency.GraphSnapshot{}, err
		}
		checkpoint, err := fold.Snapshot()
		if err != nil {
			return dependency.GraphSnapshot{}, err
		}
		snapshot.Tasks = append(snapshot.Tasks, dependency.GraphTask{
			TaskID: id, State: checkpoint.Task, FrontierDigest: checkpoint.FrontierDigest,
			Completeness: indexstore.CompletenessComplete,
		})
		for _, edge := range checkpoint.Task.Dependencies {
			snapshot.Edges = append(snapshot.Edges, dependency.GraphEdge{
				SourceTaskID: id, Relation: dependency.Relation(edge.Type),
				TargetKind: dependency.TargetLocalTask, Dependency: edge,
			})
		}
		_, _ = token.Write([]byte(id + "\x00" + checkpoint.FrontierDigest + "\x00"))
	}
	// The snapshot token has to move when the graph moves, or the pre-journal
	// revalidation this fixture inherits would accept a graph that had changed
	// underneath it.
	snapshot.SnapshotToken = hex.EncodeToString(token.Sum(nil))
	return snapshot, nil
}

// createTask publishes one task and returns its prepared intent.
func (f *supersedeCASFixture) createTask(t *testing.T, id, title string) *PreparedIntent {
	t.Helper()
	f.taskIDs = append(f.taskIDs, id)
	created, err := f.prepare(t, "task/create", map[string]any{
		"repo_addr": f.repository, "task_id": id, "title": title,
	})
	if err != nil {
		t.Fatalf("creating %s was refused: %v", id, err)
	}
	f.commitAll(t, created)
	return created
}

// commitAll durably commits EVERY bundle an intent prepared.
//
// The inherited single-bundle commit helper cannot be used for a supersede: it
// commits one bundle and republishes only that task's canonical event, which
// would make the other linked task vanish from the coordinator's view.
func (f *supersedeCASFixture) commitAll(t *testing.T, prepared *PreparedIntent) {
	t.Helper()
	bundles := prepared.Bundles
	if len(bundles) == 0 {
		bundles = []*MutationBundle{prepared.Bundle}
	}
	for _, bundle := range bundles {
		stored, err := NewStoredMaterializerState(bundle.CheckpointEvent, bundle.ResultReplayBasis,
			allowA1Mutation(), bundle.CompatibilityEvent.ID.Hex(), "")
		if err != nil {
			t.Fatal(err)
		}
		previous := ""
		if current, loadErr := f.ledger.MaterializerState.Load(context.Background(), bundle.Repository, bundle.TaskID); loadErr == nil && current != nil {
			previous = current.CheckpointID
		}
		if err := f.ledger.MaterializerState.Store(context.Background(), previous, stored); err != nil {
			t.Fatal(err)
		}
		f.published[bundle.TaskID] = cloneBundleEventPointer(bundle.CompatibilityEvent)
		f.revisions[bundle.TaskID] = bundle.CompatibilityRevision
	}
	events := make([]*gonostr.Event, 0, len(f.published))
	for _, event := range f.published {
		events = append(events, event)
	}
	f.ledger.taskStateEvents = func(context.Context, string) ([]*gonostr.Event, error) {
		return events, nil
	}
}

// frontier reports one task's current causal frontier digest, as the
// coordinator would compute it.
func (f *supersedeCASFixture) frontier(t *testing.T, id string) string {
	t.Helper()
	stored, err := f.ledger.MaterializerState.Load(context.Background(), f.repository, id)
	if err != nil {
		t.Fatalf("loading %s: %v", id, err)
	}
	fold, err := stored.Restore()
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := fold.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.FrontierDigest == "" {
		t.Fatalf("task %s published no frontier digest, so no token could ever bind it", id)
	}
	return checkpoint.FrontierDigest
}

// revision reports one task's current material compatibility revision, which is
// what base_event_id carries and what a V3-only write deliberately leaves
// unmoved.
func (f *supersedeCASFixture) revision(t *testing.T, id string) string {
	t.Helper()
	revision, ok := f.revisions[id]
	if !ok || revision == "" {
		t.Fatalf("task %s has no committed compatibility revision", id)
	}
	return revision
}

// supersedeParams renders one supersede command.
func (f *supersedeCASFixture) supersedeParams(primary, replacement string, tokens ...string) map[string]any {
	params := map[string]any{
		"repo_addr": f.repository,
		"task_id":   primary, "replacement_task_id": replacement,
	}
	if len(tokens) > 0 && tokens[0] != "" {
		params["expected_primary_frontier_digest"] = tokens[0]
	}
	if len(tokens) > 1 && tokens[1] != "" {
		params["expected_replacement_frontier_digest"] = tokens[1]
	}
	return params
}

func supersedeConflict(t *testing.T, err error) *ConflictError {
	t.Helper()
	if err == nil {
		t.Fatal("the supersede was admitted where a refusal was required")
	}
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("the supersede failed with %T (%v), want a *ConflictError the caller can act on", err, err)
	}
	return conflict
}

// twoSupersedableTasks seeds a primary and a replacement, each with a
// checkpoint, and returns the tokens both concurrent callers read.
func twoSupersedableTasks(t *testing.T) (*supersedeCASFixture, map[string]string, map[string]string) {
	t.Helper()
	f := newSupersedeCASFixture(t)
	f.createTask(t, "task-old", "the original")
	f.createTask(t, "task-new", "the replacement")
	revisions := map[string]string{
		"task-old": f.revision(t, "task-old"),
		"task-new": f.revision(t, "task-new"),
	}
	frontiers := map[string]string{
		"task-old": f.frontier(t, "task-old"),
		"task-new": f.frontier(t, "task-new"),
	}
	return f, revisions, frontiers
}

// TestConcurrentSupersedeAttemptsResolveToExactlyOneWinner is the bead's first
// criterion (nostrig-jarc).
//
// Two operators read the same pair of tasks and each decides to supersede the
// primary with the replacement. Both hold the same two compatibility revisions
// and the same two frontier digests. Exactly one may win.
func TestConcurrentSupersedeAttemptsResolveToExactlyOneWinner(t *testing.T) {
	f, revisions, frontiers := twoSupersedableTasks(t)

	params := f.supersedeParams("task-old", "task-new", frontiers["task-old"], frontiers["task-new"])
	params["base_event_id"] = revisions["task-old"]
	params["replacement_base_event_id"] = revisions["task-new"]

	first, err := f.prepare(t, "task/supersede", params)
	if err != nil {
		t.Fatalf("A's supersede was refused on two current frontiers: %v", err)
	}
	if len(first.Bundles) != 2 {
		t.Fatalf("a supersede prepared %d bundles, want both linked tasks", len(first.Bundles))
	}
	f.commitAll(t, first)

	// The precondition that makes this a real defect rather than a hypothetical
	// one, asserted rather than assumed: A moved BOTH causal frontiers, and left
	// the REPLACEMENT's compatibility revision exactly where it was. If the
	// replacement's revision moved, replacement_base_event_id would already be
	// refusing B and the replacement half of this test would be vacuous.
	for _, id := range []string{"task-old", "task-new"} {
		if moved := f.frontier(t, id); moved == frontiers[id] {
			t.Fatalf("the supersede left %s's causal frontier at %q, so no token can distinguish "+
				"it from no write at all", id, moved)
		}
	}
	if got := f.revision(t, "task-new"); got != revisions["task-new"] {
		t.Fatalf("superseding moved the replacement's compatibility revision from %q to %q; "+
			"replacement_base_event_id would already refuse the concurrent writer and the "+
			"replacement half of this test is vacuous", revisions["task-new"], got)
	}

	// B still holds what it read before A wrote. Exactly one winner: B must be
	// refused, and refused about the primary, which is the side that lost.
	//
	// The refusal arrives as stale_revision rather than stale_frontier, and that
	// is the honest outcome rather than a weaker one: superseding an OPEN task
	// also closes it, which the V2 projection carries, so the primary's
	// compatibility revision genuinely moved and base_event_id refuses first.
	// The frontier tokens are what close the cases base_event_id cannot see --
	// the replacement side, which this same test asserts above never moves its
	// revision at all, and a primary that was already closed. Those are proven
	// by TestSupersedeRefusesWhenOnlyTheReplacementFrontierMoved and
	// TestConcurrentSupersedeOfAClosedPrimaryRefusesOnTheFrontier.
	_, err = f.prepare(t, "task/supersede", params)
	conflict := supersedeConflict(t, err)
	if conflict.Reason != "stale_revision" && conflict.Reason != "stale_frontier" {
		t.Fatalf("B's concurrent supersede was refused %q, want a staleness refusal on the losing side",
			conflict.Reason)
	}
	if !strings.Contains(conflict.Resource, "task") {
		t.Fatalf("the refusal names %q, which does not identify a task the caller can re-read",
			conflict.Resource)
	}
}

// TestConcurrentSupersedesSharingAReplacementRefuseOnTheReplacementFrontier is
// the two-supersede race in the shape where the compatibility revisions CANNOT
// arbitrate it, and it is to supersede what the re-defer was to nostrig-675u.
//
// Two operators retire two different stale tasks in favour of the same new one:
// A supersedes old-a with new, B supersedes old-b with new. B's primary is
// untouched by A, so base_event_id has nothing to say about it. And A's write to
// the SHARED replacement is a `supersedes` dependency edge, which is V3-only --
// the replacement's compatibility revision does not move, so
// replacement_base_event_id has nothing to say about it either.
//
// Every token that existed before nostrig-jarc still matches. The replacement's
// frontier digest is the only thing in the system that can tell B it is linking
// to a revision that changed underneath it.
func TestConcurrentSupersedesSharingAReplacementRefuseOnTheReplacementFrontier(t *testing.T) {
	f := newSupersedeCASFixture(t)
	f.createTask(t, "task-old-a", "the first original")
	f.createTask(t, "task-old-b", "the second original")
	f.createTask(t, "task-new", "the shared replacement")

	revisions := map[string]string{}
	frontiers := map[string]string{}
	for _, id := range []string{"task-old-a", "task-old-b", "task-new"} {
		revisions[id] = f.revision(t, id)
		frontiers[id] = f.frontier(t, id)
	}

	// A wins the race.
	first := f.supersedeParams("task-old-a", "task-new", frontiers["task-old-a"], frontiers["task-new"])
	first["base_event_id"] = revisions["task-old-a"]
	first["replacement_base_event_id"] = revisions["task-new"]
	prepared, err := f.prepare(t, "task/supersede", first)
	if err != nil {
		t.Fatalf("A's supersede was refused on two current frontiers: %v", err)
	}
	f.commitAll(t, prepared)

	// The preconditions that make this the sharp case, asserted rather than
	// assumed. B's primary is untouched, and the shared replacement moved its
	// frontier WITHOUT moving its compatibility revision.
	if got := f.revision(t, "task-old-b"); got != revisions["task-old-b"] {
		t.Fatalf("A's supersede moved B's primary revision from %q to %q; the two supersedes are "+
			"supposed to be independent on that side", revisions["task-old-b"], got)
	}
	if got := f.revision(t, "task-new"); got != revisions["task-new"] {
		t.Fatalf("A's supersede moved the shared replacement's compatibility revision from %q to "+
			"%q; replacement_base_event_id would already refuse B and this test is vacuous",
			revisions["task-new"], got)
	}
	if got := f.frontier(t, "task-new"); got == frontiers["task-new"] {
		t.Fatal("A's supersede left the shared replacement's causal frontier unmoved, so there is " +
			"nothing for the replacement token to detect")
	}

	// B still holds what it read before A wrote. Both of its base_event_ids are
	// genuinely current. Only the replacement frontier can refuse it.
	second := f.supersedeParams("task-old-b", "task-new", frontiers["task-old-b"], frontiers["task-new"])
	second["base_event_id"] = revisions["task-old-b"]
	second["replacement_base_event_id"] = revisions["task-new"]

	_, err = f.prepare(t, "task/supersede", second)
	conflict := supersedeConflict(t, err)
	if conflict.Reason != "stale_frontier" {
		t.Fatalf("REGRESSION (nostrig-jarc): B's concurrent supersede was refused %q. Both "+
			"compatibility revisions are current, so stale_frontier is the only refusal that can "+
			"be arbitrating this race", conflict.Reason)
	}
	if conflict.Resource != "task:task-new" {
		t.Fatalf("REGRESSION (nostrig-jarc): the refusal names %q. Only the shared REPLACEMENT "+
			"moved, so it is the frontier that must refuse B; a refusal naming any other task "+
			"means the replacement side is not actually protected", conflict.Resource)
	}
	if conflict.ExpectedEventID != frontiers["task-new"] || conflict.ActualEventID == "" ||
		conflict.ActualEventID == frontiers["task-new"] {
		t.Fatalf("the refusal does not identify the two frontiers: %+v", conflict)
	}

	// The mirror that proves the loss is real: the identical race with neither
	// token is still admitted, and links old-b to a replacement revision B never
	// saw, with no conflict recorded.
	unprotected := f.supersedeParams("task-old-b", "task-new")
	unprotected["base_event_id"] = revisions["task-old-b"]
	unprotected["replacement_base_event_id"] = revisions["task-new"]
	admitted, err := f.prepare(t, "task/supersede", unprotected)
	if err != nil {
		t.Fatalf("the same race with neither token was refused %v; if it refuses anyway then the "+
			"existing tokens were already arbitrating it and this pair adds nothing here", err)
	}
	for _, bundle := range admitted.Bundles {
		if len(bundle.ResultCheckpoint.Conflicts) != 0 {
			t.Fatalf("the unprotected race produced conflict records %+v on %s; the premise is that "+
				"it produces none, which is why it needs a token rather than a conflict reader",
				bundle.ResultCheckpoint.Conflicts, bundle.TaskID)
		}
	}
}

// TestSupersedeRefusesWhenOnlyTheReplacementFrontierMoved is the sharpest test
// in this file, and it is the exact case nostrig-675u refused to ship half of.
//
// A concurrent write lands on the REPLACEMENT only. The primary is untouched:
// its compatibility revision AND its frontier are both exactly what the caller
// read. Every token a single-digest design could have carried still matches.
//
// If the replacement's frontier were unprotected -- which is precisely what
// sending one digest would have produced -- this supersede would be admitted,
// and it would link the primary to a replacement that is no longer the revision
// the operator chose. That is the silent half-coverage 675u declined to ship,
// and this test fails if it is ever reintroduced.
func TestSupersedeRefusesWhenOnlyTheReplacementFrontierMoved(t *testing.T) {
	f, revisions, frontiers := twoSupersedableTasks(t)

	// Somebody else writes V3-only state on the replacement task. `design` is
	// V3-only, so this moves the replacement's causal frontier and deliberately
	// does NOT move its compatibility revision.
	concurrent, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-new",
		"base_event_id": revisions["task-new"], "design": "a concurrent design note",
	})
	if err != nil {
		t.Fatalf("the concurrent V3-only update was refused: %v", err)
	}
	f.commitAll(t, concurrent)

	if got := f.revision(t, "task-new"); got != revisions["task-new"] {
		t.Fatalf("the concurrent update moved the replacement's compatibility revision from %q "+
			"to %q; replacement_base_event_id would already refuse the supersede and this test "+
			"proves nothing about the frontier", revisions["task-new"], got)
	}
	if got := f.frontier(t, "task-new"); got == frontiers["task-new"] {
		t.Fatal("the concurrent update left the replacement's causal frontier unmoved, so there is " +
			"nothing for the replacement token to detect")
	}
	if got := f.frontier(t, "task-old"); got != frontiers["task-old"] {
		t.Fatalf("the concurrent update moved the PRIMARY's frontier from %q to %q; this test "+
			"requires the primary to be untouched or it does not isolate the replacement side",
			frontiers["task-old"], got)
	}

	params := f.supersedeParams("task-old", "task-new", frontiers["task-old"], frontiers["task-new"])
	params["base_event_id"] = revisions["task-old"]
	params["replacement_base_event_id"] = revisions["task-new"]

	_, err = f.prepare(t, "task/supersede", params)
	conflict := supersedeConflict(t, err)
	if conflict.Reason != "stale_frontier" {
		t.Fatalf("the supersede was refused %q, want stale_frontier", conflict.Reason)
	}
	if conflict.Resource != "task:task-new" {
		t.Fatalf("REGRESSION (nostrig-jarc): the supersede was refused on %q. Only the REPLACEMENT "+
			"moved, so the replacement is the frontier that must refuse it; a refusal naming any "+
			"other task means the replacement side is not actually protected", conflict.Resource)
	}
	if conflict.ExpectedEventID != frontiers["task-new"] || conflict.ActualEventID == "" ||
		conflict.ActualEventID == frontiers["task-new"] {
		t.Fatalf("the refusal does not identify the two frontiers: %+v", conflict)
	}
}

// TestSupersedeRefusesWhenOnlyThePrimaryFrontierMoved is the mirror of the test
// above, and the two together are what make the protection SYMMETRIC rather
// than merely present.
//
// A change that protected only one side would pass one of these two tests and
// fail the other. Neither test alone can tell the difference.
func TestSupersedeRefusesWhenOnlyThePrimaryFrontierMoved(t *testing.T) {
	f, revisions, frontiers := twoSupersedableTasks(t)

	concurrent, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-old",
		"base_event_id": revisions["task-old"], "design": "a concurrent design note",
	})
	if err != nil {
		t.Fatalf("the concurrent V3-only update was refused: %v", err)
	}
	f.commitAll(t, concurrent)

	if got := f.revision(t, "task-old"); got != revisions["task-old"] {
		t.Fatalf("the concurrent update moved the primary's compatibility revision from %q to %q; "+
			"base_event_id would already refuse the supersede and this test proves nothing about "+
			"the frontier", revisions["task-old"], got)
	}
	if got := f.frontier(t, "task-old"); got == frontiers["task-old"] {
		t.Fatal("the concurrent update left the primary's causal frontier unmoved, so there is " +
			"nothing for the primary token to detect")
	}
	if got := f.frontier(t, "task-new"); got != frontiers["task-new"] {
		t.Fatalf("the concurrent update moved the REPLACEMENT's frontier from %q to %q; this test "+
			"requires the replacement to be untouched or it does not isolate the primary side",
			frontiers["task-new"], got)
	}

	params := f.supersedeParams("task-old", "task-new", frontiers["task-old"], frontiers["task-new"])
	params["base_event_id"] = revisions["task-old"]
	params["replacement_base_event_id"] = revisions["task-new"]

	_, err = f.prepare(t, "task/supersede", params)
	conflict := supersedeConflict(t, err)
	if conflict.Reason != "stale_frontier" {
		t.Fatalf("the supersede was refused %q, want stale_frontier", conflict.Reason)
	}
	if conflict.Resource != "task:task-old" {
		t.Fatalf("REGRESSION (nostrig-jarc): the supersede was refused on %q. Only the PRIMARY "+
			"moved, so the primary is the frontier that must refuse it", conflict.Resource)
	}
}

// TestSupersedeWithoutEitherTokenIsStillAdmitted pins backward compatibility,
// and simultaneously proves the defect the two tokens exist to let a caller opt
// out of is REAL rather than hypothetical.
//
// A client that has never heard of either parameter must still be admitted --
// and when it is, it links a primary to a replacement that moved underneath it
// and nobody is told. That is the behaviour this change lets a caller decline,
// not a behaviour it removes.
func TestSupersedeWithoutEitherTokenIsStillAdmitted(t *testing.T) {
	f, revisions, frontiers := twoSupersedableTasks(t)

	concurrent, err := f.prepare(t, "task/update", map[string]any{
		"repo_addr": f.repository, "task_id": "task-new",
		"base_event_id": revisions["task-new"], "design": "a concurrent design note",
	})
	if err != nil {
		t.Fatalf("the concurrent V3-only update was refused: %v", err)
	}
	f.commitAll(t, concurrent)
	if got := f.frontier(t, "task-new"); got == frontiers["task-new"] {
		t.Fatal("the concurrent update moved nothing, so this sequence demonstrates no loss")
	}

	// The identical supersede, minus both parameters. An old client's request.
	params := f.supersedeParams("task-old", "task-new")
	params["base_event_id"] = revisions["task-old"]
	params["replacement_base_event_id"] = revisions["task-new"]

	prepared, err := f.prepare(t, "task/supersede", params)
	if err != nil {
		t.Fatalf("adding the optional strict-V3 bases changed behaviour for a caller that does not "+
			"send them; a V2 client is now refused where it previously succeeded: %v", err)
	}
	if len(prepared.Bundles) != 2 {
		t.Fatalf("the unprotected supersede prepared %d bundles, want both linked tasks",
			len(prepared.Bundles))
	}
	// The loss, stated plainly: the link was made against a replacement revision
	// the caller never saw, and no conflict was recorded for it.
	for _, bundle := range prepared.Bundles {
		if len(bundle.ResultCheckpoint.Conflicts) != 0 {
			t.Fatalf("the unprotected supersede produced conflict records %+v on %s; the premise of "+
				"nostrig-jarc is that it produces none, because each write causally descends from "+
				"the concurrent one", bundle.ResultCheckpoint.Conflicts, bundle.TaskID)
		}
	}
}

// TestSupersedeRefusesOneTokenWithoutTheOther is the honesty requirement.
//
// Mixed presence is worse than absence. A caller that sends one digest has
// protected one task and left the other exactly as exposed as before, while
// believing it asked for compare-and-set on the LINK. Absence is a visible lack
// of protection; half-presence is an invisible lack of half of it.
//
// Both orderings are checked, because refusing only the direction somebody
// happened to think of first would leave the other silently half-honoured.
func TestSupersedeRefusesOneTokenWithoutTheOther(t *testing.T) {
	for _, testCase := range []struct {
		name              string
		primary, replaced string
	}{
		{"primary cited alone", "digest", ""},
		{"replacement cited alone", "", "digest"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f, revisions, frontiers := twoSupersedableTasks(t)
			primary, replaced := testCase.primary, testCase.replaced
			if primary != "" {
				primary = frontiers["task-old"]
			}
			if replaced != "" {
				replaced = frontiers["task-new"]
			}
			// Both tokens are the CURRENT, correct frontiers. Nothing has moved.
			// The refusal is about the shape of the request, not about staleness,
			// which is what makes it a contract rule rather than a race outcome.
			params := f.supersedeParams("task-old", "task-new", primary, replaced)
			params["base_event_id"] = revisions["task-old"]
			params["replacement_base_event_id"] = revisions["task-new"]

			_, err := f.prepare(t, "task/supersede", params)
			if err == nil {
				t.Fatal("REGRESSION (nostrig-jarc): a supersede citing one frontier digest without " +
					"the other was admitted. One task is protected and the other is silently " +
					"exposed, which is a check that looks like coverage and is not.")
			}
			if !strings.Contains(err.Error(), "pair") {
				t.Fatalf("the half-protected supersede was refused with %v, which does not tell the "+
					"caller that the two digests are a pair", err)
			}
		})
	}
}

// TestSupersedeAcceptsBothCurrentFrontiers is the not-vacuous half of every
// refusal above.
//
// If the pair check refused everything -- or if either token were compared
// against the wrong task's frontier -- every refusal test here would still pass
// while task/supersede had become permanently unusable. Only this test can tell
// the difference.
func TestSupersedeAcceptsBothCurrentFrontiers(t *testing.T) {
	f, revisions, frontiers := twoSupersedableTasks(t)

	params := f.supersedeParams("task-old", "task-new", frontiers["task-old"], frontiers["task-new"])
	params["base_event_id"] = revisions["task-old"]
	params["replacement_base_event_id"] = revisions["task-new"]

	prepared, err := f.prepare(t, "task/supersede", params)
	if err != nil {
		t.Fatalf("a supersede citing both CURRENT frontiers was refused: %v", err)
	}
	if len(prepared.Bundles) != 2 {
		t.Fatalf("prepared %d bundles, want both linked tasks", len(prepared.Bundles))
	}
	// The tokens are not merely accepted, they bind the right tasks: swapping
	// them must be refused. Without this, a coordinator that compared both
	// digests against the same task's frontier would pass every other test in
	// this file.
	swapped := f.supersedeParams("task-old", "task-new", frontiers["task-new"], frontiers["task-old"])
	swapped["base_event_id"] = revisions["task-old"]
	swapped["replacement_base_event_id"] = revisions["task-new"]
	if _, err := f.prepare(t, "task/supersede", swapped); err == nil {
		t.Fatal("a supersede that cited each task's frontier against the OTHER task was admitted; " +
			"the two tokens are not bound to the tasks they name")
	}
}

// TestSupersedeDeclaresBothFrontierTokensAndNotTheSingleTaskOne pins the wire
// contract, which is the only thing a client can match on.
//
// The single-task spelling must stay UNDECLARED. The gateway refuses undeclared
// parameters, so leaving it out is what turns a client that blindly attaches the
// one-task token to a two-task method into a hard refusal instead of a silent
// half-check -- the failure mode this whole bead exists to prevent.
func TestSupersedeDeclaresBothFrontierTokensAndNotTheSingleTaskOne(t *testing.T) {
	descriptor, ok := methodDescriptor("task/supersede")
	if !ok {
		t.Fatal("the registry no longer declares task/supersede")
	}
	declared := map[string]bool{}
	for _, name := range descriptor.Parameters.Optional {
		declared[name] = true
	}
	for _, name := range descriptor.Parameters.Required {
		declared[name] = true
	}
	for _, name := range []string{"expected_primary_frontier_digest", "expected_replacement_frontier_digest"} {
		if !declared[name] {
			t.Errorf("task/supersede does not declare %q, so the strict-V3 base a client sends for "+
				"that side would be refused as an unknown parameter rather than checked", name)
		}
	}
	if declared["expected_frontier_digest"] {
		t.Error("task/supersede declares the single-task expected_frontier_digest. One digest cannot " +
			"express two frontiers: a client sending it would protect one task and leave the other " +
			"silently exposed, which is the exact half-coverage nostrig-675u declined to ship.")
	}
}
