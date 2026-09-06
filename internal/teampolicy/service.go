package teampolicy

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ReadEvidence qualifies every team-policy read. A result without it could be
// mistaken for authority; with it, a caller always knows which generation
// answered and whether that answer was complete.
type ReadEvidence struct {
	Repository   string                  `json:"repository"`
	GenerationID string                  `json:"generation_id"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}

// PublishedOrganization is one indexed organization plus its provenance.
type PublishedOrganization struct {
	Coordinate   string                      `json:"coordinate"`
	EventID      string                      `json:"event_id"`
	Author       string                      `json:"author"`
	DataDigest   string                      `json:"canonical_data_digest"`
	Completeness indexstore.Completeness     `json:"completeness"`
	Organization protocol.OrganizationTeamV1 `json:"organization"`
}

// PublishedTeam is one indexed team plus its resolved hierarchy depth.
type PublishedTeam struct {
	Coordinate     string                      `json:"coordinate"`
	EventID        string                      `json:"event_id"`
	Author         string                      `json:"author"`
	DataDigest     string                      `json:"canonical_data_digest"`
	HierarchyDepth int                         `json:"hierarchy_depth"`
	Completeness   indexstore.Completeness     `json:"completeness"`
	Reason         indexstore.ReasonCode       `json:"reason,omitempty"`
	Team           protocol.OrganizationTeamV1 `json:"team"`
}

// PublishedGrant is one reduced grant. It carries no key material and no
// ciphertext: a grant says who may act, never how content is encrypted.
type PublishedGrant struct {
	Team             string                  `json:"team"`
	Principal        string                  `json:"principal"`
	GrantID          string                  `json:"grant_id"`
	ParentGrantID    string                  `json:"parent_grant_id,omitempty"`
	State            protocol.RoleGrantState `json:"state"`
	Roles            []protocol.GrantRole    `json:"roles"`
	RepositoryScopes []string                `json:"repository_scopes"`
	ProjectScopes    []string                `json:"project_scopes,omitempty"`
	TaskScopes       []string                `json:"task_scopes,omitempty"`
	MethodScopes     []string                `json:"method_scopes,omitempty"`
	WorkerIdentity   string                  `json:"worker_identity,omitempty"`
	ReviewerIdentity string                  `json:"reviewer_identity,omitempty"`
	DelegatedKey     string                  `json:"delegated_key,omitempty"`
	ExpiresAt        *int64                  `json:"expires_at,omitempty"`
	DelegationDepth  int                     `json:"delegation_depth"`
	IssuedAt         int64                   `json:"issued_at"`
	IssuedByEventID  string                  `json:"issued_by_event_id"`
	RevokedByEventID string                  `json:"revoked_by_event_id,omitempty"`
	SnapshotEventID  string                  `json:"snapshot_event_id,omitempty"`
	ScopeDigest      string                  `json:"scope_digest"`
	// App is set exactly when this grant is an app installation.
	App              *protocol.GrantAppInstallationV1 `json:"app,omitempty"`
	SecurityFrontier []string                         `json:"security_frontier"`
	Completeness     indexstore.Completeness          `json:"completeness"`
	Reason           indexstore.ReasonCode            `json:"reason,omitempty"`
}

// TeamSecurityState is one team's reduced epoch and frontier state.
type TeamSecurityState struct {
	Team                 string                  `json:"team"`
	Epoch                uint64                  `json:"epoch"`
	EpochRotationEventID string                  `json:"epoch_rotation_event_id,omitempty"`
	EpochForkHeads       []string                `json:"epoch_fork_heads,omitempty"`
	EpochRecipientDigest string                  `json:"epoch_recipient_digest,omitempty"`
	EpochRecipientCount  uint32                  `json:"epoch_recipient_count"`
	RotationRequired     bool                    `json:"rotation_required"`
	Frontier             []string                `json:"frontier"`
	FrontierDigest       string                  `json:"frontier_digest"`
	Completeness         indexstore.Completeness `json:"completeness"`
	Reason               indexstore.ReasonCode   `json:"reason,omitempty"`
}

type OrganizationListResult struct {
	ReadEvidence
	Organizations []PublishedOrganization `json:"organizations"`
}

type OrganizationReadResult struct {
	ReadEvidence
	Found        bool                  `json:"found"`
	Organization PublishedOrganization `json:"organization,omitempty"`
}

type TeamListResult struct {
	ReadEvidence
	Teams []PublishedTeam `json:"teams"`
}

type TeamReadResult struct {
	ReadEvidence
	Found    bool               `json:"found"`
	Team     PublishedTeam      `json:"team,omitempty"`
	Security *TeamSecurityState `json:"security,omitempty"`
}

type GrantListResult struct {
	ReadEvidence
	Grants   []PublishedGrant    `json:"grants"`
	Security []TeamSecurityState `json:"security"`
}

type GrantCheckResult struct {
	ReadEvidence
	Decision PermissionDecision `json:"decision"`
}

// VisibilityAudit is a derived answer over the signed grant projection at an
// explicit generation/frontier. It is not an ACL snapshot and is never stored.
type VisibilityAudit struct {
	ReadEvidence
	EvaluatedAt int64               `json:"evaluated_at"`
	Team        string              `json:"team,omitempty"`
	Grants      []PublishedGrant    `json:"grants"`
	Security    []TeamSecurityState `json:"security"`
}

// ReadService answers team-policy questions from one index store. Every result
// is ordered by logical coordinate so two callers reading the same generation
// see the same bytes.
type ReadService struct {
	Store      indexstore.Store
	Repository string
}

func (s ReadService) snapshot(ctx context.Context, repository string, query indexstore.PermissionEvidenceQuery) (indexstore.TeamPolicySnapshot, ReadEvidence, error) {
	if s.Store == nil {
		return indexstore.TeamPolicySnapshot{}, ReadEvidence{}, fmt.Errorf("team policy index is unavailable")
	}
	if repository == "" {
		repository = s.Repository
	}
	evidence := ReadEvidence{Repository: repository, Completeness: indexstore.CompletenessComplete}
	var snapshot indexstore.TeamPolicySnapshot
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !found {
			evidence.Completeness = indexstore.CompletenessBoundedIncomplete
			evidence.Reason = indexstore.ReasonProjectionUnavailable
			return nil
		}
		evidence.GenerationID = generation
		snapshot, e = tx.TeamPolicySnapshot(ctx, repository, generation, query)
		return e
	})
	if err != nil {
		return indexstore.TeamPolicySnapshot{}, evidence, err
	}
	// The weakest projection decides the read's completeness: a caller must not
	// read a partially reduced team as settled state.
	for _, record := range snapshot.Teams {
		if record.Completeness != indexstore.CompletenessComplete {
			evidence.Completeness, evidence.Reason = record.Completeness, record.Reason
		}
	}
	for _, record := range snapshot.TeamSecurity {
		if record.Completeness != indexstore.CompletenessComplete {
			evidence.Completeness, evidence.Reason = record.Completeness, record.Reason
		}
	}
	return snapshot, evidence, nil
}

func (s ReadService) ListOrganizations(ctx context.Context, repository string) (OrganizationListResult, error) {
	snapshot, evidence, err := s.snapshot(ctx, repository, indexstore.PermissionEvidenceQuery{})
	if err != nil {
		return OrganizationListResult{}, err
	}
	result := OrganizationListResult{ReadEvidence: evidence, Organizations: []PublishedOrganization{}}
	for _, record := range snapshot.Organizations {
		result.Organizations = append(result.Organizations, publishedOrganization(record))
	}
	sort.Slice(result.Organizations, func(i, j int) bool {
		return result.Organizations[i].Coordinate < result.Organizations[j].Coordinate
	})
	return result, nil
}

func (s ReadService) GetOrganization(ctx context.Context, repository, coordinate string) (OrganizationReadResult, error) {
	snapshot, evidence, err := s.snapshot(ctx, repository, indexstore.PermissionEvidenceQuery{})
	if err != nil {
		return OrganizationReadResult{}, err
	}
	result := OrganizationReadResult{ReadEvidence: evidence}
	for _, record := range snapshot.Organizations {
		if record.Key.Coordinate == coordinate {
			result.Found, result.Organization = true, publishedOrganization(record)
			break
		}
	}
	return result, nil
}

func (s ReadService) ListTeams(ctx context.Context, repository, organization, parent string) (TeamListResult, error) {
	snapshot, evidence, err := s.snapshot(ctx, repository, indexstore.PermissionEvidenceQuery{})
	if err != nil {
		return TeamListResult{}, err
	}
	result := TeamListResult{ReadEvidence: evidence, Teams: []PublishedTeam{}}
	for _, record := range snapshot.Teams {
		if organization != "" && record.Team.Organization != organization {
			continue
		}
		if parent != "" && record.Team.Parent != parent {
			continue
		}
		result.Teams = append(result.Teams, publishedTeam(record))
	}
	sort.Slice(result.Teams, func(i, j int) bool { return result.Teams[i].Coordinate < result.Teams[j].Coordinate })
	return result, nil
}

func (s ReadService) GetTeam(ctx context.Context, repository, coordinate string) (TeamReadResult, error) {
	snapshot, evidence, err := s.snapshot(ctx, repository, indexstore.PermissionEvidenceQuery{Team: coordinate})
	if err != nil {
		return TeamReadResult{}, err
	}
	result := TeamReadResult{ReadEvidence: evidence}
	for _, record := range snapshot.Teams {
		if record.Key.Coordinate == coordinate {
			result.Found, result.Team = true, publishedTeam(record)
			break
		}
	}
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == coordinate {
			state := teamSecurityState(record)
			result.Security = &state
			break
		}
	}
	return result, nil
}

func (s ReadService) AuditVisibility(ctx context.Context, repository, team string, at time.Time) (VisibilityAudit, error) {
	listed, err := s.ListGrants(ctx, repository, indexstore.RoleGrantQuery{Team: team})
	if err != nil {
		return VisibilityAudit{}, err
	}
	result := VisibilityAudit{
		ReadEvidence: listed.ReadEvidence, EvaluatedAt: at.UTC().Unix(), Team: team,
		Grants: []PublishedGrant{}, Security: append([]TeamSecurityState(nil), listed.Security...),
	}
	settled := true
	for _, security := range listed.Security {
		if security.Completeness != indexstore.CompletenessComplete || security.RotationRequired {
			settled = false
			result.Completeness = indexstore.CompletenessPendingParents
			result.Reason = indexstore.ReasonRotationRequired
		}
	}
	if !settled {
		return result, nil
	}
	for _, grant := range listed.Grants {
		if grant.State != protocol.RoleGrantActive || grant.ExpiresAt != nil && *grant.ExpiresAt <= result.EvaluatedAt {
			continue
		}
		effective, readable := effectiveReadGrant(grant)
		if !readable {
			continue
		}
		if grant.Completeness != indexstore.CompletenessComplete {
			result.Completeness = grant.Completeness
			result.Reason = indexstore.ReasonIncompleteTeamEvidence
		}
		result.Grants = append(result.Grants, effective)
	}
	return result, nil
}

func effectiveReadGrant(grant PublishedGrant) (PublishedGrant, bool) {
	unscoped := len(grant.MethodScopes) == 0
	methodAllowsTask := unscoped
	methodAllowsProject := unscoped
	for _, method := range grant.MethodScopes {
		switch method {
		case "task/get", "task/list", "task/search":
			methodAllowsTask = true
		case "project/get", "project/list":
			methodAllowsProject = true
		}
	}
	if !methodAllowsTask {
		grant.TaskScopes = nil
	}
	if !methodAllowsProject {
		grant.ProjectScopes = nil
	}
	if !methodAllowsTask && !methodAllowsProject {
		return PublishedGrant{}, false
	}
	for _, role := range grant.Roles {
		if role == protocol.GrantRoleTeamGuest {
			if methodAllowsTask && len(grant.TaskScopes) != 0 || methodAllowsProject && len(grant.ProjectScopes) != 0 {
				return grant, true
			}
			continue
		}
		switch role {
		case protocol.GrantRoleAdmin, protocol.GrantRoleOperator, protocol.GrantRoleOrganizationAdmin,
			protocol.GrantRoleMaintainer, protocol.GrantRoleTeamLead,
			protocol.GrantRoleDispatcher, protocol.GrantRoleTriager,
			protocol.GrantRoleWorker, protocol.GrantRoleTeamMember,
			protocol.GrantRoleReviewer, protocol.GrantRoleReadOnly:
			return grant, true
		}
	}
	return PublishedGrant{}, false
}

func grantConfersReadVisibility(grant PublishedGrant) bool {
	_, ok := effectiveReadGrant(grant)
	return ok
}

func (s ReadService) ListGrants(ctx context.Context, repository string, query indexstore.RoleGrantQuery) (GrantListResult, error) {
	snapshot, evidence, err := s.snapshot(ctx, repository, indexstore.PermissionEvidenceQuery{Team: query.Team})
	if err != nil {
		return GrantListResult{}, err
	}
	result := GrantListResult{ReadEvidence: evidence, Grants: []PublishedGrant{}, Security: []TeamSecurityState{}}
	for _, record := range snapshot.RoleGrants {
		if query.Team != "" && record.Key.Team != query.Team {
			continue
		}
		if query.Principal != "" && record.Key.Principal != query.Principal {
			continue
		}
		if query.DelegatedKey != "" && record.DelegatedKey != query.DelegatedKey {
			continue
		}
		if query.State != "" && record.State != query.State {
			continue
		}
		result.Grants = append(result.Grants, publishedGrant(record))
	}
	sort.Slice(result.Grants, func(i, j int) bool {
		if result.Grants[i].Team != result.Grants[j].Team {
			return result.Grants[i].Team < result.Grants[j].Team
		}
		return result.Grants[i].Principal < result.Grants[j].Principal
	})
	for _, record := range snapshot.TeamSecurity {
		if query.Team != "" && record.Key.Team != query.Team {
			continue
		}
		result.Security = append(result.Security, teamSecurityState(record))
	}
	sort.Slice(result.Security, func(i, j int) bool { return result.Security[i].Team < result.Security[j].Team })
	return result, nil
}

// Check answers one effective-permission question against the live projection.
func (s ReadService) Check(ctx context.Context, request PermissionRequest, options ResolverOptions) (GrantCheckResult, error) {
	resolver, err := NewEffectivePermissionResolver(s.Store, options)
	if err != nil {
		return GrantCheckResult{}, err
	}
	if request.Repository == "" {
		request.Repository = s.Repository
	}
	decision, err := resolver.Resolve(ctx, request)
	if err != nil {
		return GrantCheckResult{}, err
	}
	return GrantCheckResult{
		ReadEvidence: ReadEvidence{
			Repository: request.Repository, GenerationID: decision.Generation,
			Completeness: decision.Completeness, Reason: decision.Reason,
		},
		Decision: decision,
	}, nil
}

func publishedOrganization(record indexstore.OrganizationRecord) PublishedOrganization {
	return PublishedOrganization{
		Coordinate: record.Key.Coordinate, EventID: record.EventID, Author: record.Author,
		DataDigest: record.CanonicalDataDigest, Completeness: record.Completeness, Organization: record.Organization,
	}
}

func publishedTeam(record indexstore.TeamRecord) PublishedTeam {
	return PublishedTeam{
		Coordinate: record.Key.Coordinate, EventID: record.EventID, Author: record.Author,
		DataDigest: record.CanonicalDataDigest, HierarchyDepth: record.HierarchyDepth,
		Completeness: record.Completeness, Reason: record.Reason, Team: record.Team,
	}
}

func publishedGrant(record indexstore.RoleGrantRecord) PublishedGrant {
	return PublishedGrant{
		Team: record.Key.Team, Principal: record.Key.Principal, GrantID: record.GrantID,
		ParentGrantID: record.ParentGrantID, State: record.State, Roles: record.Roles,
		RepositoryScopes: record.RepositoryScopes, ProjectScopes: record.ProjectScopes,
		TaskScopes: record.TaskScopes, MethodScopes: record.MethodScopes, WorkerIdentity: record.WorkerIdentity,
		ReviewerIdentity: record.ReviewerIdentity, DelegatedKey: record.DelegatedKey,
		ExpiresAt: record.ExpiresAt, DelegationDepth: record.DelegationDepth,
		IssuedAt: record.IssuedAt, IssuedByEventID: record.IssuedByEventID,
		RevokedByEventID: record.RevokedByEventID, SnapshotEventID: record.SnapshotEventID,
		ScopeDigest: record.ScopeDigest, App: record.App, SecurityFrontier: record.SecurityFrontier,
		Completeness: record.Completeness, Reason: record.Reason,
	}
}

func teamSecurityState(record indexstore.TeamSecurityRecord) TeamSecurityState {
	return TeamSecurityState{
		Team: record.Key.Team, Epoch: record.Epoch, EpochRotationEventID: record.EpochRotationEventID,
		EpochForkHeads: record.EpochForkHeads, EpochRecipientDigest: record.EpochRecipientDigest,
		EpochRecipientCount: record.EpochRecipientCount, RotationRequired: record.RotationRequired,
		Frontier: record.Frontier, FrontierDigest: record.FrontierDigest,
		Completeness: record.Completeness, Reason: record.Reason,
	}
}
