package project

import (
	"reflect"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func healthID(n byte) string { return strings.Repeat(string([]byte{n}), 64) }

func update(id string, createdAt int64, health protocol.ProjectHealth, parents ...string) HealthUpdate {
	return HealthUpdate{
		EventID: id, Author: strings.Repeat("a", 64), CreatedAt: createdAt, Health: health,
		Narrative: "note " + id[:1], Parents: append([]string(nil), parents...),
		ProjectEventID: strings.Repeat("9", 64),
	}
}

// permutations returns every ordering of a small slice, which is how a fold's
// arrival-order independence is actually checked rather than asserted.
func permutations(updates []HealthUpdate) [][]HealthUpdate {
	if len(updates) <= 1 {
		return [][]HealthUpdate{append([]HealthUpdate(nil), updates...)}
	}
	out := [][]HealthUpdate{}
	for index := range updates {
		rest := make([]HealthUpdate, 0, len(updates)-1)
		rest = append(rest, updates[:index]...)
		rest = append(rest, updates[index+1:]...)
		for _, tail := range permutations(rest) {
			out = append(out, append([]HealthUpdate{updates[index]}, tail...))
		}
	}
	return out
}

// A chain of health updates reduces to its causal head whatever order the
// updates arrive in. This is the property that makes health a stream rather
// than a field: two people writing at once lose nothing.
func TestFoldHealthIsIndependentOfArrivalOrder(t *testing.T) {
	a := update(healthID('a'), 300, protocol.ProjectHealthOnTrack)
	b := update(healthID('b'), 200, protocol.ProjectHealthAtRisk, a.EventID)
	c := update(healthID('c'), 100, protocol.ProjectHealthOffTrack, b.EventID)

	var want HealthFold
	for index, order := range permutations([]HealthUpdate{a, b, c}) {
		got := FoldHealth(order, protocol.ProjectHealthOnTrack)
		if index == 0 {
			want = got
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("permutation %d folded differently:\n got %#v\nwant %#v", index, got.Projection, want.Projection)
		}
	}
	// c descends from b which descends from a, so c is the head even though it
	// carries the oldest timestamp. A chronological reducer would have chosen a.
	if want.Projection.Health != protocol.ProjectHealthOffTrack || want.Projection.CurrentEventID != c.EventID {
		t.Fatalf("projection = %#v", want.Projection)
	}
	if !reflect.DeepEqual(want.Projection.Frontier, []string{c.EventID}) {
		t.Fatalf("frontier = %v", want.Projection.Frontier)
	}
	if !reflect.DeepEqual(want.Projection.History, []string{a.EventID, b.EventID, c.EventID}) {
		t.Fatalf("history = %v", want.Projection.History)
	}
	if !want.Projection.Complete {
		t.Fatal("a fully observed chain was reported incomplete")
	}
}

// Concurrent heads are a real state, not an error. Both stay applied and on the
// frontier, and the winner is the one a relay would keep.
func TestFoldHealthResolvesConcurrentHeadsDeterministically(t *testing.T) {
	root := update(healthID('a'), 100, protocol.ProjectHealthOnTrack)
	left := update(healthID('b'), 200, protocol.ProjectHealthAtRisk, root.EventID)
	right := update(healthID('c'), 200, protocol.ProjectHealthOffTrack, root.EventID)

	fold := FoldHealth([]HealthUpdate{root, left, right}, protocol.ProjectHealthOnTrack)
	if !reflect.DeepEqual(fold.Projection.Frontier, []string{left.EventID, right.EventID}) {
		t.Fatalf("frontier = %v", fold.Projection.Frontier)
	}
	// Equal timestamps tie-break by event id, and 'c' > 'b'.
	if fold.Projection.CurrentEventID != right.EventID || fold.Projection.Health != protocol.ProjectHealthOffTrack {
		t.Fatalf("projection = %#v", fold.Projection)
	}
	if !fold.Projection.Complete {
		t.Fatal("a fork with both parents observed is complete; only missing parents qualify it")
	}
	// The reverse permutation must agree; concurrency is not arrival order.
	reversed := FoldHealth([]HealthUpdate{right, left, root}, protocol.ProjectHealthOnTrack)
	if !reflect.DeepEqual(reversed, fold) {
		t.Fatal("a fork folded differently under a different arrival order")
	}
}

// An update naming an unobserved parent is retained as pending, and the
// projection is qualified rather than reported as settled: the missing parent
// could still place an unseen update after the current winner.
func TestFoldHealthRetainsMissingParentsAsPending(t *testing.T) {
	root := update(healthID('a'), 100, protocol.ProjectHealthOnTrack)
	orphan := update(healthID('b'), 200, protocol.ProjectHealthOffTrack, healthID('f'))

	fold := FoldHealth([]HealthUpdate{root, orphan}, protocol.ProjectHealthOnTrack)
	if fold.Disposition(orphan.EventID) != HealthPending {
		t.Fatalf("orphan disposition = %q", fold.Disposition(orphan.EventID))
	}
	if fold.Disposition(root.EventID) != HealthApplied {
		t.Fatalf("root disposition = %q", fold.Disposition(root.EventID))
	}
	if fold.Projection.Complete || fold.Projection.Reason != ReasonProjectHealthPendingParents {
		t.Fatalf("projection = %#v", fold.Projection)
	}
	if fold.Projection.CurrentEventID != root.EventID {
		t.Fatalf("current = %s, want the only applied update", fold.Projection.CurrentEventID)
	}

	// The parent's arrival releases the orphan with no special replay path.
	missing := update(healthID('f'), 50, protocol.ProjectHealthAtRisk)
	released := FoldHealth([]HealthUpdate{root, orphan, missing}, protocol.ProjectHealthOnTrack)
	if released.Disposition(orphan.EventID) != HealthApplied || !released.Projection.Complete {
		t.Fatalf("released = %#v", released.Projection)
	}
	if released.Projection.CurrentEventID != orphan.EventID {
		t.Fatalf("current = %s, want the released head", released.Projection.CurrentEventID)
	}
}

// A successor whose parent was rejected cannot be more settled than the update
// it descends from, and a pending parent does not transmit dominance.
func TestFoldHealthRefusesMalformedUpdatesAndIsIdempotent(t *testing.T) {
	root := update(healthID('a'), 100, protocol.ProjectHealthOnTrack)
	broken := update(healthID('b'), 200, "green")

	fold := FoldHealth([]HealthUpdate{root, broken}, protocol.ProjectHealthOnTrack)
	if fold.Disposition(broken.EventID) != HealthRejected {
		t.Fatalf("broken disposition = %q", fold.Disposition(broken.EventID))
	}
	if fold.Reasons[broken.EventID] != indexstore.ReasonMalformedProtocol {
		t.Fatalf("broken reason = %q", fold.Reasons[broken.EventID])
	}
	if fold.Projection.CurrentEventID != root.EventID {
		t.Fatalf("a rejected update became current: %#v", fold.Projection)
	}

	// Repeated event IDs are the same signed statement, so folding one twice
	// changes nothing.
	doubled := FoldHealth([]HealthUpdate{root, broken, root, broken}, protocol.ProjectHealthOnTrack)
	if !reflect.DeepEqual(doubled, fold) {
		t.Fatal("a duplicate update changed the fold")
	}
}

// With no update at all the effective health is the entity's signed seed. That
// is what an unreported project's health genuinely is, and it is why the seed
// travels into the fold rather than being applied afterwards.
func TestFoldHealthFallsBackToTheSignedSeed(t *testing.T) {
	fold := FoldHealth(nil, protocol.ProjectHealthAtRisk)
	if fold.Projection.Health != protocol.ProjectHealthAtRisk || fold.Projection.CurrentEventID != "" {
		t.Fatalf("projection = %#v", fold.Projection)
	}
	if !fold.Projection.Complete || len(fold.Projection.History) != 0 {
		t.Fatalf("empty fold = %#v", fold.Projection)
	}
	invalid := FoldHealth(nil, "green")
	if invalid.Projection.Complete {
		t.Fatal("an invalid seed produced a settled projection")
	}
}
