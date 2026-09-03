package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (f teamPolicyFixture) savedView(t *testing.T, owner string, scope protocol.ViewScope, id, previous string, deleted bool) protocol.SavedViewV1 {
	t.Helper()
	token, team := f.repository, ""
	if scope == protocol.ViewScopeTeam {
		token, team = f.team, f.team
	}
	coordinate, err := protocol.SavedViewCoordinate(owner, scope, token, id)
	if err != nil {
		t.Fatal(err)
	}
	action := protocol.SavedViewActionCreate
	if scope != protocol.ViewScopePersonal {
		action = protocol.SavedViewActionShare
	}
	if previous != "" {
		action = protocol.SavedViewActionUpdate
	}
	visibility, _ := scope.Visibility()
	payload := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: f.repository,
		Scope: scope, ScopeToken: token, ID: id, Team: team, Visibility: visibility,
		ViewCoordinate: coordinate, Action: action, Owner: owner,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Name: "View " + id, TimeZone: "America/Vancouver",
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle},
		},
	}
	if deleted {
		payload.Action = protocol.SavedViewActionDelete
		payload.Display = nil
	}
	return payload
}

func (f teamPolicyFixture) savedViewRecord(t *testing.T, generation, owner string, scope protocol.ViewScope, id, eventID, previous string, deleted bool, createdAt int64) indexstore.SavedViewRecord {
	t.Helper()
	payload := f.savedView(t, owner, scope, id, previous, deleted)
	key, err := indexstore.SavedViewKeyForCoordinate(payload.ViewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalSavedViewRecord(indexstore.SavedViewRecord{
		Key: key, ProjectionGeneration: generation, View: payload,
		EventID: eventID, Author: owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f teamPolicyFixture) viewIntentRecord(t *testing.T, generation, owner, viewCoordinate, eventID string, createdAt int64) indexstore.ViewUserIntentRecord {
	t.Helper()
	intentID, err := protocol.ViewUserIntentID(viewCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: f.repository, Owner: owner,
		ViewCoordinate: viewCoordinate, IntentID: intentID, Action: protocol.ViewIntentFavorite,
		Policy: f.policy, PolicyEventID: f.policyEvent, Favorite: true,
	}
	record, err := indexstore.CanonicalViewUserIntentRecord(indexstore.ViewUserIntentRecord{
		Key:                  indexstore.ViewUserIntentKey{Repository: f.repository, Owner: owner, IntentID: intentID},
		ProjectionGeneration: generation, Intent: payload, EventID: eventID,
		Author: owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// runSavedViewContract is the backend-neutral saved-view and view-intent
// contract. It is what a second backend would have to satisfy: generation
// isolation, retained revisions addressable by exact event ID, tombstones that
// stay readable but leave ordinary listings, owner-keyed intents, and defensive
// copies on every read.
func runSavedViewContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("saved-view-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "view-generation"
		const other = "other-generation"
		rival := strings.Repeat("e", 64)

		root := f.savedViewRecord(t, generation, f.owner, protocol.ViewScopePersonal, "my-work", strings.Repeat("1", 64), "", false, 1_700_000_000)
		successor := f.savedViewRecord(t, generation, f.owner, protocol.ViewScopePersonal, "my-work", strings.Repeat("2", 64), strings.Repeat("1", 64), false, 1_700_000_100)
		teamView := f.savedViewRecord(t, generation, f.owner, protocol.ViewScopeTeam, "sprint", strings.Repeat("3", 64), "", false, 1_700_000_200)
		retired := f.savedViewRecord(t, generation, f.owner, protocol.ViewScopeRepository, "retired", strings.Repeat("4", 64), strings.Repeat("9", 64), true, 1_700_000_300)
		intent := f.viewIntentRecord(t, generation, rival, root.Coordinate, strings.Repeat("5", 64), 1_700_000_400)
		ownIntent := f.viewIntentRecord(t, generation, f.owner, root.Coordinate, strings.Repeat("6", 64), 1_700_000_500)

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
			for _, record := range []indexstore.SavedViewRecord{root, successor, teamView, retired} {
				if err := tx.PutSavedViewRevision(ctx, record); err != nil {
					return err
				}
			}
			for _, record := range []indexstore.SavedViewRecord{successor, teamView, retired} {
				if _, err := tx.ReplaceSavedViewProjection(ctx, record, 0); err != nil {
					return err
				}
			}
			for _, record := range []indexstore.ViewUserIntentRecord{intent, ownIntent} {
				if err := tx.PutViewUserIntentRevision(ctx, record); err != nil {
					return err
				}
				if _, err := tx.ReplaceViewUserIntentProjection(ctx, record, 0); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			current, found, err := tx.SavedView(ctx, root.Key, generation)
			if err != nil || !found {
				t.Fatalf("saved view found=%t err=%v", found, err)
			}
			if current.EventID != successor.EventID {
				t.Fatalf("current revision = %s, want the successor", current.EventID)
			}
			// The superseded revision stays addressable by exact event ID: that
			// is what makes a run, a cursor, or a subscription pinned to it
			// checkable after the view has moved on.
			pinned, found, err := tx.SavedViewRevision(ctx, f.repository, generation, root.EventID)
			if err != nil || !found || pinned.EventID != root.EventID {
				t.Fatalf("pinned revision found=%t err=%v", found, err)
			}

			live, err := tx.ListSavedViews(ctx, generation, indexstore.SavedViewQuery{Repository: f.repository})
			if err != nil {
				return err
			}
			if len(live) != 2 {
				t.Fatalf("default listing = %d rows, want the two live views", len(live))
			}
			all, err := tx.ListSavedViews(ctx, generation, indexstore.SavedViewQuery{Repository: f.repository, IncludeDeleted: true})
			if err != nil {
				return err
			}
			if len(all) != 3 {
				t.Fatalf("inclusive listing = %d rows", len(all))
			}
			team, err := tx.ListSavedViews(ctx, generation, indexstore.SavedViewQuery{Repository: f.repository, ScopeToken: f.team})
			if err != nil {
				return err
			}
			if len(team) != 1 || team[0].View.ID != "sprint" {
				t.Fatalf("team-anchored listing = %d rows", len(team))
			}

			// A generation is an isolation boundary: nothing written for one is
			// visible from another.
			if _, found, err := tx.SavedView(ctx, root.Key, other); err != nil || found {
				t.Fatalf("view leaked across generations: found=%t err=%v", found, err)
			}

			intents, err := tx.ListViewUserIntents(ctx, generation, indexstore.ViewUserIntentQuery{
				Repository: f.repository, ViewCoordinate: root.Coordinate,
			})
			if err != nil {
				return err
			}
			if len(intents) != 2 {
				t.Fatalf("two owners produced %d intent rows", len(intents))
			}

			// Reads are defensive copies. A caller that mutated a returned
			// filter tree would corrupt every later read of the same row.
			clone := current.Clone()
			if clone.View.Display != nil && current.View.Display != nil {
				clone.View.Display.Columns[0] = protocol.ViewColumnStatus
				if current.View.Display.Columns[0] != protocol.ViewColumnTitle {
					t.Fatal("a cloned view shares its display columns with the record")
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.ResetGeneration(ctx, f.repository, generation)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			if _, found, err := tx.SavedView(ctx, root.Key, generation); err != nil || found {
				t.Fatalf("view survived a generation reset: found=%t err=%v", found, err)
			}
			if _, found, err := tx.ViewUserIntent(ctx, intent.Key, generation); err != nil || found {
				t.Fatalf("intent survived a generation reset: found=%t err=%v", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
