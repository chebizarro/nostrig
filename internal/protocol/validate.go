package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	gonostr "fiatjaf.com/nostr"
)

const (
	MaxTags             = 128
	MaxTagElements      = 8
	MaxTagValueBytes    = 1024
	MaxOperationBytes   = 64 << 10
	MaxEntityBytes      = 256 << 10
	MaxCheckpointBytes  = 512 << 10
	MaxPresenceBytes    = 16 << 10
	MaxParents          = 256
	MaxTargets          = 32
	MaxFrontier         = 1024
	MaxConflicts        = 256
	MaxCollectionValues = 512
	MaxEntityDataBytes  = 192 << 10
)

var (
	ErrInvalidEvent      = errors.New("invalid manifest protocol event")
	ErrUnsupportedKind   = errors.New("unsupported manifest event kind")
	ErrUnsupportedSchema = errors.New("unsupported manifest schema")
)

// ValidateEvent performs signature-agnostic structural validation and rejects
// unknown kinds and schemas. Callers MUST verify event ID and signature first.
func ValidateEvent(event *gonostr.Event) error {
	_, err := DecodeEvent(event)
	return err
}

// DecodeEvent validates event and returns one of *Operation,
// *CollaborationEntity, *TaskCheckpointV3, or *Presence.
func DecodeEvent(event *gonostr.Event) (any, error) {
	if event == nil {
		return nil, invalid("event is nil")
	}
	if err := validateTags(event.Tags); err != nil {
		return nil, err
	}
	switch int(event.Kind) {
	case KindOperation:
		return ValidateOperationEvent(event)
	case KindCollaborationEntity:
		return ValidateCollaborationEntityEvent(event)
	case KindTaskCheckpoint:
		return ValidateTaskCheckpointEvent(event)
	case KindPresence:
		return ValidatePresenceEvent(event)
	default:
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedKind, event.Kind)
	}
}

func ValidateOperationEvent(event *gonostr.Event) (*Operation, error) {
	if err := requireKindAndSize(event, KindOperation, MaxOperationBytes); err != nil {
		return nil, err
	}
	var body Operation
	if err := decodeStrict(event.Content, &body); err != nil {
		return nil, invalid("decode operation content: %v", err)
	}
	if body.Schema != SchemaOperationV1 {
		return nil, unsupportedSchema(body.Schema)
	}
	if !body.Domain.Valid() {
		return nil, invalid("unknown operation domain %q", body.Domain)
	}
	expectedDomain, ok := body.Op.Domain()
	if !ok {
		return nil, invalid("unknown operation %q", body.Op)
	}
	if expectedDomain != body.Domain {
		return nil, invalid("operation %q does not belong to domain %q", body.Op, body.Domain)
	}
	if err := validateRepositoryCoordinate(body.Repository); err != nil {
		return nil, invalid("repository: %v", err)
	}
	if err := validatePolicyCoordinate(body.Policy, body.Repository); err != nil {
		return nil, invalid("policy: %v", err)
	}
	if !isHex(body.PolicyEventID, 32) {
		return nil, invalid("policy_event_id must be an event ID")
	}
	if len(body.Targets) > MaxTargets {
		return nil, invalid("targets exceed %d", MaxTargets)
	}
	for _, target := range body.Targets {
		if err := validateCoordinate(target); err != nil {
			return nil, invalid("target: %v", err)
		}
	}
	if needsTaskID(body.Domain) && !validIdentifier(body.TaskID) {
		return nil, invalid("task_id is required for %q operations", body.Domain)
	}
	if len(body.Parents) > MaxParents || !sortedUniqueHexIDs(body.Parents) {
		return nil, invalid("parents must be at most %d sorted unique event IDs", MaxParents)
	}
	if body.BaseCheckpoint != "" {
		kind, err := coordinateKind(body.BaseCheckpoint)
		if err != nil || kind != KindTaskCheckpoint {
			return nil, invalid("base_checkpoint must be a kind %d coordinate", KindTaskCheckpoint)
		}
	}
	if body.Grant != "" && !isHex(body.Grant, 32) {
		return nil, invalid("grant must be an event ID")
	}
	if err := validateWorkflowPin(&body); err != nil {
		return nil, err
	}
	if body.Import != nil && (body.Import.BatchID == "" || body.Import.Source == "") {
		return nil, invalid("import metadata requires batch_id and source")
	}
	if err := validateOperationShape(&body, event.PubKey.Hex(), int64(event.CreatedAt)); err != nil {
		return nil, err
	}
	if err := requireSingleTag(event, TagSchema, body.Schema); err != nil {
		return nil, err
	}
	if err := requireManifestTopic(event, body.Domain.Topic()); err != nil {
		return nil, err
	}
	if err := requireSingleTag(event, TagOp, string(body.Op)); err != nil {
		return nil, err
	}
	expectedAddresses := append([]string{body.Repository, body.Policy}, body.Targets...)
	if body.Workflow != "" {
		expectedAddresses = append(expectedAddresses, body.Workflow)
	}
	if err := requireTagSet(event, TagAddress, expectedAddresses); err != nil {
		return nil, err
	}
	if body.Domain == DomainNotification {
		// A gift-wrapped delivery is addressed by exactly one `p` tag, and that
		// tag is the only routing metadata the transport is given. A second
		// recipient would publish one person's notification to another; none at
		// all would make the rumor undeliverable while still looking valid.
		delivery, err := DecodeNotificationDelivery(body, int64(event.CreatedAt))
		if err != nil {
			return nil, invalid("notification delivery value: %v", err)
		}
		if err := requireSingleTag(event, TagPubKey, delivery.Recipient); err != nil {
			return nil, err
		}
	}
	return &body, nil
}

func ValidateCollaborationEntityEvent(event *gonostr.Event) (*CollaborationEntity, error) {
	if err := requireKindAndSize(event, KindCollaborationEntity, MaxEntityBytes); err != nil {
		return nil, err
	}
	var body CollaborationEntity
	if err := decodeStrict(event.Content, &body); err != nil {
		return nil, invalid("decode entity content: %v", err)
	}
	if body.Schema != SchemaCollaborationEntityV1 {
		return nil, unsupportedSchema(body.Schema)
	}
	if !body.Type.Valid() {
		return nil, invalid("unknown entity type %q", body.Type)
	}
	if err := validateCoordinate(body.Scope); err != nil {
		return nil, invalid("scope: %v", err)
	}
	if !validIdentifier(body.ID) {
		return nil, invalid("invalid entity id")
	}
	if body.Type == EntityPolicy && body.ID != "current" {
		return nil, invalid("policy entity id must be current")
	}
	if body.Type == EntityWorkflowConfiguration && body.ID != WorkflowConfigurationEntityID {
		return nil, invalid("workflow configuration entity id must be %s", WorkflowConfigurationEntityID)
	}
	if body.Type == EntityIntakeConfiguration && body.ID != IntakeConfigurationEntityID {
		return nil, invalid("intake configuration entity id must be %s", IntakeConfigurationEntityID)
	}
	if body.Type == EntityConversationOrigins && body.ID != ConversationOriginsEntityID {
		return nil, invalid("conversation origins entity id must be %s", ConversationOriginsEntityID)
	}
	if body.Type == EntityAbuseBudget && body.ID != AbuseBudgetEntityID {
		return nil, invalid("abuse budget entity id must be %s", AbuseBudgetEntityID)
	}
	if body.Type == EntityRetentionPolicy && body.ID != RetentionPolicyEntityID {
		return nil, invalid("retention policy entity id must be %s", RetentionPolicyEntityID)
	}
	if body.Type == EntitySLAPolicy && body.ID != SLAPolicyEntityID {
		return nil, invalid("sla policy entity id must be %s", SLAPolicyEntityID)
	}
	if body.Type == EntityRoutingRules && body.ID != RoutingRulesEntityID {
		return nil, invalid("routing rules entity id must be %s", RoutingRulesEntityID)
	}
	if len(body.Data) > MaxEntityDataBytes || !isJSONObject(body.Data) {
		return nil, invalid("entity data must be a JSON object no larger than %d bytes", MaxEntityDataBytes)
	}
	expectedD, err := EntityDValue(body.Type, body.Scope, body.ID)
	if err != nil {
		return nil, invalid("entity d value: %v", err)
	}
	if err := requireSingleTag(event, TagSchema, body.Schema); err != nil {
		return nil, err
	}
	if err := requireSingleTag(event, TagD, expectedD); err != nil {
		return nil, err
	}
	if err := requireManifestTopic(event, body.Type.Topic()); err != nil {
		return nil, err
	}
	if err := requireTagSet(event, TagAddress, []string{body.Scope}); err != nil {
		return nil, err
	}
	switch body.Type {
	case EntityMemorySnapshot:
		if _, err := DecodeMemorySnapshot(body); err != nil {
			return nil, invalid("memory snapshot data: %v", err)
		}
	case EntityFormula:
		if _, err := DecodeFormula(body); err != nil {
			return nil, invalid("formula data: %v", err)
		}
	case EntityMoleculeRun:
		if _, err := DecodeMoleculeRun(body); err != nil {
			return nil, invalid("molecule run data: %v", err)
		}
	case EntityOrganization, EntityTeam:
		if _, err := DecodeOrganizationTeam(body); err != nil {
			return nil, invalid("%s data: %v", body.Type, err)
		}
	case EntityRoleGrantSnapshot:
		if _, err := DecodeRoleGrantSnapshot(body); err != nil {
			return nil, invalid("role grant snapshot data: %v", err)
		}
	case EntityWorkflowConfiguration:
		if _, err := DecodeWorkflowConfiguration(body); err != nil {
			return nil, invalid("workflow configuration data: %v", err)
		}
	case EntityProject, EntityInitiative:
		if _, err := DecodeProject(body); err != nil {
			return nil, invalid("%s data: %v", body.Type, err)
		}
	case EntityCustomer:
		if _, err := DecodeCustomer(body); err != nil {
			return nil, invalid("customer data: %v", err)
		}
	case EntityConversationOrigins:
		payload, err := DecodeConversationOrigins(body)
		if err != nil {
			return nil, invalid("conversation origins data: %v", err)
		}
		if err := ValidateConversationOriginsSigner(payload, event.PubKey.Hex()); err != nil {
			return nil, invalid("conversation origins data: %v", err)
		}
	case EntitySLAPolicy:
		// No signer pin here: a granted admin may publish the table, so signer
		// authority is a grant question the coordinator and indexer authorizers
		// answer, not a structural one.
		if _, err := DecodeSLAPolicy(body); err != nil {
			return nil, invalid("sla policy data: %v", err)
		}
	case EntityIdentityAuthority:
		if _, err := DecodeIdentityAuthority(body); err != nil {
			return nil, invalid("identity authority data: %v", err)
		}
	case EntityIdentityBinding:
		// The configured authority signer is resolved from signed authority
		// state by coordination; bindings are never authorization evidence.
		if _, err := DecodeIdentityBinding(body); err != nil {
			return nil, invalid("identity binding data: %v", err)
		}
	case EntityRoutingRules:
		// Same rule as sla-policy: signer authority is the authorizers' question.
		if _, err := DecodeRoutingRules(body); err != nil {
			return nil, invalid("routing rules data: %v", err)
		}
	case EntityAbuseBudget:
		// Structural validity only. That the signer is the repository owner is an
		// authority question the coordinator and indexer authorizers answer, so a
		// forged budget is refused there rather than being made unparseable here.
		if _, err := DecodeAbuseBudget(body); err != nil {
			return nil, invalid("abuse budget data: %v", err)
		}
	case EntityRetentionPolicy:
		// Structural validity only, on the same terms as the abuse budget. That
		// the signer is the repository owner is what makes a retention policy
		// authoritative, and it is answered by the authorizers.
		if _, err := DecodeRetentionPolicy(body); err != nil {
			return nil, invalid("retention policy data: %v", err)
		}
	case EntityCycle:
		if _, err := DecodeCycle(body); err != nil {
			return nil, invalid("cycle data: %v", err)
		}
	case EntitySavedView:
		if _, err := DecodeSavedView(body); err != nil {
			return nil, invalid("saved view data: %v", err)
		}
	case EntityDashboard:
		if _, err := DecodeDashboard(body); err != nil {
			return nil, invalid("dashboard data: %v", err)
		}
	case EntityAppRegistration:
		if _, err := DecodeAppRegistration(body); err != nil {
			return nil, invalid("app registration data: %v", err)
		}
	case EntityViewUserIntent:
		if _, err := DecodeViewUserIntent(body); err != nil {
			return nil, invalid("view user intent data: %v", err)
		}
	case EntityNotificationPreferences:
		if _, err := DecodeNotificationPreferences(body); err != nil {
			return nil, invalid("notification preferences data: %v", err)
		}
	case EntityIntake:
		payload, err := DecodeIntakeRequest(body)
		if err != nil {
			return nil, invalid("intake request data: %v", err)
		}
		// Whether a self-asserted requester is the signer is only decidable
		// where the signature is, so it is checked here rather than in the
		// payload canonicalizer, which never sees the outer event.
		if err := ValidateIntakeRequestSigner(payload, event.PubKey.Hex()); err != nil {
			return nil, invalid("intake request data: %v", err)
		}
		// A proof-of-work commitment is shape-checked but never required: whether
		// work is required is an owner-signed policy question, and a submission
		// that fails it is quarantined rather than made structurally invalid.
		if err := ValidateIntakeNonceTags(event); err != nil {
			return nil, invalid("intake request: %v", err)
		}
	case EntityIntakeConfiguration:
		payload, err := DecodeIntakeConfiguration(body)
		if err != nil {
			return nil, invalid("intake configuration data: %v", err)
		}
		// A kind-30617 coordinate names its owner, so "the owner signed this" is
		// a structural fact rather than an index lookup.
		if err := ValidateIntakeConfigurationSigner(payload, event.PubKey.Hex()); err != nil {
			return nil, invalid("intake configuration data: %v", err)
		}
	case EntityInboxState:
		payload, err := DecodeInboxState(body)
		if err != nil {
			return nil, invalid("inbox state data: %v", err)
		}
		// Read, dismissal, and snooze instants are only meaningful against the
		// signature that carried them, so they are checked here rather than in
		// the payload canonicalizer, which never sees the outer event.
		if err := ValidateInboxStateInstant(payload, int64(event.CreatedAt)); err != nil {
			return nil, invalid("inbox state data: %v", err)
		}
	}
	return &body, nil
}

func ValidateTaskCheckpointEvent(event *gonostr.Event) (*TaskCheckpointV3, error) {
	if err := requireKindAndSize(event, KindTaskCheckpoint, MaxCheckpointBytes); err != nil {
		return nil, err
	}
	var body TaskCheckpointV3
	if err := decodeStrict(event.Content, &body); err != nil {
		return nil, invalid("decode checkpoint content: %v", err)
	}
	if body.Schema != SchemaTaskCheckpointV3 {
		return nil, unsupportedSchema(body.Schema)
	}
	if err := validateRepositoryCoordinate(body.Repository); err != nil {
		return nil, invalid("repository: %v", err)
	}
	if err := validatePolicyCoordinate(body.Policy, body.Repository); err != nil {
		return nil, invalid("policy: %v", err)
	}
	if !isHex(body.PolicyEventID, 32) {
		return nil, invalid("policy_event_id must be an event ID")
	}
	if body.ProtocolVersion == "" || body.MaterializerVersion == "" || body.CompatibilityRevision == "" {
		return nil, invalid("protocol, materializer, and compatibility versions are required")
	}
	if !validIdentifier(body.Task.ID) || body.Task.Title == "" || body.Task.Status == "" || !body.Task.StatusCategory.Valid() {
		return nil, invalid("checkpoint task identity, title, status, and status_category are required")
	}
	if len(body.Frontier) > MaxFrontier || !sortedUniqueHexIDs(body.Frontier) {
		return nil, invalid("frontier must be at most %d sorted unique event IDs", MaxFrontier)
	}
	if body.FrontierDigest != FrontierDigest(body.Frontier) {
		return nil, invalid("frontier_digest does not match frontier")
	}
	if len(body.Conflicts) > MaxConflicts {
		return nil, invalid("conflicts exceed %d", MaxConflicts)
	}
	for i, conflict := range body.Conflicts {
		if conflict.Field == "" || !isHex(conflict.WinnerEventID, 32) || !isHex(conflict.LoserEventID, 32) {
			return nil, invalid("conflict %d is malformed", i)
		}
		if !optionalJSONValue(conflict.WinnerValue) || !optionalJSONValue(conflict.LoserValue) {
			return nil, invalid("conflict %d contains invalid JSON", i)
		}
	}
	if body.Task.Repository != "" && body.Task.Repository != body.Repository {
		return nil, invalid("task repository does not match checkpoint repository")
	}
	if err := validateTaskCollections(&body.Task); err != nil {
		return nil, err
	}
	expectedD, err := TaskCheckpointDValue(body.Repository, body.Task.ID)
	if err != nil {
		return nil, invalid("checkpoint d value: %v", err)
	}
	if err := requireSingleTag(event, TagSchema, body.Schema); err != nil {
		return nil, err
	}
	if err := requireSingleTag(event, TagD, expectedD); err != nil {
		return nil, err
	}
	if err := requireManifestTopic(event, "manifest:task-checkpoint"); err != nil {
		return nil, err
	}
	if err := requireTagSet(event, TagAddress, []string{body.Repository, body.Policy}); err != nil {
		return nil, err
	}
	for tag, value := range map[string]string{
		"status": body.Task.Status, "status-category": string(body.Task.StatusCategory),
		"team": body.Task.TeamID, "workflow-state": body.Task.WorkflowStateID,
		"assignee": body.Task.Assignee, "cycle": body.Task.CycleID,
	} {
		if err := requireOptionalIndexedTag(event, tag, value); err != nil {
			return nil, err
		}
	}
	if err := requireTagSet(event, "project", body.Task.ProjectIDs); err != nil {
		return nil, err
	}
	return &body, nil
}

func ValidatePresenceEvent(event *gonostr.Event) (*Presence, error) {
	if err := requireKindAndSize(event, KindPresence, MaxPresenceBytes); err != nil {
		return nil, err
	}
	var body Presence
	if err := decodeStrict(event.Content, &body); err != nil {
		return nil, invalid("decode presence content: %v", err)
	}
	if body.Schema != SchemaPresenceV1 {
		return nil, unsupportedSchema(body.Schema)
	}
	if !body.Op.Valid() {
		return nil, invalid("unknown presence operation %q", body.Op)
	}
	if err := validateCoordinate(body.Scope); err != nil {
		return nil, invalid("scope: %v", err)
	}
	if body.ExpiresAt <= 0 {
		return nil, invalid("expires_at must be positive")
	}
	if len(body.Recipients) > MaxTargets || !uniqueStrings(body.Recipients) {
		return nil, invalid("recipients must be unique and at most %d", MaxTargets)
	}
	for _, recipient := range body.Recipients {
		if !isHex(recipient, 32) {
			return nil, invalid("recipient must be a pubkey")
		}
	}
	if len(body.Frontier) > MaxFrontier || !sortedUniqueHexIDs(body.Frontier) {
		return nil, invalid("frontier must be sorted unique event IDs")
	}
	if body.Op == PresenceFrontier && len(body.Frontier) == 0 {
		return nil, invalid("frontier presence requires a non-empty frontier")
	}
	if body.Op != PresenceFrontier && body.Target == "" {
		return nil, invalid("viewing and typing presence require a target")
	}
	if err := requireSingleTag(event, TagSchema, body.Schema); err != nil {
		return nil, err
	}
	if err := requireManifestTopic(event, "manifest:presence"); err != nil {
		return nil, err
	}
	if err := requireSingleTag(event, TagOp, string(body.Op)); err != nil {
		return nil, err
	}
	if err := requireTagSet(event, TagAddress, []string{body.Scope}); err != nil {
		return nil, err
	}
	if err := requireTagSet(event, TagPubKey, body.Recipients); err != nil {
		return nil, err
	}
	return &body, nil
}

func validateOperationShape(body *Operation, signerPubKey string, createdAt int64) error {
	hasValue := len(body.Value) != 0
	if hasValue && !json.Valid(body.Value) {
		return invalid("operation value is invalid JSON")
	}
	if body.Domain == DomainTriage {
		// Every triage operation carries a typed payload. Dispatching before the
		// generic fallback matters for the same reason it does for security: the
		// generic rule reserves the name by requiring some value, which would
		// admit any JSON at all under a domain whose entire purpose is an audit
		// trail a reader can check.
		payload, canonical, err := CanonicalIntakeDecisionPayload(body, createdAt)
		if err != nil {
			return invalid("%s value: %v", body.Op, err)
		}
		if body.Op == OpTriageWithdraw {
			if err := ValidateIntakeWithdrawalSigner(payload, signerPubKey); err != nil {
				return invalid("triage/withdraw authority: %v", err)
			}
		}
		body.Value = canonical
		return nil
	}
	if body.Domain == DomainConversation {
		_, canonical, err := CanonicalConversationMutationPayload(body)
		if err != nil {
			return invalid("conversation mutation value: %v", err)
		}
		body.Value = canonical
		return nil
	}
	if body.Domain == DomainRetention {
		// Dispatched before the generic fallback for the same reason triage and
		// security are: the fallback reserves an operation name by requiring some
		// value, which would admit any JSON at all under the one domain whose
		// payload names events a reader may delete.
		_, canonical, err := CanonicalCompactionRecordPayload(body)
		if err != nil {
			return invalid("%s value: %v", body.Op, err)
		}
		body.Value = canonical
		return nil
	}
	if body.Domain == DomainSecurity {
		// Every security operation carries a typed payload. The generic
		// "value required" fallback reserved these names without constraining
		// them; a security payload is now decoded strictly or refused.
		_, canonical, err := CanonicalSecurityOperationPayload(body, createdAt)
		if err != nil {
			return invalid("%s value: %v", body.Op, err)
		}
		body.Value = canonical
		return nil
	}
	switch body.Op {
	case OpFieldSet:
		if body.Field == "" || !hasValue {
			return invalid("field/set requires field and value")
		}
	case OpFieldClear:
		if body.Field == "" || hasValue {
			return invalid("field/clear requires field and forbids value")
		}
	case OpSetAdd:
		if body.Field == "" || body.ElementID == "" || !hasValue {
			return invalid("set/add requires field, element_id, and value")
		}
	case OpSetRemove:
		if body.Field == "" || body.ElementID == "" || len(body.ObservedAdds) == 0 || !sortedUniqueHexIDs(body.ObservedAdds) {
			return invalid("set/remove requires field, element_id, and sorted observed add event IDs")
		}
	case OpDependencyAdd:
		if body.Edge == nil || body.Edge.ID == "" || body.Edge.Source == "" || body.Edge.Target == "" || body.Edge.Type == "" {
			return invalid("dependency/add requires a complete edge")
		}
	case OpDependencyRemove:
		if body.EdgeID == "" {
			return invalid("dependency/remove requires edge_id")
		}
	case OpCommentAppend:
		_, canonical, err := CanonicalCommentAppendPayload(body)
		if err != nil {
			return invalid("comment/append value: %v", err)
		}
		body.Value = canonical
	case OpMemoryAppend:
		if body.TaskID != "" || body.BaseCheckpoint != "" || body.Field != "" || body.ElementID != "" ||
			len(body.ObservedAdds) != 0 || body.EdgeID != "" || body.Edge != nil {
			return invalid("memory/append forbids task-only selectors")
		}
		_, canonical, err := CanonicalMemoryAppendPayload(body, signerPubKey)
		if err != nil {
			return invalid("memory/append value: %v", err)
		}
		body.Value = canonical
	case OpGateRespond:
		if body.Domain != DomainGate || !validIdentifier(body.TaskID) || body.Field != "" || body.ElementID != "" ||
			len(body.ObservedAdds) != 0 || body.EdgeID != "" || body.Edge != nil || body.BaseCheckpoint != "" {
			return invalid("gate/respond requires task_id and forbids task field, set, dependency, and checkpoint selectors")
		}
		_, canonical, err := CanonicalGateResponseV1(body.Value)
		if err != nil {
			return invalid("gate/respond value: %v", err)
		}
		body.Value = canonical
	case OpNotificationDeliver:
		// Dispatched before the generic fallback for the same reason project
		// health is: the generic rule reserved this name by requiring some
		// value, which admitted any JSON at all under a domain whose whole
		// point is that a recipient can check why they were told.
		_, canonical, err := CanonicalNotificationDeliverPayload(body, createdAt)
		if err != nil {
			return invalid("notification/deliver value: %v", err)
		}
		body.Value = canonical
	case OpProjectHealthAppend:
		// Dispatched before the generic fallback: the generic rule reserved this
		// name by requiring some value, which admitted any JSON at all.
		_, canonical, err := CanonicalProjectHealthAppend(body, createdAt)
		if err != nil {
			return invalid("project-health/append value: %v", err)
		}
		body.Value = canonical
	default:
		if !hasValue {
			return invalid("operation %q requires value", body.Op)
		}
	}
	if err := ValidateProjectMembershipOperation(body); err != nil {
		return invalid("%v", err)
	}
	if err := ValidateCycleMembershipOperation(body); err != nil {
		return invalid("%v", err)
	}
	return nil
}

// validateWorkflowPin checks the optional workflow-configuration reference an
// operation may carry. Operations written before this contract revision omit
// both fields and remain valid, so a pin is an addition rather than a break.
func validateWorkflowPin(body *Operation) error {
	if body.Workflow == "" && body.WorkflowEventID == "" {
		return nil
	}
	if body.Workflow == "" || body.WorkflowEventID == "" {
		return invalid("workflow and workflow_event_id must be set together")
	}
	// Only the task domain has a workflow. Admitting a pin anywhere else would
	// create a second, unenforced meaning for the same two fields.
	if body.Domain != DomainTask {
		return invalid("only task-domain operations may pin a workflow configuration")
	}
	_, repository, _, err := ParseWorkflowConfigurationCoordinate(body.Workflow)
	if err != nil {
		return invalid("workflow: %v", err)
	}
	if repository != body.Repository {
		return invalid("workflow configuration is not anchored in the operation repository")
	}
	if !isHex(body.WorkflowEventID, 32) || body.WorkflowEventID != strings.ToLower(body.WorkflowEventID) {
		return invalid("workflow_event_id must be a lowercase event ID")
	}
	return nil
}

func validateTaskCollections(task *TaskStateV3) error {
	collections := map[string][]string{
		"skills": task.Skills, "spec_ids": task.SpecIDs, "project_ids": task.ProjectIDs,
		"label_ids": task.LabelIDs, "labels": task.Labels, "depends_on": task.DependsOn,
		"commits": task.Commits, "pull_requests": task.PullRequests,
		"customer_request_refs": task.CustomerRequestRefs,
		"intake_request_refs":   task.IntakeRequestRefs, "aliases": task.Aliases,
	}
	for name, values := range collections {
		if len(values) > MaxCollectionValues || !uniqueStrings(values) {
			return invalid("%s must be unique and contain at most %d values", name, MaxCollectionValues)
		}
	}
	counts := map[string]int{
		"dependencies": len(task.Dependencies), "checkpoints": len(task.Checkpoints),
		"patches": len(task.Patches), "evidence": len(task.Evidence),
		"execution_attempts": len(task.ExecutionAttempts), "agent_sessions": len(task.AgentSessions),
		"metadata": len(task.Metadata),
	}
	for name, count := range counts {
		if count > MaxCollectionValues {
			return invalid("%s must contain at most %d values", name, MaxCollectionValues)
		}
	}
	for i, dependency := range task.Dependencies {
		if dependency.EdgeID == "" || dependency.Source == "" || dependency.Target == "" || dependency.Type == "" || !optionalJSONObject(dependency.Metadata) {
			return invalid("dependency %d is malformed", i)
		}
	}
	for _, count := range []*int32{task.DependencyCount, task.DependentCount, task.CommentCount} {
		if count != nil && *count < 0 {
			return invalid("task counts must be non-negative")
		}
	}
	if task.EstimatePoints != nil && *task.EstimatePoints < 0 {
		return invalid("estimate_points must be non-negative")
	}
	return nil
}

func validateTags(tags gonostr.Tags) error {
	if len(tags) > MaxTags {
		return invalid("tags exceed %d", MaxTags)
	}
	for i, tag := range tags {
		if len(tag) < 2 || len(tag) > MaxTagElements {
			return invalid("tag %d must contain 2..%d elements", i, MaxTagElements)
		}
		for _, value := range tag {
			if !utf8.ValidString(value) || len(value) > MaxTagValueBytes {
				return invalid("tag %d contains an invalid or oversized value", i)
			}
		}
	}
	return nil
}

func requireKindAndSize(event *gonostr.Event, kind, maxBytes int) error {
	if event == nil {
		return invalid("event is nil")
	}
	if int(event.Kind) != kind {
		return invalid("unexpected kind %d, expected %d", event.Kind, kind)
	}
	if len(event.Content) == 0 || len(event.Content) > maxBytes {
		return invalid("kind %d content must be 1..%d bytes", kind, maxBytes)
	}
	return nil
}

func decodeStrict(content string, destination any) error {
	if err := rejectDuplicateJSONKeys(content); err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
}

func rejectDuplicateJSONKeys(content string) error {
	decoder := json.NewDecoder(strings.NewReader(content))
	if err := consumeJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values")
		}
		return err
	}
	return nil
}

func consumeJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("object key is not a string")
			}
			if _, duplicate := seen[key]; duplicate {
				return fmt.Errorf("duplicate JSON field %q", key)
			}
			seen[key] = struct{}{}
			if err := consumeJSONValue(decoder); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim('}') {
			return fmt.Errorf("unterminated JSON object")
		}
	case '[':
		for decoder.More() {
			if err := consumeJSONValue(decoder); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return fmt.Errorf("unterminated JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delimiter)
	}
	return nil
}

func requireSingleTag(event *gonostr.Event, name, expected string) error {
	values := tagValues(event, name)
	if len(values) != 1 || values[0] != expected {
		return invalid("tag %q must occur once and equal %q", name, expected)
	}
	return nil
}

func requireOptionalIndexedTag(event *gonostr.Event, name, expected string) error {
	values := tagValues(event, name)
	if expected == "" {
		if len(values) != 0 {
			return invalid("tag %q is forbidden when content value is empty", name)
		}
		return nil
	}
	if len(values) != 1 || values[0] != expected {
		return invalid("tag %q must occur once and agree with content", name)
	}
	return nil
}

func requireManifestTopic(event *gonostr.Event, expected string) error {
	var manifest []string
	for _, value := range tagValues(event, TagTopic) {
		if strings.HasPrefix(value, "manifest:") {
			manifest = append(manifest, value)
		}
	}
	if len(manifest) != 1 || manifest[0] != expected {
		return invalid("manifest t tag must occur once and equal %q", expected)
	}
	return nil
}

func requireTagSet(event *gonostr.Event, name string, expected []string) error {
	actual := tagValues(event, name)
	if !sameStringSet(actual, expected) {
		return invalid("tag %q values do not agree with content", name)
	}
	return nil
}

func tagValues(event *gonostr.Event, name string) []string {
	var values []string
	for _, tag := range event.Tags {
		if len(tag) >= 2 && tag[0] == name {
			values = append(values, tag[1])
		}
	}
	return values
}

func sameStringSet(left, right []string) bool {
	if len(left) != len(right) || !uniqueStrings(left) || !uniqueStrings(right) {
		return false
	}
	leftCopy, rightCopy := append([]string(nil), left...), append([]string(nil), right...)
	sort.Strings(leftCopy)
	sort.Strings(rightCopy)
	return slicesEqual(leftCopy, rightCopy)
}

func slicesEqual(left, right []string) bool {
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func uniqueStrings(values []string) bool {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value == "" {
			return false
		}
		if _, exists := seen[value]; exists {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}

func sortedUniqueHexIDs(values []string) bool {
	if !sort.StringsAreSorted(values) || !uniqueStrings(values) {
		return false
	}
	for _, value := range values {
		if !isHex(value, 32) || value != strings.ToLower(value) {
			return false
		}
	}
	return true
}

func needsTaskID(domain OperationDomain) bool {
	return domain == DomainTask || domain == DomainComment || domain == DomainGate
}

func validIdentifier(value string) bool {
	if value == "" || len(value) > 256 || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	return utf8.ValidString(value)
}

func validateRepositoryCoordinate(value string) error {
	kind, err := coordinateKind(value)
	if err != nil {
		return err
	}
	if kind != KindRepositoryAnnouncement {
		return fmt.Errorf("repository coordinate must use kind %d", KindRepositoryAnnouncement)
	}
	return nil
}

func validateCoordinate(value string) error {
	_, err := coordinateKind(value)
	return err
}

func validatePolicyCoordinate(value, repository string) error {
	parts := strings.SplitN(value, ":", 3)
	kind, err := coordinateKind(value)
	if err != nil || kind != KindCollaborationEntity {
		return fmt.Errorf("policy coordinate must use kind %d", KindCollaborationEntity)
	}
	d, err := ParseDValue(parts[2])
	if err != nil || d.Namespace != "policy" || d.Scope != repository || d.ID != "current" {
		return fmt.Errorf("policy coordinate must identify policy:<repository>:current")
	}
	return nil
}

func coordinateKind(value string) (int, error) {
	parts := strings.SplitN(value, ":", 3)
	if len(parts) != 3 || parts[2] == "" || len(parts[2]) > maxDValueBytes {
		return 0, fmt.Errorf("invalid addressable coordinate")
	}
	kind, err := strconv.Atoi(parts[0])
	if err != nil || strconv.Itoa(kind) != parts[0] || kind < 30000 || kind >= 40000 || !isHex(parts[1], 32) {
		return 0, fmt.Errorf("invalid addressable coordinate")
	}
	return kind, nil
}

func isHex(value string, bytes int) bool {
	if len(value) != bytes*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func isJSONObject(raw json.RawMessage) bool {
	if len(raw) == 0 || !json.Valid(raw) {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}'
}

func optionalJSONValue(raw json.RawMessage) bool { return len(raw) == 0 || json.Valid(raw) }

func optionalJSONObject(raw json.RawMessage) bool { return len(raw) == 0 || isJSONObject(raw) }

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidEvent, fmt.Sprintf(format, args...))
}

func unsupportedSchema(schema string) error {
	return fmt.Errorf("%w: %q", ErrUnsupportedSchema, schema)
}
