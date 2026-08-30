// Package dependency defines repository graph, policy, cycle, and readiness
// contracts above the frozen protocol/materializer/indexer layers.
package dependency

import (
	"context"
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const SchemaDependencyPolicyV1 = "manifest.dependency-policy.v1"

// MissingTargetBehavior controls whether unresolved relation targets exclude a
// task from readiness.
type MissingTargetBehavior string

const (
	MissingTargetBlocking MissingTargetBehavior = "blocking"
	MissingTargetAdvisory MissingTargetBehavior = "advisory"
)

// RelationRule declares graph and readiness semantics for one relation.
type RelationRule struct {
	Relation              Relation              `json:"relation"`
	Acyclic               bool                  `json:"acyclic"`
	AffectsReadiness      bool                  `json:"affects_readiness"`
	MissingTargetBehavior MissingTargetBehavior `json:"missing_target_behavior"`
	AllowedGateModes      []GateMode            `json:"allowed_gate_modes"`
}

// Policy is the strict repository-scoped dependency policy. Revision is the
// SHA-256 of the canonical document and is never serialized into that document.
type Policy struct {
	Schema                  string                    `json:"schema"`
	Repository              string                    `json:"repository"`
	Revision                string                    `json:"-"`
	Relations               []RelationRule            `json:"relations"`
	ReadyStatusCategories   []protocol.StatusCategory `json:"ready_status_categories"`
	CanceledTargetSatisfies bool                      `json:"canceled_target_satisfies"`
	RequireReviewGate       bool                      `json:"require_review_gate"`
	RequireQualityGate      bool                      `json:"require_quality_gate"`
	RequireClaimResolver    bool                      `json:"require_claim_resolver"`
}

// Rule returns a defensive copy of the rule for relation.
func (p Policy) Rule(relation Relation) (RelationRule, bool) {
	for _, rule := range p.Relations {
		if rule.Relation == relation {
			rule.AllowedGateModes = append([]GateMode(nil), rule.AllowedGateModes...)
			return rule, true
		}
	}
	return RelationRule{}, false
}

// PolicyProvider resolves one validated repository dependency policy.
type PolicyProvider interface {
	ResolveDependencyPolicy(context.Context, string) (Policy, error)
}

// SnapshotSource loads one generation-consistent repository graph.
type SnapshotSource interface {
	Load(context.Context, string) (GraphSnapshot, error)
}

// GraphSnapshot is a caller-owned, canonically ordered graph and its evidence.
type GraphSnapshot struct {
	Repository         string                  `json:"repository"`
	GenerationID       string                  `json:"generation_id"`
	SnapshotToken      string                  `json:"snapshot_token"`
	Completeness       indexstore.Completeness `json:"completeness"`
	CompletenessReason indexstore.ReasonCode   `json:"completeness_reason,omitempty"`
	PolicyRevision     string                  `json:"policy_revision,omitempty"`
	Tasks              []GraphTask             `json:"tasks"`
	Edges              []GraphEdge             `json:"edges"`
	Gaps               []GraphGap              `json:"gaps"`
}

// GraphTask contains the complete protocol-native state and persisted proof
// coordinates used by graph consumers.
type GraphTask struct {
	TaskID                string                  `json:"task_id"`
	State                 protocol.TaskStateV3    `json:"state"`
	ProjectionRevision    string                  `json:"projection_revision"`
	Frontier              []string                `json:"frontier"`
	FrontierDigest        string                  `json:"frontier_digest"`
	Completeness          indexstore.Completeness `json:"completeness"`
	MissingSeedProvenance bool                    `json:"missing_seed_provenance"`
}

// GraphEdge is one surviving stable edge with normalized relation and target.
type GraphEdge struct {
	SourceTaskID string                  `json:"source_task_id"`
	Relation     Relation                `json:"relation"`
	TargetKind   TargetKind              `json:"target_kind"`
	Dependency   protocol.TaskDependency `json:"dependency"`
}

// GraphGap is the semantic, time-independent portion of an open coverage gap.
type GraphGap struct {
	ID             string                 `json:"id"`
	Relay          string                 `json:"relay"`
	Stream         indexstore.RelayStream `json:"stream"`
	FilterDigest   string                 `json:"filter_digest"`
	Reason         indexstore.ReasonCode  `json:"reason"`
	DetailsJSON    json.RawMessage        `json:"details_json"`
	ScanGeneration string                 `json:"scan_generation"`
}
