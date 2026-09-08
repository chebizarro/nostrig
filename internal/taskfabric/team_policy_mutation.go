package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// EntityPublishRequest carries a caller-signed organization or team entity
// unchanged. The service never authors one of these: the hierarchy every grant
// hangs from is owner-signed on the wire.
type EntityPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// GrantMutationRequest carries one ordered, fully caller-signed security
// workflow. Every event is verified independently; nothing here is re-signed.
type GrantMutationRequest struct {
	Repository string
	Team       string
	CommandID  string
	// CommandSigner must equal the primary security operation's signer.
	CommandSigner string
	// SecurityEvent is the operation that defines the workflow: grant, revoke,
	// delegate, or key rotation.
	SecurityEvent gonostr.Event
	// GrantEvent is the committed grant a delegate workflow produces.
	GrantEvent *gonostr.Event
	// GrantSnapshotEvent is the coordination-authority attestation.
	GrantSnapshotEvent *gonostr.Event
	// RotationEvent commits the next private-team epoch.
	RotationEvent *gonostr.Event
	// TeamSnapshotEvent is the owner-signed team entity pointing at the new
	// rotation. Its signer may legitimately differ from the command signer.
	TeamSnapshotEvent *gonostr.Event
	// DistributionEvents are NIP-59 gift wraps. A plain inner rumor here is a
	// contract violation and is refused.
	DistributionEvents []gonostr.Event
	// ChallengeEvent is the installing principal's signed consent, required by
	// app/install and forbidden everywhere else.
	ChallengeEvent *gonostr.Event
}

// TeamPolicyPreparingLedger is the optional preparation seam.
type TeamPolicyPreparingLedger interface {
	PrepareOrganizationPublish(context.Context, EntityPublishRequest) (*MutationBundle, error)
	PrepareTeamPublish(context.Context, EntityPublishRequest) (*MutationBundle, error)
	PrepareGrantIssue(context.Context, GrantMutationRequest) (*MutationGroup, error)
	PrepareAppInstall(context.Context, GrantMutationRequest) (*MutationGroup, error)
	PrepareGrantDelegate(context.Context, GrantMutationRequest) (*MutationGroup, error)
	PrepareGrantRevoke(context.Context, GrantMutationRequest) (*MutationGroup, error)
	PrepareGrantRotateKey(context.Context, GrantMutationRequest) (*MutationGroup, error)
}

// TeamPolicyStateRepository reads the evidence a team-policy mutation needs.
type TeamPolicyStateRepository interface {
	LoadTeamPolicy(context.Context, string, indexstore.PermissionEvidenceQuery) (indexstore.TeamPolicySnapshot, bool, error)
}

type IndexstoreTeamPolicyStateRepository struct{ Store indexstore.Store }

func (r IndexstoreTeamPolicyStateRepository) LoadTeamPolicy(ctx context.Context, repository string, query indexstore.PermissionEvidenceQuery) (indexstore.TeamPolicySnapshot, bool, error) {
	if r.Store == nil {
		return indexstore.TeamPolicySnapshot{}, false, fmt.Errorf("team policy indexstore is unavailable")
	}
	var snapshot indexstore.TeamPolicySnapshot
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		found = true
		snapshot, e = tx.TeamPolicySnapshot(ctx, repository, generation, query)
		return e
	})
	return snapshot, found, err
}

// TeamPolicyMutationPreparer verifies caller-signed team-policy events and
// assembles immutable publication plans. It never signs, rewrites, or reorders
// a caller's bytes.
type TeamPolicyMutationPreparer struct{ State TeamPolicyStateRepository }

var _ TeamPolicyPreparingLedger = (*TeamPolicyMutationPreparer)(nil)

func (p *TeamPolicyMutationPreparer) PrepareOrganizationPublish(ctx context.Context, request EntityPublishRequest) (*MutationBundle, error) {
	return p.prepareEntityPublish(ctx, request, protocol.EntityOrganization)
}

func (p *TeamPolicyMutationPreparer) PrepareTeamPublish(ctx context.Context, request EntityPublishRequest) (*MutationBundle, error) {
	return p.prepareEntityPublish(ctx, request, protocol.EntityTeam)
}

func (p *TeamPolicyMutationPreparer) prepareEntityPublish(ctx context.Context, request EntityPublishRequest, expected protocol.EntityType) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("team policy mutation state is unavailable")
	}
	entity, payload, coordinate, err := validateTeamPolicyEntity(request.SignedEntity, expected)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.Repository) == "" || payload.AuthorityRepository != request.Repository {
		return nil, fmt.Errorf("%s entity repository mismatch", expected)
	}
	if signer := strings.ToLower(strings.TrimSpace(request.CommandSigner)); signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal %s entity signer", expected)
	}
	if request.CommandID == "" {
		return nil, fmt.Errorf("team policy command ID is required")
	}
	snapshot, _, err := p.State.LoadTeamPolicy(ctx, request.Repository, indexstore.PermissionEvidenceQuery{})
	if err != nil {
		return nil, err
	}
	currentEventID := ""
	if expected == protocol.EntityOrganization {
		for _, record := range snapshot.Organizations {
			if record.Key.Coordinate == coordinate {
				currentEventID = record.EventID
				break
			}
		}
	} else {
		for _, record := range snapshot.Teams {
			if record.Key.Coordinate == coordinate {
				currentEventID = record.EventID
				break
			}
		}
	}
	resource := string(expected)
	if currentEventID == "" {
		if request.ExpectedEventID != "" {
			return nil, &ConflictError{Resource: resource, Reason: "stale_projection", ExpectedEventID: request.ExpectedEventID}
		}
	} else if request.ExpectedEventID == "" || request.ExpectedEventID != currentEventID {
		return nil, &ConflictError{Resource: resource, Reason: "stale_projection", ExpectedEventID: request.ExpectedEventID, ActualEventID: currentEventID}
	}
	kind := ResourceKindOrganization
	if expected == protocol.EntityTeam {
		kind = ResourceKindTeam
	}
	bundle := &MutationBundle{
		BundleID:   stableMutationID("team-policy-entity", request.CommandID, coordinate, request.SignedEntity.ID.Hex()),
		Repository: request.Repository, ResourceKind: kind, ResourceID: coordinate,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           teamPolicyEntityResult(expected, coordinate, payload, request.SignedEntity.ID.Hex()),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	if currentEventID == request.SignedEntity.ID.Hex() {
		bundle.Unchanged = true
	}
	return cloneMutationBundle(bundle), nil
}

func (p *TeamPolicyMutationPreparer) PrepareGrantIssue(ctx context.Context, request GrantMutationRequest) (*MutationGroup, error) {
	return p.prepareGrantWorkflow(ctx, request, protocol.OpSecurityGrant, MutationGroupGrantIssue)
}

func (p *TeamPolicyMutationPreparer) PrepareGrantDelegate(ctx context.Context, request GrantMutationRequest) (*MutationGroup, error) {
	return p.prepareGrantWorkflow(ctx, request, protocol.OpSecurityDelegate, MutationGroupGrantDelegate)
}

func (p *TeamPolicyMutationPreparer) PrepareGrantRevoke(ctx context.Context, request GrantMutationRequest) (*MutationGroup, error) {
	return p.prepareGrantWorkflow(ctx, request, protocol.OpSecurityRevoke, MutationGroupGrantRevoke)
}

func (p *TeamPolicyMutationPreparer) PrepareGrantRotateKey(ctx context.Context, request GrantMutationRequest) (*MutationGroup, error) {
	return p.prepareGrantWorkflow(ctx, request, protocol.OpSecurityKeyRotate, MutationGroupGrantRotateKey)
}

// prepareGrantWorkflow verifies every submitted event on its own terms and
// assembles the publication order the protocol fixes: delegate proposal, then
// grant or revoke, then rotation, then grant snapshot, then owner team
// snapshot, then encrypted deliveries.
func (p *TeamPolicyMutationPreparer) prepareGrantWorkflow(ctx context.Context, request GrantMutationRequest, primary protocol.OperationName, kind MutationGroupKind) (*MutationGroup, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("team policy mutation state is unavailable")
	}
	if request.CommandID == "" || strings.TrimSpace(request.CommandSigner) == "" || strings.TrimSpace(request.Repository) == "" {
		return nil, fmt.Errorf("team policy command identity is incomplete")
	}
	anchor, err := protocol.TeamAnchorRepository(request.Team)
	if err != nil {
		return nil, fmt.Errorf("team coordinate: %w", err)
	}
	if anchor != request.Repository {
		return nil, fmt.Errorf("team is not anchored in repository %s", request.Repository)
	}

	primaryOperation, primaryPayload, err := validateTeamSecurityEvent(request.SecurityEvent, request.Team, primary)
	if err != nil {
		return nil, err
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SecurityEvent.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal the primary security operation signer")
	}
	if err := validateGrantScopeVocabulary(primaryPayload); err != nil {
		return nil, err
	}

	snapshot, _, err := p.State.LoadTeamPolicy(ctx, request.Repository, indexstore.PermissionEvidenceQuery{Team: request.Team})
	if err != nil {
		return nil, err
	}
	teamRecord, teamFound := teamPolicyTeam(snapshot, request.Team)
	security, _ := teamPolicySecurity(snapshot, request.Team)

	plan := teamPolicyPublicationPlan{}
	// A delegate workflow commits its child grant in the same group: the
	// proposal alone confers nothing, so publishing it without its commitment
	// would leave a proposal that can never be completed idempotently.
	if kind == MutationGroupGrantDelegate && request.GrantEvent != nil {
		committed, _, err := validateTeamSecurityEvent(*request.GrantEvent, request.Team, protocol.OpSecurityGrant)
		if err != nil {
			return nil, fmt.Errorf("committed grant: %w", err)
		}
		if !containsEventID(committed.Parents, request.SecurityEvent.ID.Hex()) {
			return nil, fmt.Errorf("committed grant must name its delegate proposal as a causal parent")
		}
		plan.committedGrant = cloneNostrEvent(*request.GrantEvent)
		plan.hasCommittedGrant = true
	}

	if request.RotationEvent != nil {
		rotationOperation, rotationPayload, err := validateTeamSecurityEvent(*request.RotationEvent, request.Team, protocol.OpSecurityKeyRotate)
		if err != nil {
			return nil, fmt.Errorf("rotation: %w", err)
		}
		rotation, _ := rotationPayload.(protocol.TeamKeyRotationV1)
		if err := validateRotationAgainstEvidence(rotation, security, primary, request.RotationEvent.PubKey.Hex(), request.SecurityEvent); err != nil {
			return nil, err
		}
		_ = rotationOperation
		plan.rotation = cloneNostrEvent(*request.RotationEvent)
		plan.hasRotation = true
		plan.rotationEpoch = rotation.Epoch
		plan.rotationEventID = request.RotationEvent.ID.Hex()
		plan.rotationRecipients = int(rotation.RecipientCount)
	}
	if primary == protocol.OpSecurityKeyRotate {
		// The primary operation is itself the rotation.
		rotation, _ := primaryPayload.(protocol.TeamKeyRotationV1)
		if err := validateRotationAgainstEvidence(rotation, security, primary, request.SecurityEvent.PubKey.Hex(), request.SecurityEvent); err != nil {
			return nil, err
		}
		if plan.hasRotation {
			return nil, fmt.Errorf("grant/rotate-key must not carry a second rotation event")
		}
		plan.rotationEpoch = rotation.Epoch
		plan.rotationEventID = request.SecurityEvent.ID.Hex()
		plan.rotationRecipients = int(rotation.RecipientCount)
	}

	if request.GrantSnapshotEvent != nil {
		snapshotPayload, err := validateRoleGrantSnapshotEvent(*request.GrantSnapshotEvent, request.Team)
		if err != nil {
			return nil, err
		}
		if err := validateGrantSnapshotAgreement(snapshotPayload, primaryPayload); err != nil {
			return nil, err
		}
		if request.GrantSnapshotEvent.PubKey.Hex() != request.SecurityEvent.PubKey.Hex() {
			return nil, fmt.Errorf("grant snapshot must be signed by the same coordination authority as its security operation")
		}
		if err := teamfabricValidateSnapshotScopes(snapshotPayload); err != nil {
			return nil, err
		}
		plan.grantSnapshot = cloneNostrEvent(*request.GrantSnapshotEvent)
		plan.hasGrantSnapshot = true
		plan.snapshotPrincipal = snapshotPayload.Principal
	}

	if request.TeamSnapshotEvent != nil {
		_, teamPayload, coordinate, err := validateTeamPolicyEntity(*request.TeamSnapshotEvent, protocol.EntityTeam)
		if err != nil {
			return nil, fmt.Errorf("team snapshot: %w", err)
		}
		if coordinate != request.Team {
			return nil, fmt.Errorf("team snapshot coordinate does not match the workflow team")
		}
		// The owner and the coordination authority are deliberately different
		// signers. The snapshot is admitted only when its signer is the owner
		// the projection already recorded, so the command signer cannot slip an
		// entity in under its own key.
		if teamFound && request.TeamSnapshotEvent.PubKey.Hex() != teamRecord.Author {
			return nil, fmt.Errorf("team snapshot must be signed by the repository owner that authored the indexed team")
		}
		if teamPayload.Visibility == protocol.VisibilityPrivate {
			if teamPayload.CurrentGroupKeyEpoch == nil ||
				teamPayload.CurrentGroupKeyEpoch.RotationEventID != plan.rotationEventID ||
				teamPayload.CurrentGroupKeyEpoch.Epoch != plan.rotationEpoch {
				return nil, fmt.Errorf("team snapshot epoch reference does not match this workflow's rotation")
			}
		}
		plan.teamSnapshot = cloneNostrEvent(*request.TeamSnapshotEvent)
		plan.hasTeamSnapshot = true
	}

	for index, wrap := range request.DistributionEvents {
		if err := validateEpochDeliveryWrap(wrap); err != nil {
			return nil, fmt.Errorf("distribution %d: %w", index, err)
		}
		plan.deliveries = append(plan.deliveries, cloneNostrEvent(wrap))
	}

	// A private team's membership change is only settled once a rotation
	// commits the new recipient set and the owner republishes the epoch
	// reference. Refusing the incomplete forms here keeps a half-applied change
	// from ever reaching a relay.
	privateTeam := teamFound && teamRecord.Team.Visibility == protocol.VisibilityPrivate
	if privateTeam && teamPolicyChangesMembership(primary) {
		if plan.rotationEventID == "" {
			return nil, &ConflictError{Resource: "team:" + request.Team, Reason: "rotation_required"}
		}
		if len(plan.deliveries) != plan.rotationRecipients {
			return nil, &ConflictError{Resource: "team:" + request.Team, Reason: "incomplete_recipient_evidence",
				ExpectedEventID: fmt.Sprintf("%d deliveries", plan.rotationRecipients), ActualEventID: fmt.Sprintf("%d deliveries", len(plan.deliveries))}
		}
	}
	if plan.rotationEventID != "" && len(plan.deliveries) != 0 && len(plan.deliveries) != plan.rotationRecipients {
		return nil, &ConflictError{Resource: "team:" + request.Team, Reason: "recipient_set_mismatch",
			ExpectedEventID: fmt.Sprintf("%d deliveries", plan.rotationRecipients), ActualEventID: fmt.Sprintf("%d deliveries", len(plan.deliveries))}
	}

	group, err := buildTeamPolicyGroup(request, kind, primaryOperation, plan)
	if err != nil {
		return nil, err
	}
	return canonicalMutationGroup(group)
}

type teamPolicyPublicationPlan struct {
	committedGrant     gonostr.Event
	hasCommittedGrant  bool
	rotation           gonostr.Event
	hasRotation        bool
	rotationEpoch      uint64
	rotationEventID    string
	rotationRecipients int
	grantSnapshot      gonostr.Event
	hasGrantSnapshot   bool
	snapshotPrincipal  string
	teamSnapshot       gonostr.Event
	hasTeamSnapshot    bool
	deliveries         []gonostr.Event
}

// buildTeamPolicyGroup fixes the publication order. Every stage is a separate
// bundle so the existing journal, outbox, and quorum machinery orders them
// without a second entity-array path.
func buildTeamPolicyGroup(request GrantMutationRequest, kind MutationGroupKind, primary *protocol.Operation, plan teamPolicyPublicationPlan) (*MutationGroup, error) {
	group := &MutationGroup{
		GroupID: stableMutationID("team-policy-group", request.CommandID, request.Team, request.SecurityEvent.ID.Hex()),
		Kind:    kind, Repository: request.Repository, ResourceID: request.Team,
		PlanDigest: teamPolicyPlanDigest(request, plan),
	}
	add := func(label string, bundle *MutationBundle) {
		group.BundleIDs = append(group.BundleIDs, bundle.BundleID)
		group.Bundles = append(group.Bundles, bundle)
		_ = label
	}

	add("primary", teamPolicyOperationBundle(request, "security", request.SecurityEvent, request.Team))
	if plan.hasCommittedGrant {
		add("grant", teamPolicyOperationBundle(request, "committed-grant", plan.committedGrant, request.Team))
	}
	if plan.hasRotation {
		add("rotation", teamPolicyOperationBundle(request, "rotation", plan.rotation, request.Team))
	}
	if plan.hasGrantSnapshot {
		add("grant-snapshot", teamPolicyEntityBundle(request, "grant-snapshot", plan.grantSnapshot, ResourceKindRoleGrant, plan.snapshotPrincipal))
	}
	if plan.hasTeamSnapshot {
		add("team-snapshot", teamPolicyEntityBundle(request, "team-snapshot", plan.teamSnapshot, ResourceKindTeam, request.Team))
	}
	if len(plan.deliveries) != 0 {
		add("deliveries", teamPolicyDeliveryBundle(request, plan.deliveries))
	}

	result := map[string]any{
		"team":                      request.Team,
		"operation":                 string(primary.Op),
		"operation_id":              request.SecurityEvent.ID.Hex(),
		"group_id":                  group.GroupID,
		"plan_digest":               group.PlanDigest,
		"distribution_count":        len(plan.deliveries),
		"staged_for_owner_snapshot": plan.rotationEventID != "" && !plan.hasTeamSnapshot,
	}
	if plan.rotationEventID != "" {
		result["rotation_event_id"] = plan.rotationEventID
		result["epoch"] = plan.rotationEpoch
	}
	if plan.hasGrantSnapshot {
		result["grant_snapshot_event_id"] = plan.grantSnapshot.ID.Hex()
		result["principal"] = plan.snapshotPrincipal
	}
	if plan.hasCommittedGrant {
		result["grant_event_id"] = plan.committedGrant.ID.Hex()
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	group.Bundles[len(group.Bundles)-1].LegacyResult = append(json.RawMessage(nil), encoded...)
	return group, nil
}

func teamPolicyOperationBundle(request GrantMutationRequest, label string, event gonostr.Event, team string) *MutationBundle {
	return &MutationBundle{
		BundleID:   stableMutationID("team-policy-"+label, request.CommandID, team, event.ID.Hex()),
		Repository: request.Repository, ResourceKind: ResourceKindTeamSecurity, ResourceID: team,
		Operations:   []PreparedOperation{{Event: cloneBundleEvent(event), Authorization: teamPolicyCoordinationAuthorization(), LogicalOrdinal: 0}},
		LegacyResult: json.RawMessage(fmt.Sprintf(`{"operation_id":%q}`, event.ID.Hex())),
	}
}

func teamPolicyEntityBundle(request GrantMutationRequest, label string, event gonostr.Event, kind MutationResourceKind, resourceID string) *MutationBundle {
	return &MutationBundle{
		BundleID:   stableMutationID("team-policy-"+label, request.CommandID, resourceID, event.ID.Hex()),
		Repository: request.Repository, ResourceKind: kind, ResourceID: resourceID,
		EntityEvent:  cloneBundleEventPointer(&event),
		LegacyResult: json.RawMessage(fmt.Sprintf(`{"entity_event_id":%q}`, event.ID.Hex())),
	}
}

// teamPolicyDeliveryBundle carries every NIP-59 wrap in auxiliary slots. A
// distribution never occupies an operation slot, so no code path can publish an
// epoch envelope as a public operation.
func teamPolicyDeliveryBundle(request GrantMutationRequest, deliveries []gonostr.Event) *MutationBundle {
	bundle := &MutationBundle{
		BundleID:   stableMutationID("team-policy-deliveries", request.CommandID, request.Team, teamPolicyDeliveryDigest(deliveries)),
		Repository: request.Repository, ResourceKind: ResourceKindTeamSecurity, ResourceID: request.Team,
	}
	for ordinal, delivery := range deliveries {
		bundle.AuxiliaryEvents = append(bundle.AuxiliaryEvents, BundleEvent{
			Stage: BundleStageTeamKeyDelivery, Ordinal: ordinal, Event: cloneBundleEvent(delivery),
		})
	}
	bundle.LegacyResult = json.RawMessage(fmt.Sprintf(`{"distribution_count":%d}`, len(deliveries)))
	return bundle
}

// teamPolicyCoordinationAuthorization records the capability evidence a
// security operation carries into the bundle. The authoritative decision is the
// indexer's, taken again after publication; this is the immutable statement of
// what the service believed at preparation time.
func teamPolicyCoordinationAuthorization() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{
		Outcome: materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{
			materializer.CapabilityCoordination, materializer.CapabilityMutation,
		},
	}
}

func teamPolicyDeliveryDigest(deliveries []gonostr.Event) string {
	ids := make([]string, 0, len(deliveries))
	for _, delivery := range deliveries {
		ids = append(ids, delivery.ID.Hex())
	}
	sort.Strings(ids)
	return indexstore.DigestBytes([]byte(strings.Join(ids, "\n")))
}

func teamPolicyPlanDigest(request GrantMutationRequest, plan teamPolicyPublicationPlan) string {
	parts := []string{request.Team, request.SecurityEvent.ID.Hex()}
	if plan.hasCommittedGrant {
		parts = append(parts, "grant="+plan.committedGrant.ID.Hex())
	}
	if plan.rotationEventID != "" {
		parts = append(parts, fmt.Sprintf("rotation=%s@%d", plan.rotationEventID, plan.rotationEpoch))
	}
	if plan.hasGrantSnapshot {
		parts = append(parts, "snapshot="+plan.grantSnapshot.ID.Hex())
	}
	if plan.hasTeamSnapshot {
		parts = append(parts, "team="+plan.teamSnapshot.ID.Hex())
	}
	if len(plan.deliveries) != 0 {
		parts = append(parts, "deliveries="+teamPolicyDeliveryDigest(plan.deliveries))
	}
	return indexstore.DigestBytes([]byte(strings.Join(parts, "\n")))
}

func teamPolicyChangesMembership(operation protocol.OperationName) bool {
	return operation == protocol.OpSecurityGrant || operation == protocol.OpSecurityRevoke || operation == protocol.OpSecurityDelegate
}

func teamPolicyTeam(snapshot indexstore.TeamPolicySnapshot, coordinate string) (indexstore.TeamRecord, bool) {
	for _, record := range snapshot.Teams {
		if record.Key.Coordinate == coordinate {
			return record, true
		}
	}
	return indexstore.TeamRecord{}, false
}

func teamPolicySecurity(snapshot indexstore.TeamPolicySnapshot, coordinate string) (indexstore.TeamSecurityRecord, bool) {
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == coordinate {
			return record, true
		}
	}
	return indexstore.TeamSecurityRecord{}, false
}

// validateRotationAgainstEvidence checks the rotation against the indexed epoch
// before anything is published. A stale epoch would create a fork that every
// consumer then has to resolve.
func validateRotationAgainstEvidence(rotation protocol.TeamKeyRotationV1, security indexstore.TeamSecurityRecord, primary protocol.OperationName, rotationSigner string, primaryEvent gonostr.Event) error {
	if rotation.Epoch != security.Epoch+1 {
		return &ConflictError{Resource: "team:" + rotation.Team, Reason: "stale_epoch",
			ExpectedEventID: fmt.Sprintf("epoch %d", security.Epoch+1), ActualEventID: fmt.Sprintf("epoch %d", rotation.Epoch)}
	}
	if security.EpochRotationEventID != rotation.PreviousRotationEventID {
		return &ConflictError{Resource: "team:" + rotation.Team, Reason: "stale_epoch",
			ExpectedEventID: security.EpochRotationEventID, ActualEventID: rotation.PreviousRotationEventID}
	}
	if len(security.EpochForkHeads) > 1 {
		return &ConflictError{Resource: "team:" + rotation.Team, Reason: "epoch_fork"}
	}
	if primary != protocol.OpSecurityKeyRotate && rotationSigner != primaryEvent.PubKey.Hex() {
		return fmt.Errorf("rotation must be signed by the same coordination authority as its security operation")
	}
	return nil
}

func validateTeamPolicyEntity(event gonostr.Event, expected protocol.EntityType) (*protocol.CollaborationEntity, protocol.OrganizationTeamV1, string, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.OrganizationTeamV1{}, "", fmt.Errorf("%s entity has an invalid NIP-01 identity or signature", expected)
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.OrganizationTeamV1{}, "", err
	}
	if entity.Type != expected {
		return nil, protocol.OrganizationTeamV1{}, "", fmt.Errorf("expected a %s entity, got %s", expected, entity.Type)
	}
	payload, err := protocol.DecodeOrganizationTeam(*entity)
	if err != nil {
		return nil, protocol.OrganizationTeamV1{}, "", err
	}
	coordinate, err := protocol.EntityCoordinate(expected, event.PubKey.Hex(), entity.Scope, entity.ID)
	if err != nil {
		return nil, protocol.OrganizationTeamV1{}, "", err
	}
	return entity, payload, coordinate, nil
}

func validateTeamSecurityEvent(event gonostr.Event, team string, expected protocol.OperationName) (*protocol.Operation, protocol.SecurityOperationPayload, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, nil, fmt.Errorf("security operation has an invalid NIP-01 identity or signature")
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return nil, nil, err
	}
	if operation.Domain != protocol.DomainSecurity || operation.Op != expected {
		return nil, nil, fmt.Errorf("signed operation is %s, expected %s", operation.Op, expected)
	}
	payload, err := protocol.DecodeSecurityOperation(*operation, int64(event.CreatedAt))
	if err != nil {
		return nil, nil, err
	}
	if payload.TeamCoordinate() != team {
		return nil, nil, fmt.Errorf("security operation targets a different team")
	}
	return operation, payload, nil
}

func validateRoleGrantSnapshotEvent(event gonostr.Event, team string) (protocol.RoleGrantSnapshotV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return protocol.RoleGrantSnapshotV1{}, fmt.Errorf("grant snapshot has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return protocol.RoleGrantSnapshotV1{}, err
	}
	payload, err := protocol.DecodeRoleGrantSnapshot(*entity)
	if err != nil {
		return protocol.RoleGrantSnapshotV1{}, err
	}
	if payload.Team != team {
		return protocol.RoleGrantSnapshotV1{}, fmt.Errorf("grant snapshot targets a different team")
	}
	return payload, nil
}

// validateEpochDeliveryWrap admits only a NIP-59 gift wrap. An inner rumor
// submitted here would place an epoch envelope on a public relay, which the
// contract forbids and no later stage could undo.
func validateEpochDeliveryWrap(event gonostr.Event) error {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return fmt.Errorf("epoch delivery has an invalid NIP-01 identity or signature")
	}
	if !isContextVMGiftWrap(event.Kind) {
		return fmt.Errorf("epoch delivery must be a NIP-59 gift wrap, got kind %d", event.Kind)
	}
	if operation, err := protocol.ValidateOperationEvent(&event); err == nil && operation.Domain == protocol.DomainSecurity {
		return fmt.Errorf("epoch delivery must not be an unencrypted security operation")
	}
	recipients := 0
	for _, tag := range event.Tags {
		if len(tag) >= 2 && tag[0] == protocol.TagPubKey {
			recipients++
		}
	}
	if recipients != 1 {
		return fmt.Errorf("epoch delivery must name exactly one recipient")
	}
	return nil
}

// validateGrantScopeVocabulary rejects method scopes that are not canonical
// registry method names. This is the service-side half of the protocol rule
// that internal/protocol cannot enforce without importing this package.
func validateGrantScopeVocabulary(payload protocol.SecurityOperationPayload) error {
	switch typed := payload.(type) {
	case protocol.SecurityGrantOperationV1:
		return ValidateGrantMethodScopes(typed.MethodScopes)
	case protocol.SecurityDelegateOperationV1:
		return ValidateGrantMethodScopes(typed.MethodScopes)
	default:
		return nil
	}
}

// SnapshotReason is a stable machine-readable code for snapshot agreement failures.
type SnapshotReason string

const (
	SnapshotReasonPrincipal        SnapshotReason = "snapshot_principal_mismatch"
	SnapshotReasonRoles            SnapshotReason = "snapshot_roles_mismatch"
	SnapshotReasonRepositoryScopes SnapshotReason = "snapshot_repository_scopes_mismatch"
	SnapshotReasonProjectScopes    SnapshotReason = "snapshot_project_scopes_mismatch"
	SnapshotReasonTaskScopes       SnapshotReason = "snapshot_task_scopes_mismatch"
	SnapshotReasonMethodScopes     SnapshotReason = "snapshot_method_scopes_mismatch"
	SnapshotReasonApp              SnapshotReason = "snapshot_app_mismatch"
	SnapshotReasonRevokeGrantID    SnapshotReason = "snapshot_revoke_grant_id_mismatch"
)

// snapshotRefusal is a typed snapshot agreement refusal carrying a stable reason.
type snapshotRefusal struct {
	reason SnapshotReason
	detail string
}

func (r *snapshotRefusal) Error() string { return r.reason.String() + ": " + r.detail }

func (r SnapshotReason) String() string  { return string(r) }

func snapshotDisagree(reason SnapshotReason, detail string) error {
	return &snapshotRefusal{reason: reason, detail: detail}
}

// SnapshotRefusalReason extracts the stable reason code, or "" for non-snapshot errors.
func SnapshotRefusalReason(err error) SnapshotReason {
	var r *snapshotRefusal
	if errors.As(err, &r) {
		return r.reason
	}
	return ""
}

func validateGrantSnapshotAgreement(snapshot protocol.RoleGrantSnapshotV1, operation protocol.SecurityOperationPayload) error {
	switch op := operation.(type) {
	case protocol.SecurityGrantOperationV1:
		if snapshot.Principal != op.Principal {
			return snapshotDisagree(SnapshotReasonPrincipal, fmt.Sprintf("grant snapshot principal %q does not match operation principal %q", snapshot.Principal, op.Principal))
		}
		if !equalSortedStrings(grantRoleNames(snapshot.Roles), grantRoleNames(op.Roles)) {
			return snapshotDisagree(SnapshotReasonRoles, "grant snapshot roles do not match operation roles")
		}
		if !equalSortedStrings(snapshot.RepositoryScopes, op.RepositoryScopes) {
			return snapshotDisagree(SnapshotReasonRepositoryScopes, "grant snapshot repository scopes do not match operation repository scopes")
		}
		if !equalSortedStrings(snapshot.ProjectScopes, op.ProjectScopes) {
			return snapshotDisagree(SnapshotReasonProjectScopes, "grant snapshot project scopes do not match operation project scopes")
		}
		if !equalSortedStrings(snapshot.TaskScopes, op.TaskScopes) {
			return snapshotDisagree(SnapshotReasonTaskScopes, "grant snapshot task scopes do not match operation task scopes")
		}
		if !equalSortedStrings(snapshot.MethodScopes, op.MethodScopes) {
			return snapshotDisagree(SnapshotReasonMethodScopes, "grant snapshot method scopes do not match operation method scopes")
		}
		if !reflect.DeepEqual(snapshot.App, op.App) {
			return snapshotDisagree(SnapshotReasonApp, "grant snapshot app does not match operation app")
		}
	case protocol.SecurityRevokeOperationV1:
		if snapshot.GrantID != op.GrantID {
			return snapshotDisagree(SnapshotReasonRevokeGrantID, fmt.Sprintf("grant snapshot grant ID %q does not match revoke operation grant ID %q", snapshot.GrantID, op.GrantID))
		}
	case protocol.SecurityDelegateOperationV1:
		if snapshot.Principal != op.Principal {
			return snapshotDisagree(SnapshotReasonPrincipal, fmt.Sprintf("grant snapshot principal %q does not match operation principal %q", snapshot.Principal, op.Principal))
		}
		if !equalSortedStrings(grantRoleNames(snapshot.Roles), grantRoleNames(op.Roles)) {
			return snapshotDisagree(SnapshotReasonRoles, "grant snapshot roles do not match operation roles")
		}
		if !equalSortedStrings(snapshot.RepositoryScopes, op.RepositoryScopes) {
			return snapshotDisagree(SnapshotReasonRepositoryScopes, "grant snapshot repository scopes do not match operation repository scopes")
		}
		if !equalSortedStrings(snapshot.ProjectScopes, op.ProjectScopes) {
			return snapshotDisagree(SnapshotReasonProjectScopes, "grant snapshot project scopes do not match operation project scopes")
		}
		if !equalSortedStrings(snapshot.TaskScopes, op.TaskScopes) {
			return snapshotDisagree(SnapshotReasonTaskScopes, "grant snapshot task scopes do not match operation task scopes")
		}
		if !equalSortedStrings(snapshot.MethodScopes, op.MethodScopes) {
			return snapshotDisagree(SnapshotReasonMethodScopes, "grant snapshot method scopes do not match operation method scopes")
		}
	}
	return nil
}

func equalSortedStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	sa := slices.Clone(a)
	sb := slices.Clone(b)
	sort.Strings(sa)
	sort.Strings(sb)
	return slices.Equal(sa, sb)
}

func grantRoleNames(roles []protocol.GrantRole) []string {
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = string(r)
	}
	return out
}

func teamfabricValidateSnapshotScopes(payload protocol.RoleGrantSnapshotV1) error {
	return ValidateGrantMethodScopes(payload.MethodScopes)
}

func teamPolicyEntityResult(entityType protocol.EntityType, coordinate string, payload protocol.OrganizationTeamV1, eventID string) json.RawMessage {
	result := map[string]any{
		"coordinate": coordinate, "id": payload.ID, "entity_event_id": eventID,
		"visibility": string(payload.Visibility), "authority_repository": payload.AuthorityRepository,
	}
	if entityType == protocol.EntityOrganization {
		result["organization_event_id"] = eventID
	} else {
		result["team_event_id"] = eventID
		result["organization"] = payload.Organization
		result["parent"] = payload.Parent
	}
	encoded, _ := json.Marshal(result)
	return encoded
}

func containsEventID(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

// decodeSignedEventParam decodes one caller-signed event parameter without
// altering a byte of it.
func decodeSignedEventParam(params map[string]any, name string) (*gonostr.Event, error) {
	raw, present := params[name]
	if !present || raw == nil {
		return nil, fmt.Errorf("%s is required", name)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var event gonostr.Event
	if err := json.Unmarshal(encoded, &event); err != nil {
		return nil, fmt.Errorf("decode %s: %w", name, err)
	}
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, fmt.Errorf("%s has an invalid NIP-01 identity or signature", name)
	}
	return &event, nil
}

func decodeOptionalSignedEventParam(params map[string]any, name string) (*gonostr.Event, error) {
	if raw, present := params[name]; !present || raw == nil {
		return nil, nil
	}
	return decodeSignedEventParam(params, name)
}

func decodeSignedEventListParam(params map[string]any, name string) ([]gonostr.Event, error) {
	raw, present := params[name]
	if !present || raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var events []gonostr.Event
	if err := json.Unmarshal(encoded, &events); err != nil {
		return nil, fmt.Errorf("decode %s: %w", name, err)
	}
	for index := range events {
		if events[index].ID == gonostr.ZeroID || !events[index].CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&events[index])) {
			return nil, fmt.Errorf("%s[%d] has an invalid NIP-01 identity or signature", name, index)
		}
	}
	return events, nil
}

// decodeGrantMutationRequest reads one grant workflow's parameters. Every
// optional event is decoded and verified here so a malformed submission is
// refused before any preparation state is consulted.
func decodeGrantMutationRequest(params map[string]any, commandID, caller string) (GrantMutationRequest, error) {
	security, err := decodeSignedEventParam(params, "security_event")
	if err != nil {
		return GrantMutationRequest{}, err
	}
	request := GrantMutationRequest{
		Repository: stringParam(params, "repo_addr"), Team: stringParam(params, "team"),
		CommandID: commandID, CommandSigner: caller, SecurityEvent: cloneNostrEvent(*security),
	}
	if request.GrantEvent, err = decodeOptionalSignedEventParam(params, "grant_event"); err != nil {
		return GrantMutationRequest{}, err
	}
	if request.GrantSnapshotEvent, err = decodeOptionalSignedEventParam(params, "grant_snapshot_event"); err != nil {
		return GrantMutationRequest{}, err
	}
	if request.RotationEvent, err = decodeOptionalSignedEventParam(params, "rotation_event"); err != nil {
		return GrantMutationRequest{}, err
	}
	if request.TeamSnapshotEvent, err = decodeOptionalSignedEventParam(params, "team_snapshot_event"); err != nil {
		return GrantMutationRequest{}, err
	}
	if request.DistributionEvents, err = decodeSignedEventListParam(params, "distribution_events"); err != nil {
		return GrantMutationRequest{}, err
	}
	if request.ChallengeEvent, err = decodeOptionalSignedEventParam(params, "challenge_event"); err != nil {
		return GrantMutationRequest{}, err
	}
	return request, nil
}
