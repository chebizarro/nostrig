package indexstore

import (
	"context"
	"time"
)

// Store is a transactional backend for durable inputs and disposable projections.
type Store interface {
	SchemaVersion(context.Context) (int, error)
	View(context.Context, func(ReadTx) error) error
	Write(context.Context, func(WriteTx) error) error
	Close() error
}

// ReadTx exposes deterministic reads from one backend transaction snapshot.
type ReadTx interface {
	ActiveGeneration(context.Context, string) (string, bool, error)
	ValidEvent(context.Context, string) (ValidEventRecord, bool, error)
	RejectedInput(context.Context, string) (RejectedInputRecord, bool, error)
	AuthorizationEvidence(context.Context, string) ([]AuthorizationEvidence, error)
	Quarantine(context.Context, string) (QuarantineRecord, bool, error)
	Task(context.Context, TaskKey, string) (TaskRecord, bool, error)
	Memory(context.Context, MemoryKey, string) (MemoryRecord, bool, error)
	ListMemories(context.Context, string, MemoryQuery) ([]MemoryRecord, error)
	Formula(context.Context, FormulaKey, string) (FormulaRecord, bool, error)
	ListFormulas(context.Context, string, FormulaQuery) (FormulaPage, error)
	MoleculeRun(context.Context, MoleculeRunKey, string) (MoleculeRunRecord, bool, error)
	ListMoleculeRuns(context.Context, string, MoleculeRunQuery) (MoleculeRunPage, error)
	GateState(context.Context, GateKey, string) (GateStateRecord, bool, error)
	Organization(context.Context, OrganizationKey, string) (OrganizationRecord, bool, error)
	ListOrganizations(context.Context, string, OrganizationQuery) ([]OrganizationRecord, error)
	Team(context.Context, TeamKey, string) (TeamRecord, bool, error)
	ListTeams(context.Context, string, TeamQuery) ([]TeamRecord, error)
	RoleGrant(context.Context, RoleGrantKey, string) (RoleGrantRecord, bool, error)
	ListRoleGrants(context.Context, string, RoleGrantQuery) ([]RoleGrantRecord, error)
	TeamSecurity(context.Context, TeamSecurityKey, string) (TeamSecurityRecord, bool, error)
	// WorkflowConfiguration returns the current configuration projected for one
	// scope in one generation.
	WorkflowConfiguration(context.Context, WorkflowConfigurationKey, string) (WorkflowConfigurationRecord, bool, error)
	// WorkflowConfigurationRevision returns one retained revision by exact
	// event ID. Retained revisions are what makes a pinned operation verifiable
	// after the configuration has moved on.
	WorkflowConfigurationRevision(context.Context, string, string, string) (WorkflowConfigurationRecord, bool, error)
	ListWorkflowConfigurations(context.Context, string, WorkflowConfigurationQuery) ([]WorkflowConfigurationRecord, error)
	// ListWorkflowConfigurationRevisions returns every retained revision for a
	// scope ordered by (created_at, event_id), so a fold sees the same input set
	// regardless of arrival order.
	ListWorkflowConfigurationRevisions(context.Context, string, WorkflowConfigurationQuery) ([]WorkflowConfigurationRecord, error)
	// Template returns the current projection for one logical template identity.
	Template(context.Context, TemplateKey, string) (TemplateRecord, bool, error)
	// TemplateRevision returns one retained revision by exact event ID. It is
	// the read that an exact provenance reference and an intake form pin both
	// resolve through, so it must stay answerable after the template has moved
	// on -- otherwise a later edit would decide what an already-signed request
	// meant.
	TemplateRevision(context.Context, string, string, string) (TemplateRecord, bool, error)
	ListTemplates(context.Context, string, TemplateQuery) ([]TemplateRecord, error)
	// ListTemplateRevisions returns every retained revision for a query ordered
	// by (created_at, event_id), so a fold sees the same input set regardless of
	// arrival order.
	ListTemplateRevisions(context.Context, string, TemplateQuery) ([]TemplateRecord, error)
	// Project returns the current projection for one logical project identity.
	Project(context.Context, ProjectKey, string) (ProjectRecord, bool, error)
	// ProjectRevision returns one retained revision by exact event ID. It stays
	// answerable after the project has moved on, which is what makes a health
	// update's pinned revision verifiable at replay time.
	ProjectRevision(context.Context, string, string, string) (ProjectRecord, bool, error)
	ListProjects(context.Context, string, ProjectQuery) ([]ProjectRecord, error)
	// ListProjectRevisions returns every retained revision for a query, ordered
	// by the same (created_at, event_id) total order replaceable resolution uses.
	ListProjectRevisions(context.Context, string, ProjectQuery) ([]ProjectRecord, error)
	// Customer returns the current customer directory projection. Exact revisions
	// remain retained so successor CAS and relay replay are independently verifiable.
	Customer(context.Context, CustomerKey, string) (CustomerRecord, bool, error)
	CustomerRevision(context.Context, string, string, string) (CustomerRecord, bool, error)
	ListCustomers(context.Context, string, CustomerQuery) ([]CustomerRecord, error)
	ListCustomerRevisions(context.Context, string, CustomerQuery) ([]CustomerRecord, error)
	SLAPolicy(context.Context, string, string) (SLAPolicyRecord, bool, error)
	SLAPolicyRevision(context.Context, string, string, string) (SLAPolicyRecord, bool, error)
	ListSLAPolicyRevisions(context.Context, string, SLAPolicyQuery) ([]SLAPolicyRecord, error)
	// AbuseBudget returns the current owner-signed ceiling table, and
	// AbuseBudgetRevision one exact retained revision. An absent row means the
	// repository declared no budget, which is never the same as a budget of zero.
	AbuseBudget(context.Context, string, string) (AbuseBudgetRecord, bool, error)
	AbuseBudgetRevision(context.Context, string, string, string) (AbuseBudgetRecord, bool, error)
	ListAbuseBudgetRevisions(context.Context, string, AbuseBudgetQuery) ([]AbuseBudgetRecord, error)
	// RetentionPolicy returns the current owner-signed retention window table,
	// and RetentionPolicyRevision one exact retained revision. An absent row
	// means the repository declared no retention policy, which means keep
	// everything forever -- never a default window.
	RetentionPolicy(context.Context, string, string) (RetentionPolicyRecord, bool, error)
	RetentionPolicyRevision(context.Context, string, string, string) (RetentionPolicyRecord, bool, error)
	ListRetentionPolicyRevisions(context.Context, string, RetentionPolicyQuery) ([]RetentionPolicyRecord, error)
	// Policy returns the current owner-signed repository policy projection for a
	// repository, and PolicyRevision one exact retained revision. An absent
	// projection means the workspace has not settled a policy, which a freshness
	// check must refuse rather than treat as an absence of policy.
	Policy(context.Context, string, string) (PolicyRecord, bool, error)
	PolicyRevision(context.Context, string, string, string) (PolicyRecord, bool, error)
	ListPolicyRevisions(context.Context, string, PolicyQuery) ([]PolicyRecord, error)
	// PolicyRevisionFloor returns the durable newest-policy watermark for one
	// repository. It is deliberately not generation-scoped: it survives rebuild
	// and generation swap so "current policy" cannot move backwards.
	PolicyRevisionFloor(context.Context, string) (PolicyRevisionFloorRecord, bool, error)
	IdentityAuthority(context.Context, string, string) (IdentityAuthorityRecord, bool, error)
	IdentityAuthorityRevision(context.Context, string, string, string) (IdentityAuthorityRecord, bool, error)
	ListIdentityAuthorityRevisions(context.Context, string, IdentityAuthorityQuery) ([]IdentityAuthorityRecord, error)
	IdentityBinding(context.Context, IdentityBindingKey, string) (IdentityBindingRecord, bool, error)
	IdentityBindingRevision(context.Context, string, string, string) (IdentityBindingRecord, bool, error)
	ListIdentityBindings(context.Context, string, IdentityBindingQuery) ([]IdentityBindingRecord, error)
	ListIdentityBindingRevisions(context.Context, string, IdentityBindingQuery) ([]IdentityBindingRecord, error)
	RoutingRules(context.Context, string, string) (RoutingRulesRecord, bool, error)
	RoutingRulesRevision(context.Context, string, string, string) (RoutingRulesRecord, bool, error)
	ListRoutingRulesRevisions(context.Context, string, RoutingRulesQuery) ([]RoutingRulesRecord, error)
	ConversationOrigins(context.Context, string, string) (ConversationOriginsRecord, bool, error)
	ConversationOriginsRevision(context.Context, string, string, string) (ConversationOriginsRecord, bool, error)
	ListConversationOriginsRevisions(context.Context, string, ConversationOriginsQuery) ([]ConversationOriginsRecord, error)
	ConversationProjection(context.Context, ConversationTargetKey, string) (ConversationProjectionRecord, bool, error)
	ListConversationProjections(context.Context, string, ConversationProjectionQuery) ([]ConversationProjectionRecord, error)
	// Cycle returns the current projection for one logical cycle identity.
	Cycle(context.Context, CycleKey, string) (CycleRecord, bool, error)
	// CycleRevision returns one retained cycle revision by exact event ID. It
	// stays answerable after the cycle has moved on, which is what makes a
	// successor's pinned predecessor revision verifiable at replay time.
	CycleRevision(context.Context, string, string, string) (CycleRecord, bool, error)
	ListCycles(context.Context, string, CycleQuery) ([]CycleRecord, error)
	// ListCycleRevisions returns every retained revision for a query, ordered by
	// the same (created_at, event_id) total order replaceable resolution uses.
	ListCycleRevisions(context.Context, string, CycleQuery) ([]CycleRecord, error)
	// SavedView returns the current projection for one logical view identity.
	SavedView(context.Context, SavedViewKey, string) (SavedViewRecord, bool, error)
	// SavedViewRevision returns one retained view revision by exact event ID. It
	// stays answerable after the view has moved on, which is what makes a run or
	// a subscription pinned to an exact revision verifiable later.
	SavedViewRevision(context.Context, string, string, string) (SavedViewRecord, bool, error)
	ListSavedViews(context.Context, string, SavedViewQuery) ([]SavedViewRecord, error)
	// ListSavedViewRevisions returns every retained revision for a query,
	// ordered by the same (created_at, event_id) total order replaceable
	// resolution uses, so a fold sees one input set whatever the arrival order.
	ListSavedViewRevisions(context.Context, string, SavedViewQuery) ([]SavedViewRecord, error)
	// Dashboard returns the current projection for one logical dashboard
	// identity, and DashboardRevision one exact retained revision by event ID —
	// the revision a render or a carried result pins.
	Dashboard(context.Context, DashboardKey, string) (DashboardRecord, bool, error)
	DashboardRevision(context.Context, string, string, string) (DashboardRecord, bool, error)
	ListDashboards(context.Context, string, DashboardQuery) ([]DashboardRecord, error)
	// ListDashboardRevisions returns every retained revision for a query,
	// ordered by the same (created_at, event_id) total order replaceable
	// resolution uses, so a fold sees one input set whatever the arrival order.
	ListDashboardRevisions(context.Context, string, DashboardQuery) ([]DashboardRecord, error)
	// AppRegistration returns the current projection for one app identity, and
	// AppRegistrationRevision one exact retained revision by event ID — the
	// revision an installation pins.
	AppRegistration(context.Context, AppRegistrationKey, string) (AppRegistrationRecord, bool, error)
	AppRegistrationRevision(context.Context, string, string, string) (AppRegistrationRecord, bool, error)
	ListAppRegistrations(context.Context, string, AppRegistrationQuery) ([]AppRegistrationRecord, error)
	// ListAppRegistrationRevisions returns every retained revision for a query,
	// ordered by the same (created_at, event_id) total order replaceable
	// resolution uses, so a fold sees one input set whatever the arrival order.
	ListAppRegistrationRevisions(context.Context, string, AppRegistrationQuery) ([]AppRegistrationRecord, error)
	// ViewUserIntent returns the current projection of one principal's intent
	// about one view.
	ViewUserIntent(context.Context, ViewUserIntentKey, string) (ViewUserIntentRecord, bool, error)
	ViewUserIntentRevision(context.Context, string, string, string) (ViewUserIntentRecord, bool, error)
	ListViewUserIntents(context.Context, string, ViewUserIntentQuery) ([]ViewUserIntentRecord, error)
	ListViewUserIntentRevisions(context.Context, string, ViewUserIntentQuery) ([]ViewUserIntentRecord, error)
	// IntakeRequestRevision returns one retained intake request revision by
	// exact event ID. It stays answerable after the request has been
	// republished, which is what makes a triage decision's pinned revision
	// resolvable rather than guessed.
	IntakeRequestRevision(context.Context, string, string, string) (IntakeRequestRecord, bool, error)
	// ListIntakeRequestRevisions returns retained request revisions ordered by
	// the same (created_at, event_id) total order replaceable resolution uses.
	ListIntakeRequestRevisions(context.Context, string, IntakeRequestQuery) ([]IntakeRequestRecord, error)
	// IntakeTriage returns the folded projection of one intake.
	IntakeTriage(context.Context, IntakeRequestKey, string) (IntakeTriageRecord, bool, error)
	// ListIntakeTriage lists folded intakes. The query must state which
	// dispositions it wants; see IntakeDispositionFilter for why there is no
	// default.
	ListIntakeTriage(context.Context, string, IntakeRequestQuery) ([]IntakeTriageRecord, error)
	// IntakeConfiguration returns the current owner-signed configuration.
	IntakeConfiguration(context.Context, string, string) (IntakeConfigurationRecord, bool, error)
	// IntakeConfigurationRevision returns one retained configuration revision by
	// exact event ID, so a request's pinned window stays answerable after the
	// owner has changed it.
	IntakeConfigurationRevision(context.Context, string, string, string) (IntakeConfigurationRecord, bool, error)
	ListIntakeConfigurationRevisions(context.Context, string, IntakeConfigurationQuery) ([]IntakeConfigurationRecord, error)
	// ListIntakeDecisionsByPin returns the decisions that pinned one exact
	// intake revision, so a revision arriving can release the decisions waiting
	// on it without scanning the repository.
	ListIntakeDecisionsByPin(context.Context, string, string, string) ([]IntakeDecisionRecord, error)
	// ListIntakeRequestRevisionsByFormTemplate returns the retained request
	// revisions that pinned one exact form-definition revision.
	//
	// It exists so a template arriving after the requests that named it can
	// release exactly those, by index lookup, instead of forcing a
	// repository-wide rescan. The asymmetry with the intake side is deliberate:
	// anybody may submit a request, so a per-arrival scan there is a cost an
	// outsider could inflict on purpose, whereas only an administrative signer
	// can publish a template.
	ListIntakeRequestRevisionsByFormTemplate(context.Context, string, string, string) ([]IntakeRequestRecord, error)
	// ListIntakeDecisions returns retained triage decisions.
	ListIntakeDecisions(context.Context, string, IntakeDecisionQuery) ([]IntakeDecisionRecord, error)
	// IntakePolicySnapshot returns the policy revision this generation derived
	// intake admission against.
	IntakePolicySnapshot(context.Context, string, string) (IntakePolicySnapshot, bool, error)
	// NotificationPreferences returns the current projection of one principal's
	// preference document.
	NotificationPreferences(context.Context, NotificationPreferencesKey, string) (NotificationPreferencesRecord, bool, error)
	NotificationPreferencesRevision(context.Context, string, string, string) (NotificationPreferencesRecord, bool, error)
	ListNotificationPreferences(context.Context, string, NotificationPreferencesQuery) ([]NotificationPreferencesRecord, error)
	ListNotificationPreferencesRevisions(context.Context, string, NotificationPreferencesQuery) ([]NotificationPreferencesRecord, error)
	// InboxState returns the current projection of one bucket of one
	// principal's inbox.
	InboxState(context.Context, InboxStateKey, string) (InboxStateRecord, bool, error)
	InboxStateRevision(context.Context, string, string, string) (InboxStateRecord, bool, error)
	ListInboxStates(context.Context, string, InboxStateQuery) ([]InboxStateRecord, error)
	ListInboxStateRevisions(context.Context, string, InboxStateQuery) ([]InboxStateRecord, error)
	// NotificationItem returns one coalesced inbox item by idempotency key.
	NotificationItem(context.Context, NotificationDeliveryKey, string) (NotificationItemRecord, bool, error)
	// ListNotificationItems returns items in the frozen cursor order, which is
	// the order an inbox is read and paged in.
	ListNotificationItems(context.Context, string, NotificationItemQuery) ([]NotificationItemRecord, error)
	// NotificationDeliveryRevision returns one retained inner delivery by exact
	// event ID. It stays answerable after coalescing, which is what makes a
	// duplicate wrap visibly a duplicate.
	NotificationDeliveryRevision(context.Context, string, string, string) (NotificationDeliveryRecord, bool, error)
	ListNotificationDeliveryRevisions(context.Context, string, NotificationDeliveryQuery) ([]NotificationDeliveryRecord, error)
	// ListNotificationSources returns the worker's source feed, in arrival order
	// when AfterSequence is set and semantic order otherwise.
	ListNotificationSources(context.Context, string, NotificationSourceQuery) ([]NotificationSourceRecord, error)
	// NotificationWorkerCursor returns how far one worker identity has derived.
	NotificationWorkerCursor(context.Context, string, string, string) (NotificationWorkerCursor, bool, error)
	// ListNotificationPendingDerivations returns work that could not be settled.
	ListNotificationPendingDerivations(context.Context, string, NotificationPendingQuery) ([]NotificationPendingDerivation, error)
	// ListNotificationAdapterJobs returns adapter work, optionally only what is
	// due.
	ListNotificationAdapterJobs(context.Context, string, NotificationAdapterQuery) ([]NotificationAdapterJob, error)
	// ProjectHealth returns one project's folded health.
	ProjectHealth(context.Context, ProjectHealthKey, string) (ProjectHealthProjectionRecord, bool, error)
	// ListProjectHealthUpdates returns retained health updates in (created_at,
	// event_id) order.
	ListProjectHealthUpdates(context.Context, string, ProjectHealthQuery) ([]ProjectHealthRecord, error)
	// TeamPolicySnapshot returns every team-policy projection an authorization
	// decision may consult, from one transaction snapshot.
	TeamPolicySnapshot(context.Context, string, string, PermissionEvidenceQuery) (TeamPolicySnapshot, error)
	ListExpiredWisps(context.Context, string, string, time.Time) ([]MoleculeRunRecord, error)
	ListImportContributions(context.Context, string, ImportContributionQuery) (ImportContributionPage, error)
	ListComments(context.Context, TaskKey, string, CommentQuery) ([]CommentProjection, error)
	RepositoryProjectionSnapshot(context.Context, string, string) (RepositoryProjectionSnapshot, error)
	ListReplayInputs(context.Context, ReplayQuery) ([]ReplayInput, error)
	// ListValidEvents returns retained durable history in (created_at, event_id)
	// order, independent of whether this workspace ever authorized it. See
	// ValidEventQuery for why that independence is the point.
	ListValidEvents(context.Context, string, ValidEventQuery) ([]ValidEventRecord, error)
	// ListValidEventObservations returns the independent relay provenance of the
	// same page ListValidEvents would return for the same query.
	//
	// Per-event relay provenance was previously write-only: a workspace recorded
	// which relay served which event and had no way to read it back, so it could
	// not state its own coverage evidence at event granularity. The page is keyed
	// by the event cursor rather than the observation count, so one event's
	// observations are never split across two pages.
	ListValidEventObservations(context.Context, string, ValidEventQuery) ([]ValidEventObservation, error)
	ListTaskAuditInputs(context.Context, TaskKey, string) ([]TaskAuditInput, error)
	ListTaskActivity(context.Context, string, string, int) ([]TaskActivityRecord, error)
	QueryTasks(context.Context, string, TaskQuery) (TaskPage, error)
	ResolveTaskIdentifier(context.Context, string, string, string) (TaskKey, bool, error)
	Hierarchy(context.Context, string, HierarchyQuery) (HierarchyPage, error)
	DisplayAliasReservation(context.Context, string, string) (DisplayAliasReservation, bool, error)
	CountTasks(context.Context, string, TaskQuery) (uint64, error)
	SearchTasks(context.Context, string, SearchQuery) (SearchPage, error)
	ListDuplicates(context.Context, string, DuplicateQuery) (DuplicatePage, error)
	ScanDuplicateCandidates(context.Context, string, DuplicateCandidateQuery) (DuplicateCandidatePage, error)
	ListCheckpointCandidates(context.Context, TaskKey) ([]CheckpointCandidate, error)
	ListMemorySnapshotCandidates(context.Context, MemoryKey) ([]MemorySnapshotCandidate, error)
	Pending(context.Context, TaskKey, string) ([]PendingRecord, error)
	Coverage(context.Context, string) ([]Coverage, error)
	OpenGaps(context.Context, string) ([]CoverageGap, error)
	Cursor(context.Context, CursorKey) (RelayCursor, bool, error)
	Generation(context.Context, string, string) (GenerationRecord, bool, error)
}

// WriteTx atomically mutates durable inputs, evidence, or whole projections.
type WriteTx interface {
	PutRejectedInput(context.Context, RejectedInputRecord) (bool, error)
	ObserveRejectedInput(context.Context, RejectedInputObservation) error
	PutValidEvent(context.Context, ValidEventRecord) (bool, error)
	ObserveValidEvent(context.Context, ValidEventObservation) error
	PutAuthorizationEvidence(context.Context, AuthorizationEvidence) error
	SetDisposition(context.Context, DispositionRecord) error
	SetQuarantine(context.Context, QuarantineRecord) error
	ClearQuarantine(context.Context, string) error
	PutCheckpointCandidate(context.Context, CheckpointCandidate) error
	PutMemorySnapshotCandidate(context.Context, MemorySnapshotCandidate) error
	PutMemoryDerivedMetadata(context.Context, MemoryDerivedMetadata) error

	// ReplaceTaskProjection is the only task-projection mutation. It replaces
	// the task row and all frontier, conflict, dependency, and pending children.
	ReplaceTaskProjection(context.Context, TaskRecord, uint64) (uint64, error)
	// ReplaceMemoryProjection atomically replaces the projection and all child indexes.
	ReplaceMemoryProjection(context.Context, MemoryRecord, uint64) (uint64, error)
	ReplaceFormulaProjection(context.Context, FormulaRecord, uint64) (uint64, error)
	ReplaceMoleculeRunProjection(context.Context, MoleculeRunRecord, uint64) (uint64, error)
	ReplaceGateStateProjection(context.Context, GateStateRecord, uint64) (uint64, error)
	ReplaceOrganizationProjection(context.Context, OrganizationRecord, uint64) (uint64, error)
	ReplaceTeamProjection(context.Context, TeamRecord, uint64) (uint64, error)
	ReplaceRoleGrantProjection(context.Context, RoleGrantRecord, uint64) (uint64, error)
	ReplaceTeamSecurityProjection(context.Context, TeamSecurityRecord, uint64) (uint64, error)
	// PutWorkflowConfigurationRevision retains one authorized revision. It is
	// idempotent on the exact event ID: re-ingesting the same bytes is not a
	// second revision.
	PutWorkflowConfigurationRevision(context.Context, WorkflowConfigurationRecord) error
	ReplaceWorkflowConfigurationProjection(context.Context, WorkflowConfigurationRecord, uint64) (uint64, error)
	// PutTemplateRevision retains one authorized template revision. It is
	// idempotent on the exact event ID: re-ingesting the same bytes is not a
	// second revision.
	PutTemplateRevision(context.Context, TemplateRecord) error
	ReplaceTemplateProjection(context.Context, TemplateRecord, uint64) (uint64, error)
	// PutProjectRevision retains one authorized project revision. It is keyed by
	// its own event ID, so a repeated ingest of the same bytes updates only the
	// completeness qualification the fold owns.
	PutProjectRevision(context.Context, ProjectRecord) error
	ReplaceProjectProjection(context.Context, ProjectRecord, uint64) (uint64, error)
	PutCustomerRevision(context.Context, CustomerRecord) error
	ReplaceCustomerProjection(context.Context, CustomerRecord, uint64) (uint64, error)
	PutSLAPolicyRevision(context.Context, SLAPolicyRecord) error
	ReplaceSLAPolicyProjection(context.Context, SLAPolicyRecord, uint64) (uint64, error)
	PutAbuseBudgetRevision(context.Context, AbuseBudgetRecord) error
	ReplaceAbuseBudgetProjection(context.Context, AbuseBudgetRecord, uint64) (uint64, error)
	PutRetentionPolicyRevision(context.Context, RetentionPolicyRecord) error
	ReplaceRetentionPolicyProjection(context.Context, RetentionPolicyRecord, uint64) (uint64, error)
	// PutPolicyRevision retains one authorized repository-policy revision. It is
	// idempotent on the exact event ID.
	PutPolicyRevision(context.Context, PolicyRecord) error
	ReplacePolicyProjection(context.Context, PolicyRecord, uint64) (uint64, error)
	// AdvancePolicyRevisionFloor raises the durable floor to candidate when it
	// is newer than the stored floor, and returns the resulting floor. It never
	// lowers the floor, so a replayed older revision cannot reopen a rollback.
	AdvancePolicyRevisionFloor(context.Context, PolicyRevisionFloorRecord) (PolicyRevisionFloorRecord, error)
	PutIdentityAuthorityRevision(context.Context, IdentityAuthorityRecord) error
	ReplaceIdentityAuthorityProjection(context.Context, IdentityAuthorityRecord, uint64) (uint64, error)
	PutIdentityBindingRevision(context.Context, IdentityBindingRecord) error
	ReplaceIdentityBindingProjection(context.Context, IdentityBindingRecord, uint64) (uint64, error)
	PutRoutingRulesRevision(context.Context, RoutingRulesRecord) error
	ReplaceRoutingRulesProjection(context.Context, RoutingRulesRecord, uint64) (uint64, error)
	PutConversationOriginsRevision(context.Context, ConversationOriginsRecord) error
	ReplaceConversationOriginsProjection(context.Context, ConversationOriginsRecord, uint64) (uint64, error)
	ReplaceConversationProjection(context.Context, ConversationProjectionRecord, uint64) (uint64, error)
	// PutCycleRevision retains one authorized cycle revision. It is keyed by its
	// own event ID, so a repeated ingest of the same bytes updates only the
	// completeness qualification the fold owns.
	PutCycleRevision(context.Context, CycleRecord) error
	ReplaceCycleProjection(context.Context, CycleRecord, uint64) (uint64, error)
	// PutSavedViewRevision retains one authorized saved-view revision, keyed by
	// its own event ID, so a repeated ingest of the same bytes updates only the
	// completeness qualification the fold owns.
	PutSavedViewRevision(context.Context, SavedViewRecord) error
	ReplaceSavedViewProjection(context.Context, SavedViewRecord, uint64) (uint64, error)
	// PutDashboardRevision retains one authorized dashboard revision, keyed by
	// its own event ID, so a repeated ingest of the same bytes updates only the
	// completeness qualification the fold owns.
	PutDashboardRevision(context.Context, DashboardRecord) error
	ReplaceDashboardProjection(context.Context, DashboardRecord, uint64) (uint64, error)
	// PutAppRegistrationRevision retains one authorized app-registration
	// revision, keyed by its own event ID, so a repeated ingest of the same
	// bytes updates only the completeness qualification the fold owns.
	PutAppRegistrationRevision(context.Context, AppRegistrationRecord) error
	ReplaceAppRegistrationProjection(context.Context, AppRegistrationRecord, uint64) (uint64, error)
	// PutIntakeRequestRevision retains one authorized intake request revision,
	// keyed by its own event ID, so a repeated ingest of the same bytes updates
	// only the completeness qualification the fold owns.
	PutIntakeRequestRevision(context.Context, IntakeRequestRecord) error
	// ReplaceIntakeTriageProjection replaces one folded intake under CAS.
	ReplaceIntakeTriageProjection(context.Context, IntakeTriageRecord, uint64) (uint64, error)
	// PutIntakeConfigurationRevision retains one authorized configuration
	// revision.
	PutIntakeConfigurationRevision(context.Context, IntakeConfigurationRecord) error
	ReplaceIntakeConfigurationProjection(context.Context, IntakeConfigurationRecord, uint64) (uint64, error)
	// PutIntakeDecision retains one authorized triage decision with the
	// disposition the fold gave it.
	PutIntakeDecision(context.Context, IntakeDecisionRecord) error
	// PutIntakePolicySnapshotIfAbsent installs a snapshot only when the
	// generation has none. It is the first-use path, where two concurrent
	// ingests could otherwise resolve two different revisions and leave one
	// generation judged under both.
	PutIntakePolicySnapshotIfAbsent(context.Context, IntakePolicySnapshot) error
	// PutIntakePolicySnapshot records the exact policy revision one intake
	// projection pass derived admission against. It is written once per
	// generation per repository so admission cannot differ within a generation.
	PutIntakePolicySnapshot(context.Context, IntakePolicySnapshot) error
	// PutViewUserIntentRevision retains one authorized intent revision.
	PutViewUserIntentRevision(context.Context, ViewUserIntentRecord) error
	ReplaceViewUserIntentProjection(context.Context, ViewUserIntentRecord, uint64) (uint64, error)
	// PutNotificationPreferencesRevision retains one authorized preference
	// revision, keyed by its own event ID.
	PutNotificationPreferencesRevision(context.Context, NotificationPreferencesRecord) error
	ReplaceNotificationPreferencesProjection(context.Context, NotificationPreferencesRecord, uint64) (uint64, error)
	// PutInboxStateRevision retains one authorized inbox revision.
	PutInboxStateRevision(context.Context, InboxStateRecord) error
	ReplaceInboxStateProjection(context.Context, InboxStateRecord, uint64) (uint64, error)
	// PutNotificationDeliveryRevision retains one inner delivery rumor. It is
	// immutable and idempotent on the exact event ID: re-receiving one gift wrap
	// is not a second delivery.
	PutNotificationDeliveryRevision(context.Context, NotificationDeliveryRecord) error
	// ReplaceNotificationItemProjection replaces one coalesced inbox item.
	ReplaceNotificationItemProjection(context.Context, NotificationItemRecord, uint64) (uint64, error)
	// PutNotificationSource records one authoritative event a rule may derive
	// from. It is idempotent on the event ID: the same source observed twice is
	// one source.
	PutNotificationSource(context.Context, NotificationSourceRecord) error
	// ReplaceNotificationWorkerCursor advances a worker cursor under CAS, so two
	// workers sharing one identity cannot both believe they own the position.
	ReplaceNotificationWorkerCursor(context.Context, NotificationWorkerCursor, uint64) (uint64, error)
	// PutNotificationPendingDerivation records unsettled work, and
	// ClearNotificationPendingDerivation removes it once it settles.
	PutNotificationPendingDerivation(context.Context, NotificationPendingDerivation) error
	ClearNotificationPendingDerivation(context.Context, string, string, string, string) error
	// PutNotificationAdapterJob stages or updates one adapter delivery stream.
	PutNotificationAdapterJob(context.Context, NotificationAdapterJob) error
	// PutProjectHealthUpdate retains one authorized health update.
	PutProjectHealthUpdate(context.Context, ProjectHealthRecord) error
	ReplaceProjectHealthProjection(context.Context, ProjectHealthProjectionRecord, uint64) (uint64, error)
	// ReserveDisplayAlias atomically serializes root collisions and sibling
	// ordinals outside disposable projection generations.
	ReserveDisplayAlias(context.Context, DisplayAliasRequest) (DisplayAliasReservation, error)

	PutCoverage(context.Context, Coverage) error
	OpenGap(context.Context, CoverageGap) error
	CloseGap(context.Context, string, time.Time) error
	PutCursor(context.Context, RelayCursor) error

	// DeleteRetainedEvents removes retained history and the evidence keyed to
	// it. It is the ONLY write that destroys durable inputs, and it exists for
	// index compaction alone.
	//
	// Every other write in this interface treats retained events as permanent,
	// which is what lets a rebuild be a pure function of them. A caller reaching
	// for this one is asserting that it has already proved the events are not
	// needed by any current projection; the store enforces only that they are
	// not checkpoint seeds and not another repository's.
	DeleteRetainedEvents(context.Context, string, []string) (int, error)

	CreateGeneration(context.Context, GenerationRecord) error
	// ResetGeneration clears only disposable staging projections. Durable raw,
	// authorization, cursor, coverage, and gap evidence must be retained.
	ResetGeneration(context.Context, string, string) error
	MarkGenerationFailed(context.Context, string, string, string) error
	// FinalizeGeneration records the final deterministic input/comparison evidence
	// while the generation is still staging.
	FinalizeGeneration(context.Context, GenerationRecord) error
	// ActivateGeneration atomically swaps a repository's active generation and
	// fails if expectedActive no longer matches.
	ActivateGeneration(context.Context, string, string, string) error
}
