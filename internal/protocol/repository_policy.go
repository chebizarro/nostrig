package protocol

import (
	"fmt"

	gonostr "fiatjaf.com/nostr"
)

const SchemaRepositoryPolicyV1 = "manifest.repository-policy.v1"

// CoordinationMode is the closed repository coordination strategy.
type CoordinationMode string

const (
	CoordinationCoordinated CoordinationMode = "coordinated"
	CoordinationEventual    CoordinationMode = "eventual"
)

// RepositoryCoordinationPolicy declares the authorities permitted to emit
// coordinated operations and the lease bounds they must observe.
type RepositoryCoordinationPolicy struct {
	Mode                CoordinationMode `json:"mode"`
	Authorities         []string         `json:"authorities"`
	DefaultLeaseSeconds int64            `json:"default_lease_seconds"`
	MaxLeaseSeconds     int64            `json:"max_lease_seconds"`
}

// RepositoryPolicy is the typed data payload embedded in a kind-30910 policy
// CollaborationEntity. Repository owners are implicit writers and checkpoint
// publishers and therefore need not be repeated in either list.
type RepositoryPolicy struct {
	Schema               string                       `json:"schema"`
	Writers              []string                     `json:"writers"`
	CheckpointPublishers []string                     `json:"checkpoint_publishers"`
	Coordination         RepositoryCoordinationPolicy `json:"coordination"`
}

// DecodeRepositoryPolicy strictly decodes and validates a repository policy
// entity. The generic collaboration envelope is validated separately from its
// event tags by ValidateCollaborationEntityEvent.
func DecodeRepositoryPolicy(entity CollaborationEntity) (RepositoryPolicy, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return RepositoryPolicy{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityPolicy {
		return RepositoryPolicy{}, fmt.Errorf("repository policy entity type must be %q", EntityPolicy)
	}
	if entity.ID != "current" {
		return RepositoryPolicy{}, fmt.Errorf("repository policy entity id must be current")
	}
	if err := validateRepositoryCoordinate(entity.Scope); err != nil {
		return RepositoryPolicy{}, fmt.Errorf("repository policy scope: %w", err)
	}
	var policy RepositoryPolicy
	if err := decodeStrict(string(entity.Data), &policy); err != nil {
		return RepositoryPolicy{}, fmt.Errorf("decode repository policy: %w", err)
	}
	if err := ValidateRepositoryPolicy(policy); err != nil {
		return RepositoryPolicy{}, err
	}
	return policy, nil
}

// ValidateRepositoryPolicy enforces the complete minimal Phase-0 policy
// schema. Lists are canonical lowercase, sorted, and unique.
func ValidateRepositoryPolicy(policy RepositoryPolicy) error {
	if policy.Schema != SchemaRepositoryPolicyV1 {
		return fmt.Errorf("unsupported repository policy schema %q", policy.Schema)
	}
	if policy.Writers == nil {
		return fmt.Errorf("repository policy writers are required")
	}
	if err := validatePolicyPubKeys("writers", policy.Writers); err != nil {
		return err
	}
	if policy.CheckpointPublishers == nil {
		return fmt.Errorf("repository policy checkpoint_publishers are required")
	}
	if err := validatePolicyPubKeys("checkpoint_publishers", policy.CheckpointPublishers); err != nil {
		return err
	}
	if policy.Coordination.Authorities == nil {
		return fmt.Errorf("repository policy coordination authorities are required")
	}
	if err := validatePolicyPubKeys("coordination authorities", policy.Coordination.Authorities); err != nil {
		return err
	}
	if policy.Coordination.DefaultLeaseSeconds <= 0 {
		return fmt.Errorf("repository policy default_lease_seconds must be positive")
	}
	if policy.Coordination.MaxLeaseSeconds <= 0 {
		return fmt.Errorf("repository policy max_lease_seconds must be positive")
	}
	if policy.Coordination.DefaultLeaseSeconds > policy.Coordination.MaxLeaseSeconds {
		return fmt.Errorf("repository policy default_lease_seconds exceeds max_lease_seconds")
	}
	switch policy.Coordination.Mode {
	case CoordinationCoordinated:
		if len(policy.Coordination.Authorities) == 0 {
			return fmt.Errorf("coordinated repository policy requires at least one authority")
		}
	case CoordinationEventual:
		if len(policy.Coordination.Authorities) != 0 {
			return fmt.Errorf("eventual repository policy forbids coordination authorities")
		}
	default:
		return fmt.Errorf("unknown repository coordination mode %q", policy.Coordination.Mode)
	}
	return nil
}

func validatePolicyPubKeys(field string, values []string) error {
	for index, value := range values {
		key, err := gonostr.PubKeyFromHex(value)
		if err != nil || key.Hex() != value {
			return fmt.Errorf("repository policy %s contains invalid pubkey at index %d", field, index)
		}
		if index > 0 && values[index-1] >= value {
			return fmt.Errorf("repository policy %s must be sorted and unique", field)
		}
	}
	return nil
}
