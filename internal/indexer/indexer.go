package indexer

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const liveGenerationID = "live-v1"

// Indexer owns verified ingestion, task serialization, and relay coverage state.
type Indexer struct {
	store      indexstore.Store
	authorizer Authorizer
	relay      RelaySource
	options    Options
	sequence   atomic.Uint64
	tasks      sync.Map // map[indexstore.TaskKey]*taskOwner
	memories   sync.Map // map[indexstore.MemoryKey]*memoryOwner
	formulas   sync.Map // map[indexstore.FormulaKey]*formulaOwner
	molecules  sync.Map // map[indexstore.MoleculeRunKey]*moleculeOwner
	gates      sync.Map // map[indexstore.GateKey]*gateOwner
	teamPolicy sync.Map // map[string]*teamPolicyOwner, keyed by repository+coordinate
	workflows  sync.Map // map[string]*workflowConfigurationOwner, keyed by repository+scope
	// templates is keyed by the full template identity rather than by scope: a
	// scope holds many independent templates, and serializing them together
	// would make every publication in a busy repository wait on every other.
	templates sync.Map // map[string]*templateOwner, keyed by repository+scope+template id
	// projects and projectHealth are keyed separately because a project entity
	// and its health stream converge independently: an entity revision never
	// changes the fold, and a health update never changes the entity.
	projects            sync.Map // map[string]*projectOwner, keyed by repository+entity type+id
	customers           sync.Map // map[string]*customerOwner, keyed by repository+id
	conversations       sync.Map // map[ConversationTargetKey]*conversationOwner
	conversationOrigins sync.Map // map[string]*conversationOriginsOwner, keyed by repository
	slaPolicies         sync.Map // map[string]*slaPolicyOwner, keyed by repository
	abuseBudgets        sync.Map // map[string]*abuseBudgetOwner, keyed by repository
	retentionPolicies   sync.Map // map[string]*retentionPolicyOwner, keyed by repository
	policies            sync.Map // map[string]*repositoryPolicyOwner, keyed by repository
	identityAuthorities sync.Map // map[string]*identityAuthorityOwner, keyed by repository
	identityBindings    sync.Map // map[string]*identityBindingOwner, keyed by repository+subject hash
	routingRules        sync.Map // map[string]*routingRulesOwner, keyed by repository
	projectHealth       sync.Map // map[string]*projectHealthOwner, keyed by repository+project coordinate
	// cycles is keyed by scope rather than by cycle identity: a cycle's place in
	// its scope's sequence chain is decided against other cycles, so the fold's
	// unit is the whole scope.
	cycles sync.Map // map[string]*cycleOwner, keyed by repository+scope
	// savedViews is keyed by the view identity rather than by its scope: unlike
	// a cycle, nothing about one view's revisions decides another's, so there is
	// no wider unit the fold has to hold.
	savedViews sync.Map // map[indexstore.SavedViewKey]*savedViewOwner
	// dashboards is keyed by the dashboard identity, like savedViews: nothing
	// about one dashboard's revisions decides another's.
	dashboards sync.Map // map[indexstore.DashboardKey]*dashboardOwner
	// appRegistrations is keyed by the app identity, like dashboards: nothing
	// about one app's revisions decides another's.
	appRegistrations sync.Map // map[indexstore.AppRegistrationKey]*appRegistrationOwner
	// viewIntents is keyed by (repository, owner, intent): every principal's
	// intent about one view is its own replaceable identity.
	viewIntents sync.Map // map[indexstore.ViewUserIntentKey]*viewUserIntentOwner
	// notificationPreferences is keyed by (repository, owner): one principal has
	// one preference document per repository.
	notificationPreferences sync.Map // map[indexstore.NotificationPreferencesKey]*notificationPreferencesOwner
	// inboxStates is keyed by (repository, owner, bucket). The bucket is the
	// unit because inbox state is sharded: making the owner the unit would
	// reintroduce exactly the contention the sharding exists to remove.
	inboxStates sync.Map // map[indexstore.InboxStateKey]*inboxStateOwner
	// notificationDeliveries is keyed by (repository, recipient, idempotency):
	// one notification, however many deliveries carry it.
	notificationDeliveries sync.Map // map[indexstore.NotificationDeliveryKey]*notificationDeliveryOwner
	// intakes is keyed by the intake coordinate: a request's revisions and its
	// triage stream converge together, because a decision's pin resolves
	// against those revisions and a new revision can release a pending
	// decision.
	intakes sync.Map // map[string]*intakeOwner
	// intakeConfigurations is keyed by repository: one owner-signed
	// configuration per repository.
	intakeConfigurations sync.Map // map[string]*intakeConfigurationOwner
	repos                sync.Map // map[string]*sync.RWMutex
}

type taskOwner struct{ mu sync.Mutex }
type memoryOwner struct{ mu sync.Mutex }
type formulaOwner struct{ mu sync.Mutex }
type moleculeOwner struct{ mu sync.Mutex }
type gateOwner struct{ mu sync.Mutex }

// teamPolicyOwner serializes one logical organization, team, or team security
// DAG. The repository gate remains the outer boundary, so a generation cannot
// activate while one team is mid-fold.
type teamPolicyOwner struct{ mu sync.Mutex }

// New constructs an indexer. A nil authorizer is permitted but always resolves
// fail-closed to retryable quarantine. Relay methods require a non-nil source.
func New(store indexstore.Store, authorizer Authorizer, relay RelaySource, options Options) (*Indexer, error) {
	if store == nil {
		return nil, fmt.Errorf("index store is required")
	}
	if strings.TrimSpace(options.Materializer.ProtocolVersion) == "" || strings.TrimSpace(options.Materializer.MaterializerVersion) == "" {
		return nil, fmt.Errorf("materializer protocol and implementation versions are required")
	}
	if options.MaxRawBytes <= 0 {
		options.MaxRawBytes = 1 << 20
	}
	if options.MaxRejectedAuditBytes <= 0 {
		options.MaxRejectedAuditBytes = 64 << 10
	}
	if options.SubscriptionBufferSize <= 0 {
		options.SubscriptionBufferSize = 256
	}
	if options.MaxBackfillEvents <= 0 {
		options.MaxBackfillEvents = 100_000
	}
	if options.BoundedFutureAdmissionSkew <= 0 {
		options.BoundedFutureAdmissionSkew = BoundedFutureAdmissionSkew
	}
	indexer := &Indexer{store: store, authorizer: authorizer, relay: relay, options: options}
	indexer.sequence.Store(uint64(time.Now().UTC().UnixNano()))
	return indexer, nil
}

func (i *Indexer) nextInputSequence() uint64 {
	for {
		current := i.sequence.Load()
		now := uint64(time.Now().UTC().UnixNano())
		if now <= current {
			now = current + 1
		}
		if i.sequence.CompareAndSwap(current, now) {
			return now
		}
	}
}

func (i *Indexer) taskOwner(key indexstore.TaskKey) *taskOwner {
	value, _ := i.tasks.LoadOrStore(key, &taskOwner{})
	return value.(*taskOwner)
}

func (i *Indexer) memoryOwner(key indexstore.MemoryKey) *memoryOwner {
	value, _ := i.memories.LoadOrStore(key, &memoryOwner{})
	return value.(*memoryOwner)
}

func (i *Indexer) formulaOwner(key indexstore.FormulaKey) *formulaOwner {
	value, _ := i.formulas.LoadOrStore(key, &formulaOwner{})
	return value.(*formulaOwner)
}

func (i *Indexer) moleculeOwner(key indexstore.MoleculeRunKey) *moleculeOwner {
	value, _ := i.molecules.LoadOrStore(key, &moleculeOwner{})
	return value.(*moleculeOwner)
}

func (i *Indexer) gateOwner(key indexstore.GateKey) *gateOwner {
	value, _ := i.gates.LoadOrStore(key, &gateOwner{})
	return value.(*gateOwner)
}

func (i *Indexer) teamPolicyOwner(repository, coordinate string) *teamPolicyOwner {
	value, _ := i.teamPolicy.LoadOrStore(repository+"\x00"+coordinate, &teamPolicyOwner{})
	return value.(*teamPolicyOwner)
}

func (i *Indexer) workflowConfigurationOwner(repository, scope string) *workflowConfigurationOwner {
	value, _ := i.workflows.LoadOrStore(repository+"\x00"+scope, &workflowConfigurationOwner{})
	return value.(*workflowConfigurationOwner)
}

func (i *Indexer) templateOwner(key indexstore.TemplateKey) *templateOwner {
	value, _ := i.templates.LoadOrStore(key.Repository+"\x00"+key.Scope+"\x00"+key.TemplateID, &templateOwner{})
	return value.(*templateOwner)
}

func (i *Indexer) projectOwner(key indexstore.ProjectKey) *projectOwner {
	value, _ := i.projects.LoadOrStore(key.Repository+"\x00"+string(key.EntityType)+"\x00"+key.ID, &projectOwner{})
	return value.(*projectOwner)
}

func (i *Indexer) customerOwner(key indexstore.CustomerKey) *customerOwner {
	value, _ := i.customers.LoadOrStore(key.Repository+"\x00"+key.ID, &customerOwner{})
	return value.(*customerOwner)
}

func (i *Indexer) projectHealthOwner(repository, coordinate string) *projectHealthOwner {
	value, _ := i.projectHealth.LoadOrStore(repository+"\x00"+coordinate, &projectHealthOwner{})
	return value.(*projectHealthOwner)
}

func (i *Indexer) cycleOwner(repository, scope string) *cycleOwner {
	value, _ := i.cycles.LoadOrStore(repository+"\x00"+scope, &cycleOwner{})
	return value.(*cycleOwner)
}

// Cycle reads the current projection of one cycle from the active generation.
func (i *Indexer) Cycle(ctx context.Context, key indexstore.CycleKey) (indexstore.CycleRecord, bool, error) {
	var record indexstore.CycleRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Cycle(ctx, key, generation)
		return e
	})
	return record, found, err
}

// ListCycles reads projected cycles from the active generation.
func (i *Indexer) ListCycles(ctx context.Context, query indexstore.CycleQuery) ([]indexstore.CycleRecord, error) {
	var records []indexstore.CycleRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListCycles(ctx, generation, query)
		return e
	})
	return records, err
}

func (i *Indexer) savedViewOwner(key indexstore.SavedViewKey) *savedViewOwner {
	value, _ := i.savedViews.LoadOrStore(key, &savedViewOwner{})
	return value.(*savedViewOwner)
}

func (i *Indexer) dashboardOwner(key indexstore.DashboardKey) *dashboardOwner {
	value, _ := i.dashboards.LoadOrStore(key, &dashboardOwner{})
	return value.(*dashboardOwner)
}

// AppRegistration reads the current projection of one app registration from
// the active generation.
func (i *Indexer) AppRegistration(ctx context.Context, key indexstore.AppRegistrationKey) (indexstore.AppRegistrationRecord, bool, error) {
	var record indexstore.AppRegistrationRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.AppRegistration(ctx, key, generation)
		return e
	})
	return record, found, err
}

// ListAppRegistrations reads projected app registrations from the active
// generation.
func (i *Indexer) ListAppRegistrations(ctx context.Context, query indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error) {
	var records []indexstore.AppRegistrationRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListAppRegistrations(ctx, generation, query)
		return e
	})
	return records, err
}

func (i *Indexer) viewUserIntentOwner(key indexstore.ViewUserIntentKey) *viewUserIntentOwner {
	value, _ := i.viewIntents.LoadOrStore(key, &viewUserIntentOwner{})
	return value.(*viewUserIntentOwner)
}

func (i *Indexer) notificationPreferencesOwner(key indexstore.NotificationPreferencesKey) *notificationPreferencesOwner {
	value, _ := i.notificationPreferences.LoadOrStore(key, &notificationPreferencesOwner{})
	return value.(*notificationPreferencesOwner)
}

func (i *Indexer) inboxStateOwner(key indexstore.InboxStateKey) *inboxStateOwner {
	value, _ := i.inboxStates.LoadOrStore(key, &inboxStateOwner{})
	return value.(*inboxStateOwner)
}

func (i *Indexer) notificationDeliveryOwner(key indexstore.NotificationDeliveryKey) *notificationDeliveryOwner {
	value, _ := i.notificationDeliveries.LoadOrStore(key, &notificationDeliveryOwner{})
	return value.(*notificationDeliveryOwner)
}

// SavedView reads the current projection of one saved view from the active
// generation.
func (i *Indexer) SavedView(ctx context.Context, key indexstore.SavedViewKey) (indexstore.SavedViewRecord, bool, error) {
	var record indexstore.SavedViewRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.SavedView(ctx, key, generation)
		return e
	})
	return record, found, err
}

// SavedViewRevision reads one exact retained view revision from the active
// generation. A run, a cursor, and a subscription all pin a revision rather
// than a coordinate, so this is what makes those pins checkable.
func (i *Indexer) SavedViewRevision(ctx context.Context, repository, eventID string) (indexstore.SavedViewRecord, bool, error) {
	var record indexstore.SavedViewRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.SavedViewRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

// ListSavedViews reads projected views from the active generation.
func (i *Indexer) ListSavedViews(ctx context.Context, query indexstore.SavedViewQuery) ([]indexstore.SavedViewRecord, error) {
	var records []indexstore.SavedViewRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListSavedViews(ctx, generation, query)
		return e
	})
	return records, err
}

// Dashboard reads the current projection of one dashboard from the active
// generation.
func (i *Indexer) Dashboard(ctx context.Context, key indexstore.DashboardKey) (indexstore.DashboardRecord, bool, error) {
	var record indexstore.DashboardRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Dashboard(ctx, key, generation)
		return e
	})
	return record, found, err
}

// ListDashboards reads projected dashboards from the active generation.
func (i *Indexer) ListDashboards(ctx context.Context, query indexstore.DashboardQuery) ([]indexstore.DashboardRecord, error) {
	var records []indexstore.DashboardRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListDashboards(ctx, generation, query)
		return e
	})
	return records, err
}

// ViewUserIntent reads one principal's projected intent about one view.
func (i *Indexer) ViewUserIntent(ctx context.Context, key indexstore.ViewUserIntentKey) (indexstore.ViewUserIntentRecord, bool, error) {
	var record indexstore.ViewUserIntentRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.ViewUserIntent(ctx, key, generation)
		return e
	})
	return record, found, err
}

// ListViewUserIntents reads projected intents from the active generation.
func (i *Indexer) ListViewUserIntents(ctx context.Context, query indexstore.ViewUserIntentQuery) ([]indexstore.ViewUserIntentRecord, error) {
	var records []indexstore.ViewUserIntentRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListViewUserIntents(ctx, generation, query)
		return e
	})
	return records, err
}

// Project reads the current projection of one project from the active
// generation.
func (i *Indexer) Project(ctx context.Context, key indexstore.ProjectKey) (indexstore.ProjectRecord, bool, error) {
	var record indexstore.ProjectRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Project(ctx, key, generation)
		return e
	})
	return record, found, err
}

// ListProjects reads projected projects from the active generation.
func (i *Indexer) ListProjects(ctx context.Context, query indexstore.ProjectQuery) ([]indexstore.ProjectRecord, error) {
	var records []indexstore.ProjectRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListProjects(ctx, generation, query)
		return e
	})
	return records, err
}

// ProjectHealth reads one project's folded health from the active generation.
func (i *Indexer) ProjectHealth(ctx context.Context, key indexstore.ProjectHealthKey) (indexstore.ProjectHealthProjectionRecord, bool, error) {
	var record indexstore.ProjectHealthProjectionRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.ProjectHealth(ctx, key, generation)
		return e
	})
	return record, found, err
}

// WorkflowConfiguration reads the current configuration for one scope from the
// active generation.
func (i *Indexer) WorkflowConfiguration(ctx context.Context, key indexstore.WorkflowConfigurationKey) (indexstore.WorkflowConfigurationRecord, bool, error) {
	var record indexstore.WorkflowConfigurationRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.WorkflowConfiguration(ctx, key, generation)
		return e
	})
	return record, found, err
}

// WorkflowConfigurationRevision reads one retained revision by exact event ID
// from the active generation.
func (i *Indexer) WorkflowConfigurationRevision(ctx context.Context, repository, eventID string) (indexstore.WorkflowConfigurationRecord, bool, error) {
	var record indexstore.WorkflowConfigurationRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.WorkflowConfigurationRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

// ListWorkflowConfigurations reads every current configuration in a repository
// from the active generation.
func (i *Indexer) ListWorkflowConfigurations(ctx context.Context, query indexstore.WorkflowConfigurationQuery) ([]indexstore.WorkflowConfigurationRecord, error) {
	var records []indexstore.WorkflowConfigurationRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListWorkflowConfigurations(ctx, generation, query)
		return e
	})
	return records, err
}

// Template reads the current projection for one template identity from the
// active generation.
func (i *Indexer) Template(ctx context.Context, key indexstore.TemplateKey) (indexstore.TemplateRecord, bool, error) {
	var record indexstore.TemplateRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Template(ctx, key, generation)
		return e
	})
	return record, found, err
}

// TemplateRevision reads one retained revision by exact event ID from the
// active generation. It is the read every exact template pin resolves through,
// and it never falls back to the current revision.
func (i *Indexer) TemplateRevision(ctx context.Context, repository, eventID string) (indexstore.TemplateRecord, bool, error) {
	var record indexstore.TemplateRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.TemplateRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

// ListTemplates reads current template projections from the active generation.
func (i *Indexer) ListTemplates(ctx context.Context, query indexstore.TemplateQuery) ([]indexstore.TemplateRecord, error) {
	var records []indexstore.TemplateRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListTemplates(ctx, generation, query)
		return e
	})
	return records, err
}

// Organization reads one organization projection from the active generation.
func (i *Indexer) Organization(ctx context.Context, key indexstore.OrganizationKey) (indexstore.OrganizationRecord, bool, error) {
	var record indexstore.OrganizationRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Organization(ctx, key, generation)
		return e
	})
	return record, found, err
}

// Team reads one team projection from the active generation.
func (i *Indexer) Team(ctx context.Context, key indexstore.TeamKey) (indexstore.TeamRecord, bool, error) {
	var record indexstore.TeamRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Team(ctx, key, generation)
		return e
	})
	return record, found, err
}

// RoleGrant reads one reduced grant from the active generation.
func (i *Indexer) RoleGrant(ctx context.Context, key indexstore.RoleGrantKey) (indexstore.RoleGrantRecord, bool, error) {
	var record indexstore.RoleGrantRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.RoleGrant(ctx, key, generation)
		return e
	})
	return record, found, err
}

// TeamSecurity reads one team's reduced security state from the active generation.
func (i *Indexer) TeamSecurity(ctx context.Context, key indexstore.TeamSecurityKey) (indexstore.TeamSecurityRecord, bool, error) {
	var record indexstore.TeamSecurityRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.TeamSecurity(ctx, key, generation)
		return e
	})
	return record, found, err
}

// TeamPolicyEvidence reads every team-policy projection for a repository from
// one transaction snapshot of the active generation.
func (i *Indexer) TeamPolicyEvidence(ctx context.Context, repository string, query indexstore.PermissionEvidenceQuery) (indexstore.TeamPolicySnapshot, error) {
	var snapshot indexstore.TeamPolicySnapshot
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		snapshot, e = tx.TeamPolicySnapshot(ctx, repository, generation, query)
		return e
	})
	return snapshot, err
}

// DiscoverEntityScopes reads the organization and team coordinates a
// repository's active projection generation has already proven, which is the
// input EntityQueryPlan needs to reach team- and grant-anchored evidence.
//
// It reports what is projected, not what is settled: a team whose ancestry has
// not been observed yet is still a coordinate whose grants must be fetched, and
// withholding it would make evidence gathering wait on the very evidence it is
// gathering.
func (i *Indexer) DiscoverEntityScopes(ctx context.Context, repository string) (EntityScopes, error) {
	snapshot, err := i.TeamPolicyEvidence(ctx, repository, indexstore.PermissionEvidenceQuery{})
	if err != nil {
		return EntityScopes{}, err
	}
	scopes := EntityScopes{
		Organizations: make([]string, 0, len(snapshot.Organizations)),
		Teams:         make([]string, 0, len(snapshot.Teams)+len(snapshot.TeamSecurity)),
	}
	for _, record := range snapshot.Organizations {
		scopes.Organizations = append(scopes.Organizations, record.Key.Coordinate)
	}
	for _, record := range snapshot.Teams {
		scopes.Teams = append(scopes.Teams, record.Key.Coordinate)
	}
	// A team's security operations arrive on the repository-anchored operation
	// stream and name their team directly, so a team can be known from its signed
	// security DAG before its own entity has been observed. Taking that as a
	// scope too means grant evidence is reachable in the round the operations
	// landed rather than the round after.
	for _, record := range snapshot.TeamSecurity {
		scopes.Teams = append(scopes.Teams, record.Key.Team)
	}
	scopes.Organizations = indexstore.SortedUniqueStrings(scopes.Organizations)
	scopes.Teams = indexstore.SortedUniqueStrings(scopes.Teams)
	return scopes, nil
}

func (i *Indexer) repositoryGate(repository string) *sync.RWMutex {
	value, _ := i.repos.LoadOrStore(repository, &sync.RWMutex{})
	return value.(*sync.RWMutex)
}

func (i *Indexer) ensureActiveGeneration(ctx context.Context, repository string) (string, error) {
	gate := i.repositoryGate(repository)
	gate.Lock()
	defer gate.Unlock()
	var active string
	var activeFound, liveFound bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		active, activeFound, err = tx.ActiveGeneration(ctx, repository)
		if err != nil || activeFound {
			return err
		}
		_, liveFound, err = tx.Generation(ctx, repository, liveGenerationID)
		return err
	}); err != nil {
		return "", err
	}
	if activeFound {
		return active, nil
	}
	err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if !liveFound {
			if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
				Repository: repository, GenerationID: liveGenerationID,
				Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory,
				InputSetDigest: indexstore.DigestBytes([]byte(repository + "\nlive-v1")),
				StartedAt:      time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, repository, liveGenerationID, "")
	})
	if err != nil {
		return "", err
	}
	return liveGenerationID, nil
}

// Task reads a task from the repository's active generation.
func (i *Indexer) Task(ctx context.Context, key indexstore.TaskKey) (indexstore.TaskRecord, bool, error) {
	var record indexstore.TaskRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		record, found, err = tx.Task(ctx, key, generation)
		return err
	})
	return record, found, err
}

// Memory reads one memory from the repository's active generation.
func (i *Indexer) Memory(ctx context.Context, key indexstore.MemoryKey) (indexstore.MemoryRecord, bool, error) {
	var record indexstore.MemoryRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		record, found, err = tx.Memory(ctx, key, generation)
		return err
	})
	return record, found, err
}

// Memories lists/searches memory projections in the active generation.
func (i *Indexer) Memories(ctx context.Context, query indexstore.MemoryQuery) ([]indexstore.MemoryRecord, error) {
	var output []indexstore.MemoryRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, query.Repository)
		if err != nil || !ok {
			return err
		}
		output, err = tx.ListMemories(ctx, generation, query)
		return err
	})
	return output, err
}

func (i *Indexer) Formula(ctx context.Context, key indexstore.FormulaKey) (indexstore.FormulaRecord, bool, error) {
	var record indexstore.FormulaRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Formula(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (i *Indexer) MoleculeRun(ctx context.Context, key indexstore.MoleculeRunKey) (indexstore.MoleculeRunRecord, bool, error) {
	var record indexstore.MoleculeRunRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.MoleculeRun(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (i *Indexer) GateState(ctx context.Context, key indexstore.GateKey) (indexstore.GateStateRecord, bool, error) {
	var record indexstore.GateStateRecord
	var found bool
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.GateState(ctx, key, generation)
		return e
	})
	return record, found, err
}

// RecallMemory resolves a canonical key within scope and owner in the active generation.
func (i *Indexer) RecallMemory(ctx context.Context, repository, key string, scope protocol.MemoryScope, scopeRef, owner string) (indexstore.MemoryRecord, bool, error) {
	records, err := i.Memories(ctx, indexstore.MemoryQuery{Repository: repository, Key: key, Scopes: []protocol.MemoryScope{scope}, ScopeRef: scopeRef, Owner: owner})
	if err != nil || len(records) == 0 {
		return indexstore.MemoryRecord{}, false, err
	}
	if len(records) != 1 {
		return indexstore.MemoryRecord{}, false, fmt.Errorf("%w: memory key resolved to %d active records", indexstore.ErrIntegrityViolation, len(records))
	}
	return records[0], true, nil
}

// Pending returns persisted pending operations from the active generation.
func (i *Indexer) Pending(ctx context.Context, key indexstore.TaskKey) ([]indexstore.PendingRecord, error) {
	var output []indexstore.PendingRecord
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !ok {
			return err
		}
		output, err = tx.Pending(ctx, key, generation)
		return err
	})
	return output, err
}
