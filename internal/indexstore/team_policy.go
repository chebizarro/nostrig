package indexstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// OrganizationKey identifies one organization projection by its canonical
// kind-30910 coordinate. The coordinate is the logical identity; the outer
// author is inside it, so a second owner cannot occupy the same row.
type OrganizationKey struct {
	Repository string `json:"repository"`
	Coordinate string `json:"coordinate"`
}

// TeamKey identifies one team projection by its canonical kind-30910 coordinate.
type TeamKey struct {
	Repository string `json:"repository"`
	Coordinate string `json:"coordinate"`
}

// RoleGrantKey is the logical grant identity: one principal inside one team.
// It is deliberately not keyed by the outer event author, so a coordination
// authority rotation keeps the same grant slot.
type RoleGrantKey struct {
	Repository string `json:"repository"`
	Team       string `json:"team"`
	Principal  string `json:"principal"`
}

// TeamSecurityKey identifies one team's reduced security DAG state.
type TeamSecurityKey struct {
	Repository string `json:"repository"`
	Team       string `json:"team"`
}

// OrganizationRecord is the generation-scoped projection of one owner-signed
// organization entity.
type OrganizationRecord struct {
	Key                             OrganizationKey             `json:"key"`
	ProjectionGeneration            string                      `json:"projection_generation"`
	Organization                    protocol.OrganizationTeamV1 `json:"organization"`
	OrganizationJSON                json.RawMessage             `json:"organization_json"`
	EventID                         string                      `json:"event_id"`
	Author                          string                      `json:"author"`
	CreatedAt                       int64                       `json:"created_at"`
	CanonicalDataDigest             string                      `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                      `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness                `json:"completeness"`
	Reason                          ReasonCode                  `json:"reason,omitempty"`
	ProjectionDigest                string                      `json:"projection_digest"`
	RowRevision                     uint64                      `json:"row_revision"`
}

// TeamRecord is the generation-scoped projection of one owner-signed team
// entity together with its resolved hierarchy depth.
type TeamRecord struct {
	Key                             TeamKey                     `json:"key"`
	ProjectionGeneration            string                      `json:"projection_generation"`
	Team                            protocol.OrganizationTeamV1 `json:"team"`
	TeamJSON                        json.RawMessage             `json:"team_json"`
	HierarchyDepth                  int                         `json:"hierarchy_depth"`
	EventID                         string                      `json:"event_id"`
	Author                          string                      `json:"author"`
	CreatedAt                       int64                       `json:"created_at"`
	CanonicalDataDigest             string                      `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                      `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness                `json:"completeness"`
	Reason                          ReasonCode                  `json:"reason,omitempty"`
	ProjectionDigest                string                      `json:"projection_digest"`
	RowRevision                     uint64                      `json:"row_revision"`
}

// RoleGrantRecord is the reduced grant state for one principal. The reducer
// output is authoritative; a signed snapshot entity is an attestation that must
// agree with it, never a source of capability.
type RoleGrantRecord struct {
	Key                  RoleGrantKey            `json:"key"`
	ProjectionGeneration string                  `json:"projection_generation"`
	GrantID              string                  `json:"grant_id"`
	ParentGrantID        string                  `json:"parent_grant_id,omitempty"`
	State                protocol.RoleGrantState `json:"state"`
	Roles                []protocol.GrantRole    `json:"roles"`
	RepositoryScopes     []string                `json:"repository_scopes"`
	ProjectScopes        []string                `json:"project_scopes,omitempty"`
	TaskScopes           []string                `json:"task_scopes,omitempty"`
	MethodScopes         []string                `json:"method_scopes,omitempty"`
	WorkerIdentity       string                  `json:"worker_identity,omitempty"`
	ReviewerIdentity     string                  `json:"reviewer_identity,omitempty"`
	DelegatedKey         string                  `json:"delegated_key,omitempty"`
	ExpiresAt            *int64                  `json:"expires_at,omitempty"`
	DelegationDepth      int                     `json:"delegation_depth"`
	IssuedAt             int64                   `json:"issued_at"`
	IssuedByEventID      string                  `json:"issued_by_event_id"`
	RevokedByEventID     string                  `json:"revoked_by_event_id,omitempty"`
	SecurityFrontier     []string                `json:"security_frontier"`
	SnapshotEventID      string                  `json:"snapshot_event_id,omitempty"`
	Policy               string                  `json:"policy"`
	PolicyEventID        string                  `json:"policy_event_id"`
	ScopeDigest          string                  `json:"scope_digest"`
	// App is set exactly when this grant is an app installation. It lives in
	// the record JSON rather than in a column: nothing queries grants by app,
	// and a column would be a second copy of a fact the signed payload already
	// carries.
	App                             *protocol.GrantAppInstallationV1 `json:"app,omitempty"`
	AuthorizationEvidenceCoordinate string                           `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness                     `json:"completeness"`
	Reason                          ReasonCode                       `json:"reason,omitempty"`
	ProjectionDigest                string                           `json:"projection_digest"`
	RowRevision                     uint64                           `json:"row_revision"`
}

// TeamSecurityRecord is the reduced state of one team's append-only security
// DAG. It contains no key material, no ciphertext, and no recipient list: only
// the epoch commitment the rotation itself published.
type TeamSecurityRecord struct {
	Key                   TeamSecurityKey `json:"key"`
	ProjectionGeneration  string          `json:"projection_generation"`
	Frontier              []string        `json:"frontier"`
	FrontierDigest        string          `json:"frontier_digest"`
	AppliedEventIDs       []string        `json:"applied_event_ids"`
	PendingEventIDs       []string        `json:"pending_event_ids,omitempty"`
	RejectedEventIDs      []string        `json:"rejected_event_ids,omitempty"`
	Epoch                 uint64          `json:"epoch"`
	EpochRotationEventID  string          `json:"epoch_rotation_event_id,omitempty"`
	EpochForkHeads        []string        `json:"epoch_fork_heads,omitempty"`
	EpochRecipientDigest  string          `json:"epoch_recipient_digest,omitempty"`
	EpochRecipientCount   uint32          `json:"epoch_recipient_count"`
	PendingRecipientCount uint32          `json:"pending_recipient_count"`
	RotationRequired      bool            `json:"rotation_required"`
	Completeness          Completeness    `json:"completeness"`
	Reason                ReasonCode      `json:"reason,omitempty"`
	ProjectionDigest      string          `json:"projection_digest"`
	RowRevision           uint64          `json:"row_revision"`
}

// OrganizationQuery selects organization projections deterministically.
type OrganizationQuery struct {
	Repository string `json:"repository"`
	Coordinate string `json:"coordinate,omitempty"`
}

// TeamQuery selects team projections deterministically.
type TeamQuery struct {
	Repository   string `json:"repository"`
	Coordinate   string `json:"coordinate,omitempty"`
	Organization string `json:"organization,omitempty"`
	Parent       string `json:"parent,omitempty"`
}

// RoleGrantQuery selects grant projections deterministically. It exposes the
// delegated-key lookup an authorization path needs without scanning.
type RoleGrantQuery struct {
	Repository    string                  `json:"repository"`
	Team          string                  `json:"team,omitempty"`
	Principal     string                  `json:"principal,omitempty"`
	DelegatedKey  string                  `json:"delegated_key,omitempty"`
	ParentGrantID string                  `json:"parent_grant_id,omitempty"`
	State         protocol.RoleGrantState `json:"state,omitempty"`
}

// PermissionEvidenceQuery bounds a single-transaction authorization read.
type PermissionEvidenceQuery struct {
	Team      string `json:"team,omitempty"`
	Principal string `json:"principal,omitempty"`
	// Signer additionally selects grants whose delegated key is this pubkey.
	Signer string `json:"signer,omitempty"`
}

// TeamPolicySnapshot is one transaction-consistent view of every team-policy
// projection an authorization decision may consult. Reading it in one
// transaction is what stops a decision from combining a new grant with a stale
// revocation.
type TeamPolicySnapshot struct {
	Repository    string               `json:"repository"`
	GenerationID  string               `json:"generation_id"`
	Organizations []OrganizationRecord `json:"organizations"`
	Teams         []TeamRecord         `json:"teams"`
	RoleGrants    []RoleGrantRecord    `json:"role_grants"`
	TeamSecurity  []TeamSecurityRecord `json:"team_security"`
}

// CanonicalOrganizationRecord validates and normalizes an organization row.
func CanonicalOrganizationRecord(input OrganizationRecord) (OrganizationRecord, error) {
	out := input
	canonical, err := protocol.CanonicalOrganizationTeamV1(input.Organization, protocol.EntityOrganization)
	if err != nil {
		return OrganizationRecord{}, err
	}
	coordinate, err := protocol.EntityCoordinate(protocol.EntityOrganization, input.Author, canonical.AuthorityRepository, canonical.ID)
	if err != nil {
		return OrganizationRecord{}, err
	}
	if coordinate != input.Key.Coordinate {
		return OrganizationRecord{}, fmt.Errorf("organization identity does not match projection key")
	}
	if canonical.AuthorityRepository != input.Key.Repository {
		return OrganizationRecord{}, fmt.Errorf("organization repository does not match projection key")
	}
	out.Organization = canonical
	if out.OrganizationJSON, err = canonicalPayloadJSON(canonical, input.OrganizationJSON, "organization"); err != nil {
		return OrganizationRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.OrganizationJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("organization", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}

// CanonicalTeamRecord validates and normalizes a team row.
func CanonicalTeamRecord(input TeamRecord) (TeamRecord, error) {
	out := input
	canonical, err := protocol.CanonicalOrganizationTeamV1(input.Team, protocol.EntityTeam)
	if err != nil {
		return TeamRecord{}, err
	}
	coordinate, err := protocol.EntityCoordinate(protocol.EntityTeam, input.Author, canonical.Organization, canonical.ID)
	if err != nil {
		return TeamRecord{}, err
	}
	if coordinate != input.Key.Coordinate {
		return TeamRecord{}, fmt.Errorf("team identity does not match projection key")
	}
	if canonical.AuthorityRepository != input.Key.Repository {
		return TeamRecord{}, fmt.Errorf("team repository does not match projection key")
	}
	if input.HierarchyDepth < 1 || input.HierarchyDepth > protocol.MaxTeamHierarchyDepth {
		return TeamRecord{}, fmt.Errorf("team hierarchy depth %d is outside 1..%d", input.HierarchyDepth, protocol.MaxTeamHierarchyDepth)
	}
	out.Team = canonical
	if out.TeamJSON, err = canonicalPayloadJSON(canonical, input.TeamJSON, "team"); err != nil {
		return TeamRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.TeamJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("team", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason,
		[]string{fmt.Sprintf("depth=%d", out.HierarchyDepth)})
	return out, nil
}

// CanonicalRoleGrantRecord validates and normalizes a reduced grant row.
func CanonicalRoleGrantRecord(input RoleGrantRecord) (RoleGrantRecord, error) {
	out := input
	if _, err := protocol.TeamAnchorRepository(out.Key.Team); err != nil {
		return RoleGrantRecord{}, fmt.Errorf("role grant team: %w", err)
	}
	if out.Key.Principal == "" || out.GrantID == "" {
		return RoleGrantRecord{}, fmt.Errorf("role grant principal and grant id are required")
	}
	if !out.State.Valid() {
		return RoleGrantRecord{}, fmt.Errorf("role grant state %q is invalid", out.State)
	}
	roles := append([]protocol.GrantRole(nil), out.Roles...)
	sort.Slice(roles, func(i, j int) bool { return roles[i] < roles[j] })
	for index, role := range roles {
		if !role.Grantable() {
			return RoleGrantRecord{}, fmt.Errorf("role grant contains ungrantable role %q", role)
		}
		if index > 0 && roles[index-1] == role {
			return RoleGrantRecord{}, fmt.Errorf("role grant contains duplicate role %q", role)
		}
	}
	out.Roles = roles
	out.RepositoryScopes = SortedUniqueStrings(out.RepositoryScopes)
	out.ProjectScopes = SortedUniqueStrings(out.ProjectScopes)
	out.TaskScopes = SortedUniqueStrings(out.TaskScopes)
	out.MethodScopes = SortedUniqueStrings(out.MethodScopes)
	out.SecurityFrontier = SortedUniqueStrings(out.SecurityFrontier)
	if out.DelegationDepth < 1 || out.DelegationDepth > protocol.MaxGrantDelegationDepth {
		return RoleGrantRecord{}, fmt.Errorf("delegation depth %d is outside 1..%d", out.DelegationDepth, protocol.MaxGrantDelegationDepth)
	}
	if out.DelegatedKey != "" && out.ExpiresAt == nil {
		return RoleGrantRecord{}, fmt.Errorf("delegated key requires an expiry")
	}
	out.ScopeDigest = protocol.GrantScopeDigestWithApp(out.Roles, out.RepositoryScopes, out.ProjectScopes, out.TaskScopes, out.MethodScopes, out.WorkerIdentity, out.ReviewerIdentity, out.App)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	expiry := "none"
	if out.ExpiresAt != nil {
		expiry = fmt.Sprintf("%d", *out.ExpiresAt)
	}
	out.ProjectionDigest = teamPolicyDigest("role-grant", out.Key, out.IssuedByEventID, out.Key.Principal, out.IssuedAt,
		out.ScopeDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"grant=" + out.GrantID, "parent=" + out.ParentGrantID, "state=" + string(out.State),
			"delegated=" + out.DelegatedKey, "expires=" + expiry,
			fmt.Sprintf("depth=%d", out.DelegationDepth),
			"revoked=" + out.RevokedByEventID,
			"frontier=" + protocol.GrantOperationFrontierDigest(out.SecurityFrontier),
			"snapshot=" + out.SnapshotEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// CanonicalTeamSecurityRecord validates and normalizes a reduced security row.
func CanonicalTeamSecurityRecord(input TeamSecurityRecord) (TeamSecurityRecord, error) {
	out := input
	if _, err := protocol.TeamAnchorRepository(out.Key.Team); err != nil {
		return TeamSecurityRecord{}, fmt.Errorf("team security team: %w", err)
	}
	out.Frontier = SortedUniqueStrings(out.Frontier)
	out.AppliedEventIDs = SortedUniqueStrings(out.AppliedEventIDs)
	out.PendingEventIDs = SortedUniqueStrings(out.PendingEventIDs)
	out.RejectedEventIDs = SortedUniqueStrings(out.RejectedEventIDs)
	out.EpochForkHeads = SortedUniqueStrings(out.EpochForkHeads)
	out.FrontierDigest = protocol.GrantOperationFrontierDigest(out.Frontier)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("team-security", out.Key, out.EpochRotationEventID, "", int64(out.Epoch),
		out.FrontierDigest, "", out.Completeness, out.Reason, []string{
			"applied=" + protocol.GrantOperationFrontierDigest(out.AppliedEventIDs),
			"pending=" + protocol.GrantOperationFrontierDigest(out.PendingEventIDs),
			"rejected=" + protocol.GrantOperationFrontierDigest(out.RejectedEventIDs),
			"forks=" + protocol.GrantOperationFrontierDigest(out.EpochForkHeads),
			"recipients=" + out.EpochRecipientDigest,
			fmt.Sprintf("count=%d", out.EpochRecipientCount),
			fmt.Sprintf("pending_count=%d", out.PendingRecipientCount),
			fmt.Sprintf("rotation_required=%t", out.RotationRequired),
		})
	return out, nil
}

func canonicalPayloadJSON(payload any, provided json.RawMessage, name string) (json.RawMessage, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	canonical, err := CanonicalJSON(raw)
	if err != nil {
		return nil, err
	}
	if len(provided) != 0 {
		existing, err := CanonicalJSON(provided)
		if err != nil || !bytes.Equal(existing, canonical) {
			return nil, fmt.Errorf("%s JSON disagrees with typed payload", name)
		}
	}
	return canonical, nil
}

func teamPolicyDigest(kind string, key any, eventID, author string, createdAt int64, dataDigest, evidence string, completeness Completeness, reason ReasonCode, extra []string) string {
	body, _ := json.Marshal(struct {
		Kind         string       `json:"kind"`
		Key          any          `json:"key"`
		EventID      string       `json:"event_id"`
		Author       string       `json:"author"`
		CreatedAt    int64        `json:"created_at"`
		DataDigest   string       `json:"data_digest"`
		Evidence     string       `json:"evidence"`
		Completeness Completeness `json:"completeness"`
		Reason       ReasonCode   `json:"reason"`
		Extra        []string     `json:"extra"`
	}{kind, key, eventID, author, createdAt, dataDigest, evidence, completeness, reason, extra})
	return DigestBytes(body)
}
