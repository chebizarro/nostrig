package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// runHygieneContract proves the backend-neutral repository activity query used
// by the hygiene application service. The contract deliberately fixes ordering,
// nil history, effective-attempt selection, allowed/applied filtering,
// generation isolation, and scan-limit refusal so every backend agrees before
// any staleness rule is applied above it.
func runHygieneContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("repository-task-activity", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		first := generation("repo", "activity-one")
		second := generation("repo", "activity-two")
		taskA := indexstore.TaskKey{Repository: "repo", TaskID: "task-a"}
		taskB := indexstore.TaskKey{Repository: "repo", TaskID: "task-b"}

		// Oldest applied operation; also applied in the second generation so the
		// query must isolate generations rather than fold every disposition.
		oldest := activityEvent("1", 1, 100, taskA.TaskID)
		// Newest applied operation whose effective allow is followed by a later
		// non-effective unresolved attempt.
		newest := activityEvent("2", 2, 300, taskA.TaskID)
		// Denied authorization must never contribute activity.
		denied := activityEvent("3", 3, 500, taskA.TaskID)
		// Allowed but not applied in this generation.
		pending := activityEvent("4", 4, 700, taskA.TaskID)
		// Allowed and applied, but addressed to another repository.
		foreign := activityEvent("5", 5, 900, taskA.TaskID)
		foreign.Repository = "other-repo"
		// Applied, but its only allow was never made effective. An attempted allow
		// is not an authorization decision.
		ineffective := activityEvent("6", 6, 1100, taskA.TaskID)

		allow := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}
		refuse := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationDeny, Reason: "not permitted"}
		unresolved := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationUnresolved, Reason: "policy unavailable"}
		_, allowDigest, err := indexstore.CanonicalAuthorizationDecision(allow)
		if err != nil {
			t.Fatal(err)
		}
		_, refuseDigest, err := indexstore.CanonicalAuthorizationDecision(refuse)
		if err != nil {
			t.Fatal(err)
		}
		_, unresolvedDigest, err := indexstore.CanonicalAuthorizationDecision(unresolved)
		if err != nil {
			t.Fatal(err)
		}

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, first); err != nil {
				return err
			}
			if err := tx.CreateGeneration(ctx, second); err != nil {
				return err
			}
			for _, record := range []indexstore.TaskRecord{
				activityTask(t, first.GenerationID, taskA.TaskID),
				activityTask(t, first.GenerationID, taskB.TaskID),
				activityTask(t, second.GenerationID, taskA.TaskID),
			} {
				if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
					return err
				}
			}
			for _, event := range []indexstore.ValidEventRecord{oldest, newest, denied, pending, foreign, ineffective} {
				if _, err := tx.PutValidEvent(ctx, event); err != nil {
					return err
				}
			}
			for _, evidence := range []indexstore.AuthorizationEvidence{
				{EventID: oldest.EventID, AttemptSequence: 1, Resolution: indexstore.AuthorizationAllowed,
					Decision: allow, DecisionDigest: allowDigest, Effective: true, DecidedAt: fixedTime},
				{EventID: newest.EventID, AttemptSequence: 1, Resolution: indexstore.AuthorizationAllowed,
					Decision: allow, DecisionDigest: allowDigest, Effective: true, DecidedAt: fixedTime},
				// A later, non-effective attempt must not hide the frozen allow.
				{EventID: newest.EventID, AttemptSequence: 2, Resolution: indexstore.AuthorizationUnresolved,
					Decision: unresolved, DecisionDigest: unresolvedDigest, DecidedAt: fixedTime},
				{EventID: denied.EventID, AttemptSequence: 1, Resolution: indexstore.AuthorizationDenied,
					Decision: refuse, DecisionDigest: refuseDigest, Effective: true, DecidedAt: fixedTime},
				{EventID: pending.EventID, AttemptSequence: 1, Resolution: indexstore.AuthorizationAllowed,
					Decision: allow, DecisionDigest: allowDigest, Effective: true, DecidedAt: fixedTime},
				{EventID: foreign.EventID, AttemptSequence: 1, Resolution: indexstore.AuthorizationAllowed,
					Decision: allow, DecisionDigest: allowDigest, Effective: true, DecidedAt: fixedTime},
				{EventID: ineffective.EventID, AttemptSequence: 1, Resolution: indexstore.AuthorizationUnresolved,
					Decision: unresolved, DecisionDigest: unresolvedDigest, DecidedAt: fixedTime},
				{EventID: ineffective.EventID, AttemptSequence: 2, Resolution: indexstore.AuthorizationAllowed,
					Decision: allow, DecisionDigest: allowDigest, DecidedAt: fixedTime},
			} {
				if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
					return err
				}
			}
			for _, disposition := range []indexstore.DispositionRecord{
				{Repository: "repo", GenerationID: first.GenerationID, EventID: oldest.EventID, Task: taskA,
					Disposition: indexstore.DispositionApplied, AppliedAt: fixedTime},
				{Repository: "repo", GenerationID: first.GenerationID, EventID: newest.EventID, Task: taskA,
					Disposition: indexstore.DispositionApplied, AppliedAt: fixedTime},
				{Repository: "repo", GenerationID: first.GenerationID, EventID: denied.EventID, Task: taskA,
					Disposition: indexstore.DispositionRejectedAuthorization, AppliedAt: fixedTime},
				{Repository: "repo", GenerationID: first.GenerationID, EventID: pending.EventID, Task: taskA,
					Disposition: indexstore.DispositionPendingParent, AppliedAt: fixedTime},
				{Repository: "repo", GenerationID: first.GenerationID, EventID: ineffective.EventID, Task: taskA,
					Disposition: indexstore.DispositionApplied, AppliedAt: fixedTime},
				{Repository: "repo", GenerationID: second.GenerationID, EventID: oldest.EventID, Task: taskA,
					Disposition: indexstore.DispositionApplied, AppliedAt: fixedTime},
			} {
				if err := tx.SetDisposition(ctx, disposition); err != nil {
					return err
				}
			}
			return tx.ActivateGeneration(ctx, "repo", first.GenerationID, "")
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			records, err := tx.ListTaskActivity(ctx, "repo", first.GenerationID, 100)
			if err != nil {
				return err
			}
			if len(records) != 2 || records[0].TaskKey != taskA || records[1].TaskKey != taskB {
				return fmt.Errorf("activity ordering: %#v", records)
			}
			// 1100 is applied but only attempted-allowed, so 300 remains the
			// latest effectively authorized and applied operation.
			if records[0].LatestAppliedOperationAt == nil || *records[0].LatestAppliedOperationAt != 300 {
				return fmt.Errorf("allowed and applied maximum: %#v", records[0])
			}
			if records[1].LatestAppliedOperationAt != nil {
				return fmt.Errorf("checkpoint-only task must report no operation: %#v", records[1])
			}
			for _, record := range records {
				if record.ProjectionRevision == "" {
					return fmt.Errorf("activity projection revision is required: %#v", record)
				}
			}
			isolated, err := tx.ListTaskActivity(ctx, "repo", second.GenerationID, 100)
			if err != nil {
				return err
			}
			if len(isolated) != 1 || isolated[0].TaskKey != taskA ||
				isolated[0].LatestAppliedOperationAt == nil || *isolated[0].LatestAppliedOperationAt != 100 {
				return fmt.Errorf("generation isolation: %#v", isolated)
			}
			if _, err := tx.ListTaskActivity(ctx, "repo", first.GenerationID, 1); !errors.Is(err, indexstore.ErrHygieneScanLimit) {
				return fmt.Errorf("scan limit error = %v", err)
			}
			exact, err := tx.ListTaskActivity(ctx, "repo", first.GenerationID, 2)
			if err != nil || len(exact) != 2 {
				return fmt.Errorf("exact limit page: %#v err=%w", exact, err)
			}
			if _, err := tx.ListTaskActivity(ctx, "", first.GenerationID, 10); err == nil {
				return errors.New("empty repository was accepted")
			}
			if _, err := tx.ListTaskActivity(ctx, "repo", first.GenerationID, 0); err == nil {
				return errors.New("non-positive limit was accepted")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func activityEvent(hexDigit string, sequence uint64, createdAt int64, taskID string) indexstore.ValidEventRecord {
	event := validEvent(hexDigit, sequence, createdAt)
	event.Kind = protocol.KindOperation
	event.TaskID = taskID
	return event
}

func activityTask(t *testing.T, generationID, taskID string) indexstore.TaskRecord {
	t.Helper()
	checkpoint := protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: "repo",
		ProtocolVersion: "3", MaterializerVersion: "hygiene-test",
		Task: protocol.TaskStateV3{ID: taskID, Repository: "repo", Title: taskID, Status: "open", StatusCategory: protocol.StatusUnstarted}}
	body, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: indexstore.TaskKey{Repository: "repo", TaskID: taskID}, ProjectionGeneration: generationID,
		CheckpointJSON: body, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "hygiene-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}
