package indexer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// QueryBounds are included in a filter identity. Nostr resumption remains inclusive.
type QueryBounds struct {
	Since *int64 `json:"since,omitempty"`
	Until *int64 `json:"until,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// FilterSet is one durable stream query and its stable canonical digest.
type FilterSet struct {
	Stream  indexstore.RelayStream `json:"stream"`
	Filters []gonostr.Filter       `json:"filters"`
	Digest  string                 `json:"digest"`
}

var taskOperations = []protocol.OperationName{
	protocol.OpFieldSet,
	protocol.OpFieldClear,
	protocol.OpSetAdd,
	protocol.OpSetRemove,
	protocol.OpDependencyAdd,
	protocol.OpDependencyRemove,
	protocol.OpCheckpointAppend,
	protocol.OpLifecycleTransition,
	protocol.OpClaimRequest,
	protocol.OpClaimGrant,
	protocol.OpClaimRelease,
	protocol.OpReviewRequest,
	protocol.OpReviewApprove,
	protocol.OpReviewReject,
	protocol.OpEvidenceAttach,
	protocol.OpExecutionStart,
	protocol.OpExecutionUpdate,
	protocol.OpExecutionEnd,
	protocol.OpSessionStart,
	protocol.OpSessionUpdate,
	protocol.OpSessionEnd,
	protocol.OpQualityRequire,
	protocol.OpQualityRespond,
	protocol.OpDeleteSoft,
	protocol.OpDeleteRestore,
	protocol.OpDeletePurgeMarker,
}

// MaterializedOperationSelectors returns the closed task/comment/gate vocabulary
// consumed by the per-task materializer, sorted lexically.
func MaterializedOperationSelectors() []protocol.OperationName {
	selectors := append([]protocol.OperationName(nil), taskOperations...)
	selectors = append(selectors, protocol.OpCommentAppend, protocol.OpGateRespond)
	sort.Slice(selectors, func(i, j int) bool { return selectors[i] < selectors[j] })
	return selectors
}

// OperationFilters builds exact kind/topic/operation/repository filters. Separate
// domain filters avoid accepting invalid topic/operation cross-products.
func OperationFilters(repository string, bounds QueryBounds) (FilterSet, error) {
	if repository == "" {
		return FilterSet{}, fmt.Errorf("repository coordinate is required")
	}
	taskSelectors := append([]protocol.OperationName(nil), taskOperations...)
	sort.Slice(taskSelectors, func(i, j int) bool { return taskSelectors[i] < taskSelectors[j] })
	filters := []gonostr.Filter{
		operationFilter(repository, protocol.DomainTask, taskSelectors, bounds),
		operationFilter(repository, protocol.DomainComment, []protocol.OperationName{protocol.OpCommentAppend}, bounds),
		operationFilter(repository, protocol.DomainGate, []protocol.OperationName{protocol.OpGateRespond}, bounds),
		operationFilter(repository, protocol.DomainMemory, []protocol.OperationName{protocol.OpMemoryAppend}, bounds),
		operationFilter(repository, protocol.DomainSecurity, securityOperations(), bounds),
		// A project-health update names its project in `a` but is anchored, like
		// every operation, at the repository the project belongs to. It is
		// therefore repository-scoped here rather than discovered per project.
		operationFilter(repository, protocol.DomainProjectHealth, projectHealthOperations(), bounds),
		operationFilter(repository, protocol.DomainTriage, triageOperations(), bounds),
		operationFilter(repository, protocol.DomainConversation, protocol.DomainOperations(protocol.DomainConversation), bounds),
		// Compaction records must be fetched like any other history, and more
		// urgently than most: a reader that never received one would fold events
		// the compacted source excluded and serve projections that disagree with
		// it. The reconstruction property is exactly what goes wrong when this
		// filter is missing, and nothing else would report it.
		operationFilter(repository, protocol.DomainRetention, protocol.DomainOperations(protocol.DomainRetention), bounds),
	}
	return NewFilterSet(indexstore.RelayStreamOperations, filters)
}

// projectHealthOperations is the publishable project-health vocabulary.
func projectHealthOperations() []protocol.OperationName {
	return protocol.DomainOperations(protocol.DomainProjectHealth)
}

// triageOperations is the closed triage decision vocabulary, read from the
// protocol rather than copied, so a new operation cannot be added without this
// round asking for it.
func triageOperations() []protocol.OperationName {
	return protocol.DomainOperations(protocol.DomainTriage)
}

// securityOperations is the publishable security vocabulary. Key distribution
// is excluded on purpose: it exists only inside NIP-59 delivery, so asking a
// relay for it would only ever surface a contract violation.
func securityOperations() []protocol.OperationName {
	all := protocol.DomainOperations(protocol.DomainSecurity)
	selectors := make([]protocol.OperationName, 0, len(all))
	for _, name := range all {
		if name == protocol.OpSecurityKeyDistribute {
			continue
		}
		selectors = append(selectors, name)
	}
	return selectors
}

// EntityBootstrapRounds is how many discovery rounds the collaboration-entity
// anchor chain is deep. The repository query is answerable with no prior
// knowledge and yields organizations, the organization query yields teams, and
// the team query yields grants and team-scoped workflow configurations. A
// fourth round can only ever repeat the third, so the bootstrap is bounded by
// the contract's own shape rather than by a timeout.
const EntityBootstrapRounds = 3

// MaxEntityScopesPerFamily bounds how many discovered coordinates one plan will
// subscribe to per anchor family. Exceeding it is an error rather than a silent
// truncation: quietly dropping scopes is precisely the failure this plan exists
// to remove, and an operator can only act on a refusal they can see.
const MaxEntityScopesPerFamily = 32

// EntityScopes are the organization and team coordinates a workspace has
// already proven from signed evidence. They are the input a scope-anchored
// entity query cannot invent; see EntityQueryPlan.
type EntityScopes struct {
	Organizations []string `json:"organizations,omitempty"`
	Teams         []string `json:"teams,omitempty"`
}

// RepositoryAnchoredEntities is every collaboration entity family whose `a` tag
// is the repository coordinate itself, so a fresh workspace can ask for it
// knowing nothing beyond its own repository. A repository-wide workflow
// configuration belongs here; a team-scoped one does not.
func RepositoryAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{
		protocol.EntityMemorySnapshot, protocol.EntityFormula, protocol.EntityMoleculeRun,
		protocol.EntityWorkflowConfiguration, protocol.EntityOrganization,
		// A project-family entity is anchored at its repository even when it names
		// a team: the team is planning metadata a project may change, and a
		// coordinate that moved with it would break every task, parent, and
		// dependency already pointing at the project.
		protocol.EntityProject, protocol.EntityInitiative, protocol.EntityCustomer, protocol.EntityConversationOrigins, protocol.EntitySLAPolicy, protocol.EntityRoutingRules,
		// A cycle is anchored at whichever scope it is planned in, exactly as a
		// workflow configuration is. A repository cycle is therefore reachable
		// immediately; a team cycle is reachable through the discovered-team round
		// below.
		protocol.EntityCycle,
		// A saved view is anchored at its scope token, and for both a personal
		// and a repository view that token is the repository. That is the whole
		// reason personal views need no round of their own: a workspace that
		// knows only its repository already receives every principal's personal
		// views in round one, and the scope prefix inside the entity id keeps
		// them from colliding with the repository-wide ones. A team view is
		// reachable through the discovered-team round below.
		protocol.EntitySavedView,
		// A dashboard follows the saved-view anchoring rule exactly: personal and
		// repository dashboards are repository-anchored, team dashboards are
		// fetched through the discovered-team round below.
		protocol.EntityDashboard,
		// An app registration is repository-wide owner-signed state about who
		// may integrate, so it is always repository-anchored: there is no team
		// or personal app.
		protocol.EntityAppRegistration,
		// A per-user intent is always repository-anchored, even when the view it
		// names is a team view: the intent belongs to a principal, not to a team,
		// and a reader that could see its own favorites only after discovering a
		// team would see them appear late for no reason it could explain.
		protocol.EntityViewUserIntent,
	}
}

// NotificationStateRepositoryAnchoredEntities is the owner-keyed notification
// state a principal discovers about themselves: their preferences and their
// inbox buckets. Both are repository-anchored, exactly as a view intent is,
// because they belong to a principal rather than to a team.
//
// They are deliberately a separate query rather than two more topics on the
// existing repository-anchored set. A FilterSet's digest is its cursor and
// coverage identity, so adding topics to the landed set would change that
// identity, discard the resumption evidence of everything already fetched
// through it, and strand the superseded digest's coverage row -- which nothing
// prunes -- as a permanently open incompleteness.
// IntakeRepositoryAnchoredEntities is the intake discovery family.
//
// It is a separate set, and therefore a separate FilterSet, for the same reason
// notification state is: adding these topics to the existing repository round
// would change that round's filter digest and reset every cursor built against
// it.
//
// The filter it produces names no authors, and that is the whole point of this
// round. Every other kind-30910 family is written by somebody the repository
// already knows; an intake request is written by whoever is asking, which may
// be a key this workspace has never seen. Constraining authors here would make
// the one family that exists for outsiders discoverable only for insiders.
func IntakeRepositoryAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{
		protocol.EntityIntake, protocol.EntityIntakeConfiguration,
	}
}

func NotificationStateRepositoryAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{
		protocol.EntityNotificationPreferences, protocol.EntityInboxState,
	}
}

// TemplateRepositoryAnchoredEntities is the repository-scoped template family.
//
// It is a separate set, and therefore a separate FilterSet, for the same reason
// notification state and intake are: a FilterSet's digest is its cursor and
// coverage identity, so appending `manifest:template` to the landed
// repository-anchored round would change that round's digest, discard the
// resumption evidence of everything already fetched through it, and strand the
// superseded digest's coverage row -- which nothing prunes -- as a permanently
// open incompleteness. Every deployed index would re-scan from zero and report
// a gap it could never close.
func TemplateRepositoryAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{protocol.EntityTemplate}
}

// IdentityAuthorityRepositoryAnchoredEntities is the owner-signed authority
// naming the sole principal permitted to attest identity bindings. Its scope is
// the repository and its entity id is always "current", so a workspace that
// knows nothing but its repository can ask for it.
//
// It is a separate FilterSet from the bindings it authorizes, and the ORDER is
// the reason. A binding's ingest decision reads the pinned authority revision
// out of this index, so a binding folded before its authority is quarantined
// unresolved -- and a rebuild replays the stored decision rather than re-making
// it, so the workspace reports incomplete evidence on every subsequent refresh
// even after the projection catches up. A relay may return the events of one
// filter in any order it likes, and returning newest first is common, so one
// mixed set would make that the ordinary case rather than the unlucky one. Two
// sets, scanned in plan order, make the authority land first by construction.
// Measured: with both families in one set and a newest-first relay, `manifest
// sync` returns ErrHistoryIncomplete on every round forever.
//
// It is also separate from the landed repository round for the usual
// cursor-identity reason template, intake and notification state are: appending
// topics to a landed round would change that round's digest, discard the
// resumption evidence of everything already fetched through it, and strand the
// superseded digest's coverage row.
//
// This family was omitted from the plan until nostrig-psoq, on the stated
// premise that Go "reaches identity state through the coordinator's own write
// path". There is no such path. `internal/indexer` is the only writer of the
// identity projections (live ingest here, replay in rebuildIdentityProjections),
// the coordinator in `internal/taskfabric` only ever READS them for its
// compare-and-swap basis, and the only production feed into ingest is a relay
// scan driven by this plan. The omission therefore made identity state
// unreachable for every Go deployment, not just relay-only ones: `manifest
// identity list` and `authority-show` answered "none" for a repository that had
// one, `manifest identity daemon` refused to start, and the coordinator refused
// every binding publication with identity_authority_incomplete. The browser
// plan in web/src/domain/relay/filter-plan.ts always asked for both. The
// browser folds them into one set, which is correct there and not here: its
// store re-derives bindings against whatever authority it currently holds
// rather than deciding once at ingest, so it has no ordering to protect. What
// the two surfaces owe each other is coverage, not set layout.
func IdentityAuthorityRepositoryAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{protocol.EntityIdentityAuthority}
}

// IdentityBindingRepositoryAnchoredEntities is the attested-binding half,
// asked for after the authority above has landed. A binding is anchored at the
// repository with the subject hash as its entity id.
func IdentityBindingRepositoryAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{protocol.EntityIdentityBinding}
}

// EnforcementRepositoryAnchoredEntities is the owner-signed, repository-wide
// replaceable family that exists only so that something is refused: the
// abuse budget's ceilings, the retention policy's windows, and the repository
// policy every other authorization decides against. Both are anchored
// at the repository with a fixed entity id (AbuseBudgetEntityID,
// RetentionPolicyEntityID), so a workspace that knows nothing but its
// repository can ask for them.
//
// They were omitted from this plan until nostrig-o447, the same defect
// nostrig-psoq found in identity and named on its way out. `internal/indexer`
// is the only writer of both projections (live ingest through verify.go's
// routing switch, replay in rebuildAbuseBudgetProjections and
// rebuildRetentionPolicyProjections), the coordinator in `internal/taskfabric`
// only ever READS them for its compare-and-swap basis, and the only production
// feed into ingest is a relay scan driven by this plan. Neither family appeared
// in any filter set in either Go or the browser, so a signed budget or window
// could not take effect on any read side of any deployment.
//
// Identity failed loudly. These two do not, which is why they outlived it:
//   - An absent budget is treated as UNLIMITED, on purpose (abusebudget.Guard
//     Check returns Enforced:false, Allowed:true rather than inventing a
//     default nobody signed). So every ceiling an owner published was inert and
//     nothing refused anything -- fail-open, and silent.
//   - An absent retention policy means keep everything forever, which is the
//     safe reading, but it is also the one thing compaction cannot proceed
//     without: planCompaction refuses with ErrNoRetentionPolicy and the
//     coordinator refuses every compaction record with
//     RetentionConflictNoPolicy. Publishing the policy could never clear it.
//
// One FilterSet, not two, and unlike the identity pair that is measured rather
// than assumed. The identity split exists because a binding's ingest decision
// reads the authority already in this index, so relay order decides whether it
// resolves. Neither of these families is decided against the other or against
// anything else a scan might not have reached yet: each is an independent
// replaceable projection whose winner is (created_at, event_id) over the
// retained revisions, and coordination's DecideAbuseBudget and
// DecideRetentionPolicy both resolve against the repository policy loader
// rather than against a projection. Compaction records look like a dependency
// and are not one: processCompactionRecord folds without consulting the policy
// projection at all, and the record's authorization is owner-only against the
// policy loader, so nothing about ingest order between the operations stream
// and this one can strand a record. The dependency is at USE time --
// planCompaction, PrepareCompactionRecord -- which runs after a refresh, not
// inside one.
//
// Separate from the landed repository round for the usual cursor-identity
// reason template, intake, notification and identity state are: appending
// topics to a landed round would change that round's digest, discard the
// resumption evidence of everything already fetched through it, and strand the
// superseded digest's coverage row as a permanently open incompleteness.
func EnforcementRepositoryAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{protocol.EntityAbuseBudget, protocol.EntityRetentionPolicy, protocol.EntityPolicy}
}

// TemplateTeamAnchoredEntities is the team-scoped template family. A template
// is anchored at whichever scope it belongs to, exactly as a workflow
// configuration is, so a team template is reachable only through the
// discovered-team round.
func TemplateTeamAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{protocol.EntityTemplate}
}

// NotificationGiftWrapFilters builds the recipient's own private delivery
// query: kind 1059 addressed to exactly one `p`.
//
// It names no repository, no topic, no operation, no rule, and no channel, and
// that is the whole point. Every one of those would tell the relay something
// about what this person is being notified of; the wrap exists so the relay
// learns only that somebody is fetching their own mail. It is also why this is
// its own stream identity rather than another entity or operation query: those
// are repository-scoped, and this one cannot be.
func NotificationGiftWrapFilters(recipient string, bounds QueryBounds) (FilterSet, error) {
	if len(recipient) != 64 || strings.ToLower(recipient) != recipient {
		return FilterSet{}, fmt.Errorf("gift wrap recipient must be a lowercase public key")
	}
	if _, err := hex.DecodeString(recipient); err != nil {
		return FilterSet{}, fmt.Errorf("gift wrap recipient must be a lowercase public key")
	}
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindGiftWrap)},
		Tags:  gonostr.TagMap{protocol.TagPubKey: {recipient}},
	}
	applyBounds(&filter, bounds)
	return NewFilterSet(indexstore.RelayStreamPrivateNotifications, []gonostr.Filter{filter})
}

// OrganizationAnchoredEntities is every family whose `a` tag is an organization
// coordinate. A team entity's scope is its owning organization, including a
// nested team's, so one query per organization reaches the whole team tree.
func OrganizationAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{protocol.EntityTeam}
}

// TeamAnchoredEntities is every family whose `a` tag is a team coordinate.
func TeamAnchoredEntities() []protocol.EntityType {
	return []protocol.EntityType{
		protocol.EntityRoleGrantSnapshot, protocol.EntityWorkflowConfiguration, protocol.EntityCycle,
		// A team view's scope token is the team coordinate, so it is fetched
		// here and nowhere else. Asking for it at the repository would match
		// nothing at all, which is the failure this per-anchor plan exists to
		// prevent.
		protocol.EntitySavedView,
		// A team dashboard is fetched at its team anchor for the same reason.
		protocol.EntityDashboard,
	}
}

// EntityQueryPlan is every kind-30910 query a repository's read side must run,
// given the organization and team coordinates discovered so far.
//
// A collaboration entity carries exactly one `a` tag and it is the entity's own
// scope, which is not the repository for every family: an organization is
// anchored at its repository, a team at its organization, and a role grant --
// the signed authorization evidence a resolver decides on -- at its team. A
// repository-only query therefore returns organizations and nothing else, which
// is how team and grant evidence came to exist only serve-side (nostrig-cog).
//
// Because a fresh workspace cannot name its team coordinates a priori, the plan
// is staged rather than assumed: callers run it, discover what it landed, and
// run it again with the wider scope set until it stops growing. That terminates
// in EntityBootstrapRounds rounds.
//
// Each discovered coordinate gets its own FilterSet rather than being merged
// into one multi-scope filter. A FilterSet's digest is its cursor and coverage
// identity, so merging would change that identity every time a new team was
// discovered, discarding the resumption evidence of the teams already proven
// and stranding the superseded digest's coverage row -- which nothing prunes --
// as a permanently open incompleteness. Per-scope sets keep each scope's
// evidence independent and stable.
func EntityQueryPlan(repository string, scopes EntityScopes, bounds QueryBounds) ([]FilterSet, error) {
	repositoryScoped, err := CollaborationEntityFilters(repository, RepositoryAnchoredEntities(), bounds)
	if err != nil {
		return nil, err
	}
	notificationState, err := CollaborationEntityFilters(repository, NotificationStateRepositoryAnchoredEntities(), bounds)
	if err != nil {
		return nil, err
	}
	intakeScoped, err := CollaborationEntityFilters(
		repository,
		IntakeRepositoryAnchoredEntities(),
		bounds,
	)
	if err != nil {
		return nil, err
	}
	templateScoped, err := CollaborationEntityFilters(repository, TemplateRepositoryAnchoredEntities(), bounds)
	if err != nil {
		return nil, err
	}
	// The authority precedes the bindings it authorizes: a caller scans the plan
	// in order, and a binding folded before its authority is quarantined
	// unresolved in a way no later refresh re-decides.
	identityAuthority, err := CollaborationEntityFilters(repository, IdentityAuthorityRepositoryAnchoredEntities(), bounds)
	if err != nil {
		return nil, err
	}
	identityBindings, err := CollaborationEntityFilters(repository, IdentityBindingRepositoryAnchoredEntities(), bounds)
	if err != nil {
		return nil, err
	}
	// The abuse ceilings and retention windows. One set, because neither family
	// is decided against the other and nothing else is decided against either, so
	// there is no ordering here for the plan to protect.
	enforcement, err := CollaborationEntityFilters(repository, EnforcementRepositoryAnchoredEntities(), bounds)
	if err != nil {
		return nil, err
	}
	plan := []FilterSet{repositoryScoped, notificationState, intakeScoped, templateScoped, identityAuthority, identityBindings, enforcement}

	organizations, err := canonicalEntityScopes("organization", scopes.Organizations, func(coordinate string) error {
		_, _, parseErr := protocol.ParseOrganizationCoordinate(coordinate)
		return parseErr
	})
	if err != nil {
		return nil, err
	}
	for _, organization := range organizations {
		set, setErr := ScopedCollaborationEntityFilters(organization, OrganizationAnchoredEntities(), bounds)
		if setErr != nil {
			return nil, setErr
		}
		plan = append(plan, set)
	}

	teams, err := canonicalEntityScopes("team", scopes.Teams, func(coordinate string) error {
		_, parseErr := protocol.TeamAnchorRepository(coordinate)
		return parseErr
	})
	if err != nil {
		return nil, err
	}
	for _, team := range teams {
		set, setErr := ScopedCollaborationEntityFilters(team, TeamAnchoredEntities(), bounds)
		if setErr != nil {
			return nil, setErr
		}
		plan = append(plan, set)
		templateSet, templateErr := ScopedCollaborationEntityFilters(team, TemplateTeamAnchoredEntities(), bounds)
		if templateErr != nil {
			return nil, templateErr
		}
		plan = append(plan, templateSet)
	}
	return plan, nil
}

// canonicalEntityScopes sorts, deduplicates, and proves a discovered scope set.
// A coordinate that does not parse as its family is refused rather than sent to
// a relay, because an unparseable scope is evidence of a corrupt projection and
// a query built from it would silently match nothing.
func canonicalEntityScopes(family string, coordinates []string, validate func(string) error) ([]string, error) {
	scopes := make([]string, 0, len(coordinates))
	for _, coordinate := range coordinates {
		coordinate = strings.TrimSpace(coordinate)
		if coordinate == "" {
			continue
		}
		if err := validate(coordinate); err != nil {
			return nil, fmt.Errorf("%s scope %q: %w", family, coordinate, err)
		}
		scopes = append(scopes, coordinate)
	}
	scopes = indexstore.SortedUniqueStrings(scopes)
	if len(scopes) > MaxEntityScopesPerFamily {
		return nil, fmt.Errorf("%d discovered %s scopes exceed the %d one query plan supports", len(scopes), family, MaxEntityScopesPerFamily)
	}
	return scopes, nil
}

// CollaborationEntityFilters builds an exact kind-30910 query for a closed
// set of typed entity topic tags anchored at a repository coordinate.
func CollaborationEntityFilters(repository string, entityTypes []protocol.EntityType, bounds QueryBounds) (FilterSet, error) {
	if repository == "" {
		return FilterSet{}, fmt.Errorf("repository coordinate is required")
	}
	return ScopedCollaborationEntityFilters(repository, entityTypes, bounds)
}

// ScopedCollaborationEntityFilters builds an exact kind-30910 query for a closed
// set of typed entity topic tags anchored at one scope coordinate, whatever
// family that coordinate belongs to.
func ScopedCollaborationEntityFilters(scope string, entityTypes []protocol.EntityType, bounds QueryBounds) (FilterSet, error) {
	if strings.TrimSpace(scope) == "" {
		return FilterSet{}, fmt.Errorf("scope coordinate is required")
	}
	topics := make([]string, 0, len(entityTypes))
	for _, entityType := range entityTypes {
		if !entityType.Valid() {
			return FilterSet{}, fmt.Errorf("unknown collaboration entity type %q", entityType)
		}
		topics = append(topics, entityType.Topic())
	}
	topics = indexstore.SortedUniqueStrings(topics)
	if len(topics) == 0 {
		return FilterSet{}, fmt.Errorf("at least one collaboration entity type is required")
	}
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindCollaborationEntity)},
		Tags: gonostr.TagMap{
			protocol.TagAddress: {scope},
			protocol.TagTopic:   topics,
		},
	}
	applyBounds(&filter, bounds)
	return NewFilterSet(indexstore.RelayStreamEntities, []gonostr.Filter{filter})
}

// MemoryEntityFilters retains the stable memory-only public query.
func MemoryEntityFilters(repository string, bounds QueryBounds) (FilterSet, error) {
	return CollaborationEntityFilters(repository, []protocol.EntityType{protocol.EntityMemorySnapshot}, bounds)
}

// CheckpointFilters builds the exact durable kind-30911 bootstrap query.
func CheckpointFilters(repository string, bounds QueryBounds) (FilterSet, error) {
	if repository == "" {
		return FilterSet{}, fmt.Errorf("repository coordinate is required")
	}
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindTaskCheckpoint)},
		Tags: gonostr.TagMap{
			protocol.TagAddress: {repository},
			protocol.TagTopic:   {"manifest:task-checkpoint"},
		},
	}
	applyBounds(&filter, bounds)
	return NewFilterSet(indexstore.RelayStreamCheckpoints, []gonostr.Filter{filter})
}

func operationFilter(repository string, domain protocol.OperationDomain, selectors []protocol.OperationName, bounds QueryBounds) gonostr.Filter {
	operations := make([]string, len(selectors))
	for i, selector := range selectors {
		operations[i] = string(selector)
	}
	sort.Strings(operations)
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindOperation)},
		Tags: gonostr.TagMap{
			protocol.TagAddress: {repository},
			protocol.TagTopic:   {domain.Topic()},
			protocol.TagOp:      operations,
		},
	}
	applyBounds(&filter, bounds)
	return filter
}

func applyBounds(filter *gonostr.Filter, bounds QueryBounds) {
	if bounds.Since != nil {
		filter.Since = gonostr.Timestamp(*bounds.Since)
	}
	if bounds.Until != nil {
		filter.Until = gonostr.Timestamp(*bounds.Until)
	}
	if bounds.Limit > 0 {
		filter.Limit = bounds.Limit
	}
}

// NewFilterSet defensively copies filters and computes a permutation-stable digest.
func NewFilterSet(stream indexstore.RelayStream, filters []gonostr.Filter) (FilterSet, error) {
	switch stream {
	case indexstore.RelayStreamOperations, indexstore.RelayStreamCheckpoints,
		indexstore.RelayStreamEntities, indexstore.RelayStreamPrivateNotifications:
	default:
		return FilterSet{}, fmt.Errorf("unsupported relay stream %q", stream)
	}
	copies := make([]gonostr.Filter, len(filters))
	for i := range filters {
		copies[i] = filters[i].Clone()
	}
	canonical, err := canonicalFilterSetJSON(stream, copies)
	if err != nil {
		return FilterSet{}, err
	}
	return FilterSet{Stream: stream, Filters: copies, Digest: indexstore.DigestBytes(canonical)}, nil
}

type canonicalFilter struct {
	IDs       []string       `json:"ids"`
	Kinds     []int          `json:"kinds"`
	Authors   []string       `json:"authors"`
	Tags      []canonicalTag `json:"tags"`
	Since     int64          `json:"since,omitempty"`
	Until     int64          `json:"until,omitempty"`
	Limit     int            `json:"limit,omitempty"`
	LimitZero bool           `json:"limit_zero,omitempty"`
	Search    string         `json:"search,omitempty"`
}

type canonicalTag struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

func canonicalFilterSetJSON(stream indexstore.RelayStream, filters []gonostr.Filter) ([]byte, error) {
	encoded := make([][]byte, len(filters))
	for i, filter := range filters {
		canonical := canonicalFilter{
			IDs:     indexstore.SortedUniqueStrings(hexIDs(filter.IDs)),
			Kinds:   sortedKinds(filter.Kinds),
			Authors: indexstore.SortedUniqueStrings(hexPubKeys(filter.Authors)),
			Since:   int64(filter.Since), Until: int64(filter.Until),
			Limit: filter.Limit, LimitZero: filter.LimitZero, Search: filter.Search,
		}
		tagNames := make([]string, 0, len(filter.Tags))
		for name := range filter.Tags {
			tagNames = append(tagNames, name)
		}
		sort.Strings(tagNames)
		canonical.Tags = make([]canonicalTag, 0, len(tagNames))
		for _, name := range tagNames {
			canonical.Tags = append(canonical.Tags, canonicalTag{Name: name, Values: indexstore.SortedUniqueStrings(filter.Tags[name])})
		}
		var err error
		encoded[i], err = json.Marshal(canonical)
		if err != nil {
			return nil, fmt.Errorf("marshal filter %d: %w", i, err)
		}
	}
	sort.Slice(encoded, func(i, j int) bool { return bytes.Compare(encoded[i], encoded[j]) < 0 })
	body := struct {
		Stream  indexstore.RelayStream `json:"stream"`
		Filters []json.RawMessage      `json:"filters"`
	}{Stream: stream, Filters: make([]json.RawMessage, len(encoded))}
	for i := range encoded {
		body.Filters[i] = encoded[i]
	}
	return json.Marshal(body)
}

func hexIDs(ids []gonostr.ID) []string {
	output := make([]string, len(ids))
	for i := range ids {
		output[i] = ids[i].Hex()
	}
	return output
}

func hexPubKeys(keys []gonostr.PubKey) []string {
	output := make([]string, len(keys))
	for i := range keys {
		output[i] = keys[i].Hex()
	}
	return output
}

func sortedKinds(kinds []gonostr.Kind) []int {
	output := make([]int, len(kinds))
	for i := range kinds {
		output[i] = int(kinds[i])
	}
	sort.Ints(output)
	if output == nil {
		return []int{}
	}
	return output
}
