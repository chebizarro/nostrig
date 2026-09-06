// Package teampolicy folds a team's append-only security operations into a
// deterministic grant projection and resolves effective permission from it.
//
// Nothing here decides who may sign an event: signature and policy authority
// are proven upstream by the indexer and the coordination authorizer. This
// package answers a different question — given the operations that were
// authorized, what capability does a signer actually hold, and is the evidence
// complete enough to say so.
package teampolicy

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SecurityInput is one already authorized security operation.
type SecurityInput struct {
	EventID       string
	Signer        string
	CreatedAt     int64
	Parents       []string
	Policy        string
	PolicyEventID string
	Payload       protocol.SecurityOperationPayload
}

// ReducerConfig bounds a fold. Zero values take the frozen protocol limits.
type ReducerConfig struct {
	MaxDelegationDepth int
}

func (c ReducerConfig) delegationDepth() int {
	if c.MaxDelegationDepth <= 0 {
		return protocol.MaxGrantDelegationDepth
	}
	return c.MaxDelegationDepth
}

// Grant is one principal's reduced grant state.
type Grant struct {
	GrantID          string
	ParentGrantID    string
	Principal        string
	State            protocol.RoleGrantState
	Roles            []protocol.GrantRole
	RepositoryScopes []string
	ProjectScopes    []string
	TaskScopes       []string
	MethodScopes     []string
	WorkerIdentity   string
	ReviewerIdentity string
	DelegatedKey     string
	ExpiresAt        *int64
	Depth            int
	IssuedAt         int64
	IssuedByEventID  string
	RevokedByEventID string
	// SupersededByGrantID names the later grant that replaced this one for the
	// same principal. A principal holds at most one live grant per team, so a
	// new grant retires the old one rather than accumulating capability.
	SupersededByGrantID string
	Policy              string
	PolicyEventID       string
	// App is set exactly when this grant is an app installation. It is carried
	// through the fold unchanged: an installation is narrowed by nothing and
	// delegated by nothing, so there is no chain rule to apply to it.
	App *protocol.GrantAppInstallationV1
}

// Active reports whether the grant is unrevoked and unexpired at instant.
func (g Grant) Active(at int64) bool {
	if g.State != protocol.RoleGrantActive {
		return false
	}
	return g.ExpiresAt == nil || *g.ExpiresAt > at
}

// RejectedNode records one operation the fold refused and why. A refusal is
// evidence, not silence: it is projected so an operator can see that a signed
// event exists and did not take effect.
type RejectedNode struct {
	EventID string
	Reason  indexstore.ReasonCode
	Detail  string
}

// Projection is the complete deterministic result of one fold.
type Projection struct {
	Team     string
	Frontier []string
	Applied  []string
	Pending  []string
	Rejected []RejectedNode
	// Grants is every grant the fold observed, keyed by grant id, including
	// retired ones. Chain walking needs the history.
	Grants []Grant
	// Effective is the one live-or-latest grant per principal. It is what a
	// projection stores, because a projection is keyed by principal.
	Effective            []Grant
	Epoch                uint64
	EpochRotationEventID string
	EpochForkHeads       []string
	EpochRecipientDigest string
	EpochRecipientCount  uint32
	PendingRecipients    []string
	RotationRequired     bool
	Complete             bool
	Reason               indexstore.ReasonCode
}

// Reducer owns one logical team's security DAG during ingest or rebuild.
type Reducer struct {
	team   string
	config ReducerConfig
	inputs map[string]SecurityInput
}

// NewReducer constructs a reducer for one team coordinate.
func NewReducer(team string, config ReducerConfig) *Reducer {
	return &Reducer{team: team, config: config, inputs: map[string]SecurityInput{}}
}

// ApplyResult reports whether an input joined the fold's input set.
type ApplyResult struct {
	Accepted bool
	Reason   indexstore.ReasonCode
}

// Apply adds one input. Every input is retained, including one the fold will
// refuse: a refusal is evidence an operator must be able to see, and dropping
// it here would make the same event vanish instead of being recorded as
// rejected. The returned result is the classification Reduce will reach.
func (r *Reducer) Apply(input SecurityInput) ApplyResult {
	r.inputs[input.EventID] = input
	if input.Payload == nil || input.Payload.TeamCoordinate() != r.team {
		return ApplyResult{Reason: indexstore.ReasonCoordinateMismatch}
	}
	if input.Payload.SecurityOperation() == protocol.OpSecurityKeyDistribute {
		// A key distribution is an inner rumor. Observing one as an indexed
		// event means it was published, which is a contract violation.
		return ApplyResult{Reason: indexstore.ReasonPrivateDeliveryOnly}
	}
	return ApplyResult{Accepted: true}
}

// Snapshot folds every applied input into a deterministic projection.
func (r *Reducer) Snapshot() Projection {
	inputs := make([]SecurityInput, 0, len(r.inputs))
	for _, input := range r.inputs {
		inputs = append(inputs, input)
	}
	return Reduce(r.team, inputs, r.config)
}

type foldState struct {
	team            string
	config          ReducerConfig
	nodes           map[string]SecurityInput
	applied         map[string]bool
	appliedOrder    []string
	grantsByID      map[string]*Grant
	grantOrder      []string
	delegates       map[string]protocol.SecurityDelegateOperationV1
	delegateSigner  map[string]string
	delegateAt      map[string]int64
	rotations       map[string]protocol.TeamKeyRotationV1
	rotationEpoch   map[string]uint64
	superseded      map[string]bool
	rejected        []RejectedNode
	epochRecipients []string
}

// Reduce is the pure fold. Ready operations are applied one at a time, always
// taking the smallest (created_at, event_id) among those whose causal parents
// are already applied, so any permutation of the same input set produces the
// same projection.
func Reduce(team string, inputs []SecurityInput, config ReducerConfig) Projection {
	state := &foldState{
		team: team, config: config,
		nodes: map[string]SecurityInput{}, applied: map[string]bool{},
		grantsByID: map[string]*Grant{}, delegates: map[string]protocol.SecurityDelegateOperationV1{},
		delegateSigner: map[string]string{}, delegateAt: map[string]int64{},
		rotations: map[string]protocol.TeamKeyRotationV1{}, rotationEpoch: map[string]uint64{},
		superseded: map[string]bool{},
	}
	for _, input := range inputs {
		if input.Payload == nil || input.Payload.TeamCoordinate() != team {
			state.reject(input.EventID, indexstore.ReasonCoordinateMismatch, "operation does not belong to this team")
			continue
		}
		if input.Payload.SecurityOperation() == protocol.OpSecurityKeyDistribute {
			state.reject(input.EventID, indexstore.ReasonPrivateDeliveryOnly, "key distribution must not be published")
			continue
		}
		state.nodes[input.EventID] = input
	}

	for {
		next, ok := state.nextReady()
		if !ok {
			break
		}
		state.applyNode(state.nodes[next])
		state.applied[next] = true
		state.appliedOrder = append(state.appliedOrder, next)
	}

	projection := Projection{Team: team, Complete: true}
	projection.Applied = indexstore.SortedUniqueStrings(state.appliedOrder)
	for id := range state.nodes {
		if !state.applied[id] {
			projection.Pending = append(projection.Pending, id)
		}
	}
	projection.Pending = indexstore.SortedUniqueStrings(projection.Pending)
	projection.Rejected = state.sortedRejections()
	projection.Frontier = state.frontier()
	for _, id := range state.grantOrder {
		projection.Grants = append(projection.Grants, *state.grantsByID[id])
	}
	projection.Effective = state.effectiveGrants()

	heads := state.rotationHeads()
	projection.EpochForkHeads = heads
	switch len(heads) {
	case 0:
		projection.Epoch = 0
	case 1:
		projection.Epoch = state.rotationEpoch[heads[0]]
		projection.EpochRotationEventID = heads[0]
		rotation := state.rotations[heads[0]]
		projection.EpochRecipientDigest = rotation.RecipientDigest
		projection.EpochRecipientCount = rotation.RecipientCount
		projection.EpochForkHeads = nil
	default:
		projection.Complete = false
		projection.Reason = indexstore.ReasonEpochFork
	}

	projection.PendingRecipients = state.recipients(state.latestInstant())
	if len(heads) == 1 && !equalStrings(projection.PendingRecipients, state.epochRecipients) {
		projection.RotationRequired = true
	}
	if len(projection.Pending) != 0 {
		projection.Complete = false
		if projection.Reason == "" {
			projection.Reason = indexstore.ReasonMissingGrantParent
		}
	}
	return projection
}

func (s *foldState) nextReady() (string, bool) {
	best := ""
	var bestInput SecurityInput
	for id, input := range s.nodes {
		if s.applied[id] {
			continue
		}
		ready := true
		for _, parent := range input.Parents {
			if !s.applied[parent] {
				ready = false
				break
			}
		}
		if !ready {
			continue
		}
		if best == "" || input.CreatedAt < bestInput.CreatedAt ||
			(input.CreatedAt == bestInput.CreatedAt && id < best) {
			best, bestInput = id, input
		}
	}
	return best, best != ""
}

func (s *foldState) applyNode(input SecurityInput) {
	switch payload := input.Payload.(type) {
	case protocol.SecurityGrantOperationV1:
		s.applyGrant(input, payload)
	case protocol.SecurityRevokeOperationV1:
		s.applyRevoke(input, payload)
	case protocol.SecurityDelegateOperationV1:
		s.applyDelegate(input, payload)
	case protocol.TeamKeyRotationV1:
		s.applyRotation(input, payload)
	default:
		s.reject(input.EventID, indexstore.ReasonMalformedProtocol, "unsupported security payload")
	}
}

func (s *foldState) applyGrant(input SecurityInput, payload protocol.SecurityGrantOperationV1) {
	grant := Grant{
		GrantID: input.EventID, ParentGrantID: payload.ParentGrantID, Principal: payload.Principal,
		State: protocol.RoleGrantActive, Roles: payload.Roles,
		RepositoryScopes: payload.RepositoryScopes, ProjectScopes: payload.ProjectScopes,
		TaskScopes: payload.TaskScopes, MethodScopes: payload.MethodScopes, WorkerIdentity: payload.WorkerIdentity,
		ReviewerIdentity: payload.ReviewerIdentity, DelegatedKey: payload.DelegatedKey,
		ExpiresAt: payload.ExpiresAt, Depth: 1, IssuedAt: input.CreatedAt,
		IssuedByEventID: input.EventID, Policy: input.Policy, PolicyEventID: input.PolicyEventID,
		App: payload.App,
	}
	if payload.ParentGrantID != "" {
		parent, ok := s.grantsByID[payload.ParentGrantID]
		if !ok {
			s.reject(input.EventID, indexstore.ReasonMissingGrantParent, "parent grant is not applied")
			return
		}
		if !parent.Active(input.CreatedAt) {
			reason := indexstore.ReasonGrantRevoked
			if parent.State == protocol.RoleGrantActive {
				reason = indexstore.ReasonGrantExpired
			}
			s.reject(input.EventID, reason, "parent grant is not active at issuance")
			return
		}
		if parent.Depth+1 > s.config.delegationDepth() {
			s.reject(input.EventID, indexstore.ReasonDelegationDepth, "delegation chain is too deep")
			return
		}
		delegate, ok := s.delegates[payload.DelegateEventID]
		if !ok {
			s.reject(input.EventID, indexstore.ReasonMissingGrantParent, "delegate proposal is not applied")
			return
		}
		if delegate.ParentGrantID != payload.ParentGrantID || delegate.Principal != payload.Principal {
			s.reject(input.EventID, indexstore.ReasonScopeEscalation, "committed grant does not match its delegate proposal")
			return
		}
		if !s.certifies(parent, s.delegateSigner[payload.DelegateEventID], s.delegateAt[payload.DelegateEventID]) {
			s.reject(input.EventID, indexstore.ReasonScopeEscalation, "delegate proposal signer is not certified by the parent grant")
			return
		}
		proposal := grantFromDelegate(delegate)
		if !narrows(grant, proposal) || !narrows(proposal, *parent) {
			s.reject(input.EventID, indexstore.ReasonScopeEscalation, "delegated scope is not a subset of its proposal or parent")
			return
		}
		if grant.ExpiresAt == nil && parent.ExpiresAt != nil {
			s.reject(input.EventID, indexstore.ReasonScopeEscalation, "delegated grant outlives its parent")
			return
		}
		if grant.ExpiresAt != nil && parent.ExpiresAt != nil && *grant.ExpiresAt > *parent.ExpiresAt {
			s.reject(input.EventID, indexstore.ReasonScopeEscalation, "delegated grant outlives its parent")
			return
		}
		grant.Depth = parent.Depth + 1
	}
	s.supersedePrincipal(grant.Principal, grant.GrantID)
	s.putGrant(grant)
}

// supersedePrincipal retires a principal's previous grant when a new one is
// issued. Without it, one principal could hold two live grants and a projection
// keyed by principal would have to choose between them arbitrarily.
func (s *foldState) supersedePrincipal(principal, replacementGrantID string) {
	for _, id := range s.grantOrder {
		grant := s.grantsByID[id]
		if grant.Principal != principal || grant.State == protocol.RoleGrantRevoked {
			continue
		}
		grant.State = protocol.RoleGrantRevoked
		grant.SupersededByGrantID = replacementGrantID
		grant.RevokedByEventID = replacementGrantID
		s.revokeDescendants(grant.GrantID, replacementGrantID)
	}
}

// effectiveGrants selects one grant per principal: the live one when there is
// one, otherwise the most recently issued retired one, so a caller always sees
// why a principal has no capability rather than seeing nothing at all.
func (s *foldState) effectiveGrants() []Grant {
	chosen := map[string]*Grant{}
	for _, id := range s.grantOrder {
		grant := s.grantsByID[id]
		current, ok := chosen[grant.Principal]
		if !ok {
			chosen[grant.Principal] = grant
			continue
		}
		if grantOutranks(*grant, *current) {
			chosen[grant.Principal] = grant
		}
	}
	principals := make([]string, 0, len(chosen))
	for principal := range chosen {
		principals = append(principals, principal)
	}
	sort.Strings(principals)
	out := make([]Grant, 0, len(principals))
	for _, principal := range principals {
		out = append(out, *chosen[principal])
	}
	return out
}

func grantOutranks(candidate, current Grant) bool {
	candidateActive := candidate.State == protocol.RoleGrantActive
	currentActive := current.State == protocol.RoleGrantActive
	if candidateActive != currentActive {
		return candidateActive
	}
	if candidate.IssuedAt != current.IssuedAt {
		return candidate.IssuedAt > current.IssuedAt
	}
	return candidate.GrantID > current.GrantID
}

func (s *foldState) applyRevoke(input SecurityInput, payload protocol.SecurityRevokeOperationV1) {
	grant, ok := s.grantsByID[payload.GrantID]
	if !ok {
		s.reject(input.EventID, indexstore.ReasonGrantAbsent, "revoked grant is not applied")
		return
	}
	if grant.State == protocol.RoleGrantRevoked {
		// Revocation is terminal and idempotent: a second revoke changes
		// nothing, and the first revoker stays the recorded cause.
		return
	}
	grant.State = protocol.RoleGrantRevoked
	grant.RevokedByEventID = input.EventID
	// Every grant delegated from this one loses its chain at the same instant.
	s.revokeDescendants(grant.GrantID, input.EventID)
}

func (s *foldState) revokeDescendants(parentGrantID, revokeEventID string) {
	for _, id := range s.grantOrder {
		grant := s.grantsByID[id]
		if grant.ParentGrantID != parentGrantID || grant.State == protocol.RoleGrantRevoked {
			continue
		}
		grant.State = protocol.RoleGrantRevoked
		grant.RevokedByEventID = revokeEventID
		s.revokeDescendants(grant.GrantID, revokeEventID)
	}
}

func (s *foldState) applyDelegate(input SecurityInput, payload protocol.SecurityDelegateOperationV1) {
	parent, ok := s.grantsByID[payload.ParentGrantID]
	if !ok {
		s.reject(input.EventID, indexstore.ReasonMissingGrantParent, "delegate parent grant is not applied")
		return
	}
	if !parent.Active(input.CreatedAt) {
		s.reject(input.EventID, indexstore.ReasonGrantRevoked, "delegate parent grant is not active")
		return
	}
	if !s.certifies(parent, input.Signer, input.CreatedAt) {
		s.reject(input.EventID, indexstore.ReasonScopeEscalation, "delegate signer is not the parent principal or its certified device key")
		return
	}
	if !narrows(grantFromDelegate(payload), *parent) {
		s.reject(input.EventID, indexstore.ReasonScopeEscalation, "delegate proposal widens its parent scope")
		return
	}
	s.delegates[input.EventID] = payload
	s.delegateSigner[input.EventID] = input.Signer
	s.delegateAt[input.EventID] = input.CreatedAt
}

func (s *foldState) applyRotation(input SecurityInput, payload protocol.TeamKeyRotationV1) {
	previousEpoch := uint64(0)
	if payload.PreviousRotationEventID != "" {
		if _, ok := s.rotations[payload.PreviousRotationEventID]; !ok {
			s.reject(input.EventID, indexstore.ReasonMissingGrantParent, "previous rotation is not applied")
			return
		}
		// A fork is resolved by naming every current head as a causal parent;
		// the successor epoch is then one past the highest head it absorbs.
		for _, parent := range input.Parents {
			if epoch, ok := s.rotationEpoch[parent]; ok && epoch > previousEpoch {
				previousEpoch = epoch
			}
		}
	}
	if payload.Epoch != previousEpoch+1 {
		s.reject(input.EventID, indexstore.ReasonMalformedProtocol, "rotation epoch does not extend its parent epoch by one")
		return
	}
	recipients := s.recipients(input.CreatedAt)
	if payload.RecipientDigest != protocol.TeamKeyRecipientDigest(payload.Epoch, recipients) ||
		int(payload.RecipientCount) != len(recipients) {
		// The rotation committed to a member set the signed grants do not
		// produce. Accepting it would let a rotation address keys the team
		// never authorized, so it does not take effect.
		s.reject(input.EventID, indexstore.ReasonRecipientDigestMismatch, "rotation recipient commitment disagrees with the reduced member set")
		return
	}
	s.rotations[input.EventID] = payload
	s.rotationEpoch[input.EventID] = payload.Epoch
	for _, parent := range input.Parents {
		if _, ok := s.rotations[parent]; ok {
			s.superseded[parent] = true
		}
	}
	s.epochRecipients = recipients
}

// certifies reports whether signer acts for grant at instant: either the
// principal itself, or a delegated device key that is still unexpired.
func (s *foldState) certifies(grant *Grant, signer string, at int64) bool {
	if signer == "" {
		return false
	}
	if signer == grant.Principal {
		return true
	}
	if grant.DelegatedKey != signer {
		return false
	}
	return grant.ExpiresAt != nil && *grant.ExpiresAt > at
}

func (s *foldState) putGrant(grant Grant) {
	if _, exists := s.grantsByID[grant.GrantID]; !exists {
		s.grantOrder = append(s.grantOrder, grant.GrantID)
		sort.Strings(s.grantOrder)
	}
	copied := grant
	s.grantsByID[grant.GrantID] = &copied
}

func (s *foldState) reject(eventID string, reason indexstore.ReasonCode, detail string) {
	s.rejected = append(s.rejected, RejectedNode{EventID: eventID, Reason: reason, Detail: detail})
}

func (s *foldState) sortedRejections() []RejectedNode {
	out := append([]RejectedNode(nil), s.rejected...)
	sort.Slice(out, func(i, j int) bool { return out[i].EventID < out[j].EventID })
	return out
}

// frontier returns the applied operations no other applied operation names as a
// causal parent.
func (s *foldState) frontier() []string {
	referenced := map[string]bool{}
	for _, id := range s.appliedOrder {
		for _, parent := range s.nodes[id].Parents {
			referenced[parent] = true
		}
	}
	var heads []string
	for _, id := range s.appliedOrder {
		if !referenced[id] {
			heads = append(heads, id)
		}
	}
	return indexstore.SortedUniqueStrings(heads)
}

func (s *foldState) rotationHeads() []string {
	var heads []string
	for id := range s.rotations {
		if !s.superseded[id] {
			heads = append(heads, id)
		}
	}
	return indexstore.SortedUniqueStrings(heads)
}

// recipients is the authorized key set at instant: every active unexpired
// principal plus each of their unexpired delegated device keys.
func (s *foldState) recipients(at int64) []string {
	var keys []string
	for _, id := range s.grantOrder {
		grant := s.grantsByID[id]
		if !grant.Active(at) {
			continue
		}
		keys = append(keys, grant.Principal)
		if grant.DelegatedKey != "" && grant.ExpiresAt != nil && *grant.ExpiresAt > at {
			keys = append(keys, grant.DelegatedKey)
		}
	}
	return indexstore.SortedUniqueStrings(keys)
}

func (s *foldState) latestInstant() int64 {
	var latest int64
	for _, id := range s.appliedOrder {
		if s.nodes[id].CreatedAt > latest {
			latest = s.nodes[id].CreatedAt
		}
	}
	return latest
}

func grantFromDelegate(payload protocol.SecurityDelegateOperationV1) Grant {
	return Grant{
		Principal: payload.Principal, Roles: payload.Roles,
		RepositoryScopes: payload.RepositoryScopes, ProjectScopes: payload.ProjectScopes,
		TaskScopes: payload.TaskScopes, MethodScopes: payload.MethodScopes, WorkerIdentity: payload.WorkerIdentity,
		ReviewerIdentity: payload.ReviewerIdentity, DelegatedKey: payload.DelegatedKey,
		ExpiresAt: payload.ExpiresAt,
	}
}

// narrows reports whether child's capability surface is contained in parent's.
// An empty project or method scope means "unrestricted", so a child may only
// leave it empty when its parent already is.
func narrows(child, parent Grant) bool {
	if !subsetRoles(child.Roles, parent.Roles) {
		return false
	}
	if !subsetStrings(child.RepositoryScopes, parent.RepositoryScopes) {
		return false
	}
	if !subsetOptional(child.ProjectScopes, parent.ProjectScopes) {
		return false
	}
	if !subsetOptional(child.TaskScopes, parent.TaskScopes) {
		return false
	}
	if !subsetOptional(child.MethodScopes, parent.MethodScopes) {
		return false
	}
	if parent.WorkerIdentity != "" && child.WorkerIdentity != parent.WorkerIdentity {
		return false
	}
	if parent.ReviewerIdentity != "" && child.ReviewerIdentity != parent.ReviewerIdentity {
		return false
	}
	return true
}

func subsetRoles(child, parent []protocol.GrantRole) bool {
	allowed := make(map[protocol.GrantRole]struct{}, len(parent))
	for _, role := range parent {
		allowed[role] = struct{}{}
	}
	for _, role := range child {
		if _, ok := allowed[role]; !ok {
			return false
		}
	}
	return true
}

func subsetStrings(child, parent []string) bool {
	allowed := make(map[string]struct{}, len(parent))
	for _, value := range parent {
		allowed[value] = struct{}{}
	}
	for _, value := range child {
		if _, ok := allowed[value]; !ok {
			return false
		}
	}
	return len(child) != 0
}

func subsetOptional(child, parent []string) bool {
	if len(parent) == 0 {
		return true
	}
	if len(child) == 0 {
		return false
	}
	return subsetStrings(child, parent)
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
