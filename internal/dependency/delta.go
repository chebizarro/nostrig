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

// GroupMutationRequest validates every new task edge against one immutable
// graph/policy read. ProposedTaskIDs includes tasks without outgoing edges.
type GroupMutationRequest struct {
	Repository      string               `json:"repository"`
	CommandID       string               `json:"command_id"`
	ProposedTaskIDs []string             `json:"proposed_task_ids"`
	Deltas          map[string]EdgeDelta `json:"deltas"`
}

type ValidatedMutationGroup struct {
	Repository      string           `json:"repository"`
	ProposedTaskIDs []string         `json:"proposed_task_ids"`
	Deltas          []ValidatedDelta `json:"deltas"`
	SnapshotToken   string           `json:"snapshot_token"`
	PolicyRevision  string           `json:"policy_revision"`
	ProofDigest     string           `json:"proof_digest"`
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

// ValidateMutationGroup applies every canonical delta to one private graph and
// produces durable evidence binding the complete proposed task set.
func (v *Validator) ValidateMutationGroup(ctx context.Context, request GroupMutationRequest) (ValidatedMutationGroup, error) {
	request.Repository = strings.TrimSpace(request.Repository)
	if request.Repository == "" || strings.TrimSpace(request.CommandID) == "" {
		return ValidatedMutationGroup{}, fmt.Errorf("group repository and command ID are required")
	}
	taskIDs := append([]string(nil), request.ProposedTaskIDs...)
	for index := range taskIDs {
		taskIDs[index] = strings.TrimPrefix(strings.TrimSpace(taskIDs[index]), "task:")
		if target, err := NormalizeTarget(taskIDs[index]); err != nil || target.Kind != TargetLocalTask {
			return ValidatedMutationGroup{}, fmt.Errorf("invalid proposed task ID %q", taskIDs[index])
		}
	}
	if len(taskIDs) == 0 {
		return ValidatedMutationGroup{}, fmt.Errorf("at least one proposed task ID is required")
	}
	sort.Strings(taskIDs)
	for index := 1; index < len(taskIDs); index++ {
		if taskIDs[index] == taskIDs[index-1] {
			return ValidatedMutationGroup{}, fmt.Errorf("duplicate proposed task ID %q", taskIDs[index])
		}
	}
	snapshot, policy, err := v.load(ctx, request.Repository, true)
	if err != nil {
		return ValidatedMutationGroup{}, err
	}
	existing := make(map[string]struct{}, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		existing[task.TaskID] = struct{}{}
	}
	for _, taskID := range taskIDs {
		if _, found := existing[taskID]; found {
			return ValidatedMutationGroup{}, fmt.Errorf("proposed task %s already exists", taskID)
		}
	}
	group := ValidatedMutationGroup{Repository: request.Repository, ProposedTaskIDs: taskIDs, SnapshotToken: snapshot.SnapshotToken, PolicyRevision: policy.Revision}
	proposed := make(map[string]struct{}, len(taskIDs))
	for _, taskID := range taskIDs {
		proposed[taskID] = struct{}{}
	}
	for source := range request.Deltas {
		canonicalSource := strings.TrimPrefix(strings.TrimSpace(source), "task:")
		if _, ok := proposed[canonicalSource]; !ok || canonicalSource != source {
			return ValidatedMutationGroup{}, fmt.Errorf("dependency delta source %q is not a canonical proposed task", source)
		}
	}
	all := EdgeDelta{}
	seenEdges := map[string]struct{}{}
	for _, source := range taskIDs {
		delta, present := request.Deltas[source]
		if !present || delta.Empty() {
			continue
		}
		canonical, err := NormalizeDelta(MutationRequest{Repository: request.Repository, SourceTaskID: source, CommandID: request.CommandID, Delta: delta})
		if err != nil {
			return ValidatedMutationGroup{}, err
		}
		if err := validateDeltaPolicy(canonical, policy); err != nil {
			return ValidatedMutationGroup{}, err
		}
		for _, edge := range canonical.Adds {
			if _, duplicate := seenEdges[edge.ID]; duplicate {
				return ValidatedMutationGroup{}, fmt.Errorf("duplicate dependency edge ID %q across group", edge.ID)
			}
			seenEdges[edge.ID] = struct{}{}
			all.Adds = append(all.Adds, cloneDependencyEdge(edge))
		}
		all.Removes = append(all.Removes, canonical.Removes...)
		group.Deltas = append(group.Deltas, ValidatedDelta{Repository: request.Repository, SourceTaskID: source, Delta: cloneEdgeDelta(canonical), SnapshotToken: snapshot.SnapshotToken, PolicyRevision: policy.Revision})
	}
	if err := validateCycles(snapshot, policy, all); err != nil {
		return ValidatedMutationGroup{}, err
	}
	group.ProofDigest, err = mutationGroupProofDigest(group)
	if err != nil {
		return ValidatedMutationGroup{}, err
	}
	return group, nil
}

func (v *Validator) RevalidateGroup(ctx context.Context, validated ValidatedMutationGroup) error {
	proofDigest, err := mutationGroupProofDigest(validated)
	if err != nil || proofDigest != validated.ProofDigest {
		return fmt.Errorf("dependency group proof digest is invalid")
	}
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

func mutationGroupProofDigest(group ValidatedMutationGroup) (string, error) {
	proofBody, err := json.Marshal(struct {
		Repository      string
		ProposedTaskIDs []string
		Deltas          []ValidatedDelta
		SnapshotToken   string
		PolicyRevision  string
	}{group.Repository, group.ProposedTaskIDs, group.Deltas, group.SnapshotToken, group.PolicyRevision})
	if err != nil {
		return "", err
	}
	proof := sha256.Sum256(proofBody)
	return hex.EncodeToString(proof[:]), nil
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
