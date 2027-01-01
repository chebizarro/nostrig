package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// runIntakeContract exercises the sqlcore intake family (595 lines) against
// every backend: retained request revisions, the folded triage projection, its
// generation scoping, and its compare-and-set. Before this contract the string
// "Intake" appeared in no _test.go under internal/indexstore, so the intake
// tables -- among the largest in the schema -- had no cross-dialect guard and a
// PostgreSQL-only schema divergence in them would have passed unnoticed.
func runIntakeContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("intake-request-triage-round-trip-and-generation-scoping", func(t *testing.T) {
		ctx := context.Background()
		store := fresh(t, factory)

		owner := strings.Repeat("a", 64)
		repository := "30617:" + owner + ":manifest"
		policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
		if err != nil {
			t.Fatal(err)
		}
		policy := "30910:" + owner + ":" + policyD
		policyEvent := strings.Repeat("c", 64)
		submitter := strings.Repeat("e", 64)

		requestRecord, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
			ProjectionGeneration: "gen-1",
			Request: protocol.IntakeRequestV1{
				Schema:        protocol.SchemaIntakeRequestV1,
				Repository:    repository,
				Policy:        policy,
				PolicyEventID: policyEvent,
				Source:        protocol.IntakeSourceSelfService,
				Requester:     protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: submitter},
				Title:         "Conformance intake request",
			},
			EventID:   strings.Repeat("1", 64),
			Author:    submitter,
			CreatedAt: 100,
		})
		if err != nil {
			t.Fatal(err)
		}

		triageRecord, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
			Coordinate:           requestRecord.Coordinate,
			ProjectionGeneration: "gen-1",
			HasRequest:           true,
			CurrentEventID:       requestRecord.EventID,
			Submitter:            submitter,
			SubmittedAt:          100,
			State:                protocol.IntakeStateNew,
		})
		if err != nil {
			t.Fatal(err)
		}

		var triageRevision uint64
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, generation(repository, "gen-1")); err != nil {
				return err
			}
			if err := tx.PutIntakeRequestRevision(ctx, requestRecord); err != nil {
				return err
			}
			rev, err := tx.ReplaceIntakeTriageProjection(ctx, triageRecord, 0)
			triageRevision = rev
			return err
		}); err != nil {
			t.Fatal(err)
		}

		query := indexstore.IntakeRequestQuery{Repository: repository, Disposition: indexstore.IntakeDispositionFilterAll}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			revision, found, err := tx.IntakeRequestRevision(ctx, repository, "gen-1", requestRecord.EventID)
			if err != nil || !found {
				return fmt.Errorf("request revision found=%v err=%v", found, err)
			}
			if revision.Coordinate != requestRecord.Coordinate || revision.Request.Title != "Conformance intake request" {
				return fmt.Errorf("request revision mismatch %#v", revision)
			}
			revisions, err := tx.ListIntakeRequestRevisions(ctx, "gen-1", query)
			if err != nil {
				return err
			}
			if len(revisions) != 1 {
				return fmt.Errorf("request revisions=%d want 1", len(revisions))
			}

			triage, found, err := tx.IntakeTriage(ctx, requestRecord.Key, "gen-1")
			if err != nil || !found {
				return fmt.Errorf("triage found=%v err=%v", found, err)
			}
			if triage.State != protocol.IntakeStateNew || triage.CurrentEventID != requestRecord.EventID {
				return fmt.Errorf("triage mismatch %#v", triage)
			}
			triaged, err := tx.ListIntakeTriage(ctx, "gen-1", query)
			if err != nil {
				return err
			}
			if len(triaged) != 1 {
				return fmt.Errorf("triage rows=%d want 1", len(triaged))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// Generation scoping: an empty sibling generation sees neither the
		// request revision nor the triage projection.
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.CreateGeneration(ctx, generation(repository, "gen-2"))
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			if _, found, err := tx.IntakeTriage(ctx, requestRecord.Key, "gen-2"); err != nil || found {
				return fmt.Errorf("triage leaked into gen-2 found=%v err=%v", found, err)
			}
			revisions, err := tx.ListIntakeRequestRevisions(ctx, "gen-2", query)
			if err != nil {
				return err
			}
			if len(revisions) != 0 {
				return fmt.Errorf("gen-2 request revisions=%d want 0", len(revisions))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// Compare-and-set: replacing the projection against a stale revision is
		// refused, so a concurrent fold cannot silently clobber a newer row.
		updated, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
			Coordinate:           requestRecord.Coordinate,
			ProjectionGeneration: "gen-1",
			HasRequest:           true,
			CurrentEventID:       requestRecord.EventID,
			Submitter:            submitter,
			SubmittedAt:          100,
			State:                protocol.IntakeStateAccepted,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, err := tx.ReplaceIntakeTriageProjection(ctx, updated, triageRevision+7)
			return err
		}); !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale triage CAS error=%v want %v", err, indexstore.ErrProjectionConflict)
		}
	})
}
