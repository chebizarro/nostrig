package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (f teamPolicyFixture) cycleCoordinate(t *testing.T, scope, id string) string {
	t.Helper()
	coordinate, err := protocol.CycleCoordinate(f.owner, scope, id)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func (f teamPolicyFixture) cycle(t *testing.T, team, id, previous string, sequence uint32, start, end string) protocol.CycleV1 {
	t.Helper()
	scope, err := protocol.CycleScope(f.repository, team)
	if err != nil {
		t.Fatal(err)
	}
	action := protocol.CycleActionCreate
	if previous != "" {
		action = protocol.CycleActionUpdate
	}
	return protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: f.repository, Team: team, ID: id,
		CycleCoordinate: f.cycleCoordinate(t, scope, id), Action: action, Creator: f.owner,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Sequence: sequence, Name: "Cycle " + id, TimeZone: "America/Vancouver",
		StartDate: start, EndDate: end, CooldownDays: 2,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentOnEnterStarted,
	}
}

func (f teamPolicyFixture) cycleRecord(t *testing.T, generation, team, id, eventID, previous string, sequence uint32, start, end string, createdAt int64) indexstore.CycleRecord {
	t.Helper()
	payload := f.cycle(t, team, id, previous, sequence, start, end)
	key, err := indexstore.CycleKeyForCoordinate(payload.CycleCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
		Key: key, ProjectionGeneration: generation, Cycle: payload,
		EventID: eventID, Author: f.owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func runCycleContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("cycle-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "cycle-generation"
		const other = "other-generation"
		first := strings.Repeat("1", 64)
		second := strings.Repeat("2", 64)

		root := f.cycleRecord(t, generation, "", "c-01", first, "", 1, "2026-01-05", "2026-01-19", 1_700_000_000)
		successor := f.cycleRecord(t, generation, "", "c-01", second, first, 1, "2026-01-05", "2026-01-19", 1_700_000_100)
		teamCycle := f.cycleRecord(t, generation, f.team, "c-01", strings.Repeat("3", 64), "", 1, "2026-01-05", "2026-01-19", 1_700_000_200)

		// A closed cycle is the terminal revision and holds the velocity record,
		// so it is stored and then proven to be excluded by default.
		closedPayload := f.cycle(t, "", "c-00", strings.Repeat("4", 64), 1, "2025-12-08", "2025-12-22")
		closedPayload.Action = protocol.CycleActionClose
		frontier := []string{strings.Repeat("a", 64)}
		closedPayload.CloseSnapshot = &protocol.CycleCloseSnapshotV1{
			ClosedAt: 1_700_000_400, EvidenceGeneration: generation,
			InitialScope: emptyAggregate(), FinalScope: emptyAggregate(), CompletedScope: emptyAggregate(),
			EvidenceFrontier: frontier, EvidenceFrontierDigest: protocol.FrontierDigest(frontier),
			FactsDigest: strings.Repeat("5", 64),
		}
		closedKey, err := indexstore.CycleKeyForCoordinate(closedPayload.CycleCoordinate)
		if err != nil {
			t.Fatal(err)
		}
		closed, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
			Key: closedKey, ProjectionGeneration: generation, Cycle: closedPayload,
			EventID: strings.Repeat("6", 64), Author: f.owner, CreatedAt: 1_700_000_400,
		})
		if err != nil {
			t.Fatal(err)
		}

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, id := range []string{generation, other} {
				if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
					Repository: f.repository, GenerationID: id, Status: indexstore.GenerationStaging,
					Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(id)),
					StartedAt: time.Unix(100, 0).UTC(),
				}); err != nil {
					return err
				}
			}
			for _, record := range []indexstore.CycleRecord{root, successor, teamCycle, closed} {
				if err := tx.PutCycleRevision(ctx, record); err != nil {
					return err
				}
			}
			// Retaining a revision twice is idempotent: the same bytes are not a
			// second revision.
			if err := tx.PutCycleRevision(ctx, root); err != nil {
				return err
			}
			if _, err := tx.ReplaceCycleProjection(ctx, successor, 0); err != nil {
				return err
			}
			if _, err := tx.ReplaceCycleProjection(ctx, teamCycle, 0); err != nil {
				return err
			}
			_, err := tx.ReplaceCycleProjection(ctx, closed, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		key, err := indexstore.CycleKeyForCoordinate(successor.Coordinate)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			current, found, err := tx.Cycle(ctx, key, generation)
			if err != nil || !found || current.EventID != second || current.RowRevision != 1 {
				t.Fatalf("current=%#v found=%t err=%v", current, found, err)
			}
			// The superseded revision stays readable by exact event ID; that is
			// what keeps a successor's sequence pin verifiable after the
			// predecessor has moved on.
			revision, found, err := tx.CycleRevision(ctx, f.repository, generation, first)
			if err != nil || !found || revision.Key != key {
				t.Fatalf("revision=%#v found=%t err=%v", revision, found, err)
			}
			revisions, err := tx.ListCycleRevisions(ctx, generation, indexstore.CycleQuery{
				Repository: f.repository, Coordinate: successor.Coordinate,
			})
			if err != nil || len(revisions) != 2 || revisions[0].EventID != first || revisions[1].EventID != second {
				t.Fatalf("revisions=%#v err=%v", revisions, err)
			}
			// A revision listing never hides closed cycles: a fold that could not
			// see a terminal revision would decide its successor was missing a
			// predecessor it actually has.
			scopeRevisions, err := tx.ListCycleRevisions(ctx, generation, indexstore.CycleQuery{
				Repository: f.repository, Scope: f.repository,
			})
			if err != nil || len(scopeRevisions) != 3 {
				t.Fatalf("scope revisions=%#v err=%v", scopeRevisions, err)
			}

			// Closed cycles are excluded from a projection listing by default and
			// admitted explicitly.
			live, err := tx.ListCycles(ctx, generation, indexstore.CycleQuery{Repository: f.repository})
			if err != nil || len(live) != 2 {
				t.Fatalf("live cycles=%#v err=%v", live, err)
			}
			all, err := tx.ListCycles(ctx, generation, indexstore.CycleQuery{Repository: f.repository, IncludeClosed: true})
			if err != nil || len(all) != 3 {
				t.Fatalf("all cycles=%#v err=%v", all, err)
			}
			byScope, err := tx.ListCycles(ctx, generation, indexstore.CycleQuery{Repository: f.repository, Scope: f.team})
			if err != nil || len(byScope) != 1 || byScope[0].Cycle.Team != f.team {
				t.Fatalf("team cycles=%#v err=%v", byScope, err)
			}

			// Generations are isolated: another generation sees nothing.
			if _, found, err := tx.Cycle(ctx, key, other); err != nil || found {
				t.Fatalf("cycle leaked across generations: found=%t err=%v", found, err)
			}
			if _, found, err := tx.CycleRevision(ctx, f.repository, other, first); err != nil || found {
				t.Fatalf("revision leaked across generations: found=%t err=%v", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// A stale expected revision is a conflict, never a silent overwrite.
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.ReplaceCycleProjection(ctx, root, 0)
			return e
		})
		if !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale cycle revision error = %v, want ErrProjectionConflict", err)
		}

		// A record whose key disagrees with its payload is refused rather than
		// stored as a row nobody can trust.
		mismatched := root
		mismatched.Key.ID = "other"
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.PutCycleRevision(ctx, mismatched)
		})
		if !errors.Is(err, indexstore.ErrCorruptCanonicalJSON) {
			t.Fatalf("mismatched cycle key error = %v, want ErrCorruptCanonicalJSON", err)
		}

		// A team cycle stored under the repository scope is the same failure one
		// level out: the scope is part of the identity, not a label.
		rescoped := teamCycle
		rescoped.Key.Scope = f.repository
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.PutCycleRevision(ctx, rescoped)
		})
		if !errors.Is(err, indexstore.ErrCorruptCanonicalJSON) {
			t.Fatalf("rescoped cycle error = %v, want ErrCorruptCanonicalJSON", err)
		}
	})
}

func emptyAggregate() protocol.CycleScopeAggregateV1 {
	categories := make([]protocol.CycleCategoryCountV1, 0, len(protocol.CycleStatusCategories()))
	for _, category := range protocol.CycleStatusCategories() {
		categories = append(categories, protocol.CycleCategoryCountV1{Category: category})
	}
	return protocol.CycleScopeAggregateV1{Categories: categories}
}
