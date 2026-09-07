package teampolicy

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Clock is the resolver's injected time source. Expiry is never read from the
// machine clock directly so a test can pin it and a caller cannot drift it.
type Clock func() time.Time

// ResolverOptions bounds one resolver. Zero values take frozen protocol limits.
type ResolverOptions struct {
	Clock              Clock
	MaxClockSkew       time.Duration
	MaxDelegationDepth int
}

func (o ResolverOptions) now() time.Time {
	if o.Clock != nil {
		return o.Clock().UTC()
	}
	return time.Now().UTC()
}

// skew returns the configured tolerance, clamped to the frozen upper bound. A
// deployment may narrow this window; nothing may widen it.
func (o ResolverOptions) skew() time.Duration {
	limit := time.Duration(protocol.MaxSecurityClockSkewSeconds) * time.Second
	if o.MaxClockSkew <= 0 || o.MaxClockSkew > limit {
		return limit
	}
	return o.MaxClockSkew
}

func (o ResolverOptions) depth() int {
	if o.MaxDelegationDepth <= 0 || o.MaxDelegationDepth > protocol.MaxGrantDelegationDepth {
		return protocol.MaxGrantDelegationDepth
	}
	return o.MaxDelegationDepth
}

// AuthorityCheckKind names which of the two authorization questions a caller
// is asking. They are different questions, and answering one with the other's
// rules is what nostrig-sx5v was.
//
//	DispatchLive     -- "may this signer do this NOW?"  The command is a
//	                    request to act, so it must be fresh (inside the skew
//	                    window) and every grant in the chain must still be live
//	                    at the resolver's own clock. This is the replay defence:
//	                    an attacker who signs a mutation dated far in the future
//	                    or replays a stale one is refused here.
//
//	IngestHistorical -- "was this signer authorized AT THE INSTANT IT SIGNED?"
//	                    The event is a historical fact that already happened;
//	                    folding it is not acting on it. The wall clock is not
//	                    evidence about that instant and is deliberately not
//	                    consulted: freshness is bounded by the retained corpus
//	                    itself -- the signature over the event fixes its instant,
//	                    and the policy revision and grant chain it resolves
//	                    against are the retained ones, whose own issued/expiry
//	                    instants are compared to that instant. A reader that only
//	                    started today must reach the same answer the origin
//	                    workspace reached when the event was live, or a
//	                    repository's history cannot be reproduced at all.
//
// There is deliberately no zero value that means either one. A request that
// names no kind is unresolved, so no caller can inherit a hidden default.
//
// One consequence is worth naming rather than discovering. `CommandAt` is the
// signer's own `created_at`, which the signer chooses freely, so an ingest
// check no longer refuses an event dated in the far future. That is correct
// here and cannot be fixed here: refusing a future-dated event requires the
// wall clock, and a fold that reads the wall clock is the defect this type
// exists to remove -- two readers would disagree about the same corpus. It is
// also not a hole this check ever closed properly, since it never saw the
// owner-signed or writer-policy families at all. A future-dating bound belongs
// at the indexer's event-admission layer, which decides whether to RETAIN an
// event and may legitimately use a clock to do it, applied uniformly to every
// family. The write path already works this way: see the comment on the skew
// check in taskfabric.TriageMutationPreparer.PrepareTriageDecision -- "the only
// place a clock comparison is meaningful; the index must keep accepting
// historical events forever".
type AuthorityCheckKind string

const (
	// AuthorityCheckUnspecified is the zero value and is never a valid question.
	AuthorityCheckUnspecified AuthorityCheckKind = ""
	// AuthorityCheckDispatchLive evaluates a fresh command against the clock.
	AuthorityCheckDispatchLive AuthorityCheckKind = "dispatch_live"
	// AuthorityCheckIngestHistorical evaluates a signed historical event at its
	// own instant.
	AuthorityCheckIngestHistorical AuthorityCheckKind = "ingest_historical"
)

// Valid reports whether the kind names one of the two questions.
func (k AuthorityCheckKind) Valid() bool {
	return k == AuthorityCheckDispatchLive || k == AuthorityCheckIngestHistorical
}

// PermissionRequest is one authorization question about a signed command.
type PermissionRequest struct {
	Repository string `json:"repository"`
	Signer     string `json:"signer"`
	CommandAt  int64  `json:"command_at"`
	// Check names which question is being asked. It has no default: see
	// AuthorityCheckKind.
	Check            AuthorityCheckKind `json:"check"`
	Team             string             `json:"team,omitempty"`
	Project          string             `json:"project,omitempty"`
	Task             string             `json:"task,omitempty"`
	Method           string             `json:"method,omitempty"`
	WorkerIdentity   string             `json:"worker_identity,omitempty"`
	ReviewerIdentity string             `json:"reviewer_identity,omitempty"`
	// GrantReference optionally pins the grant a delegated signer claims. When
	// set, the resolved chain must contain exactly that grant.
	GrantReference string `json:"grant,omitempty"`
}

// PermissionDecision is the fail-closed outcome of one resolution.
type PermissionDecision struct {
	Resolution       indexstore.AuthorizationResolution `json:"resolution"`
	RootPrincipal    string                             `json:"root_principal,omitempty"`
	Team             string                             `json:"team,omitempty"`
	GrantID          string                             `json:"grant_id,omitempty"`
	EffectiveRoles   []protocol.GrantRole               `json:"effective_roles,omitempty"`
	RepositoryScopes []string                           `json:"repository_scopes,omitempty"`
	ProjectScopes    []string                           `json:"project_scopes,omitempty"`
	TaskScopes       []string                           `json:"task_scopes,omitempty"`
	MethodScopes     []string                           `json:"method_scopes,omitempty"`
	// AppInstallation is set exactly when the resolved leaf grant is an app
	// installation. The coordinator narrows the request further against the
	// app's registration and scope profile; this decision alone never admits a
	// method the profile does not enumerate.
	AppInstallation *protocol.GrantAppInstallationV1 `json:"app_installation,omitempty"`
	// WorkerIdentity and ReviewerIdentity are the identities the chain binds
	// this signer to. A consumer must refuse a request asserting any other.
	WorkerIdentity   string                  `json:"worker_identity,omitempty"`
	ReviewerIdentity string                  `json:"reviewer_identity,omitempty"`
	ChainEventIDs    []string                `json:"chain_event_ids,omitempty"`
	PolicyRevision   string                  `json:"policy_revision,omitempty"`
	Generation       string                  `json:"generation,omitempty"`
	Completeness     indexstore.Completeness `json:"completeness"`
	Reason           indexstore.ReasonCode   `json:"reason,omitempty"`
	Detail           string                  `json:"detail,omitempty"`
}

// EvidenceStatus reports whether a repository has usable signed grant state at
// all. It is the input to the legacy-versus-signed operating-mode decision;
// "configured but incomplete" is deliberately distinguishable from "absent".
type EvidenceStatus struct {
	Repository    string                `json:"repository"`
	Generation    string                `json:"generation,omitempty"`
	Configured    bool                  `json:"configured"`
	Complete      bool                  `json:"complete"`
	Organizations int                   `json:"organizations"`
	Teams         int                   `json:"teams"`
	Grants        int                   `json:"grants"`
	Reason        indexstore.ReasonCode `json:"reason,omitempty"`
	Detail        string                `json:"detail,omitempty"`
}

// EffectivePermissionResolver answers permission questions from the active
// projection generation of one index store.
type EffectivePermissionResolver struct {
	store   indexstore.Store
	options ResolverOptions
}

// NewEffectivePermissionResolver constructs a resolver over an index store.
func NewEffectivePermissionResolver(store indexstore.Store, options ResolverOptions) (*EffectivePermissionResolver, error) {
	if store == nil {
		return nil, fmt.Errorf("index store is required")
	}
	return &EffectivePermissionResolver{store: store, options: options}, nil
}

// EvidenceStatus reads whether signed team-policy state exists and is complete.
func (r *EffectivePermissionResolver) EvidenceStatus(ctx context.Context, repository string) (EvidenceStatus, error) {
	status := EvidenceStatus{Repository: repository}
	err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !ok {
			// A repository with no projection generation has answered nothing
			// yet. Saying so explicitly keeps it distinguishable from a
			// repository that has been indexed and holds no team policy.
			status.Reason, status.Detail = indexstore.ReasonProjectionUnavailable, "repository has no active projection generation"
			return nil
		}
		status.Generation = generation
		snapshot, err := tx.TeamPolicySnapshot(ctx, repository, generation, indexstore.PermissionEvidenceQuery{})
		if err != nil {
			return err
		}
		status.Organizations = len(snapshot.Organizations)
		status.Teams = len(snapshot.Teams)
		status.Grants = len(snapshot.RoleGrants)
		status.Configured = status.Organizations != 0 || status.Teams != 0 || status.Grants != 0
		status.Complete = true
		for _, record := range snapshot.TeamSecurity {
			if record.Completeness != indexstore.CompletenessComplete {
				status.Complete, status.Reason, status.Detail = false, record.Reason, "team security evidence is incomplete"
			}
		}
		for _, record := range snapshot.Teams {
			if record.Completeness != indexstore.CompletenessComplete {
				status.Complete, status.Reason, status.Detail = false, record.Reason, "team hierarchy evidence is incomplete"
			}
		}
		if !status.Configured {
			status.Complete = false
			status.Reason, status.Detail = indexstore.ReasonTeamPolicyAbsent, "no signed team policy has been observed"
		}
		return nil
	})
	return status, err
}

// Resolve answers one permission request from a single transaction snapshot, so
// a decision can never combine a new grant with a stale revocation.
func (r *EffectivePermissionResolver) Resolve(ctx context.Context, request PermissionRequest) (PermissionDecision, error) {
	var snapshot indexstore.TeamPolicySnapshot
	var generation string
	var found bool
	err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		generation, found, err = tx.ActiveGeneration(ctx, request.Repository)
		if err != nil || !found {
			return err
		}
		snapshot, err = tx.TeamPolicySnapshot(ctx, request.Repository, generation, indexstore.PermissionEvidenceQuery{Team: request.Team, Signer: request.Signer})
		return err
	})
	if err != nil {
		return unresolved(indexstore.ReasonProjectionUnavailable, err.Error()), err
	}
	if !found {
		return unresolved(indexstore.ReasonProjectionUnavailable, "repository has no active projection generation"), nil
	}
	decision := r.decide(snapshot, request)
	decision.Generation = generation
	return decision, nil
}

// ResolveSnapshot is the pure decision over an already-read snapshot. It exists
// so the same rules can be exercised without a store.
func (r *EffectivePermissionResolver) ResolveSnapshot(snapshot indexstore.TeamPolicySnapshot, request PermissionRequest) PermissionDecision {
	return r.decide(snapshot, request)
}

func (r *EffectivePermissionResolver) decide(snapshot indexstore.TeamPolicySnapshot, request PermissionRequest) PermissionDecision {
	if request.Signer == "" || request.Repository == "" {
		return unresolved(indexstore.ReasonCoordinateMismatch, "permission requests require a repository and a signer")
	}
	if !request.Check.Valid() {
		// Fail closed on the question itself. A caller that did not say whether
		// it is dispatching a live command or folding a historical event has not
		// asked an answerable question, and guessing either way is how one of
		// the two guarantees gets silently dropped.
		return unresolved(indexstore.ReasonAuthorityCheckUnspecified,
			"permission requests must name an authority check kind")
	}
	now := r.options.now().Unix()
	skew := int64(r.options.skew() / time.Second)
	if request.CommandAt <= 0 {
		return unresolved(indexstore.ReasonClockSkew, "command instant is required")
	}
	// The skew window is the live-dispatch replay defence and is applied in full
	// there. It is not applied to a historical ingest, where the wall clock says
	// nothing about whether a signed event was authorized when it was signed --
	// applying it there refuses every event older than the window and makes a
	// repository's history unreadable to any reader that was not already running.
	if request.Check == AuthorityCheckDispatchLive &&
		(request.CommandAt > now+skew || request.CommandAt < now-skew) {
		return PermissionDecision{
			Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
			Reason: indexstore.ReasonClockSkew,
			Detail: fmt.Sprintf("command instant is outside the %d second skew window", skew),
		}
	}

	if len(snapshot.Organizations) == 0 && len(snapshot.Teams) == 0 && len(snapshot.RoleGrants) == 0 {
		// Complete absence of signed state is a denial, not an unresolved
		// result: there is nothing missing to wait for.
		return PermissionDecision{
			Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
			Reason: indexstore.ReasonTeamPolicyAbsent, Detail: "no signed team policy grants this repository",
		}
	}

	grantsByID := make(map[string]indexstore.RoleGrantRecord, len(snapshot.RoleGrants))
	securityByTeam := make(map[string]indexstore.TeamSecurityRecord, len(snapshot.TeamSecurity))
	teamsByCoordinate := make(map[string]indexstore.TeamRecord, len(snapshot.Teams))
	for _, record := range snapshot.RoleGrants {
		grantsByID[record.GrantID] = record
	}
	for _, record := range snapshot.TeamSecurity {
		securityByTeam[record.Key.Team] = record
	}
	for _, record := range snapshot.Teams {
		teamsByCoordinate[record.Key.Coordinate] = record
	}
	hierarchy := NewHierarchyView(snapshot)

	candidates := make([]indexstore.RoleGrantRecord, 0, 4)
	for _, record := range snapshot.RoleGrants {
		if request.Team != "" && record.Key.Team != request.Team {
			continue
		}
		if record.Key.Principal == request.Signer || record.DelegatedKey == request.Signer {
			candidates = append(candidates, record)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Key.Team != candidates[j].Key.Team {
			return candidates[i].Key.Team < candidates[j].Key.Team
		}
		return candidates[i].Key.Principal < candidates[j].Key.Principal
	})
	if len(candidates) == 0 {
		return PermissionDecision{
			Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
			Reason: indexstore.ReasonGrantAbsent, Detail: "signer holds no grant in this repository",
		}
	}

	var lastFailure PermissionDecision
	lastFailure.Resolution = indexstore.AuthorizationDenied
	lastFailure.Completeness = indexstore.CompletenessComplete
	lastFailure.Reason = indexstore.ReasonGrantAbsent
	lastFailure.Detail = "no grant chain satisfies the request"
	for _, candidate := range candidates {
		decision := r.evaluate(candidate, request, grantsByID, securityByTeam, teamsByCoordinate, hierarchy, now)
		if decision.Resolution == indexstore.AuthorizationAllowed {
			return decision
		}
		// Unresolved outranks denied: incomplete evidence must never be
		// reported as a decided "no".
		if decision.Resolution == indexstore.AuthorizationUnresolved || lastFailure.Resolution != indexstore.AuthorizationUnresolved {
			lastFailure = decision
		}
	}
	return lastFailure
}

func (r *EffectivePermissionResolver) evaluate(
	leaf indexstore.RoleGrantRecord,
	request PermissionRequest,
	grantsByID map[string]indexstore.RoleGrantRecord,
	securityByTeam map[string]indexstore.TeamSecurityRecord,
	teamsByCoordinate map[string]indexstore.TeamRecord,
	hierarchy HierarchyView,
	now int64,
) PermissionDecision {
	team := leaf.Key.Team
	security, ok := securityByTeam[team]
	if !ok {
		return unresolved(indexstore.ReasonIncompleteTeamEvidence, "team security projection is missing")
	}
	if security.Completeness != indexstore.CompletenessComplete {
		return unresolvedWith(security.Reason, indexstore.ReasonIncompleteTeamEvidence, "team security evidence is incomplete")
	}
	if len(security.EpochForkHeads) > 1 {
		return unresolved(indexstore.ReasonEpochFork, "team key epoch is forked")
	}
	teamRecord, ok := teamsByCoordinate[team]
	if !ok {
		return unresolved(indexstore.ReasonTeamHierarchyUnresolved, "team entity is not projected")
	}
	if teamRecord.Completeness != indexstore.CompletenessComplete {
		return unresolvedWith(teamRecord.Reason, indexstore.ReasonTeamHierarchyUnresolved, "team entity evidence is incomplete")
	}
	if teamRecord.Team.Visibility == protocol.VisibilityPrivate && security.RotationRequired {
		// The signed membership changed and no rotation has committed the new
		// epoch yet, so the private team's authorization state is not settled.
		return unresolved(indexstore.ReasonRotationRequired, "private team membership changed without a committed rotation")
	}
	if result := hierarchy.Resolve(team); result.Reason != "" {
		if result.Reason == indexstore.ReasonTeamHierarchyCycle || result.Reason == indexstore.ReasonTeamHierarchyDepth {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: result.Reason, Detail: result.Detail,
			}
		}
		return unresolved(result.Reason, result.Detail)
	}

	chain := []indexstore.RoleGrantRecord{}
	seen := map[string]bool{}
	current := leaf
	for {
		if seen[current.GrantID] {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: indexstore.ReasonDelegationCycle, Detail: "grant chain repeats a grant id",
			}
		}
		seen[current.GrantID] = true
		chain = append(chain, current)
		if len(chain) > r.options.depth() {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: indexstore.ReasonDelegationDepth, Detail: "grant chain exceeds the delegation depth limit",
			}
		}
		if current.ParentGrantID == "" {
			break
		}
		parent, ok := grantsByID[current.ParentGrantID]
		if !ok {
			return unresolved(indexstore.ReasonMissingGrantParent, "a parent grant in the chain is not projected")
		}
		current = parent
	}

	// Every hop must be live at the signed command instant: a chain that was not
	// yet live when the command was signed never authorized anything, and one
	// that had already expired by then never authorized this.
	//
	// A live dispatch additionally requires the chain to still be live at the
	// resolver's own clock, because it is about to act. A historical ingest does
	// not: whether a grant has lapsed since is not evidence about the instant the
	// event was signed, and consulting it would make the same signed history fold
	// differently depending on the day a reader syncs -- which is the opposite of
	// the byte-identical replay the projection is built on.
	liveNow := request.Check == AuthorityCheckDispatchLive
	for _, hop := range chain {
		if hop.State == protocol.RoleGrantRevoked {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: indexstore.ReasonGrantRevoked, Detail: "a grant in the chain is revoked",
			}
		}
		if hop.Completeness != indexstore.CompletenessComplete {
			return unresolvedWith(hop.Reason, indexstore.ReasonIncompleteTeamEvidence, "a grant in the chain is incomplete")
		}
		if hop.ExpiresAt != nil && (*hop.ExpiresAt <= request.CommandAt || (liveNow && *hop.ExpiresAt <= now)) {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: indexstore.ReasonGrantExpired, Detail: "a grant in the chain is expired",
			}
		}
		if hop.IssuedAt > request.CommandAt {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: indexstore.ReasonGrantAbsent, Detail: "a grant in the chain was issued after the command",
			}
		}
	}

	// A delegated device key authorizes only while its own grant certifies it.
	if leaf.Key.Principal != request.Signer {
		if leaf.DelegatedKey != request.Signer || leaf.ExpiresAt == nil ||
			*leaf.ExpiresAt <= request.CommandAt || (liveNow && *leaf.ExpiresAt <= now) {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: indexstore.ReasonGrantExpired, Detail: "delegated device key is not certified at the command instant",
			}
		}
	}
	if request.GrantReference != "" {
		pinned := false
		for _, hop := range chain {
			if hop.GrantID == request.GrantReference || hop.IssuedByEventID == request.GrantReference {
				pinned = true
				break
			}
		}
		if !pinned {
			return PermissionDecision{
				Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
				Team: team, Reason: indexstore.ReasonGrantAbsent, Detail: "pinned grant reference is not part of the resolved chain",
			}
		}
	}

	// Intersecting at every hop is what makes the chain narrowing-only: a child
	// can never contribute capability its ancestors did not already hold.
	roles := leaf.Roles
	repositories := leaf.RepositoryScopes
	projects := leaf.ProjectScopes
	tasks := leaf.TaskScopes
	methods := leaf.MethodScopes
	worker, reviewer := leaf.WorkerIdentity, leaf.ReviewerIdentity
	for _, hop := range chain[1:] {
		roles = intersectRoles(roles, hop.Roles)
		repositories = intersectStrings(repositories, hop.RepositoryScopes)
		projects = intersectOptional(projects, hop.ProjectScopes)
		tasks = intersectOptional(tasks, hop.TaskScopes)
		methods = intersectOptional(methods, hop.MethodScopes)
		if hop.WorkerIdentity != "" {
			if worker != "" && worker != hop.WorkerIdentity {
				return denyScope(team, "worker identity is not consistent across the chain")
			}
			worker = hop.WorkerIdentity
		}
		if hop.ReviewerIdentity != "" {
			if reviewer != "" && reviewer != hop.ReviewerIdentity {
				return denyScope(team, "reviewer identity is not consistent across the chain")
			}
			reviewer = hop.ReviewerIdentity
		}
	}
	if len(roles) == 0 {
		return denyScope(team, "no role survives the delegation chain")
	}
	if !containsString(repositories, request.Repository) {
		return denyScope(team, "repository is outside the effective grant scope")
	}
	if request.Project != "" && len(projects) != 0 && !containsString(projects, request.Project) {
		return denyScope(team, "project is outside the effective grant scope")
	}
	if request.Task != "" && len(tasks) != 0 && !containsString(tasks, request.Task) {
		return denyScope(team, "task is outside the effective grant scope")
	}
	if containsRole(roles, protocol.GrantRoleTeamGuest) && request.Task != "" && !containsString(tasks, request.Task) {
		return denyScope(team, "guest task is outside explicit task scopes")
	}
	if containsRole(roles, protocol.GrantRoleTeamGuest) && request.Project != "" && !containsString(projects, request.Project) {
		return denyScope(team, "guest project is outside explicit project scopes")
	}
	if request.Method != "" && len(methods) != 0 && !containsString(methods, request.Method) {
		return denyScope(team, "method is outside the effective grant scope")
	}
	if request.WorkerIdentity != "" && worker != "" && request.WorkerIdentity != worker {
		return denyScope(team, "worker identity is outside the effective grant scope")
	}
	if request.ReviewerIdentity != "" && reviewer != "" && request.ReviewerIdentity != reviewer {
		return denyScope(team, "reviewer identity is outside the effective grant scope")
	}

	chainIDs := make([]string, 0, len(chain))
	for _, hop := range chain {
		chainIDs = append(chainIDs, hop.GrantID)
	}
	root := chain[len(chain)-1]
	return PermissionDecision{
		Resolution: indexstore.AuthorizationAllowed, Completeness: indexstore.CompletenessComplete,
		RootPrincipal: root.Key.Principal, Team: team, GrantID: leaf.GrantID,
		EffectiveRoles: roles, RepositoryScopes: repositories, ProjectScopes: projects, TaskScopes: tasks, MethodScopes: methods,
		// An installation is never delegated, so the leaf is the only hop that
		// can carry one and there is nothing to intersect.
		AppInstallation: leaf.App,
		WorkerIdentity:  worker, ReviewerIdentity: reviewer,
		ChainEventIDs: chainIDs, PolicyRevision: leaf.PolicyEventID,
	}
}

func denyScope(team, detail string) PermissionDecision {
	return PermissionDecision{
		Resolution: indexstore.AuthorizationDenied, Completeness: indexstore.CompletenessComplete,
		Team: team, Reason: indexstore.ReasonScopeEscalation, Detail: detail,
	}
}

func unresolved(reason indexstore.ReasonCode, detail string) PermissionDecision {
	return PermissionDecision{
		Resolution: indexstore.AuthorizationUnresolved, Completeness: indexstore.CompletenessBoundedIncomplete,
		Reason: reason, Detail: detail,
	}
}

func unresolvedWith(preferred, fallback indexstore.ReasonCode, detail string) PermissionDecision {
	if preferred == "" {
		preferred = fallback
	}
	return unresolved(preferred, detail)
}

func intersectRoles(left, right []protocol.GrantRole) []protocol.GrantRole {
	allowed := make(map[protocol.GrantRole]struct{}, len(right))
	for _, role := range right {
		allowed[role] = struct{}{}
	}
	out := make([]protocol.GrantRole, 0, len(left))
	for _, role := range left {
		if _, ok := allowed[role]; ok {
			out = append(out, role)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func intersectStrings(left, right []string) []string {
	allowed := make(map[string]struct{}, len(right))
	for _, value := range right {
		allowed[value] = struct{}{}
	}
	out := make([]string, 0, len(left))
	for _, value := range left {
		if _, ok := allowed[value]; ok {
			out = append(out, value)
		}
	}
	return indexstore.SortedUniqueStrings(out)
}

// intersectOptional treats an empty set as "unrestricted", so intersecting an
// unrestricted parent with a restricted child yields the child's restriction.
func intersectOptional(left, right []string) []string {
	if len(left) == 0 {
		return indexstore.SortedUniqueStrings(right)
	}
	if len(right) == 0 {
		return indexstore.SortedUniqueStrings(left)
	}
	return intersectStrings(left, right)
}

func containsRole(values []protocol.GrantRole, needle protocol.GrantRole) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}
