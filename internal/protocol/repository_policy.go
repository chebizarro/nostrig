package protocol

import (
	"errors"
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

// CoordinationEpochPolicy is the closed declaration of how a coordinated
// repository resolves more than one coordination authority into a single
// coordination epoch. It is an additive `manifest.repository-policy.v1` field:
// policies written before it decode as EpochPolicySingle.
//
// EpochPolicySingle is the only implemented member. EpochPolicyThreshold and
// EpochPolicyElection are reserved names for the mechanisms this contract
// revision explicitly defers; declaring either is a well-formed statement that
// this build cannot honor, so it fails closed rather than degrading into the
// unbounded any-listed-authority behavior it is meant to replace.
type CoordinationEpochPolicy string

const (
	// EpochPolicySingle is the implicit default: exactly one authority owns the
	// coordination epoch and is the only signer that may issue grants.
	EpochPolicySingle CoordinationEpochPolicy = "single"
	// EpochPolicyThreshold is reserved for threshold authorities (deferred).
	EpochPolicyThreshold CoordinationEpochPolicy = "threshold"
	// EpochPolicyElection is reserved for leader election (deferred).
	EpochPolicyElection CoordinationEpochPolicy = "election"
)

// ErrCoordinationEpochUnsafe reports a coordination policy that does not name
// exactly one signer as the owner of its coordination epoch. It is the
// fail-closed sentinel for the Phase 1 coordinator-epoch-safety criterion.
var ErrCoordinationEpochUnsafe = errors.New("coordination epoch is not exclusively determined")

// RepositoryCoordinationPolicy declares the authorities permitted to emit
// coordinated operations and the lease bounds they must observe.
type RepositoryCoordinationPolicy struct {
	Mode                CoordinationMode        `json:"mode"`
	Authorities         []string                `json:"authorities"`
	EpochPolicy         CoordinationEpochPolicy `json:"epoch_policy,omitempty"`
	DefaultLeaseSeconds int64                   `json:"default_lease_seconds"`
	MaxLeaseSeconds     int64                   `json:"max_lease_seconds"`
	// DefaultAssignLeaseSeconds is the soft-grant lease window applied to a
	// task/assign that names no explicit lease_seconds. Zero means fall back to
	// DefaultLeaseSeconds, so a policy that never opines on assigns is unchanged.
	DefaultAssignLeaseSeconds int64 `json:"default_assign_lease_seconds,omitempty"`
}

// EpochAuthority returns the single signer that owns this policy's coordination
// epoch. It is the one chokepoint every coordination-capability decision must
// pass through, so a policy naming two coordinators can never authorize a grant
// regardless of which seam observes it.
//
// It fails closed with ErrCoordinationEpochUnsafe unless the policy is
// coordinated, declares no unimplemented epoch mechanism, and names exactly one
// authority.
func (c RepositoryCoordinationPolicy) EpochAuthority() (string, error) {
	if c.Mode != CoordinationCoordinated {
		return "", fmt.Errorf("%w: %q repositories declare no coordination epoch authority", ErrCoordinationEpochUnsafe, c.Mode)
	}
	switch c.EpochPolicy {
	case "", EpochPolicySingle:
	case EpochPolicyThreshold, EpochPolicyElection:
		return "", fmt.Errorf("%w: epoch_policy %q is a reserved name with no implementation in this contract revision", ErrCoordinationEpochUnsafe, c.EpochPolicy)
	default:
		return "", fmt.Errorf("%w: unknown epoch_policy %q", ErrCoordinationEpochUnsafe, c.EpochPolicy)
	}
	switch len(c.Authorities) {
	case 1:
		return c.Authorities[0], nil
	case 0:
		return "", fmt.Errorf("%w: coordinated policy names no coordination authority", ErrCoordinationEpochUnsafe)
	default:
		return "", fmt.Errorf("%w: coordinated policy names %d coordination authorities without an explicit epoch_policy (%q or %q)",
			ErrCoordinationEpochUnsafe, len(c.Authorities), EpochPolicyThreshold, EpochPolicyElection)
	}
}

// WorkflowMode declares whether governed task mutations in this repository must
// carry workflow-configuration evidence. It is an additive
// `manifest.repository-policy.v1` field: policies written before it decode as
// WorkflowModeUnset and behave exactly as they did.
//
// Workflow configuration deliberately lives in its own replaceable entity, not
// in this owner-signed anchor: routine workflow edits would otherwise force a
// policy revision and conflate repository authorization evidence with team
// configuration. This flag is the one owner-signed statement about it -- when
// enforcement begins.
type WorkflowMode string

const (
	// WorkflowModeUnset is the implicit default: no workflow evidence is
	// required and no configuration is synthesized.
	WorkflowModeUnset WorkflowMode = ""
	// WorkflowModeRequired makes workflow evidence mandatory for governed task
	// mutations. An operator enables it only after publishing and fully indexing
	// a configuration, because an unresolvable pin is refused, never guessed.
	WorkflowModeRequired WorkflowMode = "required"
)

func (m WorkflowMode) Valid() bool {
	return m == WorkflowModeUnset || m == WorkflowModeRequired
}

// RepositoryIntakeSettingsV1 is the owner's authorization statement about
// intake: who may submit a request without being a writer.
//
// Only the authorization half lives here. Service-level windows are routine
// operational configuration and live in the separate intake-configuration
// entity, for the same reason workflow configuration does: shortening a
// response window must not force a policy revision that every authorization
// decision then has to be re-pinned against.
type RepositoryIntakeSettingsV1 struct {
	Mode IntakeModeV1 `json:"mode"`
	// Allowlist is the sorted unique set of non-writer submitters admitted in
	// allowlist mode, and is forbidden in every other mode: a list that had no
	// effect would read like a permission somebody had been granted.
	Allowlist []string `json:"allowlist,omitempty"`
	// MinDifficultyBits is the NIP-13 difficulty required in proof-of-work
	// mode, measured in leading zero bits of the event ID.
	MinDifficultyBits int `json:"min_difficulty_bits,omitempty"`
}

// RepositoryPolicy is the typed data payload embedded in a kind-30910 policy
// CollaborationEntity. Repository owners are implicit writers and checkpoint
// publishers and therefore need not be repeated in either list.
type RepositoryPolicy struct {
	Schema               string                       `json:"schema"`
	Writers              []string                     `json:"writers"`
	CheckpointPublishers []string                     `json:"checkpoint_publishers"`
	Coordination         RepositoryCoordinationPolicy `json:"coordination"`
	WorkflowMode         WorkflowMode                 `json:"workflow_mode,omitempty"`
	// Intake is an additive `manifest.repository-policy.v1` field. It is a
	// pointer so an absent field is distinguishable from an explicitly encoded
	// one: policies written before intake existed decode as nil and resolve to
	// IntakeModeDisabled, so a repository accepts non-writer submissions only
	// once its owner has said so in signed state.
	//
	// Because policy decoding is strict, a policy carrying this field is
	// refused by binaries predating it. That is fail-closed rather than silent,
	// but it is a rolling-upgrade constraint: upgrade readers before publishing
	// the first policy that opens intake.
	Intake *RepositoryIntakeSettingsV1 `json:"intake,omitempty"`
}

// ResolvedIntakeSettings reports the intake settings this policy revision
// establishes. An absent field is not an omission to be guessed at: it is the
// statement that nobody outside the writer list may submit.
func (p RepositoryPolicy) ResolvedIntakeSettings() RepositoryIntakeSettingsV1 {
	if p.Intake == nil {
		return RepositoryIntakeSettingsV1{Mode: IntakeModeDisabled}
	}
	settings := *p.Intake
	if settings.Mode == "" {
		settings.Mode = IntakeModeDisabled
	}
	return settings
}

// ResolvedWorkflowMode reports the workflow mode this policy revision
// establishes. An unknown non-empty value is refused at validation time, so
// this accessor never has to guess what a future spelling meant.
func (p RepositoryPolicy) ResolvedWorkflowMode() WorkflowMode {
	if p.WorkflowMode == WorkflowModeRequired {
		return WorkflowModeRequired
	}
	return WorkflowModeUnset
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
	if policy.Coordination.DefaultAssignLeaseSeconds < 0 {
		return fmt.Errorf("repository policy default_assign_lease_seconds must not be negative")
	}
	if policy.Coordination.DefaultAssignLeaseSeconds > policy.Coordination.MaxLeaseSeconds {
		return fmt.Errorf("repository policy default_assign_lease_seconds exceeds max_lease_seconds")
	}
	if !policy.WorkflowMode.Valid() {
		return fmt.Errorf("unknown repository policy workflow_mode %q", policy.WorkflowMode)
	}
	if err := validateRepositoryIntakeSettings(policy.Intake); err != nil {
		return err
	}
	switch policy.Coordination.Mode {
	case CoordinationCoordinated:
		// Coordinator epoch safety is a configuration-time control, not an
		// operational assumption: a policy that names two coordinators for one
		// epoch is refused here, so it never becomes usable policy evidence.
		if _, err := policy.Coordination.EpochAuthority(); err != nil {
			return fmt.Errorf("coordinated repository policy: %w", err)
		}
	case CoordinationEventual:
		if len(policy.Coordination.Authorities) != 0 {
			return fmt.Errorf("eventual repository policy forbids coordination authorities")
		}
		if policy.Coordination.EpochPolicy != "" {
			return fmt.Errorf("eventual repository policy forbids epoch_policy %q", policy.Coordination.EpochPolicy)
		}
	default:
		return fmt.Errorf("unknown repository coordination mode %q", policy.Coordination.Mode)
	}
	return nil
}

// validateRepositoryIntakeSettings enforces mode-specific exclusivity. Every
// field that a mode does not use is forbidden rather than ignored, so a policy
// cannot carry an allowlist under `anyone` that a reader might one day start
// honoring.
func validateRepositoryIntakeSettings(settings *RepositoryIntakeSettingsV1) error {
	if settings == nil {
		return nil
	}
	if !settings.Mode.Valid() {
		return fmt.Errorf("unknown repository policy intake mode %q", settings.Mode)
	}
	if len(settings.Allowlist) > MaxIntakeAllowlist {
		return fmt.Errorf("repository policy intake allowlist exceeds %d entries", MaxIntakeAllowlist)
	}
	if err := validatePolicyPubKeys("intake allowlist", settings.Allowlist); err != nil {
		return err
	}
	if settings.MinDifficultyBits < 0 || settings.MinDifficultyBits > MaxIntakeDifficultyBits {
		return fmt.Errorf("repository policy intake min_difficulty_bits must be 0..%d", MaxIntakeDifficultyBits)
	}
	switch settings.Mode {
	case IntakeModeAllowlist:
		if len(settings.Allowlist) == 0 {
			return fmt.Errorf("allowlist intake mode requires a non-empty intake allowlist")
		}
		if settings.MinDifficultyBits != 0 {
			return fmt.Errorf("allowlist intake mode forbids min_difficulty_bits")
		}
	case IntakeModeProofOfWork:
		if settings.MinDifficultyBits <= 0 {
			return fmt.Errorf("proof-of-work intake mode requires a positive min_difficulty_bits")
		}
		if len(settings.Allowlist) != 0 {
			return fmt.Errorf("proof-of-work intake mode forbids an intake allowlist")
		}
	case IntakeModeDisabled, IntakeModeAnyone:
		if len(settings.Allowlist) != 0 {
			return fmt.Errorf("%s intake mode forbids an intake allowlist", settings.Mode)
		}
		if settings.MinDifficultyBits != 0 {
			return fmt.Errorf("%s intake mode forbids min_difficulty_bits", settings.Mode)
		}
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
