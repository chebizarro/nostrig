package history

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const maxAuditInputs = 100_000

type auditNode struct {
	input      indexstore.TaskAuditInput
	event      *gonostr.Event
	operation  protocol.Operation
	references []string
}

type replayView struct {
	ordered   []*auditNode
	entries   []HistoryEntry
	revisions map[string]TaskRevision
	final     TaskRevision
	engine    *materializer.TaskMaterializer
}

func prepareAudit(key indexstore.TaskKey, inputs []indexstore.TaskAuditInput) ([]*auditNode, error) {
	if len(inputs) > maxAuditInputs {
		return nil, fmt.Errorf("%w: task has %d audit inputs; maximum is %d", indexstore.ErrHistoryIncomplete, len(inputs), maxAuditInputs)
	}
	nodes := make([]*auditNode, 0, len(inputs))
	seen := make(map[string]struct{}, len(inputs))
	for _, input := range inputs {
		if input.Event.Repository != key.Repository || input.Event.TaskID != key.TaskID || input.Event.Kind != protocol.KindOperation {
			return nil, fmt.Errorf("%w: audit input %s has the wrong task coordinate", indexstore.ErrIntegrityViolation, input.Event.EventID)
		}
		if _, duplicate := seen[input.Event.EventID]; duplicate {
			return nil, fmt.Errorf("%w: duplicate audit event %s", indexstore.ErrIntegrityViolation, input.Event.EventID)
		}
		seen[input.Event.EventID] = struct{}{}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return nil, fmt.Errorf("%w: decode raw event %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		if event.ID.Hex() != input.Event.EventID || event.PubKey.Hex() != input.Event.PubKey ||
			int64(event.CreatedAt) != input.Event.CreatedAt || int(event.Kind) != input.Event.Kind {
			return nil, fmt.Errorf("%w: raw event metadata disagrees for %s", indexstore.ErrIntegrityViolation, input.Event.EventID)
		}
		operation, err := protocol.ValidateOperationEvent(&event)
		if err != nil {
			return nil, fmt.Errorf("%w: revalidate operation %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		if operation.Repository != key.Repository || operation.TaskID != key.TaskID || operation.Op != input.Event.OperationSelector {
			return nil, fmt.Errorf("%w: decoded operation identity disagrees for %s", indexstore.ErrIntegrityViolation, input.Event.EventID)
		}
		references := append([]string(nil), operation.Parents...)
		references = append(references, operation.ObservedAdds...)
		sort.Strings(references)
		references = uniqueStrings(references)
		nodes = append(nodes, &auditNode{input: input, event: &event, operation: *operation, references: references})
	}
	return nodes, nil
}

func linearizeAudit(nodes []*auditNode, include map[string]bool) ([]*auditNode, error) {
	byID := make(map[string]*auditNode, len(nodes))
	for _, node := range nodes {
		if include == nil || include[node.input.Event.EventID] {
			byID[node.input.Event.EventID] = node
		}
	}
	indegree := make(map[string]int, len(byID))
	children := make(map[string][]string, len(byID))
	for id, node := range byID {
		for _, parent := range node.references {
			if byID[parent] == nil {
				continue
			}
			indegree[id]++
			children[parent] = append(children[parent], id)
		}
	}
	ready := make([]*auditNode, 0)
	for id, node := range byID {
		if indegree[id] == 0 {
			ready = append(ready, node)
		}
	}
	sortAuditNodes(ready)
	ordered := make([]*auditNode, 0, len(byID))
	for len(ready) != 0 {
		node := ready[0]
		ready = ready[1:]
		ordered = append(ordered, node)
		for _, child := range children[node.input.Event.EventID] {
			indegree[child]--
			if indegree[child] == 0 {
				ready = append(ready, byID[child])
			}
		}
		sortAuditNodes(ready)
	}
	if len(ordered) != len(byID) {
		return nil, fmt.Errorf("%w: accepted task operations contain a causal cycle", indexstore.ErrIntegrityViolation)
	}
	return ordered, nil
}

func sortAuditNodes(nodes []*auditNode) {
	sort.Slice(nodes, func(i, j int) bool {
		left, right := nodes[i].input.Event, nodes[j].input.Event
		if left.CreatedAt != right.CreatedAt {
			return left.CreatedAt < right.CreatedAt
		}
		return left.EventID < right.EventID
	})
}

func replayAudit(ctx context.Context, key indexstore.TaskKey, generationID string, active indexstore.TaskRecord, nodes []*auditNode, include map[string]bool, includePayload bool) (replayView, error) {
	ordered, err := linearizeAudit(nodes, include)
	if err != nil {
		return replayView{}, err
	}
	engine, err := materializer.NewTask(materializer.TaskCoordinate{Repository: key.Repository, TaskID: key.TaskID}, materializer.Config{
		ProtocolVersion: active.ProtocolVersion, MaterializerVersion: active.MaterializerVersion,
	})
	if err != nil {
		return replayView{}, err
	}
	view := replayView{ordered: ordered, entries: make([]HistoryEntry, 0, len(ordered)), revisions: make(map[string]TaskRevision, len(ordered)), engine: engine}
	for _, node := range ordered {
		if err := ctx.Err(); err != nil {
			return replayView{}, err
		}
		before, err := revisionDocument(engine)
		if err != nil {
			return replayView{}, err
		}
		beforeConflicts := engine.Conflicts()
		entry := HistoryEntry{
			EventID: node.input.Event.EventID, Actor: node.input.Event.PubKey,
			OccurredAt: node.input.Event.CreatedAt, Domain: node.operation.Domain, Operation: node.operation.Op,
			Changes: []FieldChange{}, Conflicts: []ConflictAudit{}, Frontier: engine.Frontier(),
		}
		if node.input.Authorization != nil {
			entry.Authorization = node.input.Authorization.Resolution
		}
		if node.input.Disposition != nil {
			entry.Disposition = node.input.Disposition.Disposition
			entry.Reason = node.input.Disposition.Reason
		}
		if includePayload {
			payload, marshalErr := json.Marshal(node.operation)
			if marshalErr != nil {
				return replayView{}, marshalErr
			}
			entry.Payload, err = indexstore.CanonicalJSON(payload)
			if err != nil {
				return replayView{}, err
			}
		}

		resolution, decision, err := auditAuthorization(node.input.Authorization)
		if err != nil {
			return replayView{}, fmt.Errorf("%w: event %s: %v", indexstore.ErrIntegrityViolation, node.input.Event.EventID, err)
		}
		switch resolution {
		case indexstore.AuthorizationDenied:
			entry.Effect = EffectDenied
			if err := verifyDisposition(node, indexstore.DispositionRejectedAuthorization); err != nil {
				return replayView{}, err
			}
		case indexstore.AuthorizationUnresolved:
			entry.Effect = EffectUnresolved
			if err := verifyDisposition(node, indexstore.DispositionAuthorizationPending); err != nil {
				return replayView{}, err
			}
		case indexstore.AuthorizationAllowed:
			result := engine.Apply(node.event, decision)
			expected := indexstore.DispositionApplied
			switch result.Status {
			case materializer.StatusPendingParent:
				expected, entry.Effect = indexstore.DispositionPendingParent, EffectPending
			case materializer.StatusRejected:
				expected, entry.Effect = indexstore.DispositionRejectedMaterializer, EffectRejected
			case materializer.StatusApplied:
				// Effect is classified after comparing winning state and conflicts.
			default:
				return replayView{}, fmt.Errorf("%w: unknown apply status %q", indexstore.ErrIntegrityViolation, result.Status)
			}
			if err := verifyDisposition(node, expected); err != nil {
				return replayView{}, err
			}
		}

		after, err := revisionDocument(engine)
		if err != nil {
			return replayView{}, err
		}
		entry.Changes, err = diffDocumentValues(before, after)
		if err != nil {
			return replayView{}, err
		}
		entry.Conflicts = introducedConflicts(beforeConflicts, engine.Conflicts())
		if resolution == indexstore.AuthorizationAllowed && entry.Effect == "" {
			switch {
			case len(entry.Changes) != 0:
				entry.Effect = EffectChanged
			case conflictLostBy(entry.Conflicts, entry.EventID):
				entry.Effect = EffectConflictLoser
			default:
				entry.Effect = EffectNoEffect
			}
		}
		entry.Frontier = engine.Frontier()
		entry.StateDigest, err = documentDigest(after)
		if err != nil {
			return replayView{}, err
		}
		selector := RevisionSelector{Kind: RevisionEvent, EventID: entry.EventID}
		revision, err := revisionFromEngine(engine, selector, generationID, active, entry.EventID, true)
		if err != nil {
			return replayView{}, err
		}
		view.entries = append(view.entries, entry)
		view.revisions[entry.EventID] = revision
	}
	annotateFinalConflictLosers(view.entries, engine.Conflicts())
	view.final, err = revisionFromEngine(engine, RevisionSelector{Kind: RevisionActive}, generationID, active, "", true)
	if err != nil {
		return replayView{}, err
	}
	return view, nil
}

func auditAuthorization(evidence *indexstore.AuthorizationEvidence) (indexstore.AuthorizationResolution, materializer.AuthorizationDecision, error) {
	if evidence == nil || !evidence.Effective || evidence.Resolution == indexstore.AuthorizationUnresolved {
		return indexstore.AuthorizationUnresolved, materializer.AuthorizationDecision{}, nil
	}
	switch evidence.Resolution {
	case indexstore.AuthorizationAllowed:
		if evidence.Decision.Outcome != materializer.AuthorizationAllow {
			return "", materializer.AuthorizationDecision{}, fmt.Errorf("allowed evidence contains %q decision", evidence.Decision.Outcome)
		}
		return evidence.Resolution, evidence.Decision, nil
	case indexstore.AuthorizationDenied:
		if evidence.Decision.Outcome != materializer.AuthorizationDeny {
			return "", materializer.AuthorizationDecision{}, fmt.Errorf("denied evidence contains %q decision", evidence.Decision.Outcome)
		}
		return evidence.Resolution, evidence.Decision, nil
	default:
		return "", materializer.AuthorizationDecision{}, fmt.Errorf("unknown authorization resolution %q", evidence.Resolution)
	}
}

func verifyDisposition(node *auditNode, expected indexstore.EventDisposition) error {
	if node.input.Disposition == nil {
		return nil
	}
	if node.input.Disposition.Disposition != expected {
		return fmt.Errorf("%w: event %s replay disposition %q disagrees with stored %q", indexstore.ErrIntegrityViolation,
			node.input.Event.EventID, expected, node.input.Disposition.Disposition)
	}
	return nil
}

func revisionFromEngine(engine *materializer.TaskMaterializer, selector RevisionSelector, generationID string, active indexstore.TaskRecord, eventID string, exact bool) (TaskRevision, error) {
	state, err := engine.State()
	if err != nil {
		return TaskRevision{}, err
	}
	doc, err := revisionDocument(engine)
	if err != nil {
		return TaskRevision{}, err
	}
	digest, err := documentDigest(doc)
	if err != nil {
		return TaskRevision{}, err
	}
	frontier := engine.Frontier()
	return TaskRevision{
		Selector: selector, State: state, Comments: engine.Comments(), Conflicts: engine.Conflicts(),
		Evidence: RevisionEvidence{
			GenerationID: generationID, ProjectionRevision: active.ProjectionRevision,
			EventID: eventID, Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier),
			StateDigest: digest, Completeness: active.MaterializerCompleteness, Exact: exact,
		},
	}, nil
}

func verifyFinalProjection(key indexstore.TaskKey, active indexstore.TaskRecord, engine *materializer.TaskMaterializer) error {
	snapshot, err := engine.Snapshot()
	if err != nil {
		return fmt.Errorf("%w: reconstruct terminal checkpoint: %v", indexstore.ErrIntegrityViolation, err)
	}
	checkpointJSON, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	conflicts := make([]indexstore.ConflictRecord, 0, len(engine.Conflicts()))
	for _, conflict := range engine.Conflicts() {
		raw, err := json.Marshal(conflict)
		if err != nil {
			return err
		}
		conflicts = append(conflicts, indexstore.ConflictRecord{
			Kind: conflict.Kind, Field: conflict.Field, WinnerEventID: conflict.Winner.EventID,
			LoserEventID: conflict.Loser.EventID, CanonicalJSON: raw,
		})
	}
	dependencies := make([]indexstore.DependencyRecord, 0, len(snapshot.Task.Dependencies))
	for _, edge := range snapshot.Task.Dependencies {
		raw, err := json.Marshal(edge)
		if err != nil {
			return err
		}
		dependencies = append(dependencies, indexstore.DependencyRecord{
			Source: key, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: raw,
		})
	}
	pending := make([]indexstore.PendingRecord, 0, len(engine.Pending()))
	for _, operation := range engine.Pending() {
		pending = append(pending, indexstore.PendingRecord{
			EventID: operation.Context.EventID, Task: key, Reason: indexstore.ReasonMissingParent,
			MissingParents: operation.MissingParents,
		})
	}
	comments := make([]indexstore.CommentRecord, 0, len(engine.Comments()))
	commentRevisions := make([]indexstore.CommentRevisionRecord, 0)
	for _, comment := range engine.Comments() {
		record, err := indexstore.NewCommentRecord(key, comment)
		if err != nil {
			return err
		}
		comments = append(comments, record)
		for _, revision := range engine.CommentHistory(comment.ID) {
			record, err := indexstore.NewCommentRevisionRecord(key, revision)
			if err != nil {
				return err
			}
			commentRevisions = append(commentRevisions, record)
		}
	}
	basis, err := engine.ExportReplayBasis()
	if err != nil {
		return fmt.Errorf("%w: export reconstructed replay basis: %v", indexstore.ErrIntegrityViolation, err)
	}
	basisJSON, err := canonicalHistoryReplayBasisJSON(basis)
	if err != nil {
		return fmt.Errorf("%w: canonicalize reconstructed replay basis: %v", indexstore.ErrIntegrityViolation, err)
	}
	stateInfo := engine.StateInfo()
	reconstructed, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: key, ProjectionGeneration: active.ProjectionGeneration,
		CheckpointJSON: checkpointJSON, ReplayBasisJSON: basisJSON,
		Frontier: engine.Frontier(), Conflicts: conflicts, Dependencies: dependencies, Pending: pending,
		Comments: comments, CommentRevisions: commentRevisions,
		MaterializerCompleteness: indexstore.Completeness(stateInfo.Completeness),
		ProtocolVersion:          active.ProtocolVersion, MaterializerVersion: active.MaterializerVersion,
	})
	if err != nil {
		return fmt.Errorf("%w: canonicalize reconstructed terminal projection: %v", indexstore.ErrIntegrityViolation, err)
	}
	if reconstructed.SnapshotDigest != active.SnapshotDigest || reconstructed.ReplayBasisDigest != active.ReplayBasisDigest ||
		reconstructed.FrontierDigest != active.FrontierDigest || reconstructed.ConflictsDigest != active.ConflictsDigest ||
		reconstructed.DependenciesDigest != active.DependenciesDigest || reconstructed.PendingDigest != active.PendingDigest ||
		reconstructed.CommentsDigest != active.CommentsDigest || reconstructed.CommentRevisionsDigest != active.CommentRevisionsDigest ||
		reconstructed.PendingCount != active.PendingCount || reconstructed.ProjectionRevision != active.ProjectionRevision {
		return fmt.Errorf("%w: reconstructed terminal projection digests disagree for %s/%s", indexstore.ErrIntegrityViolation, key.Repository, key.TaskID)
	}
	return nil
}

func canonicalHistoryReplayBasisJSON(basis materializer.ReplayBasis) ([]byte, error) {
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

func introducedConflicts(before, after []materializer.Conflict) []ConflictAudit {
	known := make(map[string]struct{}, len(before))
	for _, conflict := range before {
		known[conflictKey(conflict)] = struct{}{}
	}
	output := make([]ConflictAudit, 0)
	for _, conflict := range after {
		if _, exists := known[conflictKey(conflict)]; exists {
			continue
		}
		output = append(output, ConflictAudit{
			Kind: conflict.Kind, Field: conflict.Field, WinnerEventID: conflict.Winner.EventID,
			LoserEventID: conflict.Loser.EventID, WinnerValue: cloneRaw(conflict.WinnerValue), LoserValue: cloneRaw(conflict.LoserValue),
		})
	}
	sort.Slice(output, func(i, j int) bool {
		if output[i].Field != output[j].Field {
			return output[i].Field < output[j].Field
		}
		if output[i].WinnerEventID != output[j].WinnerEventID {
			return output[i].WinnerEventID < output[j].WinnerEventID
		}
		return output[i].LoserEventID < output[j].LoserEventID
	})
	return output
}

func conflictKey(conflict materializer.Conflict) string {
	return string(conflict.Kind) + "\x00" + conflict.Field + "\x00" + conflict.Winner.EventID + "\x00" + conflict.Loser.EventID
}

func annotateFinalConflictLosers(entries []HistoryEntry, conflicts []materializer.Conflict) {
	byID := make(map[string]int, len(entries))
	for i := range entries {
		byID[entries[i].EventID] = i
	}
	for _, conflict := range conflicts {
		index, ok := byID[conflict.Loser.EventID]
		if !ok {
			continue
		}
		entry := &entries[index]
		if entry.Effect == EffectChanged || entry.Effect == EffectNoEffect {
			entry.Effect = EffectConflictLoser
		}
		audit := ConflictAudit{
			Kind: conflict.Kind, Field: conflict.Field, WinnerEventID: conflict.Winner.EventID,
			LoserEventID: conflict.Loser.EventID, WinnerValue: cloneRaw(conflict.WinnerValue), LoserValue: cloneRaw(conflict.LoserValue),
		}
		present := false
		for _, existing := range entry.Conflicts {
			if existing.Kind == audit.Kind && existing.Field == audit.Field && existing.WinnerEventID == audit.WinnerEventID && existing.LoserEventID == audit.LoserEventID {
				present = true
				break
			}
		}
		if !present {
			entry.Conflicts = append(entry.Conflicts, audit)
		}
	}
}

func conflictLostBy(conflicts []ConflictAudit, eventID string) bool {
	for _, conflict := range conflicts {
		if conflict.LoserEventID == eventID {
			return true
		}
	}
	return false
}

func cloneRaw(input json.RawMessage) json.RawMessage { return append(json.RawMessage(nil), input...) }

func uniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	output := values[:0]
	for _, value := range values {
		if value != "" && (len(output) == 0 || output[len(output)-1] != value) {
			output = append(output, value)
		}
	}
	return output
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
