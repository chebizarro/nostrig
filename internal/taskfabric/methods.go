package taskfabric

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// ResourceExpectation describes which repository-scoped resource a method
// resolves before its handler is invoked.
type ResourceExpectation string

const (
	ResourceTaskCreate ResourceExpectation = "task-create"
	ResourceTask       ResourceExpectation = "task"
	ResourceTaskSet    ResourceExpectation = "task-set"
	ResourceQueue      ResourceExpectation = "queue"
	ResourceQueueTask  ResourceExpectation = "queue-task"
	ResourceMemory     ResourceExpectation = "memory"
	ResourceFormula    ResourceExpectation = "formula"
	ResourceMolecule   ResourceExpectation = "molecule"
	ResourceGate       ResourceExpectation = "gate"
	ResourceImport     ResourceExpectation = "import"

	ResourceWorkflow ResourceExpectation = "workflow"

	// ResourceTemplate covers the template family. A template is scoped to a
	// team or to a teamless repository, exactly as a workflow configuration is,
	// so the registry treats it as one resource and the scope check happens
	// against the signed entity rather than against a second resource name.
	ResourceTemplate ResourceExpectation = "template"

	// ResourceProject covers projects, initiatives, and milestones. They share
	// one resource because they share one payload, one authority rule, and one
	// repository anchor; only the parent rules differ, and those are the
	// contract's business rather than the registry's.
	ResourceProject             ResourceExpectation = "project"
	ResourceCustomer            ResourceExpectation = "customer"
	ResourceConversation        ResourceExpectation = "conversation"
	ResourceConversationOrigins ResourceExpectation = "conversation-origins"
	ResourceSLAPolicy           ResourceExpectation = "sla-policy"
	ResourceAbuseBudget         ResourceExpectation = "abuse-budget"
	ResourceRetentionPolicy     ResourceExpectation = "retention-policy"
	ResourceCompaction          ResourceExpectation = "compaction"
	ResourceIdentityAuthority   ResourceExpectation = "identity-authority"
	ResourceIdentityBinding     ResourceExpectation = "identity-binding"
	ResourceRoutingRules        ResourceExpectation = "routing-rules"

	// ResourceCycle covers the timebox cycle family. A cycle is scoped to a team
	// or to a teamless repository, exactly as a workflow configuration is, so the
	// registry treats it as one resource and the scope check happens against the
	// signed entity rather than against a second resource name.
	ResourceCycle ResourceExpectation = "cycle"

	// ResourceSavedView covers the saved-view family. A view is scoped to one
	// principal, one team, or one repository, and the scope lives inside the
	// signed identity, so the registry treats it as one resource and the scope
	// check happens against the entity rather than against a second name.
	ResourceSavedView ResourceExpectation = "saved-view"
	// ResourceDashboard covers the dashboard family, which follows the
	// saved-view scope model: the scope lives inside the signed identity, so
	// the registry treats it as one resource and the scope check happens
	// against the entity.
	ResourceDashboard ResourceExpectation = "dashboard"
	// ResourceAppRegistration covers the app family. The repository lives
	// inside the signed identity, so the registry treats it as one resource and
	// the scope check happens against the entity rather than against a second
	// name.
	ResourceAppRegistration ResourceExpectation = "app-registration"
	// ResourceViewIntent is one principal's own favorite or subscription about a
	// view. It is a separate resource because it answers to different authority:
	// the owner's, and nobody else's.
	ResourceViewIntent ResourceExpectation = "view-intent"

	// ResourceNotificationPreferences is one principal's own statement about
	// what they want to be told, and ResourceInbox what they have done about the
	// notifications they were told. They are separate resources for the same
	// reason the view pair is: they answer to one authority -- the owner's -- but
	// choosing what to receive and marking something read are different acts, and
	// a grant scoping one must not admit the other.
	ResourceNotificationPreferences ResourceExpectation = "notification-preferences"
	ResourceInbox                   ResourceExpectation = "inbox"
	// ResourceNotificationDelivery is a worker-signed delivery to somebody
	// else. It is a separate resource from the two above because it answers to
	// the opposite authority: those are a principal acting on their own state,
	// this is a machine acting on somebody's behalf.
	ResourceNotificationDelivery ResourceExpectation = "notification-delivery"

	// ResourceIntake is one submitted request, and ResourceTriage a decision
	// about one. They are separate resources because they answer to opposite
	// authority: submitting is the one act in this system a principal performs
	// with no grant at all, and deciding somebody else's request is an
	// authorized act a grant has to admit.
	ResourceIntake ResourceExpectation = "intake"
	ResourceTriage ResourceExpectation = "triage"

	ResourceOrganization ResourceExpectation = "organization"
	ResourceTeam         ResourceExpectation = "team"
	ResourceRoleGrant    ResourceExpectation = "role-grant"
)

// RevisionExpectation records which optimistic-concurrency revision, if any,
// is expected in base_event_id.
type RevisionExpectation string

const (
	RevisionNone  RevisionExpectation = "none"
	RevisionTask  RevisionExpectation = "task"
	RevisionQueue RevisionExpectation = "queue"
)

type ParameterExpectations struct {
	Required []string
	Optional []string
}

type FieldAuthorization struct {
	Role                  Role
	AllowedFields         []string
	DeniedFields          []string
	RequireAssignee       bool
	AllowUnassigned       bool
	EnforceWorkerIdentity bool
}

type MutationKind string

const (
	MutationNone     MutationKind = ""
	MutationTask     MutationKind = "task"
	MutationQueue    MutationKind = "queue"
	MutationComment  MutationKind = "comment"
	MutationMemory   MutationKind = "memory"
	MutationFormula  MutationKind = "formula"
	MutationMolecule MutationKind = "molecule"
	MutationGate     MutationKind = "gate"
	MutationImport   MutationKind = "import"
	// MutationTeamPolicy covers every caller-signed organization, team, and
	// grant publication. Its authority, CAS, current frontier, expiry, and
	// recipient set all depend on evidence that only exists at submission time,
	// so nothing in this kind is ever offline-queueable.
	MutationTeamPolicy MutationKind = "team-policy"
	// MutationWorkflowConfiguration is the caller-signed workflow-configuration
	// publication. Its CAS basis is the projected current revision, which only
	// exists at submission time, so it is never offline-queueable either.
	MutationWorkflowConfiguration MutationKind = "workflow-configuration"
	// MutationTemplate is the caller-signed template publication. Its CAS basis
	// is the projected current revision, which only exists at submission time,
	// so it is never offline-queueable.
	MutationTemplate MutationKind = "template"
	// MutationProject is the caller-signed project, initiative, and milestone
	// publication. Its CAS basis is the projected current revision, so it is
	// never offline-queueable.
	MutationProject             MutationKind = "project"
	MutationCustomer            MutationKind = "customer"
	MutationConversation        MutationKind = "conversation"
	MutationConversationOrigins MutationKind = "conversation-origins"
	MutationSLAPolicy           MutationKind = "sla-policy"
	MutationAbuseBudget         MutationKind = "abuse-budget"
	MutationRetentionPolicy     MutationKind = "retention-policy"
	// MutationCompaction is one caller-signed compaction record. It is the only
	// mutation in this registry whose subject is the corpus itself.
	MutationCompaction        MutationKind = "compaction"
	MutationIdentityAuthority MutationKind = "identity-authority"
	MutationIdentityBinding   MutationKind = "identity-binding"
	MutationRoutingRules      MutationKind = "routing-rules"
	// MutationCycle is the caller-signed cycle publication. Its CAS basis is the
	// projected current revision and, for anything past the first cycle of a
	// scope, the projected sequence chain; neither exists offline, so it is never
	// offline-queueable.
	MutationCycle MutationKind = "cycle"
	// MutationCycleRollover is the caller-signed close-with-successor
	// transition. It is its own kind because it publishes a durable group -- two
	// entities and every task move between them -- rather than one entity.
	MutationCycleRollover MutationKind = "cycle-rollover"
	// MutationSavedView is the caller-signed saved-view publication. Its CAS
	// basis is the projected current revision, which only exists at submission
	// time, so it is never offline-queueable.
	MutationSavedView MutationKind = "saved-view"
	// MutationViewIntent is the owner-signed favorite/subscription publication.
	// Its CAS basis is the projected current intent, so it is never
	// offline-queueable either.
	MutationViewIntent MutationKind = "view-intent"
	// MutationDashboard is the caller-signed dashboard publication. Its CAS
	// basis is the projected current revision, which only exists at submission
	// time, so it is never offline-queueable.
	MutationDashboard MutationKind = "dashboard"
	// MutationAppRegistration is the caller-signed app-registration
	// publication. Its CAS basis is the projected current revision, and it is
	// additionally measured against the projected origin allowlist, neither of
	// which exists offline, so it is never offline-queueable.
	MutationAppRegistration MutationKind = "app-registration"
	// MutationProjectHealth is the caller-signed project-health publication.
	// Its CAS basis is the projected health frontier, which only exists at
	// submission time, so it is never offline-queueable.
	MutationProjectHealth MutationKind = "project-health"
	// MutationTriage is one caller-signed triage decision.
	MutationTriage MutationKind = "triage"
	// MutationTriageAccept is the two-child conversion: the coordinator-signed
	// task creation first, the caller-signed acceptance last.
	MutationTriageAccept MutationKind = "triage-accept"
	// MutationNotificationPreferences is the owner-signed preference
	// publication, and MutationInboxState the owner-signed read, snooze,
	// dismissal, or cursor advance. Both take CAS against the projected current
	// revision, which only exists at submission time, so neither is ever
	// offline-queueable: a locally accepted read mark would claim somebody had
	// seen something before any relay agreed they had.
	MutationNotificationPreferences MutationKind = "notification-preferences"
	MutationInboxState              MutationKind = "inbox-state"
	// MutationNotificationDelivery is the worker-signed private delivery. It is
	// never offline-queueable: its authority is a grant that can be revoked
	// between queueing and sending, and its recipient's right to read the
	// source is rechecked immediately before it is prepared.
	MutationNotificationDelivery MutationKind = "notification-delivery"
)

type methodHandler uint8

const (
	handleTaskCreate methodHandler = iota
	handleClaim
	handleTaskRelease
	handleTaskAssign
	handleTaskUpdate
	handleTaskClose
	handleEpicCloseEligible
	handleTaskRichMutation
	handleTaskSupersede
	handleTaskQualityStatus
	handleCommentMutation
	handleQueueEnqueue
	handleQueueList
	handleMemoryMutation
	handleMemoryQuery
	handleFormulaPublish
	handleMoleculePour
	handleMoleculePromote
	handleMoleculeBurn
	handleMoleculeGateRespond
	handleBeadsImport
	handleBeadsRevert
	handleOrganizationPublish
	handleTeamPublish
	handleGrantIssue
	handleGrantDelegate
	handleGrantRevoke
	handleGrantRotateKey
	handleTeamPolicyQuery
	handleWorkflowPublish
	handleWorkflowQuery
	handleTemplatePublish
	handleTemplateQuery
	handleProjectPublish
	handleCustomerPublish
	handleConversationMutation
	handleConversationOriginsPublish
	handleConversationQuery
	handleSLAPolicyPublish
	handleSLAPolicyQuery
	handleAbuseBudgetPublish
	handleAbuseBudgetQuery
	handleRetentionPolicyPublish
	handleRetentionPolicyQuery
	handleCompactionPublish
	handleIdentityAuthorityPublish
	handleIdentityBindingPublish
	handleRoutingRulesPublish
	handleRoutingRulesQuery
	handleProjectQuery
	handleCyclePublish
	handleSavedViewPublish
	handleSavedViewQuery
	handleDashboardPublish
	handleDashboardQuery
	handleAppRegistrationPublish
	handleAppInstall
	handleViewIntentPublish
	handleCycleQuery
	handleCycleMembership
	handleCycleRollover
	handleProjectMembership
	handleProjectHealthPublish
	handleRoadmapQuery
	handleNotificationPreferencesPublish
	handleNotificationPreferencesQuery
	handleInboxStatePublish
	handleInboxQuery
	handleNotificationDeliveryPublish
	handleTriageAccept
	handleTriageDecision
	handleIntakeQuery
	// handleTaskQuery answers the canonical non-mutating task reads. They are
	// registry methods rather than an API-private surface so that a grant can
	// scope them, and so a relay-direct caller can address exactly the same
	// capability an HTTP integration does.
	handleTaskQuery
)

// OfflineQueuePolicy states whether a client may durably hold a signed request
// for this method locally before any relay has seen it.
//
// The policy lives on the descriptor because the registry is the only
// authoritative mapping from a stable CLI operation to a ContextVM method: a
// CLI-local allowlist would silently drift from the method surface it claims to
// describe. The zero value is deliberately invalid so a newly registered method
// cannot become queueable by omission.
type OfflineQueuePolicy string

const (
	// OfflineQueueNever refuses local queueing. Anything whose outcome depends
	// on authoritative state at submission time — leases, status transitions,
	// protected or destructive lifecycle, coordinator-ordered queues — is never
	// queueable, because a locally accepted intent would misrepresent an
	// authority decision that has not happened.
	OfflineQueueNever OfflineQueuePolicy = "never"
	// OfflineQueueAllowed permits queueing for any accepted parameter set.
	OfflineQueueAllowed OfflineQueuePolicy = "allowed"
	// OfflineQueueValidateParams permits queueing only for parameter sets that
	// pass the method's queue-specific validation.
	OfflineQueueValidateParams OfflineQueuePolicy = "validate-params"
)

// MethodDescriptor is the single source of truth for the supported ContextVM
// method surface.
type MethodDescriptor struct {
	Name               string
	Aliases            []string
	Parameters         ParameterExpectations
	Resource           ResourceExpectation
	Revision           RevisionExpectation
	AllowedRoles       []Role
	FieldAuthorization []FieldAuthorization
	Handler            methodHandler
	Mutation           MutationKind
	CLIOperation       string
	OfflineQueue       OfflineQueuePolicy
}

var methodRegistry = []MethodDescriptor{
	{
		Name: "beads/revert-plan", CLIOperation: "beads-revert-plan", Handler: handleBeadsRevert, OfflineQueue: OfflineQueueNever,
		Resource: ResourceImport, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "resource", "resource_id", "command_id", "generation_token", "at", "policy", "policy_event_id", "original_batch_id", "revert_batch_id", "plan_digest"},
			Optional: []string{"base_event_id", "projection_digest", "original_event_id", "operation_event"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "beads/revert-apply", CLIOperation: "beads-revert-apply", Handler: handleBeadsRevert, Mutation: MutationImport, OfflineQueue: OfflineQueueNever,
		Resource: ResourceImport, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "resource", "resource_id", "command_id", "generation_token", "at", "policy", "policy_event_id", "original_batch_id", "revert_batch_id", "plan_digest"},
			Optional: []string{"base_event_id", "projection_digest", "original_event_id", "operation_event"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "beads/import-plan", CLIOperation: "beads-import-plan", Handler: handleBeadsImport, OfflineQueue: OfflineQueueNever,
		Resource: ResourceImport, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "resource", "command_id", "generation_token", "at", "policy", "policy_event_id", "import"}, Optional: []string{"desired", "task_id", "base_event_id", "comment", "operation_event"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "beads/import-apply", CLIOperation: "beads-import-apply", Handler: handleBeadsImport, Mutation: MutationImport, OfflineQueue: OfflineQueueNever,
		Resource: ResourceImport, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "resource", "command_id", "generation_token", "at", "policy", "policy_event_id", "import"}, Optional: []string{"desired", "task_id", "base_event_id", "comment", "operation_event"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "task/create", CLIOperation: "task-create", Handler: handleTaskCreate, Mutation: MutationTask, OfflineQueue: OfflineQueueValidateParams,
		Resource: ResourceTaskCreate, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			// `title` is conditionally required rather than unconditionally so.
			// An ordinary create must state one, and every caller on the bd and
			// native surfaces does; a template-backed create may instead let the
			// pinned revision's title pattern supply it. Declaring it required
			// would be a false statement about the second case, and moving it to
			// optional without saying why would read as a relaxation. The
			// handler enforces the real rule: a create ends with a title or it
			// is refused.
			Required: []string{"repo_addr", "task_id"},
			// The display-identity group is read by prepareHierarchyMutation and
			// reserves an authoritative name, so it is declared here rather than
			// left implicit: an undeclared parameter is how a caller comes to
			// send one the coordinator never reads (nostrig-8va).
			// `title`, `workflow_state_id`, and `set_label_ids` are declared here
			// because the handler and the rich-delta builder read them on this
			// method: an undeclared parameter the coordinator reads is the same
			// defect as a declared one it ignores (nostrig-8va).
			//
			// `template_ref`/`template_event_id` name the exact revision a
			// template-backed create resolves; `occurrence_utc`/
			// `occurrence_index` name the recurrence instance one belongs to.
			// The occurrence pair is not trusted: the coordinator recomputes the
			// occurrence key and proves the instant is a member of the
			// template's own series, so a caller cannot forge an occurrence, only
			// replay one.
			Optional: []string{"title", "description", "status", "priority", "parent", "epic", "assignee", "labels", "depends_on", "issue_type", "owner", "acceptance_criteria", "notes", "project", "queue", "review_required", "review_requirements", "quality_required", "feature_id", "nip34_event_id", "nip34_kind", "dependencies", "add_edges", "remove_edge_ids", "estimate_points", "due_at", "expires_at", "design", "set_skills", "set_spec_ids", "alias", "provisional_alias", "display_prefix", "allocation_id", "allocate_display_id", "team_id", "expected_generation", "set_intake_refs", "workflow_state_id", "set_label_ids", "template_ref", "template_event_id", "occurrence_utc", "occurrence_index"},
		},
		AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/claim", CLIOperation: "task-claim", Handler: handleClaim, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:         ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "claimer", "lease_seconds", "dispatch", "execution_attempt_id", "agent_session_id", "branch"}},
		AllowedRoles:       append(allWriteRoles(), RoleWorker),
		FieldAuthorization: []FieldAuthorization{{Role: RoleWorker, RequireAssignee: true, AllowUnassigned: true, EnforceWorkerIdentity: true}},
	},
	{
		Name: "task/release", CLIOperation: "task-release", Handler: handleTaskRelease, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"task_id", "lease_id", "base_event_id"}, Optional: []string{"repo_addr", "queue"}},
		AllowedRoles: append(allWriteRoles(), RoleWorker),
	},
	{
		Name: "task/assign", CLIOperation: "task-assign", Handler: handleTaskAssign, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{Required: []string{"task_id", "assignee", "base_event_id"}, Optional: []string{"repo_addr", "execution_attempt_id", "agent_session_id", "branch", "lease_seconds"}},
		// Assignment is the dispatcher's one task register. The other allowed
		// parameters identify the task/CAS basis or record the existing dispatch
		// attempt; adding a new parameter does not silently grant authority to set it.
		// RoleIntegrationBot is appended from the frozen task:write profile and is
		// constrained to the same envelope.
		AllowedRoles: []Role{RoleDispatcher},
		FieldAuthorization: []FieldAuthorization{
			{Role: RoleDispatcher, AllowedFields: taskAssignAuthorizedFields()},
			{Role: RoleIntegrationBot, AllowedFields: taskAssignAuthorizedFields()},
		},
	},
	{
		Name: "task/update", CLIOperation: "task-update", Handler: handleTaskUpdate, Mutation: MutationTask, OfflineQueue: OfflineQueueValidateParams,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{
			Required: []string{"task_id", "base_event_id"},
			// parent, issue_type and acceptance_criteria are declared because the
			// handler reads them: an undeclared parameter is exactly how a flag
			// comes to be signed and silently dropped (nostrig-8va, nostrig-j1c).
			// `parent` is the hierarchy input; the projected `parent_id` is not an
			// input name and is deliberately absent.
			// `expected_frontier_digest` is the optional strict-V3 base. A caller
			// writing a V3-only field -- design, estimate_points, skills, typed
			// edges -- cites it alongside base_event_id, because the compatibility
			// revision base_event_id normally carries is blind to exactly those
			// fields and would admit a concurrent overwrite
			// (docs/designs/compatibility-revision-cas-contract.md).
			Optional: []string{"repo_addr", "expected_frontier_digest", "status", "assignee", "title", "description", "priority", "parent", "epic", "issue_type", "acceptance_criteria", "set_labels", "add_labels", "remove_labels", "add_dependencies", "remove_dependencies", "add_typed_dependencies", "remove_typed_dependencies", "feature_id", "nip34_event_id", "nip34_kind", "status_reason", "blocker_description", "notes", "evidence_ids", "checkpoint_summary", "checkpoint_id", "checkpoint_status", "checkpoint_evidence_ids", "request_validation", "reviewer", "review_requirements", "execution_attempt_id", "attempt_status", "attempt_status_reason", "attempt_branch", "attempt_commits", "attempt_pull_requests", "attempt_evidence_ids", "agent_session_status", "add_edges", "remove_edge_ids", "estimate_points", "due_at", "expires_at", "design", "set_skills", "add_skills", "remove_skills", "set_spec_ids", "add_spec_ids", "remove_spec_ids", "clear_fields", "workflow_state_id", "set_label_ids", "add_label_ids", "remove_label_ids", "set_intake_refs", "add_intake_refs", "remove_intake_refs"},
		},
		AllowedRoles: append(allWriteRoles(), RoleWorker),
		FieldAuthorization: []FieldAuthorization{
			// A worker may report on the work it holds, never redefine it: the
			// three fields joined here place the task in the hierarchy, classify
			// it, and state what closing it has to satisfy. `parent` is denied
			// alongside its deprecated `epic` spelling, so the new name cannot
			// become a way around the old denial.
			{Role: RoleWorker, RequireAssignee: true, DeniedFields: []string{"assignee", "priority", "title", "parent", "epic", "issue_type", "acceptance_criteria", "feature_id", "nip34_event_id", "nip34_kind", "add_dependencies", "remove_dependencies", "add_typed_dependencies", "remove_typed_dependencies", "add_edges", "remove_edge_ids", "estimate_points", "due_at", "expires_at", "design", "set_skills", "add_skills", "remove_skills", "set_spec_ids", "add_spec_ids", "remove_spec_ids", "clear_fields", "status:closed"}},
			{Role: RoleDispatcher, AllowedFields: []string{"task_id", "repo_addr", "base_event_id", "priority"}},
		},
	},
	{
		Name: "task/close", CLIOperation: "task-close", Handler: handleTaskClose, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:         ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "close_reason", "acceptance_evidence_ids", "workflow_state_id"}},
		AllowedRoles:       append(append(allWriteRoles(), RoleWorker), RoleReviewer),
		FieldAuthorization: []FieldAuthorization{{Role: RoleWorker, RequireAssignee: true}},
	},
	{
		Name: "epic/close-eligible", CLIOperation: "epic-close-eligible", Handler: handleEpicCloseEligible, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "epic_task_id", "expected_generation", "expected_hierarchy_digest", "expected_projection_revision"},
			Optional: []string{"close_reason", "acceptance_evidence_ids"},
		},
		AllowedRoles:       append(append(allWriteRoles(), RoleWorker), RoleReviewer),
		FieldAuthorization: []FieldAuthorization{{Role: RoleWorker, RequireAssignee: true}},
	},
	{
		Name: "task/defer", CLIOperation: "task-defer", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		// `expected_frontier_digest` is the optional strict-V3 base, declared here
		// for the same reason it is declared on task/update
		// (docs/designs/compatibility-revision-cas-contract.md, nostrig-675u).
		//
		// defer_until is the sharpest case in the whole contract. Deferring a task
		// that is not already deferred also moves it to the `deferred` status,
		// which the V2 projection carries, so base_event_id moves with it and
		// refuses a concurrent writer. Re-deferring a task that is ALREADY
		// deferred changes nothing the V2 projection can see: the status is
		// already `deferred`, and defer_until is V3-only. The compatibility
		// revision does not move, both writers are admitted, and the later
		// deadline simply replaces the earlier one.
		//
		// Unlike pin or hook this is not an idempotent flag settling on the same
		// value. "Defer to Monday" and "defer to Friday" are different facts, and
		// the losing one is destroyed rather than merely restated.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id", "defer_until"}, Optional: []string{"repo_addr", "expected_frontier_digest", "reason"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/undefer", CLIOperation: "task-undefer", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id", "status"}, Optional: []string{"repo_addr", "reason"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/reopen", CLIOperation: "task-reopen", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "status", "reason"}}, AllowedRoles: protectedTransitionRoles(),
	},
	{
		Name: "task/archive", CLIOperation: "task-archive", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		// archived_at is V3-only and archiving does not move the projected V2
		// status, so the compatibility revision does not move across an archive.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest", "reason"}}, AllowedRoles: protectedTransitionRoles(),
	},
	{
		Name: "task/unarchive", CLIOperation: "task-unarchive", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		// Clearing archived_at is as invisible to the compatibility revision as
		// setting it was.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest", "reason"}}, AllowedRoles: protectedTransitionRoles(),
	},
	{
		Name: "task/pin", CLIOperation: "task-pin", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueAllowed,
		Resource: ResourceTask, Revision: RevisionTask,
		// `pinned` is V3-only, and pinning writes nothing else, so a pin moves the
		// causal frontier and leaves the compatibility revision exactly where it
		// was. base_event_id alone cannot refuse a concurrent pin/unpin pair.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/unpin", CLIOperation: "task-unpin", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueAllowed,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/hook", CLIOperation: "task-hook", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueAllowed,
		Resource: ResourceTask, Revision: RevisionTask,
		// `hooked` is V3-only on exactly the same terms as `pinned`.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/unhook", CLIOperation: "task-unhook", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueAllowed,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/duplicate", CLIOperation: "task-duplicate", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		// duplicate_of is V3-only and task/duplicate -- unlike task/duplicate-merge
		// -- deliberately does not move the status, so it writes nothing the
		// compatibility revision can see.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id", "duplicate_of"}, Optional: []string{"repo_addr", "expected_frontier_digest", "reason"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/duplicate-merge", CLIOperation: "task-duplicate-merge", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id", "duplicate_of"}, Optional: []string{"repo_addr", "reason"}}, AllowedRoles: protectedTransitionRoles(),
	},
	{
		Name: "task/delete", CLIOperation: "task-delete", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		// deleted_at and recover_until are both V3-only. A soft delete is a
		// tombstone the V2 projection does not carry, so like defer_until,
		// recover_until is a value a concurrent writer can destroy rather than
		// merely restate.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest", "recover_until", "reason"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/restore", CLIOperation: "task-restore", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		// Clearing the tombstone is as invisible to the compatibility revision as
		// setting it was.
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "expected_frontier_digest", "reason"}}, AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/purge", CLIOperation: "task-purge", Handler: handleTaskRichMutation, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{Required: []string{"task_id", "base_event_id", "reason"}, Optional: []string{"repo_addr"}}, AllowedRoles: []Role{RoleAdmin, RoleMaintainer},
	},
	{
		Name: "task/supersede", CLIOperation: "task-supersede", Handler: handleTaskSupersede, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		// task/supersede is the one task method that writes V3-only state on TWO
		// tasks: `superseded_by` on the primary, and a `supersedes` dependency
		// edge on the replacement. Neither is carried by the V2 projection, so
		// neither base_event_id nor replacement_base_event_id can refuse a
		// concurrent writer on its own side (nostrig-jarc, closing the case
		// nostrig-675u deferred).
		//
		// It therefore declares TWO strict-V3 bases rather than one. A digest
		// binds exactly one task's causal frontier -- that is what gsg6 made it
		// mean -- so a single token here could only ever bind one of the two
		// tasks and would leave the other silently unprotected.
		//
		// The single-task spelling `expected_frontier_digest` is deliberately
		// NOT declared. The gateway refuses undeclared parameters, so a client
		// that blindly attaches the one-task token to this method is refused
		// outright instead of quietly receiving half a check.
		//
		// Both are optional and are checked when present, but they are checked
		// as a PAIR: citing one without the other is refused. See
		// RelayLedger.ExecuteLinkedTaskMutation.
		Parameters: ParameterExpectations{
			Required: []string{"task_id", "base_event_id", "replacement_task_id", "replacement_base_event_id"},
			Optional: []string{"repo_addr", "expected_primary_frontier_digest", "expected_replacement_frontier_digest", "reason"},
		},
		AllowedRoles: protectedTransitionRoles(),
	},
	{
		Name: "task/comment-add", CLIOperation: "task-comment-add", Handler: handleCommentMutation, Mutation: MutationComment, OfflineQueue: OfflineQueueAllowed,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"task_id", "base_event_id", "body"}, Optional: []string{"repo_addr", "parent_id", "format", "evidence_ids"}},
		AllowedRoles: guestCommentRoles(),
	},
	{
		Name: "task/comment-edit", CLIOperation: "task-comment-edit", Handler: handleCommentMutation, Mutation: MutationComment, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"task_id", "base_event_id", "comment_id", "body"}, Optional: []string{"repo_addr", "format", "evidence_ids"}},
		AllowedRoles: commentWriteRoles(),
	},
	{
		Name: "task/comment-delete", CLIOperation: "task-comment-delete", Handler: handleCommentMutation, Mutation: MutationComment, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"task_id", "base_event_id", "comment_id"}, Optional: []string{"repo_addr"}},
		AllowedRoles: commentWriteRoles(),
	},
	{
		Name: "task/note-add", CLIOperation: "task-note-add", Handler: handleCommentMutation, Mutation: MutationComment, OfflineQueue: OfflineQueueAllowed,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"task_id", "base_event_id", "body"}, Optional: []string{"repo_addr", "format", "evidence_ids"}},
		AllowedRoles: commentWriteRoles(),
	},
	{
		Name: "task/quality-status", CLIOperation: "task-quality-status", Handler: handleTaskQualityStatus, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTaskSet, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"task_id", "task_ids", "queue"}},
		AllowedRoles: append(append(append(allWriteRoles(), RoleWorker), RoleReviewer), RoleReadOnly),
	},
	{
		Name: "queue/enqueue", CLIOperation: "queue-enqueue", Handler: handleQueueEnqueue, Mutation: MutationQueue, OfflineQueue: OfflineQueueNever,
		Resource: ResourceQueueTask, Revision: RevisionQueue,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "task_id", "base_event_id"}, Optional: []string{"queue"}},
		AllowedRoles: allWriteRoles(),
	},
	{
		Name: "queue/claim-next", Aliases: []string{"queue/dequeue"}, CLIOperation: "queue-claim-next", Handler: handleClaim, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceQueue, Revision: RevisionQueue,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "base_event_id"}, Optional: []string{"queue", "lease_seconds"}},
		AllowedRoles: append(allWriteRoles(), RoleWorker),
	},
	{
		Name: "queue/list", CLIOperation: "queue-list", Handler: handleQueueList, OfflineQueue: OfflineQueueNever,
		Resource: ResourceQueue, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"queue"}},
		AllowedRoles: append(append(append(allWriteRoles(), RoleWorker), RoleReviewer), RoleReadOnly),
	},
	{
		Name: "formula/publish", CLIOperation: "formula-publish", Handler: handleFormulaPublish, Mutation: MutationFormula, OfflineQueue: OfflineQueueNever,
		Resource: ResourceFormula, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "formula_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "molecule/pour", CLIOperation: "molecule-pour", Handler: handleMoleculePour, Mutation: MutationMolecule, OfflineQueue: OfflineQueueNever,
		Resource: ResourceMolecule, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "proto", "bindings", "instance_key", "category", "mode", "evaluation_time", "policy", "policy_event_id"},
			Optional: []string{"ttl_seconds", "expected_generation", "allocate_display_ids", "display_prefix", "root_alias", "team_id"},
		},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "molecule/promote", CLIOperation: "molecule-promote", Handler: handleMoleculePromote, Mutation: MutationMolecule, OfflineQueue: OfflineQueueNever,
		Resource: ResourceMolecule, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "run_id", "expected_run_event_id", "expected_run_revision", "expected_generation", "plan_digest", "task_base_revisions", "evaluation_time", "policy", "policy_event_id"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "molecule/burn", CLIOperation: "molecule-burn", Handler: handleMoleculeBurn, Mutation: MutationMolecule, OfflineQueue: OfflineQueueNever,
		Resource: ResourceMolecule, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "run_id", "expected_run_event_id", "expected_run_revision", "expected_generation", "plan_digest", "task_base_revisions", "evaluation_time", "policy", "policy_event_id"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer},
	},
	{
		Name: "molecule/gate-respond", CLIOperation: "molecule-gate-respond", Handler: handleMoleculeGateRespond, Mutation: MutationGate, OfflineQueue: OfflineQueueNever,
		Resource: ResourceGate, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "operation_event"}},
		AllowedRoles: []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleReviewer},
	},
	{
		Name: "memory/remember", CLIOperation: "memory-remember", Handler: handleMemoryMutation, Mutation: MutationMemory, OfflineQueue: OfflineQueueAllowed,
		Resource: ResourceMemory, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "operation_event"}}, AllowedRoles: memoryWriteRoles(),
	},
	{
		Name: "memory/forget", CLIOperation: "memory-forget", Handler: handleMemoryMutation, Mutation: MutationMemory, OfflineQueue: OfflineQueueNever,
		Resource: ResourceMemory, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "operation_event"}}, AllowedRoles: memoryWriteRoles(),
	},
	{
		Name: "memory/list", CLIOperation: "memory-list", Handler: handleMemoryQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceMemory, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"scope", "scope_ref", "owner", "tags", "search"}}, AllowedRoles: memoryReadRoles(),
	},
	{
		Name: "memory/recall", CLIOperation: "memory-recall", Handler: handleMemoryQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceMemory, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "identifier"}, Optional: []string{"scope", "scope_ref", "owner"}}, AllowedRoles: memoryReadRoles(),
	},
	{
		Name: "memory/prime", CLIOperation: "memory-prime", Handler: handleMemoryQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceMemory, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"scope", "scope_ref", "owner", "tags", "query", "max_bytes", "max_tokens"}}, AllowedRoles: memoryReadRoles(),
	},
	{
		Name: "org/publish", CLIOperation: "org-publish", Handler: handleOrganizationPublish, Mutation: MutationTeamPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceOrganization, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "organization_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: teamPolicyOwnerRoles(),
	},
	{
		Name: "org/get", CLIOperation: "org-get", Handler: handleTeamPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceOrganization, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "organization"}, Optional: []string{"allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "org/list", CLIOperation: "org-list", Handler: handleTeamPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceOrganization, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "team/publish", CLIOperation: "team-publish", Handler: handleTeamPublish, Mutation: MutationTeamPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTeam, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "team_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: teamPolicyOwnerRoles(),
	},
	{
		Name: "team/get", CLIOperation: "team-get", Handler: handleTeamPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTeam, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "team"}, Optional: []string{"allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "team/list", CLIOperation: "team-list", Handler: handleTeamPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTeam, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"organization", "parent", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "grant/issue", CLIOperation: "grant-issue", Handler: handleGrantIssue, Mutation: MutationTeamPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoleGrant, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "team", "security_event"},
			Optional: []string{"grant_snapshot_event", "rotation_event", "team_snapshot_event", "distribution_events"},
		},
		AllowedRoles: teamPolicyCoordinationRoles(),
	},
	{
		Name: "grant/delegate", CLIOperation: "grant-delegate", Handler: handleGrantDelegate, Mutation: MutationTeamPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoleGrant, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "team", "security_event"},
			Optional: []string{"grant_event", "grant_snapshot_event", "rotation_event", "team_snapshot_event", "distribution_events"},
		},
		AllowedRoles: teamPolicyDelegationRoles(),
	},
	{
		Name: "grant/revoke", CLIOperation: "grant-revoke", Handler: handleGrantRevoke, Mutation: MutationTeamPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoleGrant, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "team", "security_event"},
			Optional: []string{"grant_snapshot_event", "rotation_event", "team_snapshot_event", "distribution_events"},
		},
		AllowedRoles: teamPolicyCoordinationRoles(),
	},
	{
		Name: "grant/rotate-key", CLIOperation: "grant-rotate-key", Handler: handleGrantRotateKey, Mutation: MutationTeamPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoleGrant, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "team", "security_event"},
			Optional: []string{"team_snapshot_event", "distribution_events"},
		},
		AllowedRoles: teamPolicyCoordinationRoles(),
	},
	{
		Name: "grant/list", CLIOperation: "grant-list", Handler: handleTeamPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoleGrant, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "principal", "delegated_key", "state", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "grant/check", CLIOperation: "grant-check", Handler: handleTeamPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoleGrant, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "signer"}, Optional: []string{"team", "project", "method", "worker_identity", "reviewer_identity", "grant", "at", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "workflow/publish", CLIOperation: "workflow-publish", Handler: handleWorkflowPublish, Mutation: MutationWorkflowConfiguration, OfflineQueue: OfflineQueueNever,
		Resource: ResourceWorkflow, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "workflow_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: workflowConfigurationRoles(),
	},
	{
		// A transition check is read-only and answers from state that only
		// exists at submission time, so it is never offline-queueable.
		Name: "workflow/check-transition", CLIOperation: "workflow-check-transition", Handler: handleWorkflowQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceWorkflow, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "task_id", "to_state_id"}, Optional: []string{"team", "from_state_id", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "workflow/get", CLIOperation: "workflow-get", Handler: handleWorkflowQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceWorkflow, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "scope", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "workflow/list", CLIOperation: "workflow-list", Handler: handleWorkflowQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceWorkflow, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	// Three template methods are registered because three handlers exist.
	// `template/publish` serves both `manifest template create` and `manifest
	// template update` — they differ only in whether an expected revision is
	// supplied, and a second method name would be a second grant scope for one
	// capability. There is deliberately no `template/instantiate` and no
	// `recurrence/run` method: instantiation and recurrence both terminate in
	// ordinary `task/create`, so a method name for either would be a registered
	// name with no distinct handler and no distinct authority behind it, which
	// is the exact defect the registry discipline exists to prevent
	// (nostrig-xuf).
	{
		Name: "template/publish", CLIOperation: "template-publish", Handler: handleTemplatePublish, Mutation: MutationTemplate, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTemplate, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "template_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: templateRoles(),
	},
	{
		Name: "template/get", CLIOperation: "template-get", Handler: handleTemplateQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTemplate, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "scope", "template_id", "event_id", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "template/list", CLIOperation: "template-list", Handler: handleTemplateQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTemplate, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "scope", "variant", "recurring", "limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "customer/create", CLIOperation: "customer-create", Handler: handleCustomerPublish, Mutation: MutationCustomer, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCustomer, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "customer_event"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "customer/update", CLIOperation: "customer-update", Handler: handleCustomerPublish, Mutation: MutationCustomer, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCustomer, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "customer_event", "expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "customer/archive", CLIOperation: "customer-archive", Handler: handleCustomerPublish, Mutation: MutationCustomer, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCustomer, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "customer_event", "expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "customer/link-request", CLIOperation: "customer-link-request", Handler: handleCustomerPublish, Mutation: MutationCustomer, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCustomer, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "customer_event", "expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "customer/unlink-request", CLIOperation: "customer-unlink-request", Handler: handleCustomerPublish, Mutation: MutationCustomer, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCustomer, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "customer_event", "expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	// The app family: three mutations that each publish one caller-signed
	// registration, and no reads. Registration is repository-root authority —
	// the indexer authorizer admits the repository owner and nobody else — so
	// the service role ceiling below is a ceiling, never a sufficient reason.
	//
	// The three methods are separate because a grant naming one must not admit
	// the others: introducing an integration and retiring one are different
	// acts with different consequences.
	// One installation is issued under its own method, never as a mode of
	// grant/issue: a grant scoped to grant/issue lets a principal add a
	// teammate and must not thereby let them introduce an outside integration.
	// Retiring an installation is the ordinary grant/revoke, because revocation
	// only ever narrows.
	{
		Name: "app/install", CLIOperation: "app-install", Handler: handleAppInstall, Mutation: MutationTeamPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoleGrant, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "team", "security_event", "challenge_event"},
			Optional: []string{"grant_snapshot_event", "rotation_event", "team_snapshot_event", "distribution_events"},
		},
		AllowedRoles: teamPolicyCoordinationRoles(),
	},
	{
		Name: "app/register", CLIOperation: "app-register", Handler: handleAppRegistrationPublish, Mutation: MutationAppRegistration, OfflineQueue: OfflineQueueNever,
		Resource: ResourceAppRegistration, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "app_event"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "app/update", CLIOperation: "app-update", Handler: handleAppRegistrationPublish, Mutation: MutationAppRegistration, OfflineQueue: OfflineQueueNever,
		Resource: ResourceAppRegistration, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "app_event", "expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "app/revoke", CLIOperation: "app-revoke", Handler: handleAppRegistrationPublish, Mutation: MutationAppRegistration, OfflineQueue: OfflineQueueNever,
		Resource: ResourceAppRegistration, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "app_event", "expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "conversation/origins-set", CLIOperation: "conversation-origins-set", Handler: handleConversationOriginsPublish, Mutation: MutationConversationOrigins, OfflineQueue: OfflineQueueNever,
		Resource: ResourceConversationOrigins, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "origins_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "sla/policy-set", CLIOperation: "sla-policy-set", Handler: handleSLAPolicyPublish, Mutation: MutationSLAPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSLAPolicy, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "sla_policy_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "sla/policy-get", CLIOperation: "sla-policy-get", Handler: handleSLAPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSLAPolicy, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		// Owner-only: AllowedRoles is the registry's half of the same rule the
		// indexer authorizer enforces independently on every retained revision.
		Name: "abuse-budget/set", CLIOperation: "abuse-budget-set", Handler: handleAbuseBudgetPublish, Mutation: MutationAbuseBudget, OfflineQueue: OfflineQueueNever,
		Resource: ResourceAbuseBudget, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "abuse_budget_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "abuse-budget/get", CLIOperation: "abuse-budget-get", Handler: handleAbuseBudgetQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceAbuseBudget, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		// Owner-only, like abuse-budget/set, and for a stronger version of the
		// same reason: a retention window is the sole authority under which
		// retained signed history may be DELETED, and no later correction undoes a
		// deletion. AllowedRoles is the registry's half of the rule the indexer
		// authorizer enforces independently on every retained revision.
		//
		// coordination.RetentionPolicySetMethod named this method from the day the
		// retention policy landed (nostrig-jifg) but nothing registered it, so the
		// entity could be folded and could never be published: there was no
		// coordinator path to it at all, and a compaction refuses without a policy.
		// The feature was reachable only from tests that hand-built events
		// (nostrig-v4zf).
		Name: "retention-policy/set", CLIOperation: "retention-policy-set", Handler: handleRetentionPolicyPublish, Mutation: MutationRetentionPolicy, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRetentionPolicy, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "retention_policy_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "retention-policy/get", CLIOperation: "retention-policy-get", Handler: handleRetentionPolicyQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRetentionPolicy, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		// Owner-only, and narrower than every other operation this registry
		// admits. Publishing a compaction record does not itself delete anything
		// -- a reader re-proves the byte-identity criterion before removing a byte
		// -- but an accepted record is excluded from every fold, so admitting one
		// from a delegated principal would let them make events vanish from every
		// projection while the bytes sat untouched on disk.
		Name: "retention/compact", CLIOperation: "retention-compact", Handler: handleCompactionPublish, Mutation: MutationCompaction, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCompaction, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "compaction_event"}, Optional: []string{"expected_frontier_digest"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "identity/authority-set", CLIOperation: "identity-authority-set", Handler: handleIdentityAuthorityPublish, Mutation: MutationIdentityAuthority, OfflineQueue: OfflineQueueNever,
		Resource: ResourceIdentityAuthority, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "identity_authority_event"}, Optional: []string{"expected_event_id"}}, AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "identity/bind", CLIOperation: "identity-bind", Handler: handleIdentityBindingPublish, Mutation: MutationIdentityBinding, OfflineQueue: OfflineQueueNever,
		Resource: ResourceIdentityBinding, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "identity_binding_event"}, Optional: []string{"expected_event_id"}}, AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "identity/unbind", CLIOperation: "identity-unbind", Handler: handleIdentityBindingPublish, Mutation: MutationIdentityBinding, OfflineQueue: OfflineQueueNever,
		Resource: ResourceIdentityBinding, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "identity_binding_event", "expected_event_id"}}, AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "identity/rotate", CLIOperation: "identity-rotate", Handler: handleIdentityBindingPublish, Mutation: MutationIdentityBinding, OfflineQueue: OfflineQueueNever,
		Resource: ResourceIdentityBinding, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "identity_binding_event", "expected_event_id"}}, AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "routing/rules-set", CLIOperation: "routing-rules-set", Handler: handleRoutingRulesPublish, Mutation: MutationRoutingRules, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoutingRules, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "routing_rules_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "routing/rules-get", CLIOperation: "routing-rules-get", Handler: handleRoutingRulesQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceRoutingRules, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "conversation/link", CLIOperation: "conversation-link", Handler: handleConversationMutation, Mutation: MutationConversation, OfflineQueue: OfflineQueueNever,
		Resource: ResourceConversation, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "conversation_event", "expected_frontier_digest"}},
		AllowedRoles: triageRoles(),
	},
	{
		Name: "conversation/unlink", CLIOperation: "conversation-unlink", Handler: handleConversationMutation, Mutation: MutationConversation, OfflineQueue: OfflineQueueNever,
		Resource: ResourceConversation, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "conversation_event", "expected_frontier_digest"}},
		AllowedRoles: triageRoles(),
	},
	{
		Name: "conversation/list", CLIOperation: "conversation-list", Handler: handleConversationQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceConversation, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "target_kind", "target"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "project/create", CLIOperation: "project-create", Handler: handleProjectPublish, Mutation: MutationProject, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project_event"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "project/update", CLIOperation: "project-update", Handler: handleProjectPublish, Mutation: MutationProject, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project_event", "expected_event_id"}},
		AllowedRoles: projectLeadRoles(),
	},
	{
		Name: "project/archive", CLIOperation: "project-archive", Handler: handleProjectPublish, Mutation: MutationProject, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project_event", "expected_event_id"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "project/get", CLIOperation: "project-get", Handler: handleProjectQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project"}, Optional: []string{"event_id", "allow_incomplete"}},
		AllowedRoles: guestReadRoles(),
	},
	{
		Name: "project/list", CLIOperation: "project-list", Handler: handleProjectQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"variant", "team", "parent", "include_archived", "limit", "allow_incomplete"}},
		AllowedRoles: guestReadRoles(),
	},
	// The initiative methods are separate canonical names rather than aliases of
	// the project ones. A grant's method scope names a capability, and authority
	// over a repository's projects is not the same capability as authority over
	// its initiatives; an alias would have made the two indistinguishable in a
	// scope while looking like a rename.
	{
		Name: "initiative/create", CLIOperation: "initiative-create", Handler: handleProjectPublish, Mutation: MutationProject, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project_event"}},
		AllowedRoles: projectOwnerRoles(),
	},
	{
		Name: "initiative/update", CLIOperation: "initiative-update", Handler: handleProjectPublish, Mutation: MutationProject, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project_event", "expected_event_id"}},
		AllowedRoles: projectLeadRoles(),
	},
	{
		Name: "initiative/list", CLIOperation: "initiative-list", Handler: handleProjectQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "parent", "include_archived", "limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	// Membership is a task mutation: the task's own project_ids set is where a
	// membership lives, so these methods resolve a task and travel the ordinary
	// signed task-mutation path. Their project scope is enforced against the
	// signed operation at index time.
	{
		Name: "project/add-task", CLIOperation: "project-add-task", Handler: handleProjectMembership, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project", "task_id", "base_event_id"}, Optional: []string{"expected_project_event_id"}},
		AllowedRoles: projectLeadRoles(),
	},
	{
		Name: "project/remove-task", CLIOperation: "project-remove-task", Handler: handleProjectMembership, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project", "task_id", "base_event_id"}, Optional: []string{"expected_project_event_id"}},
		AllowedRoles: projectLeadRoles(),
	},
	{
		Name: "project/health-add", CLIOperation: "project-health-add", Handler: handleProjectHealthPublish, Mutation: MutationProjectHealth, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "health_event"}, Optional: []string{"expected_frontier_digest"}},
		AllowedRoles: projectLeadRoles(),
	},
	{
		Name: "project/health-list", CLIOperation: "project-health-list", Handler: handleProjectQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project"}, Optional: []string{"limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "project/rollup", CLIOperation: "project-rollup", Handler: handleProjectQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "project"}, Optional: []string{"allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "roadmap/list", CLIOperation: "roadmap-list", Handler: handleRoadmapQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceProject, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "variant", "include_archived", "include_rollup", "limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	// Only the cycle methods that have handlers are registered. Close, rollover,
	// and task membership land with the services that answer them; registering a
	// name before its handler exists is how a method comes to authorize, fall
	// through, and fail with a message about something the caller never asked for
	// (nostrig-xuf).
	{
		Name: "cycle/create", CLIOperation: "cycle-create", Handler: handleCyclePublish, Mutation: MutationCycle, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCycle, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "cycle_event"}},
		AllowedRoles: cycleManagementRoles(),
	},
	{
		Name: "cycle/update", CLIOperation: "cycle-update", Handler: handleCyclePublish, Mutation: MutationCycle, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCycle, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "cycle_event", "expected_event_id"}},
		AllowedRoles: cycleManagementRoles(),
	},
	// Cycle membership travels as an ordinary task mutation, so it declares the
	// task resource and revision: it is based on the task's own current revision
	// and conflicts on the task, which is what stops two people moving one task
	// into two cycles at once.
	{
		Name: "cycle/add-task", CLIOperation: "cycle-add-task", Handler: handleCycleMembership, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "cycle", "task_id", "base_event_id"}, Optional: []string{"expected_cycle_event_id", "expected_current_cycle"}},
		AllowedRoles: cycleManagementRoles(),
	},
	{
		Name: "cycle/remove-task", CLIOperation: "cycle-remove-task", Handler: handleCycleMembership, Mutation: MutationTask, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "cycle", "task_id", "base_event_id"}, Optional: []string{"expected_cycle_event_id", "expected_current_cycle"}},
		AllowedRoles: cycleManagementRoles(),
	},
	{
		Name: "cycle/close", CLIOperation: "cycle-close", Handler: handleCyclePublish, Mutation: MutationCycle, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCycle, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "cycle_event", "expected_event_id"}},
		AllowedRoles: cycleManagementRoles(),
	},
	{
		Name: "cycle/rollover", CLIOperation: "cycle-rollover", Handler: handleCycleRollover, Mutation: MutationCycleRollover, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCycle, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "successor_event", "close_event", "expected_event_id"}},
		AllowedRoles: cycleManagementRoles(),
	},
	// Only the triage methods that have handlers are registered. Registering a
	// name before its handler exists is how a method comes to authorize, fall
	// through, and fail with a message about something the caller never asked
	// for (nostrig-xuf). `triage/admission-set` is deliberately absent: the
	// operation is frozen in the protocol vocabulary, but nothing on this
	// surface builds one yet, and a registered name with no command behind it
	// is the exact defect that rule exists to prevent.
	{
		Name: "triage/accept", CLIOperation: "triage-accept", Handler: handleTriageAccept, Mutation: MutationTriageAccept, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTriage, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "accept_event", "task_id", "title"},
			// The creation fields are declared because the acceptance dispatch
			// forwards them to `task/create`: an undeclared parameter is how a
			// flag comes to be signed and silently dropped (nostrig-8va).
			Optional: []string{"expected_frontier_digest", "description", "status", "priority", "parent", "assignee", "labels", "issue_type", "owner", "acceptance_criteria", "notes", "project", "queue", "estimate_points", "due_at", "design", "team_id", "alias"},
		},
		AllowedRoles: triageRoles(),
	},
	{
		Name: "triage/decline", CLIOperation: "triage-decline", Handler: handleTriageDecision, Mutation: MutationTriage, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTriage, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "decision_event"}, Optional: []string{"expected_frontier_digest"}},
		AllowedRoles: triageRoles(),
	},
	{
		Name: "triage/merge", CLIOperation: "triage-merge", Handler: handleTriageDecision, Mutation: MutationTriage, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTriage, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "decision_event"}, Optional: []string{"expected_frontier_digest"}},
		AllowedRoles: triageRoles(),
	},
	{
		Name: "triage/snooze", CLIOperation: "triage-snooze", Handler: handleTriageDecision, Mutation: MutationTriage, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTriage, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "decision_event"}, Optional: []string{"expected_frontier_digest"}},
		AllowedRoles: triageRoles(),
	},
	{
		Name: "triage/route", CLIOperation: "triage-route", Handler: handleTriageDecision, Mutation: MutationTriage, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTriage, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "decision_event"}, Optional: []string{"expected_frontier_digest"}},
		AllowedRoles: triageRoles(),
	},
	{
		Name: "intake/list", CLIOperation: "intake-list", Handler: handleIntakeQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceIntake, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"state", "disposition", "submitter", "linked_task", "limit", "allow_incomplete"}},
		AllowedRoles: intakeReadRoles(),
	},
	{
		Name: "intake/show", CLIOperation: "intake-show", Handler: handleIntakeQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceIntake, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "intake"}, Optional: []string{"allow_incomplete"}},
		AllowedRoles: intakeReadRoles(),
	},
	// Only the view methods that have handlers are registered. Registering a
	// name before its handler exists is how a method comes to authorize, fall
	// through, and fail with a message about something the caller never asked
	// for (nostrig-xuf).
	{
		Name: "view/create", CLIOperation: "view-create", Handler: handleSavedViewPublish, Mutation: MutationSavedView, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "view_event"}},
		// Saving your own view is ordinary work, so the service role ceiling is
		// every role that may act at all. The authority that actually decides is
		// authorship: the signed entity must be the caller's own personal view.
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "view/share", CLIOperation: "view-share", Handler: handleSavedViewPublish, Mutation: MutationSavedView, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters: ParameterExpectations{Required: []string{"repo_addr", "view_event"}},
		// Deciding what a team or a repository looks at is administrative, so
		// the ceiling is tighter than for a personal view -- and still never
		// sufficient on its own.
		AllowedRoles: savedViewManagementRoles(),
	},
	{
		Name: "view/update", CLIOperation: "view-update", Handler: handleSavedViewPublish, Mutation: MutationSavedView, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "view_event", "expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "view/delete", CLIOperation: "view-delete", Handler: handleSavedViewPublish, Mutation: MutationSavedView, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "view_event", "expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "view/get", CLIOperation: "view-get", Handler: handleSavedViewQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "view"}, Optional: []string{"event_id", "include_deleted", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "view/list", CLIOperation: "view-list", Handler: handleSavedViewQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"scope", "team", "owner", "include_deleted", "limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "view/run", CLIOperation: "view-run", Handler: handleSavedViewQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "view"}, Optional: []string{"event_id", "evaluation_at", "limit", "allow_incomplete", "reference"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	// The membership-delta read is the contract the notification workstream
	// consumes. It derives evidence and publishes nothing: there is no
	// recipient, channel, or schedule in its parameters or its result, and no
	// CLI command for it, because a delta is something a service computes rather
	// than something a person asks for.
	{
		Name: "view/membership-delta", CLIOperation: "view-membership-delta", Handler: handleSavedViewQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceSavedView, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "view", "from_generation", "to_generation"},
			Optional: []string{"event_id", "from_at", "to_at"},
		},
		AllowedRoles: teamPolicyReadRoles(),
	},
	// The dashboard family follows the saved-view registration shape: three
	// mutations that publish one caller-signed entity each, and two reads.
	// Creating your own personal dashboard is ordinary work; the authority
	// that decides a shared one is the signed entity's own scope rule, checked
	// by the indexer authorizer — the service role ceiling is never sufficient.
	{
		Name: "dashboard/create", CLIOperation: "dashboard-create", Handler: handleDashboardPublish, Mutation: MutationDashboard, OfflineQueue: OfflineQueueNever,
		Resource: ResourceDashboard, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "dashboard_event"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "dashboard/update", CLIOperation: "dashboard-update", Handler: handleDashboardPublish, Mutation: MutationDashboard, OfflineQueue: OfflineQueueNever,
		Resource: ResourceDashboard, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "dashboard_event", "expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "dashboard/delete", CLIOperation: "dashboard-delete", Handler: handleDashboardPublish, Mutation: MutationDashboard, OfflineQueue: OfflineQueueNever,
		Resource: ResourceDashboard, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "dashboard_event", "expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "dashboard/get", CLIOperation: "dashboard-get", Handler: handleDashboardQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceDashboard, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "dashboard"}, Optional: []string{"event_id", "include_deleted", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "dashboard/list", CLIOperation: "dashboard-list", Handler: handleDashboardQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceDashboard, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"scope", "team", "owner", "include_deleted", "limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	// One principal's intent about a view. The four actions are separate methods
	// because a grant naming one must not admit the others, and they share one
	// handler because they are one transition over one entity.
	{
		Name: "view/favorite", CLIOperation: "view-favorite", Handler: handleViewIntentPublish, Mutation: MutationViewIntent, OfflineQueue: OfflineQueueNever,
		Resource: ResourceViewIntent, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "intent_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "view/unfavorite", CLIOperation: "view-unfavorite", Handler: handleViewIntentPublish, Mutation: MutationViewIntent, OfflineQueue: OfflineQueueNever,
		Resource: ResourceViewIntent, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "intent_event", "expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "view/subscribe", CLIOperation: "view-subscribe", Handler: handleViewIntentPublish, Mutation: MutationViewIntent, OfflineQueue: OfflineQueueNever,
		Resource: ResourceViewIntent, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "intent_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "view/unsubscribe", CLIOperation: "view-unsubscribe", Handler: handleViewIntentPublish, Mutation: MutationViewIntent, OfflineQueue: OfflineQueueNever,
		Resource: ResourceViewIntent, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "intent_event", "expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	// One principal's own notification state. Every one of these is authorized
	// by authorship rather than by a role: the service ceiling is every role
	// that may act at all, and the authority that decides is that the state has
	// to be yours. Only the methods with handlers are registered; the worker's
	// notification/deliver arrives with the worker that submits it.
	{
		Name: "notify-prefs/get", CLIOperation: "notify-prefs-get", Handler: handleNotificationPreferencesQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceNotificationPreferences, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"owner", "event_id", "policy", "policy_event_id", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "notify-prefs/set", CLIOperation: "notify-prefs-set", Handler: handleNotificationPreferencesPublish, Mutation: MutationNotificationPreferences, OfflineQueue: OfflineQueueNever,
		Resource: ResourceNotificationPreferences, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "preference_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "inbox/list", CLIOperation: "inbox-list", Handler: handleInboxQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceInbox, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr"},
			Optional: []string{"owner", "after_cursor", "include_read", "include_snoozed", "include_dismissed", "limit", "evaluated_at", "allow_incomplete"},
		},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "inbox/read", CLIOperation: "inbox-read", Handler: handleInboxStatePublish, Mutation: MutationInboxState, OfflineQueue: OfflineQueueNever,
		Resource: ResourceInbox, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "inbox_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "inbox/snooze", CLIOperation: "inbox-snooze", Handler: handleInboxStatePublish, Mutation: MutationInboxState, OfflineQueue: OfflineQueueNever,
		Resource: ResourceInbox, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "inbox_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	{
		Name: "inbox/dismiss", CLIOperation: "inbox-dismiss", Handler: handleInboxStatePublish, Mutation: MutationInboxState, OfflineQueue: OfflineQueueNever,
		Resource: ResourceInbox, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "inbox_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	// The cursor advance has no CLI command of its own -- a person marks
	// notifications read, they do not move a cursor by hand -- but it is a real
	// method with a real handler, because a grant has to be able to scope it and
	// the index authorizes deliveries against exactly this name.
	{
		Name: "inbox/advance", CLIOperation: "inbox-advance", Handler: handleInboxStatePublish, Mutation: MutationInboxState, OfflineQueue: OfflineQueueNever,
		Resource: ResourceInbox, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "inbox_event"}, Optional: []string{"expected_event_id"}},
		AllowedRoles: savedViewAuthorRoles(),
	},
	// The worker's own method. It is the one notification method not authorized
	// by authorship, and the only descriptor that lists the notification-worker
	// service role -- which is why that role inherits nothing.
	{
		Name: "notification/deliver", CLIOperation: "notification-deliver", Handler: handleNotificationDeliveryPublish, Mutation: MutationNotificationDelivery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceNotificationDelivery, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "delivery_event", "gift_wrap"}},
		AllowedRoles: []Role{RoleNotificationWorker},
	},
	{
		Name: "cycle/get", CLIOperation: "cycle-get", Handler: handleCycleQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCycle, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "cycle"}, Optional: []string{"event_id", "at", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "cycle/list", CLIOperation: "cycle-list", Handler: handleCycleQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceCycle, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"team", "phase", "at", "include_closed", "limit", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	// The canonical task reads.
	//
	// Every other family already had named read methods, so a grant could scope
	// "may list cycles" without also admitting "may publish one". Tasks did not:
	// a caller reading a task over a service surface had to be authorized
	// against some unrelated task mutation, which is how a read comes to require
	// write authority -- or, worse, how a write scope comes to be treated as
	// proof that a read was allowed. These five methods name the read
	// capabilities themselves. No role receives them implicitly; a grant has to
	// say so.
	{
		Name: "task/get", CLIOperation: "task-get", Handler: handleTaskQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "task_id"}, Optional: []string{"include_deleted_comments", "allow_incomplete"}},
		AllowedRoles: guestReadRoles(),
	},
	{
		Name: "task/list", CLIOperation: "task-list", Handler: handleTaskQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTaskSet, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr"},
			Optional: []string{"status", "status_category", "assignee", "priority", "issue_type", "queue", "parent",
				"cycle", "project", "team", "label", "task_id", "root_only", "include_deleted",
				"sort", "direction", "limit", "cursor", "allow_incomplete"},
		},
		AllowedRoles: guestReadRoles(),
	},
	{
		Name: "task/search", CLIOperation: "task-search", Handler: handleTaskQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTaskSet, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "text"},
			Optional: []string{"status", "status_category", "assignee", "priority", "issue_type", "queue", "parent",
				"cycle", "project", "team", "label", "task_id", "root_only", "include_deleted",
				"limit", "cursor", "allow_incomplete"},
		},
		AllowedRoles: guestReadRoles(),
	},
	{
		Name: "task/history", CLIOperation: "task-history", Handler: handleTaskQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "task_id"}, Optional: []string{"limit", "cursor", "include_payload", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
	{
		Name: "task/graph", CLIOperation: "task-graph", Handler: handleTaskQuery, OfflineQueue: OfflineQueueNever,
		Resource: ResourceTask, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "task_id"}, Optional: []string{"direction", "max_depth", "limit", "cursor", "include_deleted", "allow_incomplete"}},
		AllowedRoles: teamPolicyReadRoles(),
	},
}

// cycleManagementRoles gates cycle publication on the service surface. Deciding
// when a team's timebox starts and what it commits to is a planning-
// administrative act, which is the team lead's job -- and a team lead maps onto
// the maintainer service role. Holding the role is necessary, never sufficient:
// the signed entity must independently prove on-Nostr authority for the exact
// repository, team, and method.
func cycleManagementRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer}
}

// savedViewAuthorRoles gates the commands a principal runs on their own state:
// their personal views and their own favorites and subscriptions. Every role
// that may act at all may do this, because a filter you saved for yourself is
// not a privilege -- the rule that matters is that it has to be yours, and that
// is authorship rather than a role.
func savedViewAuthorRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker, RoleReviewer}
}

// savedViewManagementRoles gates shared-view publication on the service
// surface. Deciding what a whole team looks at is a planning-administrative
// act, which is the team lead's job -- and a team lead maps onto the maintainer
// service role. Holding the role is necessary, never sufficient: the signed
// entity must independently prove on-Nostr authority for that exact scope.
func savedViewManagementRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer}
}

// projectOwnerRoles gates the owner-level project commands on the service
// surface. Holding one of these roles is necessary, never sufficient: the
// signed entity must independently prove on-Nostr authority, and the resolved
// root principal must be the project's own owner.
func projectOwnerRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer}
}

// projectLeadRoles additionally admits the roles a project lead operates under.
// A lead is a planning role, not an administrative one, so gating updates at
// maintainer would have locked out the very people the owner/lead rule is meant
// to admit; the narrowing to owner-or-lead still happens against signed grants.
func projectLeadRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleWorker, RoleReviewer}
}

// workflowConfigurationRoles gates workflow publication on the service surface.
// Holding one of these roles is necessary, never sufficient: the signed entity
// must independently prove on-Nostr authority (repository owner, or an active
// grant scoped to workflow/publish) before the indexer projects it.
func workflowConfigurationRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer}
}

// templateRoles gates template publication on the service surface. It is
// deliberately the same narrow set workflow configuration uses: a template
// decides the state, priority, and labels every task created from it starts in,
// and an intake-form template decides what an outsider is allowed to say.
// Holding one of these roles is necessary, never sufficient — the signed entity
// must independently prove on-Nostr authority (repository owner, or an active
// grant scoped to template/publish) before the indexer projects it.
func templateRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer}
}

// teamPolicyOwnerRoles gates organization and team publication. The hierarchy
// every grant hangs from is owner-authored on the wire, so the service surface
// admits only the roles an owner operates under; the signed event's own signer
// is checked independently by the preparer.
func teamPolicyOwnerRoles() []Role {
	return []Role{RoleAdmin, RoleOperator}
}

// teamPolicyCoordinationRoles gates the security commitments that must be
// signed by the coordination epoch authority.
func teamPolicyCoordinationRoles() []Role {
	return []Role{RoleAdmin, RoleOperator}
}

// teamPolicyDelegationRoles additionally admits the maintainer and worker roles
// a delegating principal operates under. Holding the role is not sufficient:
// the delegate proposal still needs an active scope-matching parent grant.
func teamPolicyDelegationRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleWorker, RoleReviewer}
}

// triageRoles gates the decision commands on the service surface. Deciding
// whose requests become work is a maintainer-shaped act, and the signed
// triager role narrows onto it. Holding the service role is necessary and never
// sufficient: the coordination layer independently requires the signed triager
// role or repository ownership, so a maintainer without one decides nothing.
// triageRoles gates the five triage decisions and the two conversation-link
// mutations a triager makes while taking them.
//
// RoleTriager is listed because the indexer requires the signed triager role for
// exactly these operations; without it the coordinator and the indexer stated
// different rules about the same role, and the only principal who satisfied both
// was the repository owner.
func triageRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleTriager}
}

// intakeReadRoles gates the intake read commands. Every role that may read at
// all may run them, because what a caller actually sees is decided by the
// visibility rule against their own key rather than by their service role.
func intakeReadRoles() []Role {
	return teamPolicyReadRoles()
}

func teamPolicyReadRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker, RoleReviewer, RoleReadOnly}
}

// CanonicalMethodName reports whether name is a registry method's canonical
// name rather than an alias or an unknown value.
//
// A grant's method scope names a capability, and an alias is a second spelling
// of one. Accepting an alias would let two scopes that look different mean the
// same capability — and let a scope written against an alias silently stop
// matching if that alias is ever retired.
func CanonicalMethodName(name string) bool {
	name = strings.TrimSpace(name)
	for _, descriptor := range methodRegistry {
		if descriptor.Name == name {
			return true
		}
	}
	return false
}

// ValidateGrantMethodScopes refuses any method scope that is not a canonical
// registry method name. It is the service-side half of the protocol's
// shape-only method-scope rule, which cannot import this registry.
func ValidateGrantMethodScopes(scopes []string) error {
	for _, scope := range scopes {
		if !CanonicalMethodName(scope) {
			if _, alias := methodDescriptor(scope); alias {
				return fmt.Errorf("grant method scope %q is a registry alias; scopes must name canonical methods", scope)
			}
			return fmt.Errorf("grant method scope %q is not a registered method", scope)
		}
	}
	return nil
}

// ServiceRolesForGrantRoles maps the signed role vocabulary onto the service
// ACL roles. The mapping is deterministic and never manufactures authority: a
// signed role contributes a service role, and the grant's own scopes still bound
// what that role may touch.
//
// organization-owner is deliberately absent: it is implicit anchor-repository
// ownership and the protocol refuses to let a signed grant name it.
func ServiceRolesForGrantRoles(roles []protocol.GrantRole) []Role {
	mapped := map[Role]struct{}{}
	for _, role := range roles {
		switch role {
		case protocol.GrantRoleAdmin:
			mapped[RoleAdmin] = struct{}{}
		case protocol.GrantRoleOperator, protocol.GrantRoleOrganizationAdmin:
			mapped[RoleOperator] = struct{}{}
		case protocol.GrantRoleMaintainer, protocol.GrantRoleTeamLead:
			mapped[RoleMaintainer] = struct{}{}
		case protocol.GrantRoleDispatcher:
			mapped[RoleDispatcher] = struct{}{}
		case protocol.GrantRoleTriager:
			// A triager narrows onto BOTH roles, and needs both. RoleTriager is
			// what the triage descriptors list; RoleDispatcher is what accepting
			// a request needs, because acceptance converts through the ordinary
			// task/create path rather than through a triage-only side door.
			// Task/assign authority rides on the same RoleDispatcher coupling.
			// This is intentional: a triager who can accept work into the ledger
			// must also be able to assign it, or the triage surface scales only
			// half of the lifecycle it authorises.
			mapped[RoleDispatcher] = struct{}{}
			mapped[RoleTriager] = struct{}{}
		case protocol.GrantRoleWorker, protocol.GrantRoleTeamMember:
			mapped[RoleWorker] = struct{}{}
		case protocol.GrantRoleReviewer:
			mapped[RoleReviewer] = struct{}{}
		case protocol.GrantRoleReadOnly:
			mapped[RoleReadOnly] = struct{}{}
		case protocol.GrantRoleTeamGuest:
			mapped[RoleGuest] = struct{}{}
		case protocol.GrantRoleNotificationWorker:
			// Mapped onto its own service role and onto nothing else. The only
			// descriptor that lists it is notification/deliver, so this grant
			// role authorizes exactly one method and inherits nothing.
			mapped[RoleNotificationWorker] = struct{}{}
		case protocol.GrantRoleIntegrationBot:
			// Phase 3 gives the reserved role its own service role and nothing
			// else. The descriptors that list it are exactly the union of the
			// v1 app scope profiles, so this mapping invents no capability: it
			// names the ceiling the profile table already fixed.
			mapped[RoleIntegrationBot] = struct{}{}
		}
	}
	out := make([]Role, 0, len(mapped))
	for role := range mapped {
		out = append(out, role)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func taskAssignAuthorizedFields() []string {
	return []string{"task_id", "repo_addr", "assignee", "base_event_id", "execution_attempt_id", "agent_session_id", "branch", "lease_seconds"}
}

func allWriteRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher}
}

func protectedTransitionRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer}
}

func commentWriteRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker, RoleReviewer}
}

func guestCommentRoles() []Role {
	return append(commentWriteRoles(), RoleGuest)
}

func guestReadRoles() []Role {
	return append(teamPolicyReadRoles(), RoleGuest)
}

func memoryWriteRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker, RoleReviewer}
}

func memoryReadRoles() []Role {
	return append(memoryWriteRoles(), RoleReadOnly)
}

func methodDescriptor(name string) (MethodDescriptor, bool) {
	name = strings.TrimSpace(name)
	for _, descriptor := range methodRegistry {
		if descriptor.Name == name || contains(descriptor.Aliases, name) {
			return cloneMethodDescriptor(descriptor), true
		}
	}
	return MethodDescriptor{}, false
}

func methodDescriptorForCLI(operation string) (MethodDescriptor, bool) {
	operation = strings.TrimSpace(operation)
	for _, descriptor := range methodRegistry {
		if descriptor.CLIOperation == operation {
			return descriptor, true
		}
	}
	return MethodDescriptor{}, false
}

func cloneMethodDescriptor(descriptor MethodDescriptor) MethodDescriptor {
	out := descriptor
	out.Aliases = append([]string(nil), descriptor.Aliases...)
	out.Parameters.Required = append([]string(nil), descriptor.Parameters.Required...)
	out.Parameters.Optional = append([]string(nil), descriptor.Parameters.Optional...)
	out.AllowedRoles = append([]Role(nil), descriptor.AllowedRoles...)
	out.FieldAuthorization = append([]FieldAuthorization(nil), descriptor.FieldAuthorization...)
	for i := range out.FieldAuthorization {
		out.FieldAuthorization[i].AllowedFields = append([]string(nil), descriptor.FieldAuthorization[i].AllowedFields...)
		out.FieldAuthorization[i].DeniedFields = append([]string(nil), descriptor.FieldAuthorization[i].DeniedFields...)
	}
	return out
}

// MethodDescriptors returns a defensive copy in stable registry order.
func MethodDescriptors() []MethodDescriptor {
	out := make([]MethodDescriptor, len(methodRegistry))
	for i, descriptor := range methodRegistry {
		out[i] = cloneMethodDescriptor(descriptor)
	}
	return out
}

// MethodNameForCLIOperation resolves the stable CLI operation to its ContextVM
// method name.
func MethodNameForCLIOperation(operation string) (string, bool) {
	descriptor, ok := methodDescriptorForCLI(operation)
	return descriptor.Name, ok
}

// ErrQueueIneligible is the sentinel every offline-queue refusal wraps, so a
// caller can classify the refusal without matching on message text.
var ErrQueueIneligible = errors.New("operation is not eligible for offline queueing")

// QueueEligibilityError explains exactly which operation, and where relevant
// which parameter, made an offline queue request ineligible.
type QueueEligibilityError struct {
	Operation string
	Reason    string
	Field     string
}

func (e *QueueEligibilityError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Field) != "" {
		return fmt.Sprintf("operation %q cannot be queued offline: %s (%s)", e.Operation, e.Reason, e.Field)
	}
	return fmt.Sprintf("operation %q cannot be queued offline: %s", e.Operation, e.Reason)
}

func (e *QueueEligibilityError) Unwrap() error { return ErrQueueIneligible }

func queueRefusal(operation, reason, field string) error {
	return &QueueEligibilityError{Operation: strings.TrimSpace(operation), Reason: reason, Field: field}
}

// queueRoutingParameters are addressing inputs rather than mutated content, so
// they never count as a changed field when a queued request is evaluated.
var queueRoutingParameters = map[string]struct{}{
	"task_id": {}, "base_event_id": {}, "repo_addr": {},
	// The strict-V3 base is a concurrency token, not mutated content, exactly
	// as base_event_id is. Omitting it here would make a queued update that
	// carries it refuse as though the caller had asked to write an
	// unqueueable field.
	"expected_frontier_digest": {},
}

// queueableTaskUpdateFields is the settled scalar/set/dependency/design/date/
// estimate/skill/spec surface a client may hold locally. Everything outside it
// — status, assignee, checkpoint, execution, review, and every unknown key — is
// refused fail-closed, because those fields either encode an authority decision
// or have no reviewed offline semantics yet.
//
// `parent` is deliberately outside it: a parent change is decided by a
// coordinator preflight against one active generation — the cycle, depth, and
// epic rules — so an offline client holding one would be holding a placement no
// authority has agreed to. `issue_type` is outside it for the same reason at
// one remove: it is what makes a task eligible to be a parent.
// `acceptance_criteria` stays outside it as the fail-closed default this list
// is built on: it is admitted when its offline semantics are reviewed, not
// because it happens to be a string.
var queueableTaskUpdateFields = map[string]struct{}{
	"title": {}, "description": {}, "priority": {}, "epic": {}, "notes": {},
	"set_labels": {}, "add_labels": {}, "remove_labels": {},
	"add_dependencies": {}, "remove_dependencies": {},
	"add_typed_dependencies": {}, "remove_typed_dependencies": {},
	"add_edges": {}, "remove_edge_ids": {},
	"design": {}, "due_at": {}, "expires_at": {}, "estimate_points": {},
	"set_skills": {}, "add_skills": {}, "remove_skills": {},
	"set_spec_ids": {}, "add_spec_ids": {}, "remove_spec_ids": {},
	"clear_fields": {},
}

// queueDeniedTaskCreateFields are display-identity and certification requests.
// They allocate scarce authoritative names, so an offline client must not hold
// an intent that presumes an allocation the coordinator never made.
var queueDeniedTaskCreateFields = map[string]struct{}{
	"alias": {}, "provisional_alias": {}, "display_prefix": {},
	"allocation_id": {}, "allocate_display_id": {}, "allocate_display_ids": {},
	"root_alias": {},
}

// QueueEligibilityForCLIOperation reports whether a stable CLI operation and
// its parameters may be durably queued by a client before publication.
//
// It is fail-closed by construction: an unknown operation, a method with no
// declared policy, and any parameter the policy does not explicitly accept are
// all refusals.
func QueueEligibilityForCLIOperation(operation string, params map[string]any) error {
	operation = strings.TrimSpace(operation)
	descriptor, ok := methodDescriptorForCLI(operation)
	if !ok {
		return queueRefusal(operation, "unknown CLI operation", "")
	}
	switch descriptor.OfflineQueue {
	case OfflineQueueAllowed:
		return nil
	case OfflineQueueValidateParams:
		return queueParameterEligibility(descriptor, params)
	case OfflineQueueNever:
		return queueRefusal(operation, "the operation requires an authoritative response at submission time", "")
	default:
		return queueRefusal(operation, "the method declares no offline queue policy", "")
	}
}

func queueParameterEligibility(descriptor MethodDescriptor, params map[string]any) error {
	switch descriptor.Name {
	case "task/create":
		for key := range params {
			normalized := strings.TrimSpace(key)
			if _, denied := queueDeniedTaskCreateFields[normalized]; denied {
				return queueRefusal(descriptor.CLIOperation, "display identity allocation cannot be requested offline", normalized)
			}
			if strings.Contains(normalized, "certif") {
				return queueRefusal(descriptor.CLIOperation, "certification cannot be requested offline", normalized)
			}
		}
		return nil
	case "task/update":
		changed := 0
		for key := range params {
			normalized := strings.TrimSpace(key)
			if _, routing := queueRoutingParameters[normalized]; routing {
				continue
			}
			if _, allowed := queueableTaskUpdateFields[normalized]; !allowed {
				return queueRefusal(descriptor.CLIOperation, "field cannot be updated offline", normalized)
			}
			changed++
		}
		if changed == 0 {
			return queueRefusal(descriptor.CLIOperation, "no queueable field was requested", "")
		}
		return queueableClearFields(descriptor, params)
	default:
		return queueRefusal(descriptor.CLIOperation, "the method declares parameter validation but implements none", "")
	}
}

// queueableClearFields holds clear_fields to exactly the same allowed surface as
// a set: clearing a field a client may not set would be an equivalent bypass.
func queueableClearFields(descriptor MethodDescriptor, params map[string]any) error {
	raw, present := params["clear_fields"]
	if !present || raw == nil {
		return nil
	}
	values, err := queueClearFieldValues(raw)
	if err != nil {
		return queueRefusal(descriptor.CLIOperation, err.Error(), "clear_fields")
	}
	if len(values) == 0 {
		return queueRefusal(descriptor.CLIOperation, "clear_fields must not be empty", "clear_fields")
	}
	for _, value := range values {
		normalized := strings.TrimSpace(value)
		if normalized == "" || normalized == "clear_fields" {
			return queueRefusal(descriptor.CLIOperation, "clear_fields values must name a clearable field", normalized)
		}
		if _, allowed := queueableTaskUpdateFields[normalized]; !allowed {
			return queueRefusal(descriptor.CLIOperation, "field cannot be cleared offline", normalized)
		}
	}
	return nil
}

func queueClearFieldValues(raw any) ([]string, error) {
	switch typed := raw.(type) {
	case []string:
		return append([]string(nil), typed...), nil
	case string:
		return []string{typed}, nil
	case []any:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			value, ok := item.(string)
			if !ok {
				return nil, errors.New("clear_fields values must be strings")
			}
			values = append(values, value)
		}
		return values, nil
	default:
		return nil, errors.New("clear_fields must be a string list")
	}
}

func fieldAuthorizationFor(descriptor MethodDescriptor, role Role) (FieldAuthorization, bool) {
	for _, authorization := range descriptor.FieldAuthorization {
		if authorization.Role == role {
			return authorization, true
		}
	}
	return FieldAuthorization{}, false
}
