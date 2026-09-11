// Package notificationauthority adapts the indexed team-policy projection to
// the notification worker's read-authority and root-resolution seams.
package notificationauthority

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// ErrRootUnresolved reports that the active projection cannot prove one
// unambiguous, currently-live root for a signing key.
var ErrRootUnresolved = errors.New("notification root unresolved")

// GrantBacked resolves notification visibility and signer roots from the active
// local team-policy projection. Every call uses one read transaction, so a
// generation swap or revocation cannot be observed half-applied.
type GrantBacked struct {
	Store indexstore.Store
	// Now supplies the query instant for ResolveRoot, whose interface has no
	// timestamp. ResolveRecipientRead instead uses the explicit request.Now.
	Now func() time.Time
}

var _ notificationworker.ReadAuthority = (*GrantBacked)(nil)
var _ notificationworker.RootResolver = (*GrantBacked)(nil)

// New constructs a grant-backed notification authority.
func New(store indexstore.Store) *GrantBacked {
	return &GrantBacked{Store: store}
}

type projectionRead struct {
	generation  string
	found       bool
	snapshot    indexstore.TeamPolicySnapshot
	revokedAt   map[string]int64
	revokeKnown map[string]bool
}

// ResolveRecipientRead answers the historical and current read questions from
// one projection snapshot. A retained revocation is applied only at and after
// its signed instant, which preserves the distinction between somebody who
// could read the source then and somebody who may still read it now.
func (a *GrantBacked) ResolveRecipientRead(ctx context.Context, request notificationworker.ReadAuthorityRequest) (notificationworker.ReadAuthorityDecision, error) {
	if a == nil || a.Store == nil {
		return notificationworker.ReadAuthorityDecision{}, fmt.Errorf("notification authority requires an index store")
	}
	request.Repository = strings.TrimSpace(request.Repository)
	request.Principal = strings.TrimSpace(request.Principal)
	request.Team = strings.TrimSpace(request.Team)
	if request.Repository == "" || request.Principal == "" || request.SourceCreatedAt <= 0 || request.Now <= 0 {
		return notificationworker.ReadAuthorityDecision{}, fmt.Errorf("notification read authority requires repository, principal, source instant, and current instant")
	}
	if request.Now < request.SourceCreatedAt {
		return notificationworker.ReadAuthorityDecision{}, fmt.Errorf("notification current instant precedes source instant")
	}
	if request.Team != "" {
		repository, err := protocol.TeamAnchorRepository(request.Team)
		if err != nil {
			return notificationworker.ReadAuthorityDecision{}, fmt.Errorf("notification source team: %w", err)
		}
		if repository != request.Repository {
			return notificationworker.ReadAuthorityDecision{}, fmt.Errorf("notification source team belongs to repository %s, not %s", repository, request.Repository)
		}
	}

	read, err := a.readProjection(ctx, request.Repository, request.Team, request.PinnedGeneration)
	if err != nil {
		return notificationworker.ReadAuthorityDecision{}, err
	}
	if !read.found {
		visibility := notification.Visibility{Reason: string(indexstore.ReasonProjectionUnavailable)}
		return notificationworker.ReadAuthorityDecision{
			AtSource: visibility,
			Current:  visibility,
			Revision: missingProjectionRevision(request.Repository, request.Principal, request.Team),
		}, nil
	}

	atSource := a.resolveReadAtSource(read, request.Principal, request.Team, request.SourceCreatedAt)
	current := a.resolvePermission(read, teampolicy.PermissionRequest{
		Repository: read.snapshot.Repository,
		Signer:     request.Principal,
		CommandAt:  request.Now,
		Check:      teampolicy.AuthorityCheckDispatchLive,
		Team:       request.Team,
	})
	return notificationworker.ReadAuthorityDecision{
		AtSource: visibility(atSource),
		Current:  visibility(current),
		Revision: decisionRevision(read, request, atSource, current),
	}, nil
}

// ResolveRoot maps an owner or delegated signing key to the root principal it
// acts for in the pinned or active projection. The repository owner is
// syntactically its own root; every other key must have one complete, live,
// repository-scoped grant chain. Distinct roots across teams are refused as
// ambiguous.
//
// An empty revision uses the active generation; a non-empty revision reads
// from the specified projection generation.
func (a *GrantBacked) ResolveRoot(ctx context.Context, repository, signer, revision string) (string, error) {
	if a == nil || a.Store == nil {
		return "", fmt.Errorf("notification root resolver requires an index store")
	}
	repository = strings.TrimSpace(repository)
	signer = strings.TrimSpace(signer)
	if repository == "" || signer == "" {
		return "", fmt.Errorf("notification root resolver requires repository and signer")
	}
	owner, err := protocol.RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", fmt.Errorf("notification root repository: %w", err)
	}
	if signer == owner {
		return owner, nil
	}

	read, err := a.readProjection(ctx, repository, "", revision)
	if err != nil {
		return "", err
	}
	if !read.found {
		return "", fmt.Errorf("%w: repository has no active projection generation", ErrRootUnresolved)
	}
	instant := time.Now().UTC().Unix()
	if a.Now != nil {
		instant = a.Now().UTC().Unix()
	}
	if instant <= 0 {
		return "", fmt.Errorf("%w: current instant is invalid", ErrRootUnresolved)
	}

	teams := candidateTeams(read.snapshot, signer)
	if len(teams) == 0 {
		return "", fmt.Errorf("%w: signer has no grant in repository", ErrRootUnresolved)
	}
	roots := map[string]struct{}{}
	for _, team := range teams {
		decision := a.resolvePermission(read, teampolicy.PermissionRequest{
			Repository: read.snapshot.Repository,
			Signer:     signer,
			CommandAt:  instant,
			Check:      teampolicy.AuthorityCheckDispatchLive,
			Team:       team,
		})
		switch decision.Resolution {
		case indexstore.AuthorizationAllowed:
			if decision.RootPrincipal == "" {
				return "", fmt.Errorf("%w: allowed grant chain has no root", ErrRootUnresolved)
			}
			roots[decision.RootPrincipal] = struct{}{}
		case indexstore.AuthorizationUnresolved:
			return "", fmt.Errorf("%w: %s", ErrRootUnresolved, decision.Reason)
		}
	}
	if len(roots) != 1 {
		if len(roots) == 0 {
			return "", fmt.Errorf("%w: signer has no current complete grant", ErrRootUnresolved)
		}
		return "", fmt.Errorf("%w: signer maps to multiple principals", ErrRootUnresolved)
	}
	for root := range roots {
		return root, nil
	}
	panic("unreachable")
}

func (a *GrantBacked) readProjection(ctx context.Context, repository, team, pinnedGeneration string) (projectionRead, error) {
	read := projectionRead{revokedAt: map[string]int64{}, revokeKnown: map[string]bool{}}
	err := a.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation := pinnedGeneration
		var found bool
		var err error
		if generation != "" {
			_, found, err = tx.Generation(ctx, repository, generation)
			if err != nil {
				return err
			}
		} else {
			generation, found, err = tx.ActiveGeneration(ctx, repository)
		}
		if err != nil || !found {
			return err
		}
		read.generation, read.found = generation, true
		read.snapshot, err = tx.TeamPolicySnapshot(ctx, repository, generation, indexstore.PermissionEvidenceQuery{Team: team})
		if err != nil {
			return err
		}
		for _, grant := range read.snapshot.RoleGrants {
			if grant.State != protocol.RoleGrantRevoked && grant.RevokedByEventID == "" {
				continue
			}
			if grant.RevokedByEventID == "" {
				read.revokeKnown[grant.GrantID] = false
				continue
			}
			record, found, err := tx.ValidEvent(ctx, grant.RevokedByEventID)
			if err != nil {
				return err
			}
			read.revokeKnown[grant.GrantID] = found
			if found {
				read.revokedAt[grant.GrantID] = record.CreatedAt
			}
		}
		return nil
	})
	if err != nil {
		return projectionRead{}, fmt.Errorf("read notification authority projection: %w", err)
	}
	return read, nil
}

func (a *GrantBacked) resolvePermission(read projectionRead, req teampolicy.PermissionRequest) teampolicy.PermissionDecision {
	snapshot := snapshotAt(read, req.CommandAt)
	resolver, err := teampolicy.NewEffectivePermissionResolver(a.Store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return time.Unix(req.CommandAt, 0).UTC() },
	})
	if err != nil {
		return teampolicy.PermissionDecision{
			Resolution:   indexstore.AuthorizationUnresolved,
			Completeness: indexstore.CompletenessBoundedIncomplete,
			Reason:       indexstore.ReasonProjectionUnavailable,
			Detail:       err.Error(),
		}
	}
	decision := resolver.ResolveSnapshot(snapshot, req)
	decision.Generation = read.generation
	return decision
}

// snapshotAt replays only the temporal edge retained by RoleGrantRecord: a
// revoked grant was active before its revocation event and revoked at/after it.
// If that event is unavailable, the row becomes incomplete rather than being
// accepted or denied with invented certainty.
func snapshotAt(read projectionRead, instant int64) indexstore.TeamPolicySnapshot {
	snapshot := read.snapshot
	snapshot.RoleGrants = append([]indexstore.RoleGrantRecord(nil), read.snapshot.RoleGrants...)
	for i := range snapshot.RoleGrants {
		grant := &snapshot.RoleGrants[i]
		if grant.State != protocol.RoleGrantRevoked && grant.RevokedByEventID == "" {
			continue
		}
		if !read.revokeKnown[grant.GrantID] {
			grant.State = protocol.RoleGrantActive
			grant.Completeness = indexstore.CompletenessBoundedIncomplete
			grant.Reason = indexstore.ReasonIncompleteTeamEvidence
			continue
		}
		if read.revokedAt[grant.GrantID] > instant {
			grant.State = protocol.RoleGrantActive
		}
	}
	return snapshot
}

func visibility(decision teampolicy.PermissionDecision) notification.Visibility {
	return notification.Visibility{
		Readable: decision.Resolution == indexstore.AuthorizationAllowed,
		Complete: decision.Resolution != indexstore.AuthorizationUnresolved && decision.Completeness == indexstore.CompletenessComplete,
		Reason:   string(decision.Reason),
	}
}

func candidateTeams(snapshot indexstore.TeamPolicySnapshot, signer string) []string {
	set := map[string]struct{}{}
	for _, grant := range snapshot.RoleGrants {
		if grant.Key.Principal == signer || grant.DelegatedKey == signer {
			set[grant.Key.Team] = struct{}{}
		}
	}
	teams := make([]string, 0, len(set))
	for team := range set {
		teams = append(teams, team)
	}
	sort.Strings(teams)
	return teams
}

type revisionDecision struct {
	Resolution   indexstore.AuthorizationResolution `json:"resolution"`
	Completeness indexstore.Completeness            `json:"completeness"`
	Reason       indexstore.ReasonCode              `json:"reason,omitempty"`
	Root         string                             `json:"root,omitempty"`
	Team         string                             `json:"team,omitempty"`
}

type revisionMaterial struct {
	Schema          string           `json:"schema"`
	Repository      string           `json:"repository"`
	Generation      string           `json:"generation"`
	Principal       string           `json:"principal"`
	Team            string           `json:"team,omitempty"`
	AtSource        revisionDecision `json:"at_source"`
	Current         revisionDecision `json:"current"`
	GrantDigests    []string         `json:"grant_digests"`
	TeamDigests     []string         `json:"team_digests"`
	SecurityDigests []string         `json:"security_digests"`
}

func decisionRevision(read projectionRead, request notificationworker.ReadAuthorityRequest, atSource, current teampolicy.PermissionDecision) string {
	teams := map[string]struct{}{}
	grantIDs := relevantGrantIDs(read.snapshot, request.Principal, request.Team, teams)
	grantDigests := []string{}
	for _, grant := range read.snapshot.RoleGrants {
		if grantIDs[grant.GrantID] {
			grantDigests = append(grantDigests, grant.ProjectionDigest)
		}
	}
	teamDigests := []string{}
	for _, record := range read.snapshot.Teams {
		if _, ok := teams[record.Key.Coordinate]; ok {
			teamDigests = append(teamDigests, record.ProjectionDigest)
		}
	}
	securityDigests := []string{}
	for _, record := range read.snapshot.TeamSecurity {
		if _, ok := teams[record.Key.Team]; ok {
			securityDigests = append(securityDigests, record.ProjectionDigest)
		}
	}
	sort.Strings(grantDigests)
	sort.Strings(teamDigests)
	sort.Strings(securityDigests)
	body, _ := json.Marshal(revisionMaterial{
		Schema:     "manifest.notification-read-authority-revision.v1",
		Repository: request.Repository, Generation: read.generation, Principal: request.Principal, Team: request.Team,
		AtSource: revisionOf(atSource), Current: revisionOf(current),
		GrantDigests: grantDigests, TeamDigests: teamDigests, SecurityDigests: securityDigests,
	})
	return indexstore.DigestBytes(body)
}

func revisionOf(decision teampolicy.PermissionDecision) revisionDecision {
	return revisionDecision{
		Resolution: decision.Resolution, Completeness: decision.Completeness,
		Reason: decision.Reason, Root: decision.RootPrincipal, Team: decision.Team,
	}
}

func relevantGrantIDs(snapshot indexstore.TeamPolicySnapshot, principal, requestedTeam string, teams map[string]struct{}) map[string]bool {
	byID := make(map[string]indexstore.RoleGrantRecord, len(snapshot.RoleGrants))
	for _, grant := range snapshot.RoleGrants {
		byID[grant.GrantID] = grant
	}
	ids := map[string]bool{}
	for _, grant := range snapshot.RoleGrants {
		if grant.Key.Principal != principal || requestedTeam != "" && grant.Key.Team != requestedTeam {
			continue
		}
		teams[grant.Key.Team] = struct{}{}
		seen := map[string]bool{}
		for current := grant; ; {
			if seen[current.GrantID] {
				break
			}
			seen[current.GrantID], ids[current.GrantID] = true, true
			teams[current.Key.Team] = struct{}{}
			if current.ParentGrantID == "" {
				break
			}
			parent, ok := byID[current.ParentGrantID]
			if !ok {
				break
			}
			current = parent
		}
	}
	return ids
}

func missingProjectionRevision(repository, principal, team string) string {
	return indexstore.DigestBytes([]byte(strings.Join([]string{
		"manifest.notification-read-authority-revision.v1", repository, principal, team, "projection-unavailable",
	}, "\x00")))
}
