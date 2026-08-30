package indexer

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
)

// canonicalReplayBasisJSON preserves the materializer replay basis self-digest
// after recursive JSON canonicalization. Canonicalization can normalize nested
// RawMessage values, so the digest must describe the typed representation that
// RestoreTask will decode, not the pre-canonical byte layout.
func canonicalReplayBasisJSON(basis materializer.ReplayBasis) ([]byte, error) {
	initial, err := json.Marshal(basis)
	if err != nil {
		return nil, err
	}
	canonical, err := indexstore.CanonicalJSON(initial)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(canonical, &basis); err != nil {
		return nil, err
	}
	basis.Digest = ""
	unsigned, err := json.Marshal(basis)
	if err != nil {
		return nil, err
	}
	basis.Digest = indexstore.DigestBytes(unsigned)
	encoded, err := json.Marshal(basis)
	if err != nil {
		return nil, err
	}
	return indexstore.CanonicalJSON(encoded)
}

func buildTaskRecord(key indexstore.TaskKey, generation string, engine *materializer.TaskMaterializer, config materializer.Config) (indexstore.TaskRecord, bool, error) {
	snapshot, err := engine.Snapshot()
	if err != nil {
		// Early task operations may be valid before required checkpoint fields are
		// all present. Their verified raw inputs remain replayable; a later event
		// will make the canonical projection exportable.
		return indexstore.TaskRecord{}, false, nil
	}
	checkpointJSON, err := json.Marshal(snapshot)
	if err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	var basisJSON []byte
	basis, basisErr := engine.ExportReplayBasis()
	if basisErr == nil {
		basisJSON, err = canonicalReplayBasisJSON(basis)
		if err != nil {
			return indexstore.TaskRecord{}, false, err
		}
	} else {
		var materializerErr *materializer.Error
		if !errors.As(basisErr, &materializerErr) || materializerErr.Code != materializer.CodeMissingSeedProvenance {
			return indexstore.TaskRecord{}, false, basisErr
		}
	}

	conflicts := engine.Conflicts()
	conflictRecords := make([]indexstore.ConflictRecord, 0, len(conflicts))
	for _, conflict := range conflicts {
		raw, err := json.Marshal(conflict)
		if err != nil {
			return indexstore.TaskRecord{}, false, err
		}
		conflictRecords = append(conflictRecords, indexstore.ConflictRecord{
			Kind: conflict.Kind, Field: conflict.Field,
			WinnerEventID: conflict.Winner.EventID, LoserEventID: conflict.Loser.EventID,
			CanonicalJSON: raw,
		})
	}
	dependencies := make([]indexstore.DependencyRecord, 0, len(snapshot.Task.Dependencies))
	for _, edge := range snapshot.Task.Dependencies {
		raw, err := json.Marshal(edge)
		if err != nil {
			return indexstore.TaskRecord{}, false, err
		}
		dependencies = append(dependencies, indexstore.DependencyRecord{
			Source: key, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: raw,
		})
	}
	pending := engine.Pending()
	pendingRecords := make([]indexstore.PendingRecord, 0, len(pending))
	for _, operation := range pending {
		pendingRecords = append(pendingRecords, indexstore.PendingRecord{
			EventID: operation.Context.EventID, Task: key,
			Reason: indexstore.ReasonMissingParent, MissingParents: operation.MissingParents,
		})
	}
	comments, commentRevisions, err := projectComments(key, engine)
	if err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	state := engine.StateInfo()
	completeness := indexstore.Completeness(state.Completeness)
	if completeness != indexstore.CompletenessComplete && completeness != indexstore.CompletenessPendingParents &&
		completeness != indexstore.CompletenessStale && completeness != indexstore.CompletenessBoundedIncomplete {
		return indexstore.TaskRecord{}, false, fmt.Errorf("unknown materializer completeness %q", state.Completeness)
	}
	record := indexstore.TaskRecord{
		Key: key, ProjectionGeneration: generation,
		CheckpointJSON: checkpointJSON, ReplayBasisJSON: basisJSON,
		Frontier: engine.Frontier(), Conflicts: conflictRecords, Dependencies: dependencies,
		Pending: pendingRecords, Comments: comments, CommentRevisions: commentRevisions,
		MaterializerCompleteness: completeness,
		MissingSeedProvenance:    completeness == indexstore.CompletenessBoundedIncomplete,
		ProtocolVersion:          config.ProtocolVersion, MaterializerVersion: config.MaterializerVersion,
	}
	canonical, err := indexstore.CanonicalTaskRecord(record)
	if err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	return canonical, true, nil
}
