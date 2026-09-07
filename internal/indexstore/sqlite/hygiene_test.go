package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func hygieneTaskRecord(t *testing.T, generationID, taskID string) indexstore.TaskRecord {
	t.Helper()
	checkpoint := protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: "repo",
		ProtocolVersion: "3", MaterializerVersion: "hygiene-sqlite",
		Task: protocol.TaskStateV3{ID: taskID, Repository: "repo", Title: taskID, Status: "open", StatusCategory: protocol.StatusUnstarted}}
	body, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: indexstore.TaskKey{Repository: "repo", TaskID: taskID}, ProjectionGeneration: generationID,
		CheckpointJSON: body, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "hygiene-sqlite",
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func seedHygieneActivityStore(t *testing.T) (*Store, indexstore.GenerationRecord) {
	t.Helper()
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	generation := indexstore.GenerationRecord{Repository: "repo", GenerationID: "hygiene-generation",
		Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory,
		InputSetDigest: indexstore.DigestBytes([]byte("inputs")), StartedAt: time.Unix(1, 0).UTC()}
	decision := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}
	_, digest, err := indexstore.CanonicalAuthorizationDecision(decision)
	if err != nil {
		t.Fatal(err)
	}
	eventID := strings.Repeat("a", 64)
	raw := []byte(`{"id":"` + eventID + `"}`)
	event := indexstore.ValidEventRecord{EventID: eventID, Kind: protocol.KindOperation, PubKey: strings.Repeat("f", 64),
		CreatedAt: 4242, Repository: "repo", TaskID: "task-a", Raw: raw, RawDigest: indexstore.DigestBytes(raw),
		Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: 1, FirstSeenAt: time.Unix(1, 0).UTC()}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		if _, err := tx.ReplaceTaskProjection(ctx, hygieneTaskRecord(t, generation.GenerationID, "task-a"), 0); err != nil {
			return err
		}
		if _, err := tx.PutValidEvent(ctx, event); err != nil {
			return err
		}
		if err := tx.PutAuthorizationEvidence(ctx, indexstore.AuthorizationEvidence{EventID: eventID, AttemptSequence: 1,
			Resolution: indexstore.AuthorizationAllowed, Decision: decision, DecisionDigest: digest,
			Effective: true, DecidedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		return tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: "repo", GenerationID: generation.GenerationID,
			EventID: eventID, Task: indexstore.TaskKey{Repository: "repo", TaskID: "task-a"},
			Disposition: indexstore.DispositionApplied, AppliedAt: time.Unix(1, 0).UTC()})
	}); err != nil {
		t.Fatal(err)
	}
	return store, generation
}

func TestListTaskActivityReadsAppliedOperationMaximum(t *testing.T) {
	ctx := context.Background()
	store, generation := seedHygieneActivityStore(t)
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		records, err := tx.ListTaskActivity(ctx, "repo", generation.GenerationID, 10)
		if err != nil {
			return err
		}
		if len(records) != 1 || records[0].LatestAppliedOperationAt == nil || *records[0].LatestAppliedOperationAt != 4242 {
			t.Fatalf("activity records=%#v", records)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestListTaskActivityRejectsProjectionRevisionDrift(t *testing.T) {
	ctx := context.Background()
	store, generation := seedHygieneActivityStore(t)
	if _, err := store.DB().ExecContext(ctx, `UPDATE task_projections SET projection_revision=? WHERE task_id=?`,
		strings.Repeat("0", 64), "task-a"); err != nil {
		t.Fatal(err)
	}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		_, err := tx.ListTaskActivity(ctx, "repo", generation.GenerationID, 10)
		return err
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("activity error = %v, want integrity violation", err)
	}
}

func TestListTaskActivityRejectsFlattenedIdentityDrift(t *testing.T) {
	ctx := context.Background()
	store, generation := seedHygieneActivityStore(t)
	var body []byte
	if err := store.DB().QueryRowContext(ctx, `SELECT record_json FROM task_projections WHERE task_id=?`, "task-a").Scan(&body); err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	record["key"] = map[string]any{"repository": "repo", "task_id": "task-z"}
	forged, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE task_projections SET record_json=? WHERE task_id=?`, forged, "task-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		_, err := tx.ListTaskActivity(ctx, "repo", generation.GenerationID, 10)
		return err
	}); !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("activity error = %v, want integrity violation", err)
	}
}

func TestListTaskActivityRejectsCorruptCanonicalRecord(t *testing.T) {
	ctx := context.Background()
	store, generation := seedHygieneActivityStore(t)
	if _, err := store.DB().ExecContext(ctx, `UPDATE task_projections SET record_json=? WHERE task_id=?`,
		[]byte(`{"key":`), "task-a"); err != nil {
		t.Fatal(err)
	}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		_, err := tx.ListTaskActivity(ctx, "repo", generation.GenerationID, 10)
		return err
	})
	if !errors.Is(err, indexstore.ErrCorruptCanonicalJSON) {
		t.Fatalf("activity error = %v, want corrupt canonical JSON", err)
	}
}

func TestListTaskActivityIgnoresNonOperationKinds(t *testing.T) {
	ctx := context.Background()
	store, generation := seedHygieneActivityStore(t)
	if _, err := store.DB().ExecContext(ctx, `UPDATE valid_events SET kind=?`, protocol.KindTaskCheckpoint); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		records, err := tx.ListTaskActivity(ctx, "repo", generation.GenerationID, 10)
		if err != nil {
			return err
		}
		if len(records) != 1 || records[0].LatestAppliedOperationAt != nil {
			t.Fatalf("checkpoint kind contributed activity: %#v", records)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
