package identity

import (
	"context"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// acceptanceAuthorizer admits every family this walk publishes.
//
// It is the same bounded stub the Phase 2 team walk uses, and it costs the same
// thing: who may sign an identity binding, an authority, or a grant is decided
// in internal/coordination and proven adversarially there. Admitting every
// event keeps "who signed it" separate from the question this journey is about,
// which is what the resulting PROJECTED state then permits.
type acceptanceAuthorizer struct{}

func (acceptanceAuthorizer) decide() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "acceptance-policy-1",
	}, nil
}

func (a acceptanceAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideOrganization(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideTeam(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideRoleGrant(context.Context, indexer.AuthorizedEvent, protocol.RoleGrantSnapshotV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideSecurityOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideWorkflowConfiguration(context.Context, indexer.AuthorizedEvent, protocol.WorkflowConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideTemplate(context.Context, indexer.AuthorizedEvent, protocol.TemplateV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideProject(context.Context, indexer.AuthorizedEvent, protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideProjectHealth(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideCycle(context.Context, indexer.AuthorizedEvent, protocol.CycleV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideSavedView(context.Context, indexer.AuthorizedEvent, protocol.SavedViewV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideViewUserIntent(context.Context, indexer.AuthorizedEvent, protocol.ViewUserIntentV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideNotificationPreferences(context.Context, indexer.AuthorizedEvent, protocol.NotificationPreferencesV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideInboxState(context.Context, indexer.AuthorizedEvent, protocol.InboxStateV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideNotificationDelivery(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.NotificationDeliveryV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// ResolveIntakePolicy supplies the exact repository policy revision intake
// admission is derived against.
//
// It is here because an authorizer that did not implement it left admission
// permanently unresolved: the triage walk still folded its five decisions, but
// every request's disposition stayed empty, so a rebuild-equality check over
// dispositions was comparing nothing to nothing. That is the same
// stubbed-context blindness that hid the member-scan and facts-digest defects,
// and it is not worth reproducing in the suite that exists to catch it.
//
// The policy admits anyone, which is a deliberate choice rather than a
// shortcut: who may submit is proven in internal/taskfabric's intake story,
// and what this walk is about is that a decision taken about an admitted
// request is observable and re-derivable.
func (a acceptanceAuthorizer) ResolveIntakePolicy(_ context.Context, repository string) (protocol.AppliedRepositoryPolicyV1, error) {
	// The coordinate is derived from the repository rather than captured from
	// the fixture, so the resolver stays a pure function of what it is asked
	// about and cannot answer about one repository with another's policy.
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		return protocol.AppliedRepositoryPolicyV1{}, err
	}
	owner := repository[strings.Index(repository, ":")+1:]
	owner = owner[:strings.Index(owner, ":")]
	return protocol.AppliedRepositoryPolicyV1{
		Repository: repository, Policy: "30910:" + owner + ":" + policyD,
		PolicyEventID: acceptancePolicyEventID,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
		},
	}, nil
}

func (a acceptanceAuthorizer) DecideMemoryOperation(context.Context, indexer.AuthorizedEvent, protocol.MemoryAppendPayload) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideMemorySnapshot(context.Context, indexer.AuthorizedEvent, protocol.MemorySnapshotV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideFormula(context.Context, indexer.AuthorizedEvent, protocol.FormulaV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideMoleculeRun(context.Context, indexer.AuthorizedEvent, protocol.MoleculeRunV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// The identity families this journey exists for. They are separate from all
// grant resolution on purpose: a binding IDENTIFIES a principal and is never
// authorization evidence.
func (a acceptanceAuthorizer) DecideIdentityAuthority(context.Context, indexer.AuthorizedEvent, protocol.IdentityAuthorityV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideIdentityBinding(context.Context, indexer.AuthorizedEvent, protocol.IdentityBindingV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
