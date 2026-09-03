package taskfabric

import (
	"fmt"

	"github.com/chebizarro/nostrig/internal/dependency"
)

type MutationGroupKind string

const (
	MutationGroupMoleculePour    MutationGroupKind = "molecule-pour"
	MutationGroupMoleculePromote MutationGroupKind = "molecule-promote"
	MutationGroupMoleculeBurn    MutationGroupKind = "molecule-burn"

	MutationGroupGrantIssue     MutationGroupKind = "grant-issue"
	MutationGroupGrantDelegate  MutationGroupKind = "grant-delegate"
	MutationGroupGrantRevoke    MutationGroupKind = "grant-revoke"
	MutationGroupGrantRotateKey MutationGroupKind = "grant-rotate-key"
)

func teamPolicyGroupKind(kind MutationGroupKind) bool {
	switch kind {
	case MutationGroupGrantIssue, MutationGroupGrantDelegate, MutationGroupGrantRevoke, MutationGroupGrantRotateKey:
		return true
	default:
		return false
	}
}

// MutationGroup is the immutable ordered unit journaled before any child can
// enter the outbox.
type MutationGroup struct {
	GroupID        string                            `json:"group_id"`
	Kind           MutationGroupKind                 `json:"kind"`
	Repository     string                            `json:"repository"`
	ResourceID     string                            `json:"resource_id"`
	PlanDigest     string                            `json:"plan_digest"`
	SnapshotToken  string                            `json:"snapshot_token"`
	PolicyRevision string                            `json:"policy_revision"`
	Proof          dependency.ValidatedMutationGroup `json:"proof"`
	BundleIDs      []string                          `json:"bundle_ids"`
	Bundles        []*MutationBundle                 `json:"bundles"`
}

func canonicalMutationGroup(input *MutationGroup) (*MutationGroup, error) {
	if input == nil || input.GroupID == "" || input.Repository == "" || input.ResourceID == "" || input.PlanDigest == "" {
		return nil, fmt.Errorf("complete mutation group identity is required")
	}
	switch input.Kind {
	case MutationGroupMoleculePour, MutationGroupMoleculePromote, MutationGroupMoleculeBurn:
	case MutationGroupGrantIssue, MutationGroupGrantDelegate, MutationGroupGrantRevoke, MutationGroupGrantRotateKey:
	case MutationGroupCycleRollover:
	default:
		return nil, fmt.Errorf("unknown mutation group kind %q", input.Kind)
	}
	out := *input
	out.BundleIDs = append([]string(nil), input.BundleIDs...)
	out.Bundles = cloneMutationBundles(input.Bundles)
	if len(out.Bundles) == 0 || len(out.BundleIDs) != len(out.Bundles) || len(out.Bundles) > 258 {
		return nil, fmt.Errorf("mutation group bundle order is invalid")
	}
	seen := map[string]struct{}{}
	for index, bundle := range out.Bundles {
		if bundle == nil || bundle.BundleID == "" || out.BundleIDs[index] != bundle.BundleID {
			return nil, fmt.Errorf("mutation group bundle identity mismatch at index %d", index)
		}
		if _, duplicate := seen[bundle.BundleID]; duplicate {
			return nil, fmt.Errorf("duplicate mutation group bundle %s", bundle.BundleID)
		}
		seen[bundle.BundleID] = struct{}{}
	}
	return &out, nil
}
