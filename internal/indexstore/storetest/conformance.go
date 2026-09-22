// Package storetest provides a reusable conformance suite for indexstore backends.
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Factory opens a fresh, isolated store for one conformance subtest.
type Factory func(testing.TB) indexstore.Store

// Run executes the backend-neutral indexstore behavioral contract.
func Run(t *testing.T, factory Factory) {
	t.Helper()
	runMemoryContract(t, factory)
	runFormulaMoleculeGateContract(t, factory)
	runTeamPolicyContract(t, factory)
	runWorkflowConfigurationContract(t, factory)
	runTemplateContract(t, factory)
	runProjectContract(t, factory)
	runCycleContract(t, factory)
	runSavedViewContract(t, factory)
	runHierarchyContract(t, factory)
	runIntakeContract(t, factory)
	runNotificationContract(t, factory)
	runQueryContract(t, factory)
	runSearchContract(t, factory)
	runHygieneContract(t, factory)
	runImportContributionContract(t, factory)
	runReplayOrderingContract(t, factory)
	runCompactionDeletionContract(t, factory)
	t.Run("schema-version", func(t *testing.T) {
		store := fresh(t, factory)
		version, err := store.SchemaVersion(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if version < 3 {
			t.Fatalf("schema version = %d, want at least 3", version)
		}
	})

	t.Run("transaction-rollback", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		record := rejected("rollback", "claimed")
		sentinel := errors.New("rollback requested")
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if _, err := tx.PutRejectedInput(ctx, record); err != nil {
				return err
			}
			return sentinel
		}); !errors.Is(err, sentinel) {
			t.Fatalf("write error = %v, want sentinel", err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			_, found, err := tx.RejectedInput(ctx, record.RawDigest)
			if err == nil && found {
				err = errors.New("rolled-back input remained visible")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("valid-event-idempotency-and-provenance", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		event := validEvent("1", 1, 10)
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			inserted, err := tx.PutValidEvent(ctx, event)
			if err != nil || !inserted {
				return fmt.Errorf("first insert: inserted=%v err=%w", inserted, err)
			}
			for _, relay := range []string{"wss://one.example", "wss://two.example"} {
				if err := tx.ObserveValidEvent(ctx, indexstore.ValidEventObservation{
					EventID: event.EventID, Relay: relay, RawDigest: event.RawDigest,
					Stream: indexstore.RelayStreamOperations, FilterDigest: digest("filter"),
					ScanGeneration: "scan-1", FirstSeenAt: fixedTime, LastSeenAt: fixedTime,
				}); err != nil {
					return err
				}
			}
			inserted, err = tx.PutValidEvent(ctx, event)
			if err != nil || inserted {
				return fmt.Errorf("duplicate insert: inserted=%v err=%w", inserted, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			got, found, err := tx.ValidEvent(ctx, event.EventID)
			if err != nil {
				return err
			}
			if !found || got.RawDigest != event.RawDigest {
				return fmt.Errorf("valid event round trip failed: found=%v got=%#v", found, got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("durable-history-paging-and-relay-provenance", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		// Deliberately inserted out of (created_at, event_id) order, and with the
		// arrival watermark disagreeing with the canonical order, so a scan that
		// returned arrival order or paged by input sequence would be visible.
		first, second, third := validEvent("1", 3, 10), validEvent("2", 1, 10), validEvent("3", 2, 20)
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, event := range []indexstore.ValidEventRecord{first, second, third} {
				if _, err := tx.PutValidEvent(ctx, event); err != nil {
					return err
				}
			}
			// Only the first event is attributed to two relays: an archive has to be
			// able to say that one relay served history another did not.
			for _, relay := range []string{"wss://two.example", "wss://one.example"} {
				if err := tx.ObserveValidEvent(ctx, indexstore.ValidEventObservation{
					EventID: first.EventID, Relay: relay, RawDigest: first.RawDigest,
					Stream: indexstore.RelayStreamOperations, FilterDigest: digest("filter"),
					ScanGeneration: "scan-1", FirstSeenAt: fixedTime, LastSeenAt: fixedTime,
				}); err != nil {
					return err
				}
			}
			return tx.ObserveValidEvent(ctx, indexstore.ValidEventObservation{
				EventID: third.EventID, Relay: "wss://one.example", RawDigest: third.RawDigest,
				Stream: indexstore.RelayStreamEntities, FilterDigest: digest("filter"),
				ScanGeneration: "scan-1", FirstSeenAt: fixedTime, LastSeenAt: fixedTime,
			})
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			page, err := tx.ListValidEvents(ctx, "repo", indexstore.ValidEventQuery{Limit: 2})
			if err != nil {
				return err
			}
			if len(page) != 2 || page[0].EventID != first.EventID || page[1].EventID != second.EventID {
				return fmt.Errorf("first page=%d ids=%v", len(page), eventIDs(page))
			}
			observations, err := tx.ListValidEventObservations(ctx, "repo", indexstore.ValidEventQuery{Limit: 2})
			if err != nil {
				return err
			}
			if len(observations) != 2 || observations[0].Relay != "wss://one.example" || observations[1].Relay != "wss://two.example" {
				return fmt.Errorf("first page observations=%#v", observations)
			}
			if !observations[0].FirstSeenAt.Equal(fixedTime) || observations[0].Stream != indexstore.RelayStreamOperations {
				return fmt.Errorf("observation provenance lost: %#v", observations[0])
			}
			cursor := indexstore.ValidEventQuery{AfterCreatedAt: page[1].CreatedAt, AfterEventID: page[1].EventID}
			page, err = tx.ListValidEvents(ctx, "repo", cursor)
			if err != nil {
				return err
			}
			if len(page) != 1 || page[0].EventID != third.EventID {
				return fmt.Errorf("second page=%d ids=%v", len(page), eventIDs(page))
			}
			// The arrival watermark is a separate bound from the page cursor: pinning
			// it must exclude the later-arriving event even though it sorts first.
			page, err = tx.ListValidEvents(ctx, "repo", indexstore.ValidEventQuery{ThroughInputSequence: 2})
			if err != nil {
				return err
			}
			if len(page) != 2 || page[0].EventID != second.EventID || page[1].EventID != third.EventID {
				return fmt.Errorf("watermarked page=%d ids=%v", len(page), eventIDs(page))
			}
			observations, err = tx.ListValidEventObservations(ctx, "repo", indexstore.ValidEventQuery{ThroughInputSequence: 2})
			if err != nil {
				return err
			}
			if len(observations) != 1 || observations[0].EventID != third.EventID {
				return fmt.Errorf("watermarked observations=%#v", observations)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("rejected-input-raw-identity", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		one := rejected("forged-one", strings.Repeat("a", 64))
		two := rejected("forged-two", strings.Repeat("a", 64))
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, record := range []indexstore.RejectedInputRecord{one, two} {
				inserted, err := tx.PutRejectedInput(ctx, record)
				if err != nil || !inserted {
					return fmt.Errorf("put rejected: inserted=%v err=%w", inserted, err)
				}
				if err := tx.ObserveRejectedInput(ctx, indexstore.RejectedInputObservation{
					RawDigest: record.RawDigest, Relay: "wss://relay.example",
					Stream: indexstore.RelayStreamOperations, FilterDigest: digest("filter"),
					ScanGeneration: "scan-1", FirstSeenAt: fixedTime, LastSeenAt: fixedTime,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if one.RawDigest == two.RawDigest {
			t.Fatal("test fixture collision")
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			for _, key := range []string{one.RawDigest, two.RawDigest} {
				if _, found, err := tx.RejectedInput(ctx, key); err != nil || !found {
					return fmt.Errorf("rejected input %s: found=%v err=%w", key, found, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("authorization-quarantine-and-replay", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		event := validEvent("2", 1, 20)
		decision := materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		}
		_, decisionDigest, err := indexstore.CanonicalAuthorizationDecision(decision)
		if err != nil {
			t.Fatal(err)
		}
		evidence := indexstore.AuthorizationEvidence{
			EventID: event.EventID, AttemptSequence: 1,
			Resolution: indexstore.AuthorizationAllowed, Decision: decision,
			DecisionDigest: decisionDigest, Effective: true, DecidedAt: fixedTime,
		}
		quarantine := indexstore.QuarantineRecord{
			EventID: event.EventID, Reason: indexstore.ReasonAuthorizationUnresolved,
			AttemptCount: 1, RetryAfter: fixedTime.Add(time.Minute), UpdatedAt: fixedTime,
		}
		generation := generation("repo", "generation-1")
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if _, err := tx.PutValidEvent(ctx, event); err != nil {
				return err
			}
			if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
				return err
			}
			if err := tx.SetQuarantine(ctx, quarantine); err != nil {
				return err
			}
			if err := tx.CreateGeneration(ctx, generation); err != nil {
				return err
			}
			if err := tx.ActivateGeneration(ctx, generation.Repository, generation.GenerationID, ""); err != nil {
				return err
			}
			return tx.SetDisposition(ctx, indexstore.DispositionRecord{
				Repository: generation.Repository, GenerationID: generation.GenerationID,
				EventID: event.EventID, Task: indexstore.TaskKey{Repository: "repo", TaskID: "task-1"},
				Disposition: indexstore.DispositionApplied, AppliedAt: fixedTime,
			})
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			items, err := tx.AuthorizationEvidence(ctx, event.EventID)
			if err != nil || len(items) != 1 || !items[0].Effective {
				return fmt.Errorf("authorization evidence: %#v err=%w", items, err)
			}
			if _, found, err := tx.Quarantine(ctx, event.EventID); err != nil || !found {
				return fmt.Errorf("quarantine: found=%v err=%w", found, err)
			}
			replay, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: "repo"})
			if err != nil || len(replay) != 1 || replay[0].Disposition == nil {
				return fmt.Errorf("replay inputs: %#v err=%w", replay, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.ClearQuarantine(ctx, event.EventID) }); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("task-audit-inputs-include-policy-gaps", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
		generation := generation(key.Repository, "history-generation")
		allowedEvent := validEvent("3", 1, 20)
		unresolvedEvent := validEvent("4", 2, 10)
		allowed := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}
		unresolved := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationUnresolved, Reason: "policy unavailable"}
		_, allowedDigest, err := indexstore.CanonicalAuthorizationDecision(allowed)
		if err != nil {
			t.Fatal(err)
		}
		_, unresolvedDigest, err := indexstore.CanonicalAuthorizationDecision(unresolved)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, generation); err != nil {
				return err
			}
			for _, event := range []indexstore.ValidEventRecord{allowedEvent, unresolvedEvent} {
				if _, err := tx.PutValidEvent(ctx, event); err != nil {
					return err
				}
			}
			if err := tx.PutAuthorizationEvidence(ctx, indexstore.AuthorizationEvidence{
				EventID: allowedEvent.EventID, AttemptSequence: 1, Resolution: indexstore.AuthorizationAllowed,
				Decision: allowed, DecisionDigest: allowedDigest, Effective: true, DecidedAt: fixedTime,
			}); err != nil {
				return err
			}
			// A later non-effective attempt must not hide the frozen effective decision.
			if err := tx.PutAuthorizationEvidence(ctx, indexstore.AuthorizationEvidence{
				EventID: allowedEvent.EventID, AttemptSequence: 2, Resolution: indexstore.AuthorizationUnresolved,
				Decision: unresolved, DecisionDigest: unresolvedDigest, DecidedAt: fixedTime.Add(time.Second),
			}); err != nil {
				return err
			}
			if err := tx.PutAuthorizationEvidence(ctx, indexstore.AuthorizationEvidence{
				EventID: unresolvedEvent.EventID, AttemptSequence: 3, Resolution: indexstore.AuthorizationUnresolved,
				Decision: unresolved, DecisionDigest: unresolvedDigest, DecidedAt: fixedTime,
			}); err != nil {
				return err
			}
			if err := tx.SetQuarantine(ctx, indexstore.QuarantineRecord{
				EventID: unresolvedEvent.EventID, Reason: indexstore.ReasonAuthorizationUnresolved,
				AttemptCount: 3, UpdatedAt: fixedTime,
			}); err != nil {
				return err
			}
			for eventID, disposition := range map[string]indexstore.EventDisposition{
				allowedEvent.EventID: indexstore.DispositionApplied, unresolvedEvent.EventID: indexstore.DispositionAuthorizationPending,
			} {
				if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{
					Repository: key.Repository, GenerationID: generation.GenerationID, EventID: eventID,
					Task: key, Disposition: disposition, AppliedAt: fixedTime,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			inputs, err := tx.ListTaskAuditInputs(ctx, key, generation.GenerationID)
			if err != nil {
				return err
			}
			if len(inputs) != 2 || inputs[0].Event.EventID != unresolvedEvent.EventID || inputs[1].Event.EventID != allowedEvent.EventID {
				return fmt.Errorf("task audit ordering: %#v", inputs)
			}
			if inputs[0].Authorization == nil || inputs[0].Authorization.AttemptSequence != 3 || inputs[0].Quarantine == nil ||
				inputs[0].Disposition == nil || inputs[0].Disposition.Disposition != indexstore.DispositionAuthorizationPending {
				return fmt.Errorf("unresolved task audit evidence: %#v", inputs[0])
			}
			if inputs[1].Authorization == nil || !inputs[1].Authorization.Effective || inputs[1].Authorization.AttemptSequence != 1 ||
				inputs[1].Quarantine != nil || inputs[1].Disposition == nil || inputs[1].Disposition.Disposition != indexstore.DispositionApplied {
				return fmt.Errorf("allowed task audit evidence: %#v", inputs[1])
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("checkpoint-candidates", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		event := validEvent("6", 1, 40)
		event.Kind = 30911
		candidate := indexstore.CheckpointCandidate{
			EventID: event.EventID, Task: indexstore.TaskKey{Repository: "repo", TaskID: "task-1"},
			PubKey: event.PubKey, CreatedAt: event.CreatedAt,
			CheckpointJSON:   json.RawMessage(`{"schema":"manifest.task-checkpoint.v3"}`),
			CheckpointDigest: digest("checkpoint"), SeedQuality: indexstore.SeedQualityExactBasis,
			ReplayBasisJSON: json.RawMessage(`{"version":"basis-v1"}`), ReplayBasisDigest: digest("basis"),
			ProtocolVersion: "v3", MaterializerVersion: "m1", CompatibilityRevision: digest("compatibility"),
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if _, err := tx.PutValidEvent(ctx, event); err != nil {
				return err
			}
			return tx.PutCheckpointCandidate(ctx, candidate)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			candidates, err := tx.ListCheckpointCandidates(ctx, candidate.Task)
			if err != nil || len(candidates) != 1 || candidates[0].EventID != candidate.EventID || len(candidates[0].ReplayBasisJSON) == 0 {
				return fmt.Errorf("checkpoint candidates: %#v err=%w", candidates, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("raw-and-projection-rollback-together", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		generation := generation("repo", "generation-1")
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.CreateGeneration(ctx, generation) }); err != nil {
			t.Fatal(err)
		}
		event := validEvent("7", 1, 50)
		key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
		sentinel := errors.New("fail after projection")
		err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if _, err := tx.PutValidEvent(ctx, event); err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, indexstore.TaskRecord{
				Key: key, ProjectionGeneration: generation.GenerationID,
				CheckpointJSON:           json.RawMessage(`{"task":"rollback"}`),
				ReplayBasisJSON:          json.RawMessage(`{"version":"v1"}`),
				MaterializerCompleteness: indexstore.CompletenessComplete,
				ProtocolVersion:          "v3", MaterializerVersion: "m1",
			}, 0); err != nil {
				return err
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("write error = %v, want sentinel", err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			if _, found, err := tx.ValidEvent(ctx, event.EventID); err != nil || found {
				return fmt.Errorf("rolled-back valid event: found=%v err=%w", found, err)
			}
			if _, found, err := tx.Task(ctx, key, generation.GenerationID); err != nil || found {
				return fmt.Errorf("rolled-back projection: found=%v err=%w", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("projection-replacement-and-generation-cas", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		generation := generation("repo", "generation-1")
		key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
		parent := strings.Repeat("3", 64)
		child := strings.Repeat("4", 64)
		record := indexstore.TaskRecord{
			Key: key, ProjectionGeneration: generation.GenerationID,
			CheckpointJSON:  json.RawMessage(`{"task":{"id":"task-1"}}`),
			ReplayBasisJSON: json.RawMessage(`{"version":"basis-v1"}`),
			Frontier:        []string{parent},
			Conflicts: []indexstore.ConflictRecord{{
				Kind: materializer.ConflictScalar, Field: "title",
				WinnerEventID: parent, LoserEventID: child,
				CanonicalJSON: json.RawMessage(`{"field":"title"}`),
			}},
			Dependencies: []indexstore.DependencyRecord{{
				Source: key, EdgeID: "edge-1", TargetTaskID: "task-2", Type: "blocks",
				CanonicalJSON: json.RawMessage(`{"id":"edge-1","target":"task-2"}`),
			}},
			Pending: []indexstore.PendingRecord{{
				EventID: child, Task: key, Reason: indexstore.ReasonMissingParent,
				MissingParents: []string{parent},
			}},
			MaterializerCompleteness: indexstore.CompletenessPendingParents,
			ProtocolVersion:          "v3", MaterializerVersion: "m1",
		}
		var rowRevision uint64
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, generation); err != nil {
				return err
			}
			var err error
			rowRevision, err = tx.ReplaceTaskProjection(ctx, record, 0)
			if err != nil {
				return err
			}
			return tx.ActivateGeneration(ctx, generation.Repository, generation.GenerationID, "")
		}); err != nil {
			t.Fatal(err)
		}
		if rowRevision != 1 {
			t.Fatalf("row revision = %d, want 1", rowRevision)
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, err := tx.ReplaceTaskProjection(ctx, record, 0)
			return err
		}); !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale projection error = %v", err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			active, found, err := tx.ActiveGeneration(ctx, key.Repository)
			if err != nil || !found || active != generation.GenerationID {
				return fmt.Errorf("active generation: %q found=%v err=%w", active, found, err)
			}
			got, found, err := tx.Task(ctx, key, generation.GenerationID)
			if err != nil || !found || got.RowRevision != 1 || got.PendingCount != 1 {
				return fmt.Errorf("task projection: found=%v got=%#v err=%w", found, got, err)
			}
			pending, err := tx.Pending(ctx, key, generation.GenerationID)
			if err != nil || len(pending) != 1 || pending[0].EventID != child {
				return fmt.Errorf("pending projection: %#v err=%w", pending, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		record.Pending = nil
		record.MaterializerCompleteness = indexstore.CompletenessComplete
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			newRevision, err := tx.ReplaceTaskProjection(ctx, record, 1)
			if err == nil && newRevision != 2 {
				err = fmt.Errorf("new row revision = %d, want 2", newRevision)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("comment-projection-replacement-query-and-isolation", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		key := indexstore.TaskKey{Repository: "repo", TaskID: "task-comments"}
		first := generation("repo", "comments-1")
		second := generation("repo", "comments-2")
		commentID := strings.Repeat("a", 64)
		noteID := strings.Repeat("b", 64)
		deletedID := strings.Repeat("c", 64)
		comment, err := indexstore.NewCommentRecord(key, materializer.CommentRecord{
			ID: commentID, Mode: protocol.CommentModeComment, Creator: strings.Repeat("d", 64),
			CreatedAt: 20, CurrentRevisionID: commentID, Body: "thread reply",
			Format: protocol.CommentFormatPlain, SortOrdinal: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		note, err := indexstore.NewCommentRecord(key, materializer.CommentRecord{
			ID: noteID, Mode: protocol.CommentModeNote, Creator: strings.Repeat("d", 64),
			CreatedAt: 10, CurrentRevisionID: noteID, Body: "note",
			Format: protocol.CommentFormatPlain, SortOrdinal: 0,
		})
		if err != nil {
			t.Fatal(err)
		}
		deleted, err := indexstore.NewCommentRecord(key, materializer.CommentRecord{
			ID: deletedID, Mode: protocol.CommentModeComment, Creator: strings.Repeat("e", 64),
			CreatedAt: 30, CurrentRevisionID: deletedID, Deleted: true,
			DeleteEventID: strings.Repeat("f", 64), SortOrdinal: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		revision, err := indexstore.NewCommentRevisionRecord(key, materializer.CommentRevision{
			CommentID: commentID, RevisionEventID: commentID, Action: protocol.CommentActionCreate,
			Mode: protocol.CommentModeComment, Signer: comment.Creator, CreatedAt: 20,
			Body: "thread reply", Format: protocol.CommentFormatPlain, RevisionOrdinal: 0,
		})
		if err != nil {
			t.Fatal(err)
		}
		noteRevision, err := indexstore.NewCommentRevisionRecord(key, materializer.CommentRevision{
			CommentID: noteID, RevisionEventID: noteID, Action: protocol.CommentActionCreate,
			Mode: protocol.CommentModeNote, Signer: note.Creator, CreatedAt: 10,
			Body: "note", Format: protocol.CommentFormatPlain, RevisionOrdinal: 0,
		})
		if err != nil {
			t.Fatal(err)
		}
		deletedCreate, err := indexstore.NewCommentRevisionRecord(key, materializer.CommentRevision{
			CommentID: deletedID, RevisionEventID: deletedID, Action: protocol.CommentActionCreate,
			Mode: protocol.CommentModeComment, Signer: deleted.Creator, CreatedAt: 30,
			Body: "deleted", Format: protocol.CommentFormatPlain, RevisionOrdinal: 0,
		})
		if err != nil {
			t.Fatal(err)
		}
		deletedRevision, err := indexstore.NewCommentRevisionRecord(key, materializer.CommentRevision{
			CommentID: deletedID, RevisionEventID: deleted.DeleteEventID, Action: protocol.CommentActionDelete,
			Mode: protocol.CommentModeComment, Signer: deleted.Creator, CreatedAt: 40, RevisionOrdinal: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		record := indexstore.TaskRecord{
			Key: key, ProjectionGeneration: first.GenerationID,
			CheckpointJSON: json.RawMessage(`{"task":"comments"}`), ReplayBasisJSON: json.RawMessage(`{"version":"v1"}`),
			Comments:                 []indexstore.CommentRecord{deleted, comment, note},
			CommentRevisions:         []indexstore.CommentRevisionRecord{revision, noteRevision, deletedCreate, deletedRevision},
			MaterializerCompleteness: indexstore.CompletenessComplete,
			ProtocolVersion:          "v3", MaterializerVersion: "m1",
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, first); err != nil {
				return err
			}
			if err := tx.CreateGeneration(ctx, second); err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
			isolated := record
			isolated.ProjectionGeneration = second.GenerationID
			isolated.Comments = []indexstore.CommentRecord{note}
			isolated.CommentRevisions = []indexstore.CommentRevisionRecord{noteRevision}
			if _, err := tx.ReplaceTaskProjection(ctx, isolated, 0); err != nil {
				return err
			}
			return tx.ActivateGeneration(ctx, key.Repository, first.GenerationID, "")
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			visible, err := tx.ListComments(ctx, key, first.GenerationID, indexstore.CommentQuery{})
			if err != nil || len(visible) != 2 || visible[0].Current.ID != noteID || visible[1].Current.ID != commentID || len(visible[1].Revisions) != 1 {
				return fmt.Errorf("visible comments: %#v err=%w", visible, err)
			}
			comments, err := tx.ListComments(ctx, key, first.GenerationID, indexstore.CommentQuery{Mode: protocol.CommentModeComment, IncludeDeleted: true})
			if err != nil || len(comments) != 2 || comments[1].Current.ID != deletedID {
				return fmt.Errorf("comment filter: %#v err=%w", comments, err)
			}
			isolated, err := tx.ListComments(ctx, key, second.GenerationID, indexstore.CommentQuery{IncludeDeleted: true})
			if err != nil || len(isolated) != 1 || isolated[0].Current.ID != noteID {
				return fmt.Errorf("generation isolation: %#v err=%w", isolated, err)
			}
			visible[1].Current.Body = "mutated"
			visible[1].Revisions[0].Body = "mutated"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			visible, err := tx.ListComments(ctx, key, first.GenerationID, indexstore.CommentQuery{})
			if err != nil || visible[1].Current.Body != "thread reply" || visible[1].Revisions[0].Body != "thread reply" {
				return fmt.Errorf("defensive comment read: %#v err=%w", visible, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.ActivateGeneration(ctx, key.Repository, second.GenerationID, first.GenerationID)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			active, found, err := tx.ActiveGeneration(ctx, key.Repository)
			if err != nil || !found || active != second.GenerationID {
				return fmt.Errorf("active generation: %q found=%v err=%w", active, found, err)
			}
			visible, err := tx.ListComments(ctx, key, active, indexstore.CommentQuery{IncludeDeleted: true})
			if err != nil || len(visible) != 1 || visible[0].Current.ID != noteID {
				return fmt.Errorf("activated comments: %#v err=%w", visible, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		failed := record
		failed.Comments = nil
		failed.CommentRevisions = nil
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, err := tx.ReplaceTaskProjection(ctx, failed, 0)
			return err
		}); !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("comment projection CAS error = %v", err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			all, err := tx.ListComments(ctx, key, first.GenerationID, indexstore.CommentQuery{IncludeDeleted: true})
			if err != nil || len(all) != 3 {
				return fmt.Errorf("failed CAS changed comments: %#v err=%w", all, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("repository-projection-snapshot", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		generation := generation("repo", "graph-generation")
		source := indexstore.TaskKey{Repository: "repo", TaskID: "task-a"}
		target := indexstore.TaskKey{Repository: "repo", TaskID: "task-b"}
		edge := protocol.TaskDependency{EdgeID: "edge-1", Source: source.TaskID, Target: target.TaskID, Type: "tracks", Metadata: json.RawMessage(`{}`)}
		edgeJSON, err := json.Marshal(edge)
		if err != nil {
			t.Fatal(err)
		}
		sourceRecord := indexstore.TaskRecord{
			Key: source, ProjectionGeneration: generation.GenerationID,
			CheckpointJSON: json.RawMessage(`{"task":"a"}`), ReplayBasisJSON: json.RawMessage(`{"version":"v1"}`),
			Dependencies: []indexstore.DependencyRecord{{
				Source: source, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: edgeJSON,
			}},
			MaterializerCompleteness: indexstore.CompletenessComplete,
			ProtocolVersion:          "v3", MaterializerVersion: "m1",
		}
		targetRecord := indexstore.TaskRecord{
			Key: target, ProjectionGeneration: generation.GenerationID,
			CheckpointJSON: json.RawMessage(`{"task":"b"}`), ReplayBasisJSON: json.RawMessage(`{"version":"v1"}`),
			MaterializerCompleteness: indexstore.CompletenessComplete,
			ProtocolVersion:          "v3", MaterializerVersion: "m1",
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, generation); err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, targetRecord, 0); err != nil {
				return err
			}
			_, err := tx.ReplaceTaskProjection(ctx, sourceRecord, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			snapshot, err := tx.RepositoryProjectionSnapshot(ctx, "repo", generation.GenerationID)
			if err != nil {
				return err
			}
			if snapshot.Repository != "repo" || snapshot.GenerationID != generation.GenerationID ||
				len(snapshot.Tasks) != 2 || snapshot.Tasks[0].Key.TaskID != "task-a" ||
				len(snapshot.Dependencies) != 1 || snapshot.Dependencies[0].EdgeID != edge.EdgeID {
				return fmt.Errorf("repository projection snapshot: %#v", snapshot)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("cursor-coverage-and-gaps", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		key := indexstore.CursorKey{
			Repository: "repo", Relay: "wss://relay.example",
			Stream: indexstore.RelayStreamOperations, FilterDigest: digest("filter"),
		}
		cursor := indexstore.RelayCursor{
			Key: key, BoundarySecond: 10, BoundaryIDs: []string{"b", "a", "a"},
			ScanGeneration: "scan-1", LowerBound: 1, UpperBound: 20, LastSuccessAt: fixedTime,
		}
		gap := indexstore.CoverageGap{
			ID: "gap-1", Key: key, Reason: indexstore.ReasonPageLimit,
			DetailsJSON: json.RawMessage(`{"limit":10}`), ScanGeneration: "scan-1", OpenedAt: fixedTime,
		}
		coverage := indexstore.Coverage{
			Key: key, NetworkState: indexstore.CompletenessBoundedIncomplete,
			SemanticState: indexstore.CompletenessComplete, Reason: indexstore.ReasonPageLimit,
			ScanGeneration: "scan-1", LowerBound: 1, UpperBound: 20,
			Cursor: cursor, ObservedAt: fixedTime, OpenGapIDs: []string{gap.ID},
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.PutCursor(ctx, cursor); err != nil {
				return err
			}
			if err := tx.OpenGap(ctx, gap); err != nil {
				return err
			}
			return tx.PutCoverage(ctx, coverage)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			got, found, err := tx.Cursor(ctx, key)
			if err != nil || !found || len(got.BoundaryIDs) != 2 || got.BoundaryIDs[0] != "a" {
				return fmt.Errorf("cursor: found=%v got=%#v err=%w", found, got, err)
			}
			coverages, err := tx.Coverage(ctx, key.Repository)
			if err != nil || len(coverages) != 1 {
				return fmt.Errorf("coverage: %#v err=%w", coverages, err)
			}
			gaps, err := tx.OpenGaps(ctx, key.Repository)
			if err != nil || len(gaps) != 1 || gaps[0].ID != gap.ID {
				return fmt.Errorf("gaps: %#v err=%w", gaps, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.CloseGap(ctx, gap.ID, fixedTime.Add(time.Hour))
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			gaps, err := tx.OpenGaps(ctx, key.Repository)
			if err == nil && len(gaps) != 0 {
				err = fmt.Errorf("closed gap remained open: %#v", gaps)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("generation-finalize", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		record := generation("repo", "finalized-generation")
		completed := fixedTime.Add(time.Hour)
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, record); err != nil {
				return err
			}
			record.InputSetDigest = digest("final-inputs")
			record.ComparisonJSON = json.RawMessage(`[{"equivalent":true}]`)
			record.CompletedAt = &completed
			return tx.FinalizeGeneration(ctx, record)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			got, found, err := tx.Generation(ctx, record.Repository, record.GenerationID)
			if err != nil || !found || got.Status != indexstore.GenerationStaging || got.InputSetDigest != record.InputSetDigest || got.CompletedAt == nil {
				return fmt.Errorf("finalized generation: found=%v got=%#v err=%w", found, got, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("generation-failure", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		record := generation("repo", "failed-generation")
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, record); err != nil {
				return err
			}
			return tx.MarkGenerationFailed(ctx, record.Repository, record.GenerationID, "injected failure")
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			got, found, err := tx.Generation(ctx, record.Repository, record.GenerationID)
			if err != nil || !found || got.Status != indexstore.GenerationFailed || got.FailureReason != "injected failure" || got.CompletedAt == nil {
				return fmt.Errorf("failed generation: found=%v got=%#v err=%w", found, got, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("generation-reset-retains-durable-inputs", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		event := validEvent("5", 1, 30)
		first := generation("repo", "generation-1")
		second := generation("repo", "generation-2")
		key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if _, err := tx.PutValidEvent(ctx, event); err != nil {
				return err
			}
			if err := tx.CreateGeneration(ctx, first); err != nil {
				return err
			}
			if err := tx.CreateGeneration(ctx, second); err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, indexstore.TaskRecord{
				Key: key, ProjectionGeneration: second.GenerationID,
				CheckpointJSON:           json.RawMessage(`{"task":"staging"}`),
				ReplayBasisJSON:          json.RawMessage(`{"version":"v1"}`),
				MaterializerCompleteness: indexstore.CompletenessComplete,
				ProtocolVersion:          "v3", MaterializerVersion: "m1",
			}, 0); err != nil {
				return err
			}
			if err := tx.ActivateGeneration(ctx, "repo", first.GenerationID, ""); err != nil {
				return err
			}
			if err := tx.ActivateGeneration(ctx, "repo", second.GenerationID, "wrong"); !errors.Is(err, indexstore.ErrGenerationChanged) {
				return fmt.Errorf("generation CAS error = %v", err)
			}
			return tx.ResetGeneration(ctx, "repo", second.GenerationID)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			if _, found, err := tx.ValidEvent(ctx, event.EventID); err != nil || !found {
				return fmt.Errorf("durable event after reset: found=%v err=%w", found, err)
			}
			if _, found, err := tx.Task(ctx, key, second.GenerationID); err != nil || found {
				return fmt.Errorf("reset staging projection: found=%v err=%w", found, err)
			}
			active, found, err := tx.ActiveGeneration(ctx, "repo")
			if err != nil || !found || active != first.GenerationID {
				return fmt.Errorf("active generation after failed CAS: %q found=%v err=%w", active, found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func fresh(t *testing.T, factory Factory) indexstore.Store {
	t.Helper()
	store := factory(t)
	if store == nil {
		t.Fatal("store factory returned nil")
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return store
}

func runImportContributionContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("immutable-import-contribution-index", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		event := validEvent("e", 7, 42)
		event.OperationDomain = protocol.DomainTask
		event.OperationSelector = protocol.OpFieldSet
		event.Import = &protocol.ImportMetadata{BatchID: "imp-" + strings.Repeat("a", 64), Source: "beads.v1.0.3", SourceID: "issue/source-1"}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error { _, err := tx.PutValidEvent(ctx, event); return err }); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			page, err := tx.ListImportContributions(ctx, event.Repository, indexstore.ImportContributionQuery{BatchID: event.Import.BatchID})
			if err != nil {
				return err
			}
			if len(page.Contributions) != 1 {
				return fmt.Errorf("contributions=%d want 1", len(page.Contributions))
			}
			got := page.Contributions[0]
			if got.EventID != event.EventID || got.SourceID != event.Import.SourceID || got.Domain != protocol.DomainTask || got.Operation != protocol.OpFieldSet {
				return fmt.Errorf("unexpected contribution %#v", got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

var fixedTime = time.Unix(1_800_000_000, 123).UTC()

func digest(value string) string { return indexstore.DigestBytes([]byte(value)) }

func eventIDs(records []indexstore.ValidEventRecord) []string {
	output := make([]string, 0, len(records))
	for _, record := range records {
		output = append(output, record.EventID[:4])
	}
	return output
}

func validEvent(hexDigit string, sequence uint64, createdAt int64) indexstore.ValidEventRecord {
	eventID := strings.Repeat(hexDigit, 64)
	raw := []byte(`{"id":"` + eventID + `"}`)
	return indexstore.ValidEventRecord{
		EventID: eventID, Kind: 1900, PubKey: strings.Repeat("f", 64), CreatedAt: createdAt,
		Repository: "repo", TaskID: "task-1", Raw: raw, RawDigest: indexstore.DigestBytes(raw),
		Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: sequence, FirstSeenAt: fixedTime,
	}
}

func rejected(raw, claimedID string) indexstore.RejectedInputRecord {
	body := []byte(raw)
	return indexstore.RejectedInputRecord{
		RawDigest: indexstore.DigestBytes(body), Raw: body, RawLength: int64(len(body)),
		ClaimedID: claimedID, Stage: indexstore.RejectStageNIP01Signature,
		Reason: indexstore.ReasonInvalidSignature, Encoding: indexstore.RawEncodingExactRelayWire,
		FirstSeen: fixedTime,
	}
}

func generation(repository, id string) indexstore.GenerationRecord {
	return indexstore.GenerationRecord{
		Repository: repository, GenerationID: id, Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: digest(id), StartedAt: fixedTime,
	}
}
