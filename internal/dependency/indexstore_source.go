package dependency

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type indexStoreSource struct {
	store    indexstore.Store
	policies PolicyProvider
}

// NewIndexStoreSource adapts an indexstore to the graph snapshot contract. A
// policy provider is optional for read-only graph inspection; when supplied,
// its revision and relation rules are bound into the snapshot and token.
func NewIndexStoreSource(store indexstore.Store, policies ...PolicyProvider) SnapshotSource {
	var provider PolicyProvider
	if len(policies) != 0 {
		provider = policies[0]
	}
	return &indexStoreSource{store: store, policies: provider}
}

func (s *indexStoreSource) Load(ctx context.Context, repository string) (GraphSnapshot, error) {
	if s == nil || s.store == nil {
		return GraphSnapshot{}, fmt.Errorf("dependency snapshot store is required")
	}
	if err := validateRepositoryCoordinate(repository); err != nil {
		return GraphSnapshot{}, err
	}
	var projection indexstore.RepositoryProjectionSnapshot
	var coverage []indexstore.Coverage
	var gaps []indexstore.CoverageGap
	var active string
	var activeFound bool
	err := s.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		active, activeFound, err = tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if activeFound {
			generation, found, err := tx.Generation(ctx, repository, active)
			if err != nil {
				return err
			}
			if !found || generation.Status != indexstore.GenerationActive {
				return fmt.Errorf("%w: active generation record is missing or inactive", indexstore.ErrIntegrityViolation)
			}
			projection, err = tx.RepositoryProjectionSnapshot(ctx, repository, active)
			if err != nil {
				return err
			}
		}
		coverage, err = tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err = tx.OpenGaps(ctx, repository)
		return err
	})
	if err != nil {
		return GraphSnapshot{}, err
	}

	result := GraphSnapshot{
		Repository: repository, GenerationID: active,
		Tasks: []GraphTask{}, Edges: []GraphEdge{}, Gaps: []GraphGap{},
	}
	result.Completeness, result.CompletenessReason = indexstore.AggregateCoverage(coverage, gaps)
	if !activeFound {
		result.GenerationID = ""
		result.Completeness = indexstore.CompletenessStale
		result.CompletenessReason = indexstore.ReasonProjectionUnavailable
	}

	var policy *Policy
	if s.policies != nil {
		resolved, err := s.policies.ResolveDependencyPolicy(ctx, repository)
		if err != nil {
			return GraphSnapshot{}, fmt.Errorf("resolve dependency policy: %w", err)
		}
		if resolved.Repository != repository {
			return GraphSnapshot{}, fmt.Errorf("dependency policy repository %q does not match %q", resolved.Repository, repository)
		}
		if err := ValidatePolicy(resolved); err != nil {
			return GraphSnapshot{}, err
		}
		if resolved.Revision == "" {
			resolved.Revision, err = policyRevision(resolved)
			if err != nil {
				return GraphSnapshot{}, err
			}
		}
		result.PolicyRevision = resolved.Revision
		policy = &resolved
	}

	for _, record := range projection.Tasks {
		checkpoint, err := decodeCheckpoint(record.CheckpointJSON)
		if err != nil {
			return GraphSnapshot{}, fmt.Errorf("%w: task %s checkpoint: %v", indexstore.ErrIntegrityViolation, record.Key.TaskID, err)
		}
		if record.Key.Repository != repository || record.ProjectionGeneration != active ||
			checkpoint.Repository != repository || checkpoint.Task.ID != record.Key.TaskID ||
			(checkpoint.Task.Repository != "" && checkpoint.Task.Repository != repository) {
			return GraphSnapshot{}, fmt.Errorf("%w: checkpoint identity disagrees for task %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
		canonicalCheckpoint, err := indexstore.CanonicalJSON(record.CheckpointJSON)
		if err != nil || indexstore.DigestBytes(canonicalCheckpoint) != record.SnapshotDigest {
			return GraphSnapshot{}, fmt.Errorf("%w: checkpoint digest disagrees for task %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
		if checkpoint.FrontierDigest != record.FrontierDigest || protocol.FrontierDigest(record.Frontier) != record.FrontierDigest ||
			!equalStrings(checkpoint.Frontier, record.Frontier) {
			return GraphSnapshot{}, fmt.Errorf("%w: checkpoint frontier disagrees for task %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
		if checkpoint.ProtocolVersion != record.ProtocolVersion || checkpoint.MaterializerVersion != record.MaterializerVersion {
			return GraphSnapshot{}, fmt.Errorf("%w: checkpoint versions disagree for task %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
		if !validCompleteness(record.MaterializerCompleteness) {
			return GraphSnapshot{}, fmt.Errorf("%w: unknown task completeness %q", indexstore.ErrIntegrityViolation, record.MaterializerCompleteness)
		}
		result.Tasks = append(result.Tasks, GraphTask{
			TaskID: record.Key.TaskID, State: checkpoint.Task,
			ProjectionRevision: record.ProjectionRevision,
			Frontier:           append([]string(nil), record.Frontier...), FrontierDigest: record.FrontierDigest,
			Completeness: record.MaterializerCompleteness, MissingSeedProvenance: record.MissingSeedProvenance,
		})
		result.Completeness, result.CompletenessReason = mergeCompleteness(
			result.Completeness, result.CompletenessReason,
			record.MaterializerCompleteness, completenessReason(record.MaterializerCompleteness),
		)
		if record.MissingSeedProvenance {
			result.Completeness, result.CompletenessReason = mergeCompleteness(
				result.Completeness, result.CompletenessReason,
				indexstore.CompletenessBoundedIncomplete, indexstore.ReasonMissingSeedProvenance,
			)
		}
	}

	for _, record := range projection.Dependencies {
		var edge protocol.TaskDependency
		if err := decodeStrict(record.CanonicalJSON, &edge); err != nil {
			return GraphSnapshot{}, fmt.Errorf("%w: decode dependency %s: %v", indexstore.ErrIntegrityViolation, record.EdgeID, err)
		}
		relation, err := NormalizeRelation(edge.Type)
		if err != nil {
			return GraphSnapshot{}, fmt.Errorf("%w: dependency %s: %v", indexstore.ErrIntegrityViolation, record.EdgeID, err)
		}
		target, err := NormalizeTarget(edge.Target)
		if err != nil {
			return GraphSnapshot{}, fmt.Errorf("%w: dependency %s: %v", indexstore.ErrIntegrityViolation, record.EdgeID, err)
		}
		mode, err := NormalizeGateMode(edge.GateMode)
		if err != nil {
			return GraphSnapshot{}, fmt.Errorf("%w: dependency %s: %v", indexstore.ErrIntegrityViolation, record.EdgeID, err)
		}
		if edge.EdgeID == "" || edge.Source != record.Source.TaskID || edge.EdgeID != record.EdgeID ||
			edge.Target != record.TargetTaskID || edge.Type != record.Type {
			return GraphSnapshot{}, fmt.Errorf("%w: dependency identity disagrees for %s", indexstore.ErrIntegrityViolation, record.EdgeID)
		}
		if len(edge.Metadata) != 0 {
			edge.Metadata, err = canonicalObject(edge.Metadata)
			if err != nil {
				return GraphSnapshot{}, fmt.Errorf("%w: dependency %s metadata: %v", indexstore.ErrIntegrityViolation, record.EdgeID, err)
			}
		}
		if policy != nil {
			rule, ok := policy.Rule(relation)
			if !ok {
				return GraphSnapshot{}, fmt.Errorf("dependency policy has no rule for graph relation %q", relation)
			}
			if !gateAllowed(rule, mode) {
				return GraphSnapshot{}, fmt.Errorf("dependency policy relation %q does not allow gate mode %q", relation, mode)
			}
		}
		edge.Target = target.Canonical
		result.Edges = append(result.Edges, GraphEdge{
			SourceTaskID: record.Source.TaskID, Relation: relation, TargetKind: target.Kind, Dependency: edge,
		})
	}

	for _, gap := range gaps {
		details := gap.DetailsJSON
		if len(details) == 0 {
			details = json.RawMessage(`{}`)
		} else {
			var err error
			details, err = indexstore.CanonicalJSON(details)
			if err != nil {
				return GraphSnapshot{}, fmt.Errorf("%w: gap %s details: %v", indexstore.ErrIntegrityViolation, gap.ID, err)
			}
		}
		result.Gaps = append(result.Gaps, GraphGap{
			ID: gap.ID, Relay: gap.Key.Relay, Stream: gap.Key.Stream, FilterDigest: gap.Key.FilterDigest,
			Reason: gap.Reason, DetailsJSON: details, ScanGeneration: gap.ScanGeneration,
		})
	}
	result, err = canonicalGraphSnapshot(result)
	if err != nil {
		return GraphSnapshot{}, err
	}
	result.SnapshotToken, err = snapshotToken(result)
	if err != nil {
		return GraphSnapshot{}, err
	}
	return result, nil
}

func decodeCheckpoint(body []byte) (protocol.TaskCheckpointV3, error) {
	var checkpoint protocol.TaskCheckpointV3
	if err := decodeStrict(body, &checkpoint); err != nil {
		return protocol.TaskCheckpointV3{}, err
	}
	if checkpoint.Schema != protocol.SchemaTaskCheckpointV3 || checkpoint.Task.ID == "" ||
		checkpoint.Repository == "" || checkpoint.ProtocolVersion == "" || checkpoint.MaterializerVersion == "" {
		return protocol.TaskCheckpointV3{}, fmt.Errorf("checkpoint required fields are missing")
	}
	if checkpoint.FrontierDigest != protocol.FrontierDigest(checkpoint.Frontier) {
		return protocol.TaskCheckpointV3{}, fmt.Errorf("checkpoint frontier digest does not match")
	}
	return checkpoint, nil
}

func decodeStrict(body []byte, output any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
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

func validCompleteness(value indexstore.Completeness) bool {
	switch value {
	case indexstore.CompletenessComplete, indexstore.CompletenessStale,
		indexstore.CompletenessPendingParents, indexstore.CompletenessBoundedIncomplete:
		return true
	default:
		return false
	}
}

func completenessReason(value indexstore.Completeness) indexstore.ReasonCode {
	switch value {
	case indexstore.CompletenessPendingParents:
		return indexstore.ReasonMissingParent
	case indexstore.CompletenessStale:
		return indexstore.ReasonProjectionUnavailable
	case indexstore.CompletenessBoundedIncomplete:
		return indexstore.ReasonMissingSeedProvenance
	default:
		return ""
	}
}

func mergeCompleteness(current indexstore.Completeness, currentReason indexstore.ReasonCode, candidate indexstore.Completeness, candidateReason indexstore.ReasonCode) (indexstore.Completeness, indexstore.ReasonCode) {
	currentRank, candidateRank := graphCompletenessRank(current), graphCompletenessRank(candidate)
	if candidateRank > currentRank {
		return candidate, candidateReason
	}
	if candidateRank < currentRank {
		return current, currentReason
	}
	if candidateReason != "" && (currentReason == "" || candidateReason < currentReason) {
		return current, candidateReason
	}
	return current, currentReason
}

func graphCompletenessRank(value indexstore.Completeness) int {
	switch value {
	case indexstore.CompletenessBoundedIncomplete:
		return 4
	case indexstore.CompletenessPendingParents:
		return 3
	case indexstore.CompletenessStale:
		return 2
	case indexstore.CompletenessComplete:
		return 1
	default:
		return 4
	}
}
