// Code generated from the published Manifest v1 API contract. DO NOT EDIT.
//
// Source: docs/api/v1/method-manifest.json and docs/api/v1/schema-contract.json.
// Regenerate with: go generate ./sdk/go/manifest/...
//
// This file is the SDK's whole knowledge of the wire contract. If the published
// contract moves, TestGeneratedContractMatchesThePublishedManifest fails and
// this file must be regenerated -- which is what keeps a client from being
// compiled against a contract the coordinator no longer serves.

package manifest

// ContractSchemaID is the published v1 schema identity this SDK was generated
// against. A client may report it so a mismatch with a deployment is a fact
// somebody can see rather than a puzzle.
const ContractSchemaID = "8fddb398f6c76cb912bd4d93f591c0f6e1939ae6668293677600d3baa3b67659"

// ContractVersion names the published contract generation.
const ContractVersion = "manifest.api.schema-contract.v1"

// MethodManifestVersion names the manifest this file was generated from.
const MethodManifestVersion = "manifest.api.method-manifest.v1"

// ScopeProfile is the closed v1 scope-profile vocabulary. Extending it requires
// a new schema name on the coordinator, so this list is complete by
// construction rather than by convention.
type ScopeProfile string

const (
	ScopeCommentWrite     ScopeProfile = "comment:write"
	ScopeNotificationRead ScopeProfile = "notification:read"
	ScopeProjectRead      ScopeProfile = "project:read"
	ScopeProjectWrite     ScopeProfile = "project:write"
	ScopeTaskRead         ScopeProfile = "task:read"
	ScopeTaskWrite        ScopeProfile = "task:write"
)

// AllScopeProfiles returns the complete sorted vocabulary.
func AllScopeProfiles() []ScopeProfile {
	return []ScopeProfile{
		ScopeCommentWrite,
		ScopeNotificationRead,
		ScopeProjectRead,
		ScopeProjectWrite,
		ScopeTaskRead,
		ScopeTaskWrite,
	}
}

// Canonical registry method names. They are constants so a caller names a
// capability the contract publishes rather than a string it typed.
const (
	MethodAbuseBudgetGet          = "abuse-budget/get"
	MethodAbuseBudgetSet          = "abuse-budget/set"
	MethodAppInstall              = "app/install"
	MethodAppRegister             = "app/register"
	MethodAppRevoke               = "app/revoke"
	MethodAppUpdate               = "app/update"
	MethodBeadsImportApply        = "beads/import-apply"
	MethodBeadsImportPlan         = "beads/import-plan"
	MethodBeadsRevertApply        = "beads/revert-apply"
	MethodBeadsRevertPlan         = "beads/revert-plan"
	MethodConversationLink        = "conversation/link"
	MethodConversationList        = "conversation/list"
	MethodConversationOriginsSet  = "conversation/origins-set"
	MethodConversationUnlink      = "conversation/unlink"
	MethodCustomerArchive         = "customer/archive"
	MethodCustomerCreate          = "customer/create"
	MethodCustomerLinkRequest     = "customer/link-request"
	MethodCustomerUnlinkRequest   = "customer/unlink-request"
	MethodCustomerUpdate          = "customer/update"
	MethodCycleAddTask            = "cycle/add-task"
	MethodCycleClose              = "cycle/close"
	MethodCycleCreate             = "cycle/create"
	MethodCycleGet                = "cycle/get"
	MethodCycleList               = "cycle/list"
	MethodCycleRemoveTask         = "cycle/remove-task"
	MethodCycleRollover           = "cycle/rollover"
	MethodCycleUpdate             = "cycle/update"
	MethodDashboardCreate         = "dashboard/create"
	MethodDashboardDelete         = "dashboard/delete"
	MethodDashboardGet            = "dashboard/get"
	MethodDashboardList           = "dashboard/list"
	MethodDashboardUpdate         = "dashboard/update"
	MethodEpicCloseEligible       = "epic/close-eligible"
	MethodFormulaPublish          = "formula/publish"
	MethodGrantCheck              = "grant/check"
	MethodGrantDelegate           = "grant/delegate"
	MethodGrantIssue              = "grant/issue"
	MethodGrantList               = "grant/list"
	MethodGrantRevoke             = "grant/revoke"
	MethodGrantRotateKey          = "grant/rotate-key"
	MethodIdentityAuthoritySet    = "identity/authority-set"
	MethodIdentityBind            = "identity/bind"
	MethodIdentityRotate          = "identity/rotate"
	MethodIdentityUnbind          = "identity/unbind"
	MethodInboxAdvance            = "inbox/advance"
	MethodInboxDismiss            = "inbox/dismiss"
	MethodInboxList               = "inbox/list"
	MethodInboxRead               = "inbox/read"
	MethodInboxSnooze             = "inbox/snooze"
	MethodInitiativeCreate        = "initiative/create"
	MethodInitiativeList          = "initiative/list"
	MethodInitiativeUpdate        = "initiative/update"
	MethodIntakeList              = "intake/list"
	MethodIntakeShow              = "intake/show"
	MethodMemoryForget            = "memory/forget"
	MethodMemoryList              = "memory/list"
	MethodMemoryPrime             = "memory/prime"
	MethodMemoryRecall            = "memory/recall"
	MethodMemoryRemember          = "memory/remember"
	MethodMoleculeBurn            = "molecule/burn"
	MethodMoleculeGateRespond     = "molecule/gate-respond"
	MethodMoleculePour            = "molecule/pour"
	MethodMoleculePromote         = "molecule/promote"
	MethodNotificationDeliver     = "notification/deliver"
	MethodNotifyPrefsGet          = "notify-prefs/get"
	MethodNotifyPrefsSet          = "notify-prefs/set"
	MethodOrgGet                  = "org/get"
	MethodOrgList                 = "org/list"
	MethodOrgPublish              = "org/publish"
	MethodProjectAddTask          = "project/add-task"
	MethodProjectArchive          = "project/archive"
	MethodProjectCreate           = "project/create"
	MethodProjectGet              = "project/get"
	MethodProjectHealthAdd        = "project/health-add"
	MethodProjectHealthList       = "project/health-list"
	MethodProjectList             = "project/list"
	MethodProjectRemoveTask       = "project/remove-task"
	MethodProjectRollup           = "project/rollup"
	MethodProjectUpdate           = "project/update"
	MethodQueueClaimNext          = "queue/claim-next"
	MethodQueueEnqueue            = "queue/enqueue"
	MethodQueueList               = "queue/list"
	MethodRetentionPolicyGet      = "retention-policy/get"
	MethodRetentionPolicySet      = "retention-policy/set"
	MethodRetentionCompact        = "retention/compact"
	MethodRoadmapList             = "roadmap/list"
	MethodRoutingRulesGet         = "routing/rules-get"
	MethodRoutingRulesSet         = "routing/rules-set"
	MethodSlaPolicyGet            = "sla/policy-get"
	MethodSlaPolicySet            = "sla/policy-set"
	MethodTaskArchive             = "task/archive"
	MethodTaskAssign              = "task/assign"
	MethodTaskClaim               = "task/claim"
	MethodTaskClose               = "task/close"
	MethodTaskCommentAdd          = "task/comment-add"
	MethodTaskCommentDelete       = "task/comment-delete"
	MethodTaskCommentEdit         = "task/comment-edit"
	MethodTaskCreate              = "task/create"
	MethodTaskDefer               = "task/defer"
	MethodTaskDelete              = "task/delete"
	MethodTaskDuplicate           = "task/duplicate"
	MethodTaskDuplicateMerge      = "task/duplicate-merge"
	MethodTaskGet                 = "task/get"
	MethodTaskGraph               = "task/graph"
	MethodTaskHistory             = "task/history"
	MethodTaskHook                = "task/hook"
	MethodTaskList                = "task/list"
	MethodTaskNoteAdd             = "task/note-add"
	MethodTaskPin                 = "task/pin"
	MethodTaskPurge               = "task/purge"
	MethodTaskQualityStatus       = "task/quality-status"
	MethodTaskRelease             = "task/release"
	MethodTaskReopen              = "task/reopen"
	MethodTaskRestore             = "task/restore"
	MethodTaskSearch              = "task/search"
	MethodTaskSupersede           = "task/supersede"
	MethodTaskUnarchive           = "task/unarchive"
	MethodTaskUndefer             = "task/undefer"
	MethodTaskUnhook              = "task/unhook"
	MethodTaskUnpin               = "task/unpin"
	MethodTaskUpdate              = "task/update"
	MethodTeamGet                 = "team/get"
	MethodTeamList                = "team/list"
	MethodTeamPublish             = "team/publish"
	MethodTemplateGet             = "template/get"
	MethodTemplateList            = "template/list"
	MethodTemplatePublish         = "template/publish"
	MethodTriageAccept            = "triage/accept"
	MethodTriageDecline           = "triage/decline"
	MethodTriageMerge             = "triage/merge"
	MethodTriageRoute             = "triage/route"
	MethodTriageSnooze            = "triage/snooze"
	MethodViewCreate              = "view/create"
	MethodViewDelete              = "view/delete"
	MethodViewFavorite            = "view/favorite"
	MethodViewGet                 = "view/get"
	MethodViewList                = "view/list"
	MethodViewMembershipDelta     = "view/membership-delta"
	MethodViewRun                 = "view/run"
	MethodViewShare               = "view/share"
	MethodViewSubscribe           = "view/subscribe"
	MethodViewUnfavorite          = "view/unfavorite"
	MethodViewUnsubscribe         = "view/unsubscribe"
	MethodViewUpdate              = "view/update"
	MethodWorkflowCheckTransition = "workflow/check-transition"
	MethodWorkflowGet             = "workflow/get"
	MethodWorkflowList            = "workflow/list"
	MethodWorkflowPublish         = "workflow/publish"
)

// MethodInfo is one method as the published contract states it.
type MethodInfo struct {
	Method         string
	Mutation       string
	Resource       string
	Read           bool
	AllowedRoles   []string
	RequiredParams []string
	OptionalParams []string
	ScopeProfiles  []ScopeProfile
	// GraphQLFields names the root Query fields that reach this method. It is
	// EMPTY for a method the v1 GraphQL surface exposes no field for -- an
	// installation may admit such a method and still find nothing to call here,
	// and the SDK says so rather than sending a request that cannot work.
	GraphQLFields []string
}

var scopeProfileMethods = map[ScopeProfile][]string{
	ScopeCommentWrite:     {"task/comment-add", "task/note-add"},
	ScopeNotificationRead: {"inbox/list", "notify-prefs/get"},
	ScopeProjectRead:      {"initiative/list", "project/get", "project/health-list", "project/list", "project/rollup", "roadmap/list"},
	ScopeProjectWrite:     {"initiative/create", "initiative/update", "project/add-task", "project/archive", "project/create", "project/health-add", "project/remove-task", "project/update"},
	ScopeTaskRead:         {"task/get", "task/graph", "task/history", "task/list", "task/search"},
	ScopeTaskWrite:        {"task/archive", "task/assign", "task/claim", "task/close", "task/create", "task/defer", "task/duplicate", "task/duplicate-merge", "task/hook", "task/pin", "task/release", "task/reopen", "task/supersede", "task/unarchive", "task/undefer", "task/unhook", "task/unpin", "task/update"},
}

var methodInfo = map[string]MethodInfo{
	"abuse-budget/get": {
		Method:         "abuse-budget/get",
		Resource:       "abuse-budget",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
	},
	"abuse-budget/set": {
		Method:         "abuse-budget/set",
		Mutation:       "abuse-budget",
		Resource:       "abuse-budget",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"abuse_budget_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"app/install": {
		Method:         "app/install",
		Mutation:       "team-policy",
		Resource:       "role-grant",
		Read:           false,
		AllowedRoles:   []string{"admin", "operator"},
		RequiredParams: []string{"challenge_event", "repo_addr", "security_event", "team"},
		OptionalParams: []string{"distribution_events", "grant_snapshot_event", "rotation_event", "team_snapshot_event"},
	},
	"app/register": {
		Method:         "app/register",
		Mutation:       "app-registration",
		Resource:       "app-registration",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"app_event", "repo_addr"},
	},
	"app/revoke": {
		Method:         "app/revoke",
		Mutation:       "app-registration",
		Resource:       "app-registration",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"app_event", "expected_event_id", "repo_addr"},
	},
	"app/update": {
		Method:         "app/update",
		Mutation:       "app-registration",
		Resource:       "app-registration",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"app_event", "expected_event_id", "repo_addr"},
	},
	"beads/import-apply": {
		Method:         "beads/import-apply",
		Mutation:       "import",
		Resource:       "import",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"at", "command_id", "generation_token", "import", "policy", "policy_event_id", "repo_addr", "resource"},
		OptionalParams: []string{"base_event_id", "comment", "desired", "operation_event", "task_id"},
	},
	"beads/import-plan": {
		Method:         "beads/import-plan",
		Resource:       "import",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"at", "command_id", "generation_token", "import", "policy", "policy_event_id", "repo_addr", "resource"},
		OptionalParams: []string{"base_event_id", "comment", "desired", "operation_event", "task_id"},
	},
	"beads/revert-apply": {
		Method:         "beads/revert-apply",
		Mutation:       "import",
		Resource:       "import",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"at", "command_id", "generation_token", "original_batch_id", "plan_digest", "policy", "policy_event_id", "repo_addr", "resource", "resource_id", "revert_batch_id"},
		OptionalParams: []string{"base_event_id", "operation_event", "original_event_id", "projection_digest"},
	},
	"beads/revert-plan": {
		Method:         "beads/revert-plan",
		Resource:       "import",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"at", "command_id", "generation_token", "original_batch_id", "plan_digest", "policy", "policy_event_id", "repo_addr", "resource", "resource_id", "revert_batch_id"},
		OptionalParams: []string{"base_event_id", "operation_event", "original_event_id", "projection_digest"},
	},
	"conversation/link": {
		Method:         "conversation/link",
		Mutation:       "conversation",
		Resource:       "conversation",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "triager"},
		RequiredParams: []string{"conversation_event", "expected_frontier_digest", "repo_addr"},
	},
	"conversation/list": {
		Method:         "conversation/list",
		Resource:       "conversation",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "target", "target_kind"},
	},
	"conversation/origins-set": {
		Method:         "conversation/origins-set",
		Mutation:       "conversation-origins",
		Resource:       "conversation-origins",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"origins_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"conversation/unlink": {
		Method:         "conversation/unlink",
		Mutation:       "conversation",
		Resource:       "conversation",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "triager"},
		RequiredParams: []string{"conversation_event", "expected_frontier_digest", "repo_addr"},
	},
	"customer/archive": {
		Method:         "customer/archive",
		Mutation:       "customer",
		Resource:       "customer",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"customer_event", "expected_event_id", "repo_addr"},
	},
	"customer/create": {
		Method:         "customer/create",
		Mutation:       "customer",
		Resource:       "customer",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"customer_event", "repo_addr"},
	},
	"customer/link-request": {
		Method:         "customer/link-request",
		Mutation:       "customer",
		Resource:       "customer",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"customer_event", "expected_event_id", "repo_addr"},
	},
	"customer/unlink-request": {
		Method:         "customer/unlink-request",
		Mutation:       "customer",
		Resource:       "customer",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"customer_event", "expected_event_id", "repo_addr"},
	},
	"customer/update": {
		Method:         "customer/update",
		Mutation:       "customer",
		Resource:       "customer",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"customer_event", "expected_event_id", "repo_addr"},
	},
	"cycle/add-task": {
		Method:         "cycle/add-task",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "cycle", "repo_addr", "task_id"},
		OptionalParams: []string{"expected_current_cycle", "expected_cycle_event_id"},
	},
	"cycle/close": {
		Method:         "cycle/close",
		Mutation:       "cycle",
		Resource:       "cycle",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"cycle_event", "expected_event_id", "repo_addr"},
	},
	"cycle/create": {
		Method:         "cycle/create",
		Mutation:       "cycle",
		Resource:       "cycle",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"cycle_event", "repo_addr"},
	},
	"cycle/get": {
		Method:         "cycle/get",
		Resource:       "cycle",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"cycle", "repo_addr"},
		OptionalParams: []string{"allow_incomplete", "at", "event_id"},
		GraphQLFields:  []string{"cycle"},
	},
	"cycle/list": {
		Method:         "cycle/list",
		Resource:       "cycle",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "at", "include_closed", "limit", "phase", "team"},
		GraphQLFields:  []string{"cycles"},
	},
	"cycle/remove-task": {
		Method:         "cycle/remove-task",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "cycle", "repo_addr", "task_id"},
		OptionalParams: []string{"expected_current_cycle", "expected_cycle_event_id"},
	},
	"cycle/rollover": {
		Method:         "cycle/rollover",
		Mutation:       "cycle-rollover",
		Resource:       "cycle",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"close_event", "expected_event_id", "repo_addr", "successor_event"},
	},
	"cycle/update": {
		Method:         "cycle/update",
		Mutation:       "cycle",
		Resource:       "cycle",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"cycle_event", "expected_event_id", "repo_addr"},
	},
	"dashboard/create": {
		Method:         "dashboard/create",
		Mutation:       "dashboard",
		Resource:       "dashboard",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"dashboard_event", "repo_addr"},
	},
	"dashboard/delete": {
		Method:         "dashboard/delete",
		Mutation:       "dashboard",
		Resource:       "dashboard",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"dashboard_event", "expected_event_id", "repo_addr"},
	},
	"dashboard/get": {
		Method:         "dashboard/get",
		Resource:       "dashboard",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"dashboard", "repo_addr"},
		OptionalParams: []string{"allow_incomplete", "event_id", "include_deleted"},
	},
	"dashboard/list": {
		Method:         "dashboard/list",
		Resource:       "dashboard",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "include_deleted", "limit", "owner", "scope", "team"},
	},
	"dashboard/update": {
		Method:         "dashboard/update",
		Mutation:       "dashboard",
		Resource:       "dashboard",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"dashboard_event", "expected_event_id", "repo_addr"},
	},
	"epic/close-eligible": {
		Method:         "epic/close-eligible",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"epic_task_id", "expected_generation", "expected_hierarchy_digest", "expected_projection_revision", "repo_addr"},
		OptionalParams: []string{"acceptance_evidence_ids", "close_reason"},
	},
	"formula/publish": {
		Method:         "formula/publish",
		Mutation:       "formula",
		Resource:       "formula",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"formula_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"grant/check": {
		Method:         "grant/check",
		Resource:       "role-grant",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "signer"},
		OptionalParams: []string{"allow_incomplete", "at", "grant", "method", "project", "reviewer_identity", "team", "worker_identity"},
	},
	"grant/delegate": {
		Method:         "grant/delegate",
		Mutation:       "team-policy",
		Resource:       "role-grant",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "security_event", "team"},
		OptionalParams: []string{"distribution_events", "grant_event", "grant_snapshot_event", "rotation_event", "team_snapshot_event"},
	},
	"grant/issue": {
		Method:         "grant/issue",
		Mutation:       "team-policy",
		Resource:       "role-grant",
		Read:           false,
		AllowedRoles:   []string{"admin", "operator"},
		RequiredParams: []string{"repo_addr", "security_event", "team"},
		OptionalParams: []string{"distribution_events", "grant_snapshot_event", "rotation_event", "team_snapshot_event"},
	},
	"grant/list": {
		Method:         "grant/list",
		Resource:       "role-grant",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "delegated_key", "principal", "state", "team"},
	},
	"grant/revoke": {
		Method:         "grant/revoke",
		Mutation:       "team-policy",
		Resource:       "role-grant",
		Read:           false,
		AllowedRoles:   []string{"admin", "operator"},
		RequiredParams: []string{"repo_addr", "security_event", "team"},
		OptionalParams: []string{"distribution_events", "grant_snapshot_event", "rotation_event", "team_snapshot_event"},
	},
	"grant/rotate-key": {
		Method:         "grant/rotate-key",
		Mutation:       "team-policy",
		Resource:       "role-grant",
		Read:           false,
		AllowedRoles:   []string{"admin", "operator"},
		RequiredParams: []string{"repo_addr", "security_event", "team"},
		OptionalParams: []string{"distribution_events", "team_snapshot_event"},
	},
	"identity/authority-set": {
		Method:         "identity/authority-set",
		Mutation:       "identity-authority",
		Resource:       "identity-authority",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"identity_authority_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"identity/bind": {
		Method:         "identity/bind",
		Mutation:       "identity-binding",
		Resource:       "identity-binding",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"identity_binding_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"identity/rotate": {
		Method:         "identity/rotate",
		Mutation:       "identity-binding",
		Resource:       "identity-binding",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"expected_event_id", "identity_binding_event", "repo_addr"},
	},
	"identity/unbind": {
		Method:         "identity/unbind",
		Mutation:       "identity-binding",
		Resource:       "identity-binding",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"expected_event_id", "identity_binding_event", "repo_addr"},
	},
	"inbox/advance": {
		Method:         "inbox/advance",
		Mutation:       "inbox-state",
		Resource:       "inbox",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"inbox_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"inbox/dismiss": {
		Method:         "inbox/dismiss",
		Mutation:       "inbox-state",
		Resource:       "inbox",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"inbox_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"inbox/list": {
		Method:         "inbox/list",
		Resource:       "inbox",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"after_cursor", "allow_incomplete", "evaluated_at", "include_dismissed", "include_read", "include_snoozed", "limit", "owner"},
		ScopeProfiles: []ScopeProfile{
			ScopeNotificationRead,
		},
		GraphQLFields: []string{"inbox"},
	},
	"inbox/read": {
		Method:         "inbox/read",
		Mutation:       "inbox-state",
		Resource:       "inbox",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"inbox_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"inbox/snooze": {
		Method:         "inbox/snooze",
		Mutation:       "inbox-state",
		Resource:       "inbox",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"inbox_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"initiative/create": {
		Method:         "initiative/create",
		Mutation:       "project",
		Resource:       "project",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"project_event", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"initiative/list": {
		Method:         "initiative/list",
		Resource:       "project",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "include_archived", "limit", "parent", "team"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectRead,
		},
		GraphQLFields: []string{"initiatives"},
	},
	"initiative/update": {
		Method:         "initiative/update",
		Mutation:       "project",
		Resource:       "project",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"expected_event_id", "project_event", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"intake/list": {
		Method:         "intake/list",
		Resource:       "intake",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "disposition", "limit", "linked_task", "state", "submitter"},
		GraphQLFields:  []string{"intakes"},
	},
	"intake/show": {
		Method:         "intake/show",
		Resource:       "intake",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"intake", "repo_addr"},
		OptionalParams: []string{"allow_incomplete"},
		GraphQLFields:  []string{"intake"},
	},
	"memory/forget": {
		Method:         "memory/forget",
		Mutation:       "memory",
		Resource:       "memory",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"operation_event", "repo_addr"},
	},
	"memory/list": {
		Method:         "memory/list",
		Resource:       "memory",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"owner", "scope", "scope_ref", "search", "tags"},
	},
	"memory/prime": {
		Method:         "memory/prime",
		Resource:       "memory",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"max_bytes", "max_tokens", "owner", "query", "scope", "scope_ref", "tags"},
	},
	"memory/recall": {
		Method:         "memory/recall",
		Resource:       "memory",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"identifier", "repo_addr"},
		OptionalParams: []string{"owner", "scope", "scope_ref"},
	},
	"memory/remember": {
		Method:         "memory/remember",
		Mutation:       "memory",
		Resource:       "memory",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"operation_event", "repo_addr"},
	},
	"molecule/burn": {
		Method:         "molecule/burn",
		Mutation:       "molecule",
		Resource:       "molecule",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"evaluation_time", "expected_generation", "expected_run_event_id", "expected_run_revision", "plan_digest", "policy", "policy_event_id", "repo_addr", "run_id", "task_base_revisions"},
	},
	"molecule/gate-respond": {
		Method:         "molecule/gate-respond",
		Mutation:       "gate",
		Resource:       "gate",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "reviewer"},
		RequiredParams: []string{"operation_event", "repo_addr"},
	},
	"molecule/pour": {
		Method:         "molecule/pour",
		Mutation:       "molecule",
		Resource:       "molecule",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"bindings", "category", "evaluation_time", "instance_key", "mode", "policy", "policy_event_id", "proto", "repo_addr"},
		OptionalParams: []string{"allocate_display_ids", "display_prefix", "expected_generation", "root_alias", "team_id", "ttl_seconds"},
	},
	"molecule/promote": {
		Method:         "molecule/promote",
		Mutation:       "molecule",
		Resource:       "molecule",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"evaluation_time", "expected_generation", "expected_run_event_id", "expected_run_revision", "plan_digest", "policy", "policy_event_id", "repo_addr", "run_id", "task_base_revisions"},
	},
	"notification/deliver": {
		Method:         "notification/deliver",
		Mutation:       "notification-delivery",
		Resource:       "notification-delivery",
		Read:           false,
		AllowedRoles:   []string{"notification-worker"},
		RequiredParams: []string{"delivery_event", "gift_wrap", "repo_addr"},
	},
	"notify-prefs/get": {
		Method:         "notify-prefs/get",
		Resource:       "notification-preferences",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "event_id", "owner", "policy", "policy_event_id"},
		ScopeProfiles: []ScopeProfile{
			ScopeNotificationRead,
		},
		GraphQLFields: []string{"notificationPreferences"},
	},
	"notify-prefs/set": {
		Method:         "notify-prefs/set",
		Mutation:       "notification-preferences",
		Resource:       "notification-preferences",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"preference_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"org/get": {
		Method:         "org/get",
		Resource:       "organization",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"organization", "repo_addr"},
		OptionalParams: []string{"allow_incomplete"},
	},
	"org/list": {
		Method:         "org/list",
		Resource:       "organization",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete"},
	},
	"org/publish": {
		Method:         "org/publish",
		Mutation:       "team-policy",
		Resource:       "organization",
		Read:           false,
		AllowedRoles:   []string{"admin", "operator"},
		RequiredParams: []string{"organization_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"project/add-task": {
		Method:         "project/add-task",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"base_event_id", "project", "repo_addr", "task_id"},
		OptionalParams: []string{"expected_project_event_id"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"project/archive": {
		Method:         "project/archive",
		Mutation:       "project",
		Resource:       "project",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"expected_event_id", "project_event", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"project/create": {
		Method:         "project/create",
		Mutation:       "project",
		Resource:       "project",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"project_event", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"project/get": {
		Method:         "project/get",
		Resource:       "project",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "guest", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"project", "repo_addr"},
		OptionalParams: []string{"allow_incomplete", "event_id"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectRead,
		},
		GraphQLFields: []string{"project"},
	},
	"project/health-add": {
		Method:         "project/health-add",
		Mutation:       "project-health",
		Resource:       "project",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"health_event", "repo_addr"},
		OptionalParams: []string{"expected_frontier_digest"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"project/health-list": {
		Method:         "project/health-list",
		Resource:       "project",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"project", "repo_addr"},
		OptionalParams: []string{"allow_incomplete", "limit"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectRead,
		},
		GraphQLFields: []string{"projectHealth"},
	},
	"project/list": {
		Method:         "project/list",
		Resource:       "project",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "guest", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "include_archived", "limit", "parent", "team", "variant"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectRead,
		},
		GraphQLFields: []string{"projects"},
	},
	"project/remove-task": {
		Method:         "project/remove-task",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"base_event_id", "project", "repo_addr", "task_id"},
		OptionalParams: []string{"expected_project_event_id"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"project/rollup": {
		Method:         "project/rollup",
		Resource:       "project",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"project", "repo_addr"},
		OptionalParams: []string{"allow_incomplete"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectRead,
		},
		GraphQLFields: []string{"projectRollup"},
	},
	"project/update": {
		Method:         "project/update",
		Mutation:       "project",
		Resource:       "project",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"expected_event_id", "project_event", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectWrite,
		},
	},
	"queue/claim-next": {
		Method:         "queue/claim-next",
		Mutation:       "task",
		Resource:       "queue",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "worker"},
		RequiredParams: []string{"base_event_id", "repo_addr"},
		OptionalParams: []string{"lease_seconds", "queue"},
	},
	"queue/enqueue": {
		Method:         "queue/enqueue",
		Mutation:       "queue",
		Resource:       "queue-task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "repo_addr", "task_id"},
		OptionalParams: []string{"queue"},
	},
	"queue/list": {
		Method:         "queue/list",
		Resource:       "queue",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"queue"},
	},
	"retention-policy/get": {
		Method:         "retention-policy/get",
		Resource:       "retention-policy",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
	},
	"retention-policy/set": {
		Method:         "retention-policy/set",
		Mutation:       "retention-policy",
		Resource:       "retention-policy",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"repo_addr", "retention_policy_event"},
		OptionalParams: []string{"expected_event_id"},
	},
	"retention/compact": {
		Method:         "retention/compact",
		Mutation:       "compaction",
		Resource:       "compaction",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"compaction_event", "repo_addr"},
		OptionalParams: []string{"expected_frontier_digest"},
	},
	"roadmap/list": {
		Method:         "roadmap/list",
		Resource:       "project",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "include_archived", "include_rollup", "limit", "team", "variant"},
		ScopeProfiles: []ScopeProfile{
			ScopeProjectRead,
		},
		GraphQLFields: []string{"roadmap"},
	},
	"routing/rules-get": {
		Method:         "routing/rules-get",
		Resource:       "routing-rules",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
	},
	"routing/rules-set": {
		Method:         "routing/rules-set",
		Mutation:       "routing-rules",
		Resource:       "routing-rules",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"repo_addr", "routing_rules_event"},
		OptionalParams: []string{"expected_event_id"},
	},
	"sla/policy-get": {
		Method:         "sla/policy-get",
		Resource:       "sla-policy",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
	},
	"sla/policy-set": {
		Method:         "sla/policy-set",
		Mutation:       "sla-policy",
		Resource:       "sla-policy",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"repo_addr", "sla_policy_event"},
		OptionalParams: []string{"expected_event_id"},
	},
	"task/archive": {
		Method:         "task/archive",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "reason", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/assign": {
		Method:         "task/assign",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"assignee", "base_event_id", "task_id"},
		OptionalParams: []string{"agent_session_id", "branch", "execution_attempt_id", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/claim": {
		Method:         "task/claim",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "worker"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"agent_session_id", "branch", "claimer", "dispatch", "execution_attempt_id", "lease_seconds", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/close": {
		Method:         "task/close",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"acceptance_evidence_ids", "close_reason", "repo_addr", "workflow_state_id"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/comment-add": {
		Method:         "task/comment-add",
		Mutation:       "comment",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "guest", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"base_event_id", "body", "task_id"},
		OptionalParams: []string{"evidence_ids", "format", "parent_id", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeCommentWrite,
		},
	},
	"task/comment-delete": {
		Method:         "task/comment-delete",
		Mutation:       "comment",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"base_event_id", "comment_id", "task_id"},
		OptionalParams: []string{"repo_addr"},
	},
	"task/comment-edit": {
		Method:         "task/comment-edit",
		Mutation:       "comment",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"base_event_id", "body", "comment_id", "task_id"},
		OptionalParams: []string{"evidence_ids", "format", "repo_addr"},
	},
	"task/create": {
		Method:         "task/create",
		Mutation:       "task",
		Resource:       "task-create",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"repo_addr", "task_id"},
		OptionalParams: []string{"acceptance_criteria", "add_edges", "alias", "allocate_display_id", "allocation_id", "assignee", "dependencies", "depends_on", "description", "design", "display_prefix", "due_at", "epic", "estimate_points", "expected_generation", "expires_at", "feature_id", "issue_type", "labels", "nip34_event_id", "nip34_kind", "notes", "occurrence_index", "occurrence_utc", "owner", "parent", "priority", "project", "provisional_alias", "quality_required", "queue", "remove_edge_ids", "review_required", "review_requirements", "set_intake_refs", "set_label_ids", "set_skills", "set_spec_ids", "status", "team_id", "template_event_id", "template_ref", "title", "workflow_state_id"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/defer": {
		Method:         "task/defer",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "defer_until", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "reason", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/delete": {
		Method:         "task/delete",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "reason", "recover_until", "repo_addr"},
	},
	"task/duplicate": {
		Method:         "task/duplicate",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "duplicate_of", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "reason", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/duplicate-merge": {
		Method:         "task/duplicate-merge",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "duplicate_of", "task_id"},
		OptionalParams: []string{"reason", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/get": {
		Method:         "task/get",
		Resource:       "task",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "guest", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "task_id"},
		OptionalParams: []string{"allow_incomplete", "include_deleted_comments"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskRead,
		},
		GraphQLFields: []string{"comments", "task", "taskConflicts"},
	},
	"task/graph": {
		Method:         "task/graph",
		Resource:       "task",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "task_id"},
		OptionalParams: []string{"allow_incomplete", "cursor", "direction", "include_deleted", "limit", "max_depth"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskRead,
		},
		GraphQLFields: []string{"taskGraph"},
	},
	"task/history": {
		Method:         "task/history",
		Resource:       "task",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "task_id"},
		OptionalParams: []string{"allow_incomplete", "cursor", "include_payload", "limit"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskRead,
		},
		GraphQLFields: []string{"taskHistory"},
	},
	"task/hook": {
		Method:         "task/hook",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/list": {
		Method:         "task/list",
		Resource:       "task-set",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "guest", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "assignee", "cursor", "cycle", "direction", "include_deleted", "issue_type", "label", "limit", "parent", "priority", "project", "queue", "root_only", "sort", "status", "status_category", "task_id", "team"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskRead,
		},
		GraphQLFields: []string{"tasks"},
	},
	"task/note-add": {
		Method:         "task/note-add",
		Mutation:       "comment",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"base_event_id", "body", "task_id"},
		OptionalParams: []string{"evidence_ids", "format", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeCommentWrite,
		},
	},
	"task/pin": {
		Method:         "task/pin",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/purge": {
		Method:         "task/purge",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer"},
		RequiredParams: []string{"base_event_id", "reason", "task_id"},
		OptionalParams: []string{"repo_addr"},
	},
	"task/quality-status": {
		Method:         "task/quality-status",
		Resource:       "task-set",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"queue", "task_id", "task_ids"},
	},
	"task/release": {
		Method:         "task/release",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "worker"},
		RequiredParams: []string{"base_event_id", "lease_id", "task_id"},
		OptionalParams: []string{"queue", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/reopen": {
		Method:         "task/reopen",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"reason", "repo_addr", "status"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/restore": {
		Method:         "task/restore",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "reason", "repo_addr"},
	},
	"task/search": {
		Method:         "task/search",
		Resource:       "task-set",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "guest", "integration-bot", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "text"},
		OptionalParams: []string{"allow_incomplete", "assignee", "cursor", "cycle", "include_deleted", "issue_type", "label", "limit", "parent", "priority", "project", "queue", "root_only", "status", "status_category", "task_id", "team"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskRead,
		},
		GraphQLFields: []string{"search"},
	},
	"task/supersede": {
		Method:         "task/supersede",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "replacement_base_event_id", "replacement_task_id", "task_id"},
		OptionalParams: []string{"expected_primary_frontier_digest", "expected_replacement_frontier_digest", "reason", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/unarchive": {
		Method:         "task/unarchive",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "reason", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/undefer": {
		Method:         "task/undefer",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "status", "task_id"},
		OptionalParams: []string{"reason", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/unhook": {
		Method:         "task/unhook",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/unpin": {
		Method:         "task/unpin",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"expected_frontier_digest", "repo_addr"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"task/update": {
		Method:         "task/update",
		Mutation:       "task",
		Resource:       "task",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "integration-bot", "maintainer", "operator", "worker"},
		RequiredParams: []string{"base_event_id", "task_id"},
		OptionalParams: []string{"acceptance_criteria", "add_dependencies", "add_edges", "add_intake_refs", "add_label_ids", "add_labels", "add_skills", "add_spec_ids", "add_typed_dependencies", "agent_session_status", "assignee", "attempt_branch", "attempt_commits", "attempt_evidence_ids", "attempt_pull_requests", "attempt_status", "attempt_status_reason", "blocker_description", "checkpoint_evidence_ids", "checkpoint_id", "checkpoint_status", "checkpoint_summary", "clear_fields", "description", "design", "due_at", "epic", "estimate_points", "evidence_ids", "execution_attempt_id", "expected_frontier_digest", "expires_at", "feature_id", "issue_type", "nip34_event_id", "nip34_kind", "notes", "parent", "priority", "remove_dependencies", "remove_edge_ids", "remove_intake_refs", "remove_label_ids", "remove_labels", "remove_skills", "remove_spec_ids", "remove_typed_dependencies", "repo_addr", "request_validation", "review_requirements", "reviewer", "set_intake_refs", "set_label_ids", "set_labels", "set_skills", "set_spec_ids", "status", "status_reason", "title", "workflow_state_id"},
		ScopeProfiles: []ScopeProfile{
			ScopeTaskWrite,
		},
	},
	"team/get": {
		Method:         "team/get",
		Resource:       "team",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "team"},
		OptionalParams: []string{"allow_incomplete"},
	},
	"team/list": {
		Method:         "team/list",
		Resource:       "team",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "organization", "parent"},
	},
	"team/publish": {
		Method:         "team/publish",
		Mutation:       "team-policy",
		Resource:       "team",
		Read:           false,
		AllowedRoles:   []string{"admin", "operator"},
		RequiredParams: []string{"repo_addr", "team_event"},
		OptionalParams: []string{"expected_event_id"},
	},
	"template/get": {
		Method:         "template/get",
		Resource:       "template",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "event_id", "scope", "team", "template_id"},
	},
	"template/list": {
		Method:         "template/list",
		Resource:       "template",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "limit", "recurring", "scope", "team", "variant"},
	},
	"template/publish": {
		Method:         "template/publish",
		Mutation:       "template",
		Resource:       "template",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"repo_addr", "template_event"},
		OptionalParams: []string{"expected_event_id"},
	},
	"triage/accept": {
		Method:         "triage/accept",
		Mutation:       "triage-accept",
		Resource:       "triage",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "triager"},
		RequiredParams: []string{"accept_event", "repo_addr", "task_id", "title"},
		OptionalParams: []string{"acceptance_criteria", "alias", "assignee", "description", "design", "due_at", "estimate_points", "expected_frontier_digest", "issue_type", "labels", "notes", "owner", "parent", "priority", "project", "queue", "status", "team_id"},
	},
	"triage/decline": {
		Method:         "triage/decline",
		Mutation:       "triage",
		Resource:       "triage",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "triager"},
		RequiredParams: []string{"decision_event", "repo_addr"},
		OptionalParams: []string{"expected_frontier_digest"},
	},
	"triage/merge": {
		Method:         "triage/merge",
		Mutation:       "triage",
		Resource:       "triage",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "triager"},
		RequiredParams: []string{"decision_event", "repo_addr"},
		OptionalParams: []string{"expected_frontier_digest"},
	},
	"triage/route": {
		Method:         "triage/route",
		Mutation:       "triage",
		Resource:       "triage",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "triager"},
		RequiredParams: []string{"decision_event", "repo_addr"},
		OptionalParams: []string{"expected_frontier_digest"},
	},
	"triage/snooze": {
		Method:         "triage/snooze",
		Mutation:       "triage",
		Resource:       "triage",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator", "triager"},
		RequiredParams: []string{"decision_event", "repo_addr"},
		OptionalParams: []string{"expected_frontier_digest"},
	},
	"view/create": {
		Method:         "view/create",
		Mutation:       "saved-view",
		Resource:       "saved-view",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "view_event"},
	},
	"view/delete": {
		Method:         "view/delete",
		Mutation:       "saved-view",
		Resource:       "saved-view",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"expected_event_id", "repo_addr", "view_event"},
	},
	"view/favorite": {
		Method:         "view/favorite",
		Mutation:       "view-intent",
		Resource:       "view-intent",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"intent_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"view/get": {
		Method:         "view/get",
		Resource:       "saved-view",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "view"},
		OptionalParams: []string{"allow_incomplete", "event_id", "include_deleted"},
		GraphQLFields:  []string{"view"},
	},
	"view/list": {
		Method:         "view/list",
		Resource:       "saved-view",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "include_deleted", "limit", "owner", "scope", "team"},
		GraphQLFields:  []string{"views"},
	},
	"view/membership-delta": {
		Method:         "view/membership-delta",
		Resource:       "saved-view",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"from_generation", "repo_addr", "to_generation", "view"},
		OptionalParams: []string{"event_id", "from_at", "to_at"},
	},
	"view/run": {
		Method:         "view/run",
		Resource:       "saved-view",
		Read:           true,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "view"},
		OptionalParams: []string{"allow_incomplete", "evaluation_at", "event_id", "limit", "reference"},
		GraphQLFields:  []string{"viewRun"},
	},
	"view/share": {
		Method:         "view/share",
		Mutation:       "saved-view",
		Resource:       "saved-view",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"repo_addr", "view_event"},
	},
	"view/subscribe": {
		Method:         "view/subscribe",
		Mutation:       "view-intent",
		Resource:       "view-intent",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"intent_event", "repo_addr"},
		OptionalParams: []string{"expected_event_id"},
	},
	"view/unfavorite": {
		Method:         "view/unfavorite",
		Mutation:       "view-intent",
		Resource:       "view-intent",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"expected_event_id", "intent_event", "repo_addr"},
	},
	"view/unsubscribe": {
		Method:         "view/unsubscribe",
		Mutation:       "view-intent",
		Resource:       "view-intent",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"expected_event_id", "intent_event", "repo_addr"},
	},
	"view/update": {
		Method:         "view/update",
		Mutation:       "saved-view",
		Resource:       "saved-view",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "reviewer", "worker"},
		RequiredParams: []string{"expected_event_id", "repo_addr", "view_event"},
	},
	"workflow/check-transition": {
		Method:         "workflow/check-transition",
		Resource:       "workflow",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr", "task_id", "to_state_id"},
		OptionalParams: []string{"allow_incomplete", "from_state_id", "team"},
	},
	"workflow/get": {
		Method:         "workflow/get",
		Resource:       "workflow",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "scope", "team"},
	},
	"workflow/list": {
		Method:         "workflow/list",
		Resource:       "workflow",
		Read:           false,
		AllowedRoles:   []string{"admin", "dispatcher", "maintainer", "operator", "read-only", "reviewer", "worker"},
		RequiredParams: []string{"repo_addr"},
		OptionalParams: []string{"allow_incomplete", "limit", "team"},
	},
	"workflow/publish": {
		Method:         "workflow/publish",
		Mutation:       "workflow-configuration",
		Resource:       "workflow",
		Read:           false,
		AllowedRoles:   []string{"admin", "maintainer", "operator"},
		RequiredParams: []string{"repo_addr", "workflow_event"},
		OptionalParams: []string{"expected_event_id"},
	},
}
