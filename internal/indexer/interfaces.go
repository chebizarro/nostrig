package indexer

import (
	"context"
	"fmt"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// AuthorizedEvent is verified outer-event metadata presented to policy resolution.
type AuthorizedEvent struct {
	EventID    string `json:"event_id"`
	PubKey     string `json:"pubkey"`
	CreatedAt  int64  `json:"created_at"`
	Kind       int    `json:"kind"`
	Repository string `json:"repository"`
	TaskID     string `json:"task_id,omitempty"`
	MemoryID   string `json:"memory_id,omitempty"`
	RawDigest  string `json:"raw_digest"`
	Relay      string `json:"relay"`
}

// AuthorizationResult couples the frozen materializer decision with policy evidence.
type AuthorizationResult struct {
	Resolution          indexstore.AuthorizationResolution `json:"resolution"`
	Decision            materializer.AuthorizationDecision `json:"decision"`
	CapabilityReference string                             `json:"capability_reference,omitempty"`
	PolicyRevision      string                             `json:"policy_revision,omitempty"`
	Reason              string                             `json:"reason,omitempty"`
}

// Authorizer is the fail-closed seam owned by the separate coordination-policy workstream.
type Authorizer interface {
	DecideOperation(context.Context, AuthorizedEvent, protocol.Operation) (AuthorizationResult, error)
	DecideCheckpoint(context.Context, AuthorizedEvent, protocol.TaskCheckpointV3) (AuthorizationResult, error)
}

// MemoryAuthorizer is an optional fail-closed extension for the first non-task domain.
type MemoryAuthorizer interface {
	DecideMemoryOperation(context.Context, AuthorizedEvent, protocol.MemoryAppendPayload) (AuthorizationResult, error)
	DecideMemorySnapshot(context.Context, AuthorizedEvent, protocol.MemorySnapshotV1) (AuthorizationResult, error)
}

// CollaborationEntityAuthorizer is the fail-closed extension for typed formula
// and molecule-run entities.
type CollaborationEntityAuthorizer interface {
	DecideFormula(context.Context, AuthorizedEvent, protocol.FormulaV1) (AuthorizationResult, error)
	DecideMoleculeRun(context.Context, AuthorizedEvent, protocol.MoleculeRunV1) (AuthorizationResult, error)
}

// OrganizationTeamAuthorizer is the fail-closed extension for owner-signed
// organization and team entities. It is a separate optional interface so every
// landed Authorizer implementation keeps compiling and keeps failing closed.
type OrganizationTeamAuthorizer interface {
	DecideOrganization(context.Context, AuthorizedEvent, protocol.OrganizationTeamV1) (AuthorizationResult, error)
	DecideTeam(context.Context, AuthorizedEvent, protocol.OrganizationTeamV1) (AuthorizationResult, error)
}

// RoleGrantAuthorizer is the fail-closed extension for coordination-authority
// signed grant snapshots.
type RoleGrantAuthorizer interface {
	DecideRoleGrant(context.Context, AuthorizedEvent, protocol.RoleGrantSnapshotV1) (AuthorizationResult, error)
}

// WorkflowConfigurationAuthorizer is the fail-closed extension for
// caller-signed workflow-configuration entities. Like every other typed entity
// authorizer it is optional and separate, so an Indexer configured with an
// authorizer that predates workflow configuration keeps compiling and leaves
// those entities unresolved instead of admitting them.
type WorkflowConfigurationAuthorizer interface {
	DecideWorkflowConfiguration(context.Context, AuthorizedEvent, protocol.WorkflowConfigurationV1) (AuthorizationResult, error)
}

// TemplateAuthorizer is the fail-closed extension for caller-signed template
// entities. Like every other typed entity authorizer it is optional and
// separate, so an Indexer configured with an authorizer that predates templates
// keeps compiling and leaves template entities unresolved instead of admitting
// them.
type TemplateAuthorizer interface {
	DecideTemplate(context.Context, AuthorizedEvent, protocol.TemplateV1) (AuthorizationResult, error)
}

// SecurityOperationAuthorizer is the fail-closed extension for typed security
// operations. The payload is closed, so an implementation cannot be handed an
// operation it has no rule for.
type SecurityOperationAuthorizer interface {
	DecideSecurityOperation(context.Context, AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (AuthorizationResult, error)
}

// IntakeAuthorizer is the fail-closed extension for the one entity family a
// non-writer may author, and for the triage decisions taken about it.
//
// Submission authorization deliberately does not decide admission. A submission
// that fails the owner's intake rule is still allowed through this seam, because
// the contract says a failed submission is quarantined rather than dropped, and
// a denial here would remove it from projection entirely -- which is dropping it
// under another name. What this seam answers is narrower: can the policy
// revision in force be resolved at all? Unresolved fails closed to retryable
// quarantine, exactly as it does everywhere else.
//
// Triage decisions are the opposite case. They are authorized acts, so a signer
// without the triager authority the repository requires is denied outright.
type IntakeAuthorizer interface {
	DecideIntakeRequest(context.Context, AuthorizedEvent, protocol.IntakeRequestV1) (AuthorizationResult, error)
	DecideIntakeConfiguration(context.Context, AuthorizedEvent, protocol.IntakeConfigurationV1) (AuthorizationResult, error)
	DecideTriageDecision(context.Context, AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (AuthorizationResult, error)
}

// IntakePolicyResolver supplies the exact repository policy revision one intake
// projection pass derives admission against.
//
// It is a separate seam from the authorizer because it is resolved once per
// repository per pass and then held immutable, not consulted per row. A
// TTL-cached policy read independently for every request would let an expiry
// halfway through a rebuild judge some requests under the old policy and some
// under the new one -- with no corpus change for the rebuild comparison to
// notice, and no way afterwards to tell which answer was which.
//
// A nil resolver, or one that cannot resolve, leaves admission unresolved. It
// never falls back to a permissive default.
type IntakePolicyResolver interface {
	ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error)
}

// ProjectAuthorizer is the fail-closed extension for caller-signed
// project-family entities. Like every other typed entity authorizer it is
// optional and separate, so an Indexer configured with an authorizer that
// predates projects keeps compiling and leaves project entities unresolved
// instead of admitting them.
type ProjectAuthorizer interface {
	DecideProject(context.Context, AuthorizedEvent, protocol.ProjectV1) (AuthorizationResult, error)
}

// CustomerAuthorizer is the fail-closed extension for caller-signed customer
// directory revisions.
type CustomerAuthorizer interface {
	DecideCustomer(context.Context, AuthorizedEvent, protocol.CustomerV1) (AuthorizationResult, error)
}

// ConversationAuthorizer independently authorizes repository origin policy and
// each signed conversation link operation during live ingest and replay.
type ConversationAuthorizer interface {
	DecideConversationOrigins(context.Context, AuthorizedEvent, protocol.ConversationOriginsV1) (AuthorizationResult, error)
	DecideConversationMutation(context.Context, AuthorizedEvent, protocol.Operation, protocol.ConversationMutationV1) (AuthorizationResult, error)
}

// SLAPolicyAuthorizer independently authorizes the repository's per-tier SLA
// target table during live ingest and replay. Owner or granted admin; the
// grant question is the authorizer's, never the validator's.
type SLAPolicyAuthorizer interface {
	DecideSLAPolicy(context.Context, AuthorizedEvent, protocol.SLAPolicyV1) (AuthorizationResult, error)
}

// AbuseBudgetAuthorizer independently authorizes the repository's ceiling table
// during live ingest and replay.
//
// It is owner-only, and deliberately narrower than the sla-policy authorizer
// that otherwise matches it. A budget bounds how often the repository's most
// expensive operations may run, including the operations an administrator would
// use to investigate an incident; letting a delegated admin raise or lower that
// would make the ceiling revocable by the same people it is meant to bound.
type AbuseBudgetAuthorizer interface {
	DecideAbuseBudget(context.Context, AuthorizedEvent, protocol.AbuseBudgetV1) (AuthorizationResult, error)
}

// RetentionPolicyAuthorizer independently authorizes the repository's retention
// window table during live ingest and replay.
//
// Owner-only, and narrower than every other config family for the reason
// deletion is different from configuration: a retention window is the sole
// authority under which retained signed history may be destroyed, and nothing
// downstream can undo a destruction that should not have happened.
type RetentionPolicyAuthorizer interface {
	DecideRetentionPolicy(context.Context, AuthorizedEvent, protocol.RetentionPolicyV1) (AuthorizationResult, error)
}

// PolicyAuthorizer independently authorizes repository-policy revisions during
// live ingest and replay. It is owner-only: the repository owner's coordinate is
// the anchor the policy itself establishes, so the decision needs no other
// policy to resolve against.
type PolicyAuthorizer interface {
	DecidePolicy(context.Context, AuthorizedEvent, protocol.RepositoryPolicy) (AuthorizationResult, error)
}

// CompactionRecordAuthorizer independently authorizes one signed compaction
// record during live ingest and replay.
//
// It is owner-only on exactly the terms the retention policy is, and it must be:
// a record admitted from anybody else would be a second, weaker authority over
// deletion sitting beside the one the policy establishes. An attacker who could
// publish an accepted record could not delete anything directly -- a reader
// re-proves the byte-identity criterion before removing an event -- but it could
// make readers exclude events from their folds, which changes what every
// projection says without deleting a byte.
type CompactionRecordAuthorizer interface {
	DecideCompactionRecord(context.Context, AuthorizedEvent, protocol.Operation, protocol.CompactionRecordV1) (AuthorizationResult, error)
}

// Identity authorizers are deliberately separate from all grant resolution:
// bindings identify principals but are never authorization evidence.
type IdentityAuthorizer interface {
	DecideIdentityAuthority(context.Context, AuthorizedEvent, protocol.IdentityAuthorityV1) (AuthorizationResult, error)
	DecideIdentityBinding(context.Context, AuthorizedEvent, protocol.IdentityBindingV1) (AuthorizationResult, error)
}

// RoutingRulesAuthorizer independently authorizes the repository's ordered
// routing table during live ingest and replay. Owner or granted admin.
type RoutingRulesAuthorizer interface {
	DecideRoutingRules(context.Context, AuthorizedEvent, protocol.RoutingRulesV1) (AuthorizationResult, error)
}

// CycleAuthorizer is the fail-closed extension for caller-signed cycle
// entities. Like every other typed entity authorizer it is optional and
// separate, so an Indexer configured with an authorizer that predates cycles
// keeps compiling and leaves cycle entities unresolved instead of admitting
// them.
type CycleAuthorizer interface {
	DecideCycle(context.Context, AuthorizedEvent, protocol.CycleV1) (AuthorizationResult, error)
}

// SavedViewAuthorizer is the fail-closed extension for caller-signed saved-view
// entities. Like every other typed entity authorizer it is optional and
// separate, so an Indexer configured with an authorizer that predates saved
// views keeps compiling and leaves view entities unresolved instead of
// admitting them.
type SavedViewAuthorizer interface {
	DecideSavedView(context.Context, AuthorizedEvent, protocol.SavedViewV1) (AuthorizationResult, error)
}

// DashboardAuthorizer is the fail-closed extension for caller-signed dashboard
// entities. Optional and separate like every typed entity authorizer, so an
// Indexer configured with an authorizer that predates dashboards keeps
// compiling and leaves dashboard entities unresolved instead of admitting
// them.
type DashboardAuthorizer interface {
	DecideDashboard(context.Context, AuthorizedEvent, protocol.DashboardV1) (AuthorizationResult, error)
}

// AppRegistrationAuthorizer is the fail-closed extension for owner-signed app
// registrations. Optional and separate like every typed entity authorizer, so
// an Indexer configured with an authorizer that predates the app family keeps
// compiling and leaves app registrations unresolved instead of admitting them.
type AppRegistrationAuthorizer interface {
	DecideAppRegistration(context.Context, AuthorizedEvent, protocol.AppRegistrationV1) (AuthorizationResult, error)
}

// ViewUserIntentAuthorizer is the fail-closed extension for owner-signed
// favorite and subscription intent. It is separate from SavedViewAuthorizer
// because the two answer different questions: one asks who may define what a
// team looks at, the other asks who may state their own preference about it.
type ViewUserIntentAuthorizer interface {
	DecideViewUserIntent(context.Context, AuthorizedEvent, protocol.ViewUserIntentV1) (AuthorizationResult, error)
}

// NotificationPreferencesAuthorizer is the fail-closed extension for
// owner-signed notification preferences. It is separate from every other
// authorizer because it answers a question none of them do: not who may act on
// shared state, but whether this signer is the principal whose own preferences
// these are.
type NotificationPreferencesAuthorizer interface {
	DecideNotificationPreferences(context.Context, AuthorizedEvent, protocol.NotificationPreferencesV1) (AuthorizationResult, error)
}

// InboxStateAuthorizer is the fail-closed extension for owner-signed inbox
// state. It is separate from the preferences authorizer because reading a
// notification and choosing which notifications to receive are different acts,
// and a registry method scope must be able to admit one without the other.
type InboxStateAuthorizer interface {
	DecideInboxState(context.Context, AuthorizedEvent, protocol.InboxStateV1) (AuthorizationResult, error)
}

// NotificationDeliveryAuthorizer is the fail-closed extension for worker-signed
// deliveries. The operation envelope travels with the typed payload because the
// decision depends on both: the payload names the recipient, the team, and the
// worker identity accountable for it, and the envelope carries the policy
// revision and the grant the worker claims.
type NotificationDeliveryAuthorizer interface {
	DecideNotificationDelivery(context.Context, AuthorizedEvent, protocol.Operation, protocol.NotificationDeliveryV1) (AuthorizationResult, error)
}

// ProjectHealthAuthorizer is the fail-closed extension for caller-signed
// project-health operations. The operation envelope travels with the typed
// payload because the decision depends on both: the payload names the project
// and the revision it pins, and the envelope carries the causal parents that
// place the update in the health stream.
type ProjectHealthAuthorizer interface {
	DecideProjectHealth(context.Context, AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (AuthorizationResult, error)
}

// FailClosedAuthorization converts missing, erroneous, or inconsistent policy
// results to retryable unresolved decisions. It never manufactures an allow.
func FailClosedAuthorization(result AuthorizationResult, resolverErr error) AuthorizationResult {
	if resolverErr != nil {
		return unresolvedAuthorization(resolverErr.Error())
	}
	expected := materializer.AuthorizationUnresolved
	switch result.Resolution {
	case indexstore.AuthorizationAllowed:
		expected = materializer.AuthorizationAllow
	case indexstore.AuthorizationDenied:
		expected = materializer.AuthorizationDeny
	case indexstore.AuthorizationUnresolved:
		expected = materializer.AuthorizationUnresolved
	default:
		return unresolvedAuthorization("authorization resolution is missing or unrecognized")
	}
	if result.Decision.Outcome != expected {
		return unresolvedAuthorization(fmt.Sprintf("authorization resolution %q disagrees with decision outcome %q", result.Resolution, result.Decision.Outcome))
	}
	result.Decision.Capabilities = append([]materializer.AuthorityCapability(nil), result.Decision.Capabilities...)
	return result
}

func unresolvedAuthorization(reason string) AuthorizationResult {
	return AuthorizationResult{
		Resolution: indexstore.AuthorizationUnresolved,
		Decision: materializer.AuthorizationDecision{
			Outcome: materializer.AuthorizationUnresolved,
			Reason:  reason,
		},
		Reason: reason,
	}
}

// BackfillRequest is always scoped to exactly one normalized relay.
type BackfillRequest struct {
	Relay          string                  `json:"relay"`
	Repository     string                  `json:"repository"`
	Query          FilterSet               `json:"query"`
	Cursor         *indexstore.RelayCursor `json:"cursor,omitempty"`
	LowerBound     int64                   `json:"lower_bound"`
	UpperBound     int64                   `json:"upper_bound"`
	ScanGeneration string                  `json:"scan_generation"`
	MaxEvents      int                     `json:"max_events"`
}

// RelaySessionResult is terminal, evidence-qualified scan/subscription metadata.
type RelaySessionResult struct {
	Relay             string                  `json:"relay"`
	Repository        string                  `json:"repository"`
	Stream            indexstore.RelayStream  `json:"stream"`
	FilterDigest      string                  `json:"filter_digest"`
	FailedFilterIndex *int                    `json:"failed_filter_index,omitempty"`
	FailedFilter      *gonostr.Filter         `json:"failed_filter,omitempty"`
	ScanGeneration    string                  `json:"scan_generation"`
	LowerBound        int64                   `json:"lower_bound"`
	UpperBound        int64                   `json:"upper_bound"`
	Cursor            *indexstore.RelayCursor `json:"cursor,omitempty"`
	Truncated         bool                    `json:"truncated"`
	Reason            indexstore.ReasonCode   `json:"reason,omitempty"`
	CompletedAt       time.Time               `json:"completed_at"`
	Err               error                   `json:"-"`
}

// BackfillResult contains bounded events plus its terminal session evidence.
type BackfillResult struct {
	Events  []SourceEnvelope   `json:"events"`
	Session RelaySessionResult `json:"session"`
}

// SubscribeRequest is one exact relay/filter live stream.
type SubscribeRequest struct {
	Relay          string    `json:"relay"`
	Repository     string    `json:"repository"`
	Query          FilterSet `json:"query"`
	ScanGeneration string    `json:"scan_generation"`
	BufferSize     int       `json:"buffer_size"`
}

// RelaySubscription exposes events and exactly one terminal result.
type RelaySubscription interface {
	Events() <-chan SourceEnvelope
	Done() <-chan RelaySessionResult
	Close() error
}

// RelaySource provides bounded backfill and live subscription for one relay at a time.
type RelaySource interface {
	Backfill(context.Context, BackfillRequest) (BackfillResult, error)
	Subscribe(context.Context, SubscribeRequest) (RelaySubscription, error)
}
