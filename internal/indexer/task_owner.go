package indexer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (i *Indexer) processOperation(ctx context.Context, source SourceEnvelope, record indexstore.ValidEventRecord, operation protocol.Operation, attempt uint64) (IngestResult, error) {
	if operation.Domain == protocol.DomainMemory && operation.Op == protocol.OpMemoryAppend {
		payload, _, err := protocol.CanonicalMemoryAppendPayload(&operation, record.PubKey)
		if err != nil {
			return IngestResult{}, err
		}
		return i.processMemoryOperation(ctx, source, record, operation, payload, attempt)
	}
	if operation.Domain == protocol.DomainGate && operation.Op == protocol.OpGateRespond {
		response, _, err := protocol.CanonicalGateResponseV1(operation.Value)
		if err != nil {
			return IngestResult{}, err
		}
		return i.processGateResponse(ctx, source, record, operation, response, attempt)
	}
	if operation.Domain == protocol.DomainSecurity {
		payload, err := protocol.DecodeSecurityOperation(operation, record.CreatedAt)
		if err != nil {
			return IngestResult{}, err
		}
		return i.processSecurityOperation(ctx, source, record, operation, payload, attempt)
	}
	if operation.Domain == protocol.DomainProjectHealth {
		// Project health has its own reducer. Routing it here rather than into the
		// generic path below is what keeps it out of task materialization: a
		// project's health is not a field of any task.
		payload, err := protocol.DecodeProjectHealthAppend(operation, record.CreatedAt)
		if err != nil {
			return IngestResult{}, err
		}
		return i.processProjectHealth(ctx, source, record, operation, payload, attempt)
	}
	if operation.Domain == protocol.DomainConversation {
		payload, err := protocol.DecodeConversationMutation(operation)
		if err != nil {
			return IngestResult{}, err
		}
		return i.processConversationMutation(ctx, source, record, operation, payload, attempt)
	}
	if operation.Domain == protocol.DomainRetention {
		// A compaction record is authorized owner-only and never materialized into
		// a task. Routing it here rather than through the generic path is what
		// keeps the deletion authority from being decided by the ordinary
		// operation authorizer, which admits every principal a grant reaches.
		payload, err := protocol.DecodeCompactionRecord(operation)
		if err != nil {
			return IngestResult{}, err
		}
		return i.processCompactionRecord(ctx, source, record, operation, payload, attempt)
	}
	if operation.Domain == protocol.DomainTriage {
		// Triage has its own reducer for the same reason project health does: a
		// decision is about a request, and folding it through task
		// materialization would give an intake's state a second, unreduced
		// meaning inside a task.
		payload, err := protocol.DecodeIntakeDecision(operation, record.CreatedAt)
		if err != nil {
			return IngestResult{}, err
		}
		return i.processTriageDecision(ctx, source, record, operation, payload, attempt)
	}
	decision := i.decideOperation(ctx, authorizationEvent(record, source), operation)
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return i.persistNonMaterialized(ctx, source, record, decision, attempt, false)
	}
	if operation.Domain != protocol.DomainTask && operation.Domain != protocol.DomainComment && operation.Domain != protocol.DomainGate {
		return i.persistNonMaterialized(ctx, source, record, decision, attempt, false)
	}
	key := indexstore.TaskKey{Repository: operation.Repository, TaskID: operation.TaskID}
	generation, release, err := i.beginRepositoryRound(ctx, key.Repository)
	if err != nil {
		return IngestResult{}, err
	}
	defer release()
	owner := i.taskOwner(key)
	owner.mu.Lock()
	defer owner.mu.Unlock()

	engine, rowRevision, err := i.loadTaskMaterializer(ctx, key, generation)
	if err != nil {
		return IngestResult{}, err
	}
	result := engine.Apply(source.Event, decision.Decision)
	projection, projectionAvailable, err := buildTaskRecord(key, generation, engine, i.options.Materializer)
	if err != nil {
		return IngestResult{}, err
	}
	evidence, err := authorizationEvidence(record, attempt, decision)
	if err != nil {
		return IngestResult{}, err
	}
	status, disposition, reason := mapApplyResult(result)
	now := receivedAt(source)
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.PutValidEvent(ctx, record); err != nil {
			return err
		}
		if source.Relay != "" {
			if err := tx.ObserveValidEvent(ctx, validObservation(record, source)); err != nil {
				return err
			}
		}
		if err := tx.PutAuthorizationEvidence(ctx, evidence); err != nil {
			return err
		}
		if err := tx.ClearQuarantine(ctx, record.EventID); err != nil {
			return err
		}
		if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{
			Repository: key.Repository, GenerationID: generation, EventID: record.EventID,
			Task: key, Disposition: disposition, Reason: reason, AppliedAt: now,
		}); err != nil {
			return err
		}
		for _, cascade := range result.Cascade {
			cascadeDisposition := indexstore.DispositionApplied
			cascadeReason := indexstore.ReasonCode("")
			if cascade.Status == materializer.StatusRejected {
				cascadeDisposition = indexstore.DispositionRejectedMaterializer
				cascadeReason = indexstore.ReasonMaterializerRejected
			}
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{
				Repository: key.Repository, GenerationID: generation, EventID: cascade.EventID,
				Task: key, Disposition: cascadeDisposition, Reason: cascadeReason, AppliedAt: now,
			}); err != nil {
				return err
			}
		}
		if disposition == indexstore.DispositionApplied {
			// The notification source feed records what happened, in the same
			// transaction that recorded it happening. A source written outside
			// this write could survive an operation that did not apply, and the
			// worker would derive a notification about a change no reader sees.
			if err := recordNotificationSource(ctx, tx, generation, record, operation); err != nil {
				return err
			}
		}
		if projectionAvailable {
			if _, err := tx.ReplaceTaskProjection(ctx, projection, rowRevision); err != nil {
				return err
			}
		} else if err := tx.OpenGap(ctx, taskGap(key, "projection", source, indexstore.ReasonProjectionUnavailable, "required checkpoint fields are not materialized yet")); err != nil {
			return err
		}
		if result.Status == materializer.StatusPendingParent {
			if err := tx.OpenGap(ctx, eventGap(record.EventID, "pending", key.Repository, source, indexstore.ReasonMissingParent, strings.Join(result.MissingParents, ","))); err != nil {
				return err
			}
		}
		if result.Status == materializer.StatusRejected && result.Rejection != nil && result.Rejection.Retryable {
			if err := tx.OpenGap(ctx, eventGap(record.EventID, "materializer", key.Repository, source, indexstore.ReasonMissingSeedProvenance, result.Rejection.Message)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return IngestResult{}, err
	}
	if err := i.refreshRepositoryConversations(ctx, generation, key.Repository); err != nil {
		return IngestResult{}, err
	}
	gapErr := i.closeGap(ctx, eventGapID(record.EventID, "authorization"))
	if result.Status != materializer.StatusPendingParent {
		gapErr = errors.Join(gapErr, i.closeGap(ctx, eventGapID(record.EventID, "pending")))
	}
	for _, cascade := range result.Cascade {
		gapErr = errors.Join(gapErr, i.closeGap(ctx, eventGapID(cascade.EventID, "pending")))
	}
	if projectionAvailable {
		gapErr = errors.Join(gapErr, i.closeGap(ctx, taskGapID(key, "projection")))
	}
	if gapErr != nil {
		return IngestResult{}, gapErr
	}
	released := make([]string, 0, len(result.Cascade))
	for _, cascade := range result.Cascade {
		released = append(released, cascade.EventID)
	}
	sort.Strings(released)
	return IngestResult{
		Status: status, EventID: record.EventID, RawDigest: record.RawDigest, Task: key,
		Disposition: disposition, Reason: reason, ProjectionRevision: projection.ProjectionRevision,
		ReleasedPendingIDs: released,
	}, nil
}

func mapApplyResult(result materializer.ApplyResult) (IngestStatus, indexstore.EventDisposition, indexstore.ReasonCode) {
	if result.Duplicate {
		return IngestDuplicate, indexstore.DispositionApplied, ""
	}
	switch result.Status {
	case materializer.StatusApplied:
		return IngestApplied, indexstore.DispositionApplied, ""
	case materializer.StatusPendingParent:
		return IngestPendingParent, indexstore.DispositionPendingParent, indexstore.ReasonMissingParent
	default:
		return IngestRejected, indexstore.DispositionRejectedMaterializer, indexstore.ReasonMaterializerRejected
	}
}

func (i *Indexer) loadTaskMaterializer(ctx context.Context, key indexstore.TaskKey, generation string) (*materializer.TaskMaterializer, uint64, error) {
	var stored indexstore.TaskRecord
	var found bool
	var replay []indexstore.ReplayInput
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		stored, found, err = tx.Task(ctx, key, generation)
		if err != nil {
			return err
		}
		replay, err = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: key.Repository, Task: &key})
		return err
	}); err != nil {
		return nil, 0, err
	}
	var engine *materializer.TaskMaterializer
	var err error
	if found {
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(stored.CheckpointJSON, &checkpoint); err != nil {
			return nil, 0, fmt.Errorf("%w: decode task checkpoint: %v", indexstore.ErrCorruptCanonicalJSON, err)
		}
		var basis *materializer.ReplayBasis
		if len(stored.ReplayBasisJSON) != 0 {
			basis = &materializer.ReplayBasis{}
			if err := json.Unmarshal(stored.ReplayBasisJSON, basis); err != nil {
				return nil, 0, fmt.Errorf("%w: decode task replay basis: %v", indexstore.ErrCorruptReplayBasis, err)
			}
		}
		engine, err = materializer.RestoreTask(i.options.Materializer, localCheckpointEvent(checkpoint), basis, allowMutationDecision())
		if err != nil {
			return nil, 0, fmt.Errorf("%w: restore task %s/%s: %v", indexstore.ErrCorruptReplayBasis, key.Repository, key.TaskID, err)
		}
	} else {
		engine, err = materializer.NewTask(materializer.TaskCoordinate{Repository: key.Repository, TaskID: key.TaskID}, i.options.Materializer)
		if err != nil {
			return nil, 0, err
		}
	}
	for _, input := range replay {
		if input.Event.Kind != protocol.KindOperation || input.Authorization.Resolution != indexstore.AuthorizationAllowed ||
			input.Authorization.Decision.Outcome != materializer.AuthorizationAllow {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return nil, 0, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		engine.Apply(&event, input.Authorization.Decision)
	}
	if found {
		return engine, stored.RowRevision, nil
	}
	return engine, 0, nil
}

func localCheckpointEvent(checkpoint protocol.TaskCheckpointV3) *gonostr.Event {
	content, _ := json.Marshal(checkpoint)
	d, _ := protocol.TaskCheckpointDValue(checkpoint.Repository, checkpoint.Task.ID)
	tags := gonostr.Tags{
		{protocol.TagSchema, checkpoint.Schema},
		{protocol.TagD, d},
		{protocol.TagTopic, "manifest:task-checkpoint"},
		{protocol.TagAddress, checkpoint.Repository},
		{protocol.TagAddress, checkpoint.Policy},
	}
	for _, indexed := range []struct{ tag, value string }{
		{"status", checkpoint.Task.Status},
		{"status-category", string(checkpoint.Task.StatusCategory)},
		{"team", checkpoint.Task.TeamID},
		{"workflow-state", checkpoint.Task.WorkflowStateID},
		{"assignee", checkpoint.Task.Assignee},
		{"cycle", checkpoint.Task.CycleID},
	} {
		if indexed.value != "" {
			tags = append(tags, gonostr.Tag{indexed.tag, indexed.value})
		}
	}
	for _, projectID := range checkpoint.Task.ProjectIDs {
		tags = append(tags, gonostr.Tag{"project", projectID})
	}
	id, _ := gonostr.IDFromHex(strings.Repeat("1", 64))
	pubkey, _ := gonostr.PubKeyFromHex(strings.Repeat("2", 64))
	return &gonostr.Event{ID: id, PubKey: pubkey, Kind: gonostr.Kind(protocol.KindTaskCheckpoint), Tags: tags, Content: string(content)}
}

func (i *Indexer) closeGap(ctx context.Context, gapID string) error {
	err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.CloseGap(ctx, gapID, receivedAt(SourceEnvelope{}))
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
