package dependency

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// DecodePolicy strictly decodes, validates, and revision-stamps a dependency
// policy document.
func DecodePolicy(body []byte) (Policy, error) {
	if err := requirePolicyFields(body); err != nil {
		return Policy{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var policy Policy
	if err := decoder.Decode(&policy); err != nil {
		return Policy{}, fmt.Errorf("decode dependency policy: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Policy{}, fmt.Errorf("decode dependency policy: multiple JSON values")
		}
		return Policy{}, fmt.Errorf("decode dependency policy: %w", err)
	}
	if err := ValidatePolicy(policy); err != nil {
		return Policy{}, err
	}
	revision, err := policyRevision(policy)
	if err != nil {
		return Policy{}, err
	}
	policy.Revision = revision
	return policy, nil
}

func requirePolicyFields(body []byte) error {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(body, &document); err != nil {
		return fmt.Errorf("decode dependency policy: %w", err)
	}
	for _, field := range []string{
		"schema", "repository", "relations", "ready_status_categories",
		"canceled_target_satisfies", "require_review_gate", "require_quality_gate", "require_claim_resolver",
	} {
		value, ok := document[field]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("dependency policy field %s is required", field)
		}
	}
	var rules []map[string]json.RawMessage
	if err := json.Unmarshal(document["relations"], &rules); err != nil {
		return fmt.Errorf("decode dependency policy relations: %w", err)
	}
	for index, rule := range rules {
		for _, field := range []string{"relation", "acyclic", "affects_readiness", "missing_target_behavior", "allowed_gate_modes"} {
			value, ok := rule[field]
			if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return fmt.Errorf("dependency policy relation %d field %s is required", index, field)
			}
		}
	}
	return nil
}

// ValidatePolicy enforces the complete local manifest.dependency-policy.v1
// schema. All sets must already be sorted and unique.
func ValidatePolicy(policy Policy) error {
	if policy.Schema != SchemaDependencyPolicyV1 {
		return fmt.Errorf("unsupported dependency policy schema %q", policy.Schema)
	}
	if err := validateRepositoryCoordinate(policy.Repository); err != nil {
		return err
	}
	if policy.Relations == nil || len(policy.Relations) == 0 {
		return fmt.Errorf("dependency policy relations are required")
	}
	for i, rule := range policy.Relations {
		if !rule.Relation.Valid() {
			return fmt.Errorf("dependency policy relation %d is unknown: %q", i, rule.Relation)
		}
		if i > 0 && policy.Relations[i-1].Relation >= rule.Relation {
			return fmt.Errorf("dependency policy relations must be sorted and unique")
		}
		switch rule.MissingTargetBehavior {
		case MissingTargetBlocking, MissingTargetAdvisory:
		default:
			return fmt.Errorf("dependency policy relation %q has unknown missing-target behavior %q", rule.Relation, rule.MissingTargetBehavior)
		}
		if rule.AllowedGateModes == nil || len(rule.AllowedGateModes) == 0 {
			return fmt.Errorf("dependency policy relation %q requires allowed_gate_modes", rule.Relation)
		}
		for gateIndex, mode := range rule.AllowedGateModes {
			if !mode.Valid() {
				return fmt.Errorf("dependency policy relation %q has unknown gate mode %q", rule.Relation, mode)
			}
			if gateIndex > 0 && rule.AllowedGateModes[gateIndex-1] >= mode {
				return fmt.Errorf("dependency policy relation %q gate modes must be sorted and unique", rule.Relation)
			}
		}
	}
	if policy.ReadyStatusCategories == nil || len(policy.ReadyStatusCategories) == 0 {
		return fmt.Errorf("dependency policy ready_status_categories are required")
	}
	for i, status := range policy.ReadyStatusCategories {
		if !status.Valid() {
			return fmt.Errorf("dependency policy has unknown ready status category %q", status)
		}
		if i > 0 && policy.ReadyStatusCategories[i-1] >= status {
			return fmt.Errorf("dependency policy ready status categories must be sorted and unique")
		}
	}
	if policy.Revision != "" {
		revision, err := policyRevision(policy)
		if err != nil {
			return err
		}
		if policy.Revision != revision {
			return fmt.Errorf("dependency policy revision does not match canonical document")
		}
	}
	return nil
}

func policyRevision(policy Policy) (string, error) {
	policy.Revision = ""
	body, err := json.Marshal(policy)
	if err != nil {
		return "", fmt.Errorf("marshal dependency policy: %w", err)
	}
	canonical, err := indexstore.CanonicalJSON(body)
	if err != nil {
		return "", fmt.Errorf("canonicalize dependency policy: %w", err)
	}
	return indexstore.DigestBytes(canonical), nil
}

// CompatibilityPolicyV1 returns the explicit local policy used only by the
// legacy relay/V2 readiness compatibility path. It is not a mutation fallback.
func CompatibilityPolicyV1(repository string) Policy {
	policy := Policy{
		Schema: SchemaDependencyPolicyV1, Repository: repository,
		Relations: []RelationRule{
			{Relation: RelationBlockedBy, Acyclic: true, AffectsReadiness: true, MissingTargetBehavior: MissingTargetBlocking, AllowedGateModes: []GateMode{GateNone}},
			{Relation: RelationBlocks, Acyclic: true, AffectsReadiness: true, MissingTargetBehavior: MissingTargetBlocking, AllowedGateModes: []GateMode{GateNone}},
			{Relation: RelationDiscoveredFrom, MissingTargetBehavior: MissingTargetAdvisory, AllowedGateModes: []GateMode{GateNone}},
			{Relation: RelationParentChild, Acyclic: true, MissingTargetBehavior: MissingTargetAdvisory, AllowedGateModes: []GateMode{GateNone}},
		},
		ReadyStatusCategories: []protocol.StatusCategory{
			protocol.StatusBacklog, protocol.StatusStarted, protocol.StatusTriage, protocol.StatusUnstarted,
		},
	}
	policy.Revision, _ = policyRevision(policy)
	return policy
}

func validateRepositoryCoordinate(value string) error {
	parts := strings.SplitN(value, ":", 3)
	if len(parts) != 3 || parts[2] == "" || len(parts[2]) > 512 || !lowerHex(parts[1], 64) {
		return fmt.Errorf("dependency policy repository must be a canonical kind-30617 coordinate")
	}
	kind, err := strconv.Atoi(parts[0])
	if err != nil || kind != 30617 || strconv.Itoa(kind) != parts[0] {
		return fmt.Errorf("dependency policy repository must be a canonical kind-30617 coordinate")
	}
	return nil
}

func gateAllowed(rule RelationRule, mode GateMode) bool {
	for _, allowed := range rule.AllowedGateModes {
		if mode == allowed {
			return true
		}
	}
	return false
}
