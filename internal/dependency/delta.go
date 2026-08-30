package dependency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// EdgeDelta is the protocol-native, stable-ID mutation unit.
type EdgeDelta struct {
	Adds    []protocol.DependencyEdge `json:"adds"`
	Removes []string                  `json:"removes"`
}

func (d EdgeDelta) Empty() bool { return len(d.Adds) == 0 && len(d.Removes) == 0 }

// MutationRequest binds a delta to the exact task checkpoint used to plan it.
type MutationRequest struct {
	Repository             string    `json:"repository"`
	SourceTaskID           string    `json:"source_task_id"`
	CommandID              string    `json:"command_id"`
	ExpectedFrontierDigest string    `json:"expected_frontier_digest,omitempty"`
	Delta                  EdgeDelta `json:"delta"`
}

// ValidatedDelta is durable optimistic-read evidence for pre-journal
// revalidation. It deliberately contains the canonical delta.
type ValidatedDelta struct {
	Repository             string    `json:"repository"`
	SourceTaskID           string    `json:"source_task_id"`
	ExpectedFrontierDigest string    `json:"expected_frontier_digest,omitempty"`
	Delta                  EdgeDelta `json:"delta"`
	SnapshotToken          string    `json:"snapshot_token"`
	PolicyRevision         string    `json:"policy_revision"`
}

// Validator checks dependency mutations and full-graph hygiene against one
// generation-consistent graph source and repository policy provider.
type Validator struct {
	Source   SnapshotSource
	Policies PolicyProvider
}

// DeriveEdgeID deterministically assigns an omitted edge identity before graph
// validation. Metadata is intentionally excluded: it is mutable edge content.
func DeriveEdgeID(commandID, source string, relation Relation, target string, gate GateMode) string {
	h := sha256.New()
	for _, part := range []string{"dependency-edge-v1", commandID, source, string(relation), target, string(gate)} {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NormalizeDelta validates identities and protocol vocabulary, canonicalizes
// JSON objects, fills omitted source/edge IDs, and returns sorted owned slices.
func NormalizeDelta(request MutationRequest) (EdgeDelta, error) {
	source := strings.TrimPrefix(request.SourceTaskID, "task:")
	if source == "" || source != strings.TrimSpace(source) {
		return EdgeDelta{}, fmt.Errorf("dependency source task ID is required")
	}
	if target, err := NormalizeTarget(source); err != nil || target.Kind != TargetLocalTask || target.Canonical != source {
		return EdgeDelta{}, fmt.Errorf("invalid dependency source task ID %q", request.SourceTaskID)
	}
	out := EdgeDelta{Adds: make([]protocol.DependencyEdge, 0, len(request.Delta.Adds)), Removes: make([]string, 0, len(request.Delta.Removes))}
	ids := make(map[string]string, len(request.Delta.Adds)+len(request.Delta.Removes))
	for _, input := range request.Delta.Adds {
		edge := input
		if edge.Source == "" {
			edge.Source = source
		}
		edge.Source = strings.TrimPrefix(edge.Source, "task:")
		if edge.Source != source {
			return EdgeDelta{}, fmt.Errorf("dependency edge source %q does not match task %q", edge.Source, source)
		}
		relation, err := NormalizeRelation(edge.Type)
		if err != nil {
			return EdgeDelta{}, err
		}
		target, err := NormalizeTarget(edge.Target)
		if err != nil {
			return EdgeDelta{}, err
		}
		gate, err := NormalizeGateMode(edge.GateMode)
		if err != nil {
			return EdgeDelta{}, err
		}
		edge.Type, edge.Target = string(relation), target.Canonical
		if gate == GateNone {
			edge.GateMode = ""
		} else {
			edge.GateMode = string(gate)
		}
		if len(edge.Metadata) != 0 {
			edge.Metadata, err = canonicalObject(edge.Metadata)
			if err != nil {
				return EdgeDelta{}, fmt.Errorf("dependency edge metadata: %w", err)
			}
		}
		if edge.ID == "" {
			if strings.TrimSpace(request.CommandID) == "" {
				return EdgeDelta{}, fmt.Errorf("command ID is required to derive dependency edge ID")
			}
			edge.ID = DeriveEdgeID(request.CommandID, source, relation, edge.Target, gate)
		}
		if err := validateEdgeID(edge.ID); err != nil {
			return EdgeDelta{}, err
		}
		if prior, exists := ids[edge.ID]; exists {
			return EdgeDelta{}, fmt.Errorf("duplicate dependency edge ID %q in %s and add", edge.ID, prior)
		}
		ids[edge.ID] = "add"
		out.Adds = append(out.Adds, cloneDependencyEdge(edge))
	}
	for _, id := range request.Delta.Removes {
		if err := validateEdgeID(id); err != nil {
			return EdgeDelta{}, err
		}
		if prior, exists := ids[id]; exists {
			return EdgeDelta{}, fmt.Errorf("duplicate dependency edge ID %q in %s and remove", id, prior)
		}
		ids[id] = "remove"
		out.Removes = append(out.Removes, id)
	}
	sort.Slice(out.Adds, func(i, j int) bool { return out.Adds[i].ID < out.Adds[j].ID })
	sort.Strings(out.Removes)
	return out, nil
}

func validateEdgeID(id string) error {
	if id == "" || id != strings.TrimSpace(id) || len(id) > 256 || !utf8.ValidString(id) || containsControl(id) {
		return fmt.Errorf("dependency edge ID must be non-empty canonical UTF-8")
	}
	return nil
}

func cloneDependencyEdge(edge protocol.DependencyEdge) protocol.DependencyEdge {
	edge.Metadata = append(json.RawMessage(nil), edge.Metadata...)
	return edge
}

func cloneEdgeDelta(delta EdgeDelta) EdgeDelta {
	out := EdgeDelta{Adds: make([]protocol.DependencyEdge, len(delta.Adds)), Removes: append([]string(nil), delta.Removes...)}
	for i, edge := range delta.Adds {
		out.Adds[i] = cloneDependencyEdge(edge)
	}
	return out
}

// ValidateMutation loads a complete graph and current policy, matches the
// source frontier, and applies the delta to a private graph copy.
func (v *Validator) ValidateMutation(ctx context.Context, request MutationRequest) (ValidatedDelta, error) {
	canonical, err := NormalizeDelta(request)
	if err != nil {
		return ValidatedDelta{}, err
	}
	snapshot, policy, err := v.load(ctx, request.Repository, true)
	if err != nil {
		return ValidatedDelta{}, err
	}
	if err := validateDeltaPolicy(canonical, policy); err != nil {
		return ValidatedDelta{}, err
	}
	actual, found := taskFrontierDigest(snapshot, strings.TrimPrefix(request.SourceTaskID, "task:"))
	if request.ExpectedFrontierDigest != "" {
		if !found || actual != request.ExpectedFrontierDigest {
			return ValidatedDelta{}, &FrontierMismatchError{TaskID: request.SourceTaskID, Expected: request.ExpectedFrontierDigest, Actual: actual}
		}
	} else if found {
		return ValidatedDelta{}, &FrontierMismatchError{TaskID: request.SourceTaskID, Expected: "", Actual: actual}
	}
	if err := validateCycles(snapshot, policy, canonical); err != nil {
		return ValidatedDelta{}, err
	}
	return ValidatedDelta{
		Repository: snapshot.Repository, SourceTaskID: strings.TrimPrefix(request.SourceTaskID, "task:"),
		ExpectedFrontierDigest: request.ExpectedFrontierDigest, Delta: cloneEdgeDelta(canonical),
		SnapshotToken: snapshot.SnapshotToken, PolicyRevision: policy.Revision,
	}, nil
}

// Revalidate fails unless the complete graph token and policy revision are
// unchanged from validation.
func (v *Validator) Revalidate(ctx context.Context, validated ValidatedDelta) error {
	snapshot, policy, err := v.load(ctx, validated.Repository, true)
	if err != nil {
		return err
	}
	if snapshot.SnapshotToken != validated.SnapshotToken {
		return &SnapshotChangedError{Expected: validated.SnapshotToken, Actual: snapshot.SnapshotToken}
	}
	if policy.Revision != validated.PolicyRevision {
		return fmt.Errorf("%w: expected %s, found %s", ErrPolicyChanged, validated.PolicyRevision, policy.Revision)
	}
	return nil
}

// LoadSnapshot exposes the same complete, policy-consistent read used by
// mutation validation for taskfabric's recovery barrier.
func (v *Validator) LoadSnapshot(ctx context.Context, repository string) (GraphSnapshot, error) {
	snapshot, _, err := v.load(ctx, repository, true)
	return snapshot, err
}

func (v *Validator) load(ctx context.Context, repository string, requireComplete bool) (GraphSnapshot, Policy, error) {
	if v == nil || v.Source == nil {
		return GraphSnapshot{}, Policy{}, &IncompleteGraphError{
			Completeness: indexstore.CompletenessStale, Reason: indexstore.ReasonProjectionUnavailable,
		}
	}
	if v.Policies == nil {
		return GraphSnapshot{}, Policy{}, ErrPolicyUnresolved
	}
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return GraphSnapshot{}, Policy{}, fmt.Errorf("dependency repository is required")
	}
	snapshot, err := v.Source.Load(ctx, repository)
	if err != nil {
		return GraphSnapshot{}, Policy{}, err
	}
	if snapshot.Repository != repository {
		return GraphSnapshot{}, Policy{}, fmt.Errorf("dependency graph repository %q does not match %q", snapshot.Repository, repository)
	}
	if requireComplete && snapshot.Completeness != indexstore.CompletenessComplete {
		return GraphSnapshot{}, Policy{}, &IncompleteGraphError{Completeness: snapshot.Completeness, Reason: snapshot.CompletenessReason}
	}
	if requireComplete {
		if snapshot.SnapshotToken == "" {
			return GraphSnapshot{}, Policy{}, &IncompleteGraphError{Completeness: indexstore.CompletenessStale, Reason: indexstore.ReasonProjectionUnavailable}
		}
		for _, task := range snapshot.Tasks {
			if task.Completeness != indexstore.CompletenessComplete {
				return GraphSnapshot{}, Policy{}, &IncompleteGraphError{Completeness: task.Completeness, Reason: indexstore.ReasonProjectionUnavailable}
			}
			if task.MissingSeedProvenance {
				return GraphSnapshot{}, Policy{}, &IncompleteGraphError{Completeness: indexstore.CompletenessBoundedIncomplete, Reason: indexstore.ReasonMissingSeedProvenance}
			}
		}
	}
	policy, err := v.Policies.ResolveDependencyPolicy(ctx, repository)
	if err != nil {
		return GraphSnapshot{}, Policy{}, fmt.Errorf("%w: %v", ErrPolicyUnresolved, err)
	}
	if policy.Repository != repository {
		return GraphSnapshot{}, Policy{}, fmt.Errorf("%w: repository mismatch", ErrPolicyUnresolved)
	}
	if err := ValidatePolicy(policy); err != nil {
		return GraphSnapshot{}, Policy{}, fmt.Errorf("%w: %v", ErrPolicyUnresolved, err)
	}
	if policy.Revision == "" {
		policy.Revision, err = policyRevision(policy)
		if err != nil {
			return GraphSnapshot{}, Policy{}, err
		}
	}
	if snapshot.PolicyRevision != "" && snapshot.PolicyRevision != policy.Revision {
		return GraphSnapshot{}, Policy{}, fmt.Errorf("%w: graph %s, resolved %s", ErrPolicyChanged, snapshot.PolicyRevision, policy.Revision)
	}
	return snapshot, policy, nil
}

func validateDeltaPolicy(delta EdgeDelta, policy Policy) error {
	for _, edge := range delta.Adds {
		relation := Relation(edge.Type)
		rule, ok := policy.Rule(relation)
		if !ok {
			return fmt.Errorf("dependency policy has no rule for relation %q", relation)
		}
		gate, _ := NormalizeGateMode(edge.GateMode)
		if !gateAllowed(rule, gate) {
			return fmt.Errorf("dependency policy relation %q does not allow gate mode %q", relation, gate)
		}
	}
	return nil
}

func taskFrontierDigest(snapshot GraphSnapshot, taskID string) (string, bool) {
	for _, task := range snapshot.Tasks {
		if task.TaskID == taskID {
			return task.FrontierDigest, true
		}
	}
	return "", false
}

// IsRetryableValidationError reports graph/policy states that callers should
// expose as retryable conflicts rather than malformed requests.
func IsRetryableValidationError(err error) bool {
	return errors.Is(err, ErrGraphIncomplete) || errors.Is(err, ErrSnapshotChanged) ||
		errors.Is(err, ErrPolicyUnresolved) || errors.Is(err, ErrPolicyChanged) || errors.Is(err, ErrFrontierMismatch)
}
