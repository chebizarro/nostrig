package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

const (
	// SchemaSLAPolicyV1 is the per-repository, per-tier SLA target table.
	//
	// V1 targets are calendar seconds, always. Business-hours windows,
	// calendars, and time zones are deliberately not expressible here: a target
	// whose meaning depends on a working calendar would make two honest
	// derivers disagree about one deadline unless the calendar itself were
	// signed state, so that extension requires a NEW schema name (for example
	// manifest.sla-policy-business-hours.v1) rather than new fields on this one.
	SchemaSLAPolicyV1 = "manifest.sla-policy.v1"
	SLAPolicyEntityID = "current"
	MaxSLAPolicyTiers = 32
	// MaxSLATargetSeconds bounds a target at ten years. A longer window is not
	// a service level; it is the absence of one.
	MaxSLATargetSeconds = int64(315_360_000)
)

// SLATierTargetV1 is one tier's response and resolution windows in calendar
// seconds from the clock-bearing intake revision's signed instant.
type SLATierTargetV1 struct {
	Tier              string `json:"tier"`
	ResponseSeconds   int64  `json:"response_seconds"`
	ResolutionSeconds int64  `json:"resolution_seconds"`
}

// SLAPolicyV1 is repository-wide signed policy mapping customer tiers to SLA
// targets. A tier absent from the table has no customer SLA; nothing inherits
// a default.
type SLAPolicyV1 struct {
	Schema        string            `json:"schema"`
	Repository    string            `json:"repository"`
	Policy        string            `json:"policy"`
	PolicyEventID string            `json:"policy_event_id"`
	Tiers         []SLATierTargetV1 `json:"tiers,omitempty"`
}

func SLAPolicyDValue(repository string) (string, error) {
	return EntityDValue(EntitySLAPolicy, repository, SLAPolicyEntityID)
}

func SLAPolicyCoordinate(repository string) (string, error) {
	owner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", err
	}
	return EntityCoordinate(EntitySLAPolicy, owner, repository, SLAPolicyEntityID)
}

func ParseSLAPolicyCoordinate(coordinate string) (owner, repository string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, id, err := parseEntityCoordinate(coordinate, EntitySLAPolicy)
	if err != nil {
		return "", "", err
	}
	if id != SLAPolicyEntityID {
		return "", "", fmt.Errorf("sla policy coordinate id must be current")
	}
	owner, err = RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", "", err
	}
	if len(parts) < 2 || parts[1] != owner {
		return "", "", fmt.Errorf("sla policy coordinate author is not repository owner")
	}
	return owner, repository, nil
}

func CanonicalSLAPolicyV1(input SLAPolicyV1) (SLAPolicyV1, error) {
	out := input
	if out.Schema != SchemaSLAPolicyV1 {
		return SLAPolicyV1{}, fmt.Errorf("sla policy schema must be %s", SchemaSLAPolicyV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return SLAPolicyV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return SLAPolicyV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) {
		return SLAPolicyV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if len(out.Tiers) > MaxSLAPolicyTiers {
		return SLAPolicyV1{}, fmt.Errorf("sla policy must contain at most %d tiers", MaxSLAPolicyTiers)
	}
	tiers := append([]SLATierTargetV1(nil), out.Tiers...)
	for _, tier := range tiers {
		if !teamPolicyIdentifier(tier.Tier) {
			return SLAPolicyV1{}, fmt.Errorf("sla tier must be a canonical lowercase identifier")
		}
		if tier.ResponseSeconds < 1 || tier.ResponseSeconds > MaxSLATargetSeconds {
			return SLAPolicyV1{}, fmt.Errorf("sla tier %s response_seconds must be between 1 and %d", tier.Tier, MaxSLATargetSeconds)
		}
		if tier.ResolutionSeconds < tier.ResponseSeconds || tier.ResolutionSeconds > MaxSLATargetSeconds {
			return SLAPolicyV1{}, fmt.Errorf("sla tier %s resolution_seconds must be between response_seconds and %d", tier.Tier, MaxSLATargetSeconds)
		}
	}
	sort.Slice(tiers, func(i, j int) bool { return tiers[i].Tier < tiers[j].Tier })
	for index := 1; index < len(tiers); index++ {
		if tiers[index].Tier == tiers[index-1].Tier {
			return SLAPolicyV1{}, fmt.Errorf("sla policy repeats tier %s", tiers[index].Tier)
		}
	}
	if len(tiers) == 0 {
		tiers = nil
	}
	out.Tiers = tiers
	return out, nil
}

func ValidateSLAPolicy(payload SLAPolicyV1) error {
	canonical, err := CanonicalSLAPolicyV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("sla policy tiers are not canonically ordered")
	}
	return nil
}

func BuildSLAPolicyEntity(payload SLAPolicyV1) (CollaborationEntity, error) {
	canonical, err := CanonicalSLAPolicyV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntitySLAPolicy, canonical.Repository, SLAPolicyEntityID, canonical)
}

func DecodeSLAPolicy(entity CollaborationEntity) (SLAPolicyV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntitySLAPolicy || entity.ID != SLAPolicyEntityID {
		return SLAPolicyV1{}, fmt.Errorf("entity is not an sla policy")
	}
	var payload SLAPolicyV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return SLAPolicyV1{}, fmt.Errorf("decode sla policy: %w", err)
	}
	if err := ValidateSLAPolicy(payload); err != nil {
		return SLAPolicyV1{}, err
	}
	if entity.Scope != payload.Repository {
		return SLAPolicyV1{}, fmt.Errorf("sla policy entity identity does not match data")
	}
	return payload, nil
}

func SLAPolicyDigest(payload SLAPolicyV1) (string, error) {
	canonical, err := CanonicalSLAPolicyV1(payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

// SLAPolicyTierTarget returns the target for one tier. A missing tier means no
// customer SLA applies, never a default.
func SLAPolicyTierTarget(payload SLAPolicyV1, tier string) (SLATierTargetV1, bool) {
	for _, target := range payload.Tiers {
		if target.Tier == tier {
			return target, true
		}
	}
	return SLATierTargetV1{}, false
}
