// Package indexstore defines backend-neutral persistence contracts for the V3
// indexer. It deliberately contains no SQL or relay implementation.
package indexstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// TaskKey identifies one task within a repository coordinate.
type TaskKey struct {
	Repository string `json:"repository"`
	TaskID     string `json:"task_id"`
}

// EventDisposition is the durable interpretation of a structurally valid event.
type EventDisposition string

const (
	DispositionApplied               EventDisposition = "applied"
	DispositionPendingParent         EventDisposition = "pending_parent"
	DispositionAuthorizationPending  EventDisposition = "authorization_pending"
	DispositionCheckpointSelected    EventDisposition = "checkpoint_selected"
	DispositionCheckpointRetained    EventDisposition = "checkpoint_retained"
	DispositionRejectedAuthorization EventDisposition = "rejected_authorization"
	DispositionRejectedMaterializer  EventDisposition = "rejected_materializer"
)

// RejectStage identifies the pipeline stage that rejected untrusted input.
type RejectStage string

const (
	RejectStageRawBounds         RejectStage = "raw_bounds"
	RejectStageNIP01ID           RejectStage = "nip01_id"
	RejectStageNIP01Signature    RejectStage = "nip01_signature"
	RejectStageProtocolStructure RejectStage = "protocol_structure"
	RejectStageProtocolVersion   RejectStage = "protocol_version"
	// RejectStageAdmissionInstant is the bounded future-instant guard: the one
	// stage that compares a signed event's own instant against this index's
	// clock, and the only stage in the pipeline that is allowed to. It runs
	// after the event is structurally understood and before anything about it
	// is retained, so a poisoned instant never reaches the store. See
	// indexer.supersededByCreatedAt for what it applies to and why.
	RejectStageAdmissionInstant RejectStage = "admission_instant"
)

// ReasonCode is a stable machine-readable disposition or gap reason.
type ReasonCode string

const (
	ReasonRawTooLarge             ReasonCode = "raw_too_large"
	ReasonInvalidEventID          ReasonCode = "invalid_event_id"
	ReasonInvalidSignature        ReasonCode = "invalid_signature"
	ReasonUnsupportedKind         ReasonCode = "unsupported_kind"
	ReasonMalformedProtocol       ReasonCode = "malformed_protocol"
	ReasonCoordinateMismatch      ReasonCode = "coordinate_mismatch"
	ReasonVersionIncompatible     ReasonCode = "version_incompatible"
	ReasonAuthorizationUnresolved ReasonCode = "authorization_unresolved"
	ReasonAuthorizationDenied     ReasonCode = "authorization_denied"
	ReasonMissingParent           ReasonCode = "missing_parent"
	ReasonMaterializerRejected    ReasonCode = "materializer_rejected"
	ReasonProjectionUnavailable   ReasonCode = "projection_unavailable"
	ReasonInferiorCheckpointSeed  ReasonCode = "inferior_checkpoint_seed"
	ReasonMissingSeedProvenance   ReasonCode = "missing_seed_provenance"
	ReasonPageLimit               ReasonCode = "page_limit"
	ReasonEventLimit              ReasonCode = "event_limit"
	ReasonTimestampBoundary       ReasonCode = "timestamp_boundary"
	ReasonLegacyFetcherLimit      ReasonCode = "legacy_fetcher_limit"
	ReasonRelayUnreachable        ReasonCode = "relay_unreachable"
	ReasonSubscriptionLost        ReasonCode = "subscription_lost"
	ReasonSubscriptionOverflow    ReasonCode = "subscription_overflow"
	ReasonFilterChanged           ReasonCode = "filter_changed"
	// ReasonFutureAdmissionInstant reports a replaceable event whose created_at
	// sits further ahead of this index's clock than the admission bound allows.
	//
	// It is deliberately distinct from ReasonClockSkew, which is a team-policy
	// answer about a live command. This one is a retention decision about an
	// event, and it is not permanent: the same event re-presented once the
	// clock has caught up to its instant is admitted normally.
	ReasonFutureAdmissionInstant ReasonCode = "future_admission_instant"
	// ReasonPolicyBelowFloor reports a repository-policy revision older than the
	// durable revision floor this workspace has already accepted. Replaceable
	// resolution would otherwise let a rebuilt fold -- or a withholding relay
	// set -- move "current policy" backwards and re-pin a coordinator the owner
	// has rotated away from. The floor never moves down, so the refusal is
	// durable rather than a transient relay failure.
	ReasonPolicyBelowFloor ReasonCode = "policy_below_floor"

	// Team-policy reason codes. Each one distinguishes "the evidence does not
	// support this" from "the evidence says no", so no caller can read an
	// incomplete projection as either a denial or an allow.
	ReasonMissingGrantParent      ReasonCode = "missing_grant_parent"
	ReasonTeamHierarchyCycle      ReasonCode = "team_hierarchy_cycle"
	ReasonTeamHierarchyDepth      ReasonCode = "team_hierarchy_depth"
	ReasonTeamHierarchyUnresolved ReasonCode = "team_hierarchy_unresolved"
	ReasonDelegationCycle         ReasonCode = "delegation_cycle"
	ReasonDelegationDepth         ReasonCode = "delegation_depth"
	ReasonScopeEscalation         ReasonCode = "scope_escalation"
	ReasonGrantExpired            ReasonCode = "grant_expired"
	ReasonGrantRevoked            ReasonCode = "grant_revoked"
	ReasonGrantAbsent             ReasonCode = "grant_absent"
	ReasonEpochFork               ReasonCode = "epoch_fork"
	ReasonRotationRequired        ReasonCode = "rotation_required"
	ReasonRecipientDigestMismatch ReasonCode = "recipient_digest_mismatch"
	ReasonIncompleteTeamEvidence  ReasonCode = "incomplete_team_evidence"
	ReasonTeamPolicyAbsent        ReasonCode = "team_policy_absent"
	ReasonClockSkew               ReasonCode = "clock_skew"
	// ReasonAuthorityCheckUnspecified reports a permission request that did not
	// say which authorization question it was asking -- whether it dispatches a
	// live command, which must be fresh against the clock, or folds a signed
	// historical event, which must be judged at its own instant. It is a caller
	// defect rather than a policy answer, and it is unresolved rather than denied
	// so it can never be read as "the grants say no".
	ReasonAuthorityCheckUnspecified ReasonCode = "authority_check_unspecified"
	ReasonSnapshotDisagreement      ReasonCode = "snapshot_disagreement"
	ReasonPrivateDeliveryOnly       ReasonCode = "private_delivery_only"

	// ReasonWorkflowSuccessionInvalid reports a workflow revision that claims a
	// predecessor it may not legally replace: it either loses replaceable
	// resolution to that predecessor, or it removes or redefines a state or
	// label that settled task data already records.
	ReasonWorkflowSuccessionInvalid ReasonCode = "workflow_succession_invalid"
	// ReasonTemplateSuccessionInvalid reports a template revision that claims a
	// predecessor it cannot legitimately replace: one it loses replaceable
	// resolution to, or one whose identity -- scope, template id, or variant --
	// it changes.
	ReasonTemplateSuccessionInvalid ReasonCode = "template_succession_invalid"
	// ReasonTemplateUnresolved reports derived state that named an exact
	// template revision the index has not observed. It is a coverage
	// qualification rather than a refusal: the pinned revision may still
	// arrive, and guessing at the current one instead is the single thing an
	// exact pin exists to prevent.
	ReasonTemplateUnresolved ReasonCode = "template_unresolved"

	// Project reason codes. Each distinguishes evidence that is missing from
	// evidence that says no, for the same reason the team-policy codes do.
	//
	// ReasonProjectSuccessionInvalid reports a revision that claims a predecessor
	// it may not legally replace: it loses replaceable resolution to that
	// predecessor, or it changes an identity or the initial health that settled
	// references already record, or it succeeds an archived project.
	ReasonProjectSuccessionInvalid ReasonCode = "project_succession_invalid"
	// ReasonProjectIdentityConflict reports a logical project identity claimed by
	// more than one root revision. Non-winning roots stay readable, so the
	// conflict is reported rather than resolved out of view.
	ReasonProjectIdentityConflict   ReasonCode = "project_identity_conflict"
	ReasonCustomerSuccessionInvalid ReasonCode = "customer_succession_invalid"
	ReasonCustomerIdentityConflict  ReasonCode = "customer_identity_conflict"
	ReasonCustomerRevisionUnknown   ReasonCode = "customer_revision_unknown"
	// ReasonProjectRevisionUnknown reports a pinned project revision this
	// workspace has not retained.
	ReasonProjectRevisionUnknown ReasonCode = "project_revision_unknown"
	// ReasonProjectAbsent reports a decided no: the repository has been indexed
	// and holds no such project.
	ReasonProjectAbsent ReasonCode = "project_absent"
	// ReasonIncompleteProjectEvidence reports a project answer that rests on a
	// projection or a health fold that has not settled.
	ReasonIncompleteProjectEvidence ReasonCode = "incomplete_project_evidence"

	// Cycle reason codes. A cycle has two independent ways of being unsettled --
	// its own revision lineage and its scope's sequence chain -- so the codes
	// name which one is unresolved. Collapsing them would leave an operator
	// unable to tell a cycle waiting for its own predecessor revision from one
	// waiting for the cycle numbered before it.
	//
	// ReasonCycleSuccessionInvalid reports a revision that claims a predecessor
	// revision it may not legally replace: it loses replaceable resolution to
	// that predecessor, changes an identity or schedule that settled task
	// membership already records, or succeeds a closed cycle.
	ReasonCycleSuccessionInvalid ReasonCode = "cycle_succession_invalid"
	// ReasonCycleIdentityConflict reports a logical cycle identity claimed by
	// more than one root revision. Non-winning roots stay readable, so the
	// conflict is reported rather than resolved out of view.
	ReasonCycleIdentityConflict ReasonCode = "cycle_identity_conflict"
	// ReasonCyclePredecessorUnresolved reports a sequence pin naming a cycle
	// revision this workspace has not observed, or one whose own chain has not
	// settled. It is evidence that has not arrived, never a decided no.
	ReasonCyclePredecessorUnresolved ReasonCode = "cycle_predecessor_unresolved"
	// ReasonCycleSequenceGap reports a chain that skips a number: the pinned
	// predecessor exists but is not the sequence immediately below.
	ReasonCycleSequenceGap ReasonCode = "cycle_sequence_gap"
	// ReasonCycleChainInvalid reports a pinned predecessor that resolves but
	// whose schedule, zone, or scope does not admit this successor.
	ReasonCycleChainInvalid ReasonCode = "cycle_chain_invalid"
	// ReasonCycleSequenceConflict reports two or more eligible cycles claiming
	// one sequence in one scope. A deterministic display order keeps readers
	// agreeing on what to show; neither claim is authoritative, and every cycle
	// downstream of the conflict inherits it.
	ReasonCycleSequenceConflict ReasonCode = "cycle_sequence_conflict"
	// ReasonCycleRevisionUnknown reports a pinned cycle revision this workspace
	// has not retained.
	ReasonCycleRevisionUnknown ReasonCode = "cycle_revision_unknown"
	// ReasonCycleAbsent reports a decided no: the repository has been indexed and
	// holds no such cycle.
	ReasonCycleAbsent ReasonCode = "cycle_absent"
	// ReasonCycleClosed reports a mutation refused because its cycle is closed.
	// Closing is terminal, so this is a decided no.
	ReasonCycleClosed ReasonCode = "cycle_closed"
	// ReasonCycleRolloverIncomplete reports a rollover whose prepared group has
	// not been fully published, so the transition is neither done nor abandoned.
	ReasonCycleRolloverIncomplete ReasonCode = "cycle_rollover_incomplete"
	// ReasonIncompleteCycleEvidence reports a cycle answer that rests on a
	// projection or a sequence chain that has not settled.
	ReasonIncompleteCycleEvidence ReasonCode = "incomplete_cycle_evidence"

	// ReasonViewSuccessionInvalid reports a saved-view revision that claims a
	// predecessor whose identity, scope, owner, or terminal state does not admit
	// it -- including any successor of a tombstone, because deletion is terminal.
	ReasonViewSuccessionInvalid ReasonCode = "view_succession_invalid"
	// ReasonViewIdentityConflict reports one logical view identity claimed by
	// two roots. Both are retained: a caller holding the losing coordinate must
	// be told its view is not canonical, not that it does not exist.
	ReasonViewIdentityConflict ReasonCode = "view_identity_conflict"
	// ReasonDashboardSuccessionInvalid and ReasonDashboardIdentityConflict are
	// the dashboard family's equivalents of the saved-view codes above, under
	// their own names so an operator is told which family a refusal is about.
	ReasonDashboardSuccessionInvalid ReasonCode = "dashboard_succession_invalid"
	ReasonDashboardIdentityConflict  ReasonCode = "dashboard_identity_conflict"
	// ReasonAppRegistrationSuccessionInvalid and
	// ReasonAppRegistrationIdentityConflict are the app-registration family's
	// equivalents, under their own names so an operator is told which family a
	// refusal is about. ReasonAppRegistrationOriginDenied reports a homepage or
	// redirect origin the pinned signed allowlist does not vouch for.
	ReasonAppRegistrationSuccessionInvalid ReasonCode = "app_registration_succession_invalid"
	ReasonAppRegistrationIdentityConflict  ReasonCode = "app_registration_identity_conflict"
	ReasonAppRegistrationOriginDenied      ReasonCode = "app_registration_origin_denied"
	// ReasonViewDeleted reports an answer refused because the view it names is a
	// signed tombstone. Deletion is terminal, so this is a decided no.
	ReasonViewDeleted ReasonCode = "view_deleted"
	// ReasonViewAbsent reports a decided no: the repository has been indexed and
	// holds no such view.
	ReasonViewAbsent ReasonCode = "view_absent"
	// ReasonViewRevisionUnknown reports a pinned view revision this workspace
	// has not retained.
	ReasonViewRevisionUnknown ReasonCode = "view_revision_unknown"
	// ReasonIncompleteViewEvidence reports a saved-view answer that rests on a
	// projection that has not settled.
	ReasonIncompleteViewEvidence ReasonCode = "incomplete_view_evidence"
	// ReasonViewIntentIdentityConflict reports one owner's intent about one view
	// claimed by two signers. The owner's own signature is the more direct
	// evidence; among delegates the lowest author wins so every reader agrees.
	ReasonViewIntentIdentityConflict ReasonCode = "view_intent_identity_conflict"
	// ReasonViewIntentSuccessionInvalid reports an intent revision whose
	// predecessor does not admit it.
	ReasonViewIntentSuccessionInvalid ReasonCode = "view_intent_succession_invalid"

	// Notification reason codes. Preferences and inbox state are owner-keyed
	// lineages exactly as a view intent is, so they fail the same two ways.
	//
	// ReasonNotificationPreferencesIdentityConflict reports one principal's
	// preference document claimed by more than one root revision.
	ReasonNotificationPreferencesIdentityConflict ReasonCode = "notification_preferences_identity_conflict"
	// ReasonNotificationPreferencesSuccessionInvalid reports a preference
	// revision that claims a predecessor it may not legally replace.
	ReasonNotificationPreferencesSuccessionInvalid ReasonCode = "notification_preferences_succession_invalid"
	// ReasonInboxStateIdentityConflict reports one inbox bucket claimed by more
	// than one root revision.
	ReasonInboxStateIdentityConflict ReasonCode = "inbox_state_identity_conflict"
	// ReasonInboxStateSuccessionInvalid reports an inbox revision that moves a
	// field its action does not name, revives a dismissed notification, or fails
	// to advance a cursor.
	ReasonInboxStateSuccessionInvalid ReasonCode = "inbox_state_succession_invalid"
	// ReasonNotificationIdempotencyConflict reports two deliveries sharing one
	// idempotency key that are not the same statement. The newcomer is
	// quarantined rather than allowed to replace what a recipient was already
	// told, because at-least-once delivery means a repeated key must always mean
	// a repeat.
	ReasonNotificationIdempotencyConflict ReasonCode = "notification_idempotency_conflict"
	// ReasonNotificationDeliveryNotPrivate reports a notification/deliver
	// operation observed as repository plaintext. It exists only inside a NIP-59
	// gift wrap, so a published one can only ever be a contract violation.
	ReasonNotificationDeliveryNotPrivate ReasonCode = "notification_delivery_not_private"
)

// RawEncoding states exactly what byte representation Raw contains.
type RawEncoding string

const (
	RawEncodingExactRelayWire     RawEncoding = "exact_relay_wire"
	RawEncodingCanonicalNostrJSON RawEncoding = "canonical_nostr_json"
)

// Completeness is the shared persisted completeness vocabulary.
type Completeness string

const (
	CompletenessComplete          Completeness = "complete"
	CompletenessStale             Completeness = "stale"
	CompletenessPendingParents    Completeness = "pending_parents"
	CompletenessBoundedIncomplete Completeness = "bounded_incomplete"
)

// RelayStream identifies one durable relay query stream.
type RelayStream string

const (
	RelayStreamOperations  RelayStream = "operations"
	RelayStreamCheckpoints RelayStream = "checkpoints"
	RelayStreamEntities    RelayStream = "entities"
	// RelayStreamPrivateNotifications is the recipient's own gift-wrap stream.
	// It is a separate stream identity because it is the only query in the
	// system addressed by recipient rather than by repository: it names no
	// repository, no topic, and no operation, so a relay serving it learns
	// nothing beyond "somebody is fetching their own mail".
	RelayStreamPrivateNotifications RelayStream = "private_notifications"
)

// AuthorizationResolution records whether external policy resolution completed.
type AuthorizationResolution string

const (
	AuthorizationAllowed    AuthorizationResolution = "allowed"
	AuthorizationDenied     AuthorizationResolution = "denied"
	AuthorizationUnresolved AuthorizationResolution = "unresolved"
)

// SeedQuality distinguishes exact local checkpoint state from bounded remote state.
type SeedQuality string

const (
	SeedQualityExactBasis     SeedQuality = "exact_basis"
	SeedQualityCheckpointOnly SeedQuality = "checkpoint_only"
)

// GenerationStatus is the lifecycle of a disposable projection generation.
type GenerationStatus string

const (
	GenerationStaging GenerationStatus = "staging"
	GenerationActive  GenerationStatus = "active"
	GenerationFailed  GenerationStatus = "failed"
)

// RebuildMode selects the durable inputs used to build a projection generation.
type RebuildMode string

const (
	RebuildFullHistory          RebuildMode = "full_history"
	RebuildExactCheckpointBasis RebuildMode = "exact_checkpoint_basis"
	RebuildCheckpointOnly       RebuildMode = "checkpoint_only"
	RebuildAuto                 RebuildMode = "auto"
)

// ValidEventRecord is a globally deduplicated, signature- and structure-valid event.
type ValidEventRecord struct {
	EventID    string `json:"event_id"`
	Kind       int    `json:"kind"`
	PubKey     string `json:"pubkey"`
	CreatedAt  int64  `json:"created_at"`
	Repository string `json:"repository"`
	TaskID     string `json:"task_id,omitempty"`
	MemoryID   string `json:"memory_id,omitempty"`
	// Logical team-policy coordinates extracted at verification time so replay
	// and projection can select one team's security DAG without re-decoding
	// every event in a repository.
	OrganizationCoordinate string                   `json:"organization_coordinate,omitempty"`
	TeamCoordinate         string                   `json:"team_coordinate,omitempty"`
	GrantPrincipal         string                   `json:"grant_principal,omitempty"`
	EntityType             protocol.EntityType      `json:"entity_type,omitempty"`
	OperationDomain        protocol.OperationDomain `json:"operation_domain,omitempty"`
	OperationSelector      protocol.OperationName   `json:"operation_selector,omitempty"`
	Import                 *protocol.ImportMetadata `json:"import,omitempty"`
	Raw                    []byte                   `json:"raw"`
	RawDigest              string                   `json:"raw_digest"`
	Encoding               RawEncoding              `json:"encoding"`
	InputSequence          uint64                   `json:"input_sequence"`
	FirstSeenAt            time.Time                `json:"first_seen_at"`
}

// ImportContributionRecord is an immutable secondary index entry derived only
// from one validated kind-1900 operation carrying protocol import metadata.
type ImportContributionRecord struct {
	Repository    string                   `json:"repository"`
	BatchID       string                   `json:"batch_id"`
	Source        string                   `json:"source"`
	SourceID      string                   `json:"source_id"`
	EventID       string                   `json:"event_id"`
	Domain        protocol.OperationDomain `json:"domain"`
	Operation     protocol.OperationName   `json:"operation"`
	TaskID        string                   `json:"task_id,omitempty"`
	MemoryID      string                   `json:"memory_id,omitempty"`
	Actor         string                   `json:"actor"`
	CreatedAt     int64                    `json:"created_at"`
	InputSequence uint64                   `json:"input_sequence"`
}

type ImportContributionQuery struct {
	BatchID        string
	Source         string
	SourceID       string
	AfterCreatedAt int64
	AfterEventID   string
	Limit          int
}

type ImportContributionPage struct {
	Contributions []ImportContributionRecord `json:"contributions"`
	NextCreatedAt int64                      `json:"next_created_at,omitempty"`
	NextEventID   string                     `json:"next_event_id,omitempty"`
}

// RejectedInputRecord is keyed only by RawDigest; ClaimedID is untrusted metadata.
type RejectedInputRecord struct {
	RawDigest string      `json:"raw_digest"`
	Raw       []byte      `json:"raw,omitempty"`
	RawPrefix []byte      `json:"raw_prefix,omitempty"`
	RawLength int64       `json:"raw_length"`
	Truncated bool        `json:"truncated"`
	ClaimedID string      `json:"claimed_id,omitempty"`
	Stage     RejectStage `json:"stage"`
	Reason    ReasonCode  `json:"reason"`
	Encoding  RawEncoding `json:"encoding"`
	FirstSeen time.Time   `json:"first_seen"`
}

// AuditKey returns the only safe identity for unverified input.
func (r RejectedInputRecord) AuditKey() string { return r.RawDigest }

// ValidEventObservation preserves independent relay provenance for a valid event.
type ValidEventObservation struct {
	EventID          string      `json:"event_id"`
	Relay            string      `json:"relay"`
	RawDigest        string      `json:"raw_digest"`
	Stream           RelayStream `json:"stream"`
	FilterDigest     string      `json:"filter_digest"`
	ScanGeneration   string      `json:"scan_generation"`
	FirstSeenAt      time.Time   `json:"first_seen_at"`
	LastSeenAt       time.Time   `json:"last_seen_at"`
	ObservationCount uint64      `json:"observation_count"`
}

// RejectedInputObservation preserves relay provenance without trusting an event ID.
type RejectedInputObservation struct {
	RawDigest        string      `json:"raw_digest"`
	Relay            string      `json:"relay"`
	Stream           RelayStream `json:"stream"`
	FilterDigest     string      `json:"filter_digest"`
	ScanGeneration   string      `json:"scan_generation"`
	FirstSeenAt      time.Time   `json:"first_seen_at"`
	LastSeenAt       time.Time   `json:"last_seen_at"`
	ObservationCount uint64      `json:"observation_count"`
}

// AuthorizationEvidence is immutable evidence for one policy-resolution attempt.
type AuthorizationEvidence struct {
	EventID             string                             `json:"event_id"`
	AttemptSequence     uint64                             `json:"attempt_sequence"`
	Resolution          AuthorizationResolution            `json:"resolution"`
	Decision            materializer.AuthorizationDecision `json:"decision"`
	DecisionDigest      string                             `json:"decision_digest"`
	CapabilityReference string                             `json:"capability_reference,omitempty"`
	PolicyRevision      string                             `json:"policy_revision,omitempty"`
	Reason              string                             `json:"reason,omitempty"`
	Effective           bool                               `json:"effective"`
	DecidedAt           time.Time                          `json:"decided_at"`
}

// DispositionRecord binds an event interpretation to one projection generation.
type DispositionRecord struct {
	Repository   string           `json:"repository"`
	GenerationID string           `json:"generation_id"`
	EventID      string           `json:"event_id"`
	Task         TaskKey          `json:"task"`
	Memory       MemoryKey        `json:"memory"`
	Team         string           `json:"team,omitempty"`
	Disposition  EventDisposition `json:"disposition"`
	Reason       ReasonCode       `json:"reason,omitempty"`
	AppliedAt    time.Time        `json:"applied_at"`
}

// QuarantineRecord describes retryable authorization quarantine.
type QuarantineRecord struct {
	EventID      string     `json:"event_id"`
	Reason       ReasonCode `json:"reason"`
	AttemptCount uint64     `json:"attempt_count"`
	RetryAfter   time.Time  `json:"retry_after,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// ConflictRecord is a storage-friendly rich materializer conflict.
type ConflictRecord struct {
	Kind          materializer.ConflictKind `json:"kind"`
	Field         string                    `json:"field"`
	ElementID     string                    `json:"element_id,omitempty"`
	WinnerEventID string                    `json:"winner_event_id"`
	LoserEventID  string                    `json:"loser_event_id"`
	CanonicalJSON json.RawMessage           `json:"conflict"`
}

// DependencyRecord is one surviving stable dependency edge.
type DependencyRecord struct {
	Source        TaskKey         `json:"source"`
	EdgeID        string          `json:"edge_id"`
	TargetTaskID  string          `json:"target_task_id"`
	Type          string          `json:"type"`
	CanonicalJSON json.RawMessage `json:"edge"`
}

// PendingRecord is one materializer-pending operation and its missing parents.
type PendingRecord struct {
	EventID        string     `json:"event_id"`
	Task           TaskKey    `json:"task"`
	Reason         ReasonCode `json:"reason"`
	MissingParents []string   `json:"missing_parents"`
}

// TaskRecord contains one complete replaceable projection and its child indexes.
type TaskRecord struct {
	Key                      TaskKey                 `json:"key"`
	ProjectionGeneration     string                  `json:"projection_generation"`
	CheckpointJSON           json.RawMessage         `json:"checkpoint_json"`
	SnapshotDigest           string                  `json:"snapshot_digest"`
	ReplayBasisJSON          json.RawMessage         `json:"replay_basis_json"`
	ReplayBasisDigest        string                  `json:"replay_basis_digest"`
	Frontier                 []string                `json:"frontier"`
	FrontierDigest           string                  `json:"frontier_digest"`
	Conflicts                []ConflictRecord        `json:"conflicts"`
	ConflictsDigest          string                  `json:"conflicts_digest"`
	Dependencies             []DependencyRecord      `json:"dependencies"`
	DependenciesDigest       string                  `json:"dependencies_digest"`
	Pending                  []PendingRecord         `json:"pending"`
	PendingDigest            string                  `json:"pending_digest"`
	PendingCount             int                     `json:"pending_count"`
	Comments                 []CommentRecord         `json:"comments"`
	CommentRevisions         []CommentRevisionRecord `json:"comment_revisions"`
	CommentsDigest           string                  `json:"comments_digest"`
	CommentRevisionsDigest   string                  `json:"comment_revisions_digest"`
	QueryDigest              string                  `json:"query_digest"`
	MaterializerCompleteness Completeness            `json:"materializer_completeness"`
	MissingSeedProvenance    bool                    `json:"missing_seed_provenance"`
	ProtocolVersion          string                  `json:"protocol_version"`
	MaterializerVersion      string                  `json:"materializer_version"`
	ProjectionRevision       string                  `json:"projection_revision"`
	RowRevision              uint64                  `json:"row_revision"`
}

// RepositoryProjectionSnapshot is a deterministic repository-wide view of one
// projection generation. Both slices are caller-owned and sorted canonically.
type RepositoryProjectionSnapshot struct {
	Repository    string               `json:"repository"`
	GenerationID  string               `json:"generation_id"`
	Tasks         []TaskRecord         `json:"tasks"`
	Memories      []MemoryRecord       `json:"memories"`
	Formulas      []FormulaRecord      `json:"formulas"`
	MoleculeRuns  []MoleculeRunRecord  `json:"molecule_runs"`
	GateStates    []GateStateRecord    `json:"gate_states"`
	Dependencies  []DependencyRecord   `json:"dependencies"`
	Organizations []OrganizationRecord `json:"organizations"`
	Teams         []TeamRecord         `json:"teams"`
	RoleGrants    []RoleGrantRecord    `json:"role_grants"`
	TeamSecurity  []TeamSecurityRecord `json:"team_security"`
	// Projects and ProjectHealth are additive: a consumer that predates them
	// reads the same task graph it always did, and a snapshot comparison that
	// includes them proves a rebuild re-derived project state rather than
	// copying it.
	Projects      []ProjectRecord                 `json:"projects"`
	ProjectHealth []ProjectHealthProjectionRecord `json:"project_health"`
	// Cycles joins for the same reason: a rebuild that re-derived a different
	// current cycle, or a different sequence-chain qualification, must not be
	// able to compare equal to the generation it replaces.
	Cycles []CycleRecord `json:"cycles"`
	// SavedViews and ViewUserIntents join for the same reason again. A saved
	// view decides what a whole workspace looks at, so a rebuild that re-derived
	// a different current revision -- or dropped a tombstone -- must not be able
	// to compare equal to the generation it replaces.
	SavedViews      []SavedViewRecord      `json:"saved_views"`
	ViewUserIntents []ViewUserIntentRecord `json:"view_user_intents"`
	// Dashboards joins for the same reason saved views did: a dashboard decides
	// what a whole workspace renders, so a rebuild that re-derived a different
	// current revision — or dropped a tombstone — must not be able to compare
	// equal to the generation it replaces.
	Dashboards []DashboardRecord `json:"dashboards"`
	// AppRegistrations join for the same reason, tombstones included: a rebuild
	// that lost a revocation would resurrect an app every integrator had been
	// told was spent, and would compare equal while doing it.
	AppRegistrations []AppRegistrationRecord `json:"app_registrations"`
}

// CheckpointCandidate preserves every authorized, structurally valid checkpoint.
type CheckpointCandidate struct {
	EventID               string          `json:"event_id"`
	Task                  TaskKey         `json:"task"`
	PubKey                string          `json:"pubkey"`
	CreatedAt             int64           `json:"created_at"`
	CheckpointJSON        json.RawMessage `json:"checkpoint_json"`
	CheckpointDigest      string          `json:"checkpoint_digest"`
	SeedQuality           SeedQuality     `json:"seed_quality"`
	ReplayBasisJSON       json.RawMessage `json:"replay_basis_json,omitempty"`
	ReplayBasisDigest     string          `json:"replay_basis_digest,omitempty"`
	ProtocolVersion       string          `json:"protocol_version"`
	MaterializerVersion   string          `json:"materializer_version"`
	CompatibilityRevision string          `json:"compatibility_revision"`
	SelectionReason       ReasonCode      `json:"selection_reason,omitempty"`
}

// CursorKey scopes an inclusive cursor to exactly one relay query.
type CursorKey struct {
	Relay        string      `json:"relay"`
	Repository   string      `json:"repository"`
	Stream       RelayStream `json:"stream"`
	FilterDigest string      `json:"filter_digest"`
}

// RelayCursor is an inclusive, second-resolution relay resumption cursor.
type RelayCursor struct {
	Key            CursorKey `json:"key"`
	BoundarySecond int64     `json:"boundary_second"`
	BoundaryIDs    []string  `json:"boundary_ids"`
	ScanGeneration string    `json:"scan_generation"`
	LowerBound     int64     `json:"lower_bound"`
	UpperBound     int64     `json:"upper_bound"`
	LastSuccessAt  time.Time `json:"last_success_at"`
}

// Coverage separately records relay/network evidence and semantic usability.
type Coverage struct {
	Key            CursorKey    `json:"key"`
	NetworkState   Completeness `json:"network_state"`
	SemanticState  Completeness `json:"semantic_state"`
	Reason         ReasonCode   `json:"reason,omitempty"`
	ScanGeneration string       `json:"scan_generation"`
	LowerBound     int64        `json:"lower_bound"`
	UpperBound     int64        `json:"upper_bound"`
	Cursor         RelayCursor  `json:"cursor"`
	ObservedAt     time.Time    `json:"observed_at"`
	OpenGapIDs     []string     `json:"open_gap_ids"`
}

// CoverageGap preserves explicit relay, authorization, causal, or seed gaps.
type CoverageGap struct {
	ID             string          `json:"id"`
	Key            CursorKey       `json:"key"`
	Reason         ReasonCode      `json:"reason"`
	DetailsJSON    json.RawMessage `json:"details_json"`
	ScanGeneration string          `json:"scan_generation"`
	OpenedAt       time.Time       `json:"opened_at"`
	ClosedAt       *time.Time      `json:"closed_at,omitempty"`
}

// GenerationRecord describes one crash-isolated projection generation.
type GenerationRecord struct {
	Repository     string           `json:"repository"`
	GenerationID   string           `json:"generation_id"`
	Status         GenerationStatus `json:"status"`
	Mode           RebuildMode      `json:"mode"`
	InputSetDigest string           `json:"input_set_digest"`
	ComparisonJSON json.RawMessage  `json:"comparison_json,omitempty"`
	FailureReason  string           `json:"failure_reason,omitempty"`
	StartedAt      time.Time        `json:"started_at"`
	CompletedAt    *time.Time       `json:"completed_at,omitempty"`
}

// ReplayInput is a deterministic rebuild input with its effective decision.
type ReplayInput struct {
	Event         ValidEventRecord      `json:"event"`
	Authorization AuthorizationEvidence `json:"authorization"`
	Disposition   *DispositionRecord    `json:"disposition,omitempty"`
}

// ValidEventQuery bounds one scan of retained durable history.
//
// It exists because ReplayQuery answers a different question. A replay input is
// an event *joined to an effective authorization decision*, so an event this
// workspace verified but could not settle -- one waiting on unreachable policy
// -- is silently absent from it. That omission is correct for a fold, which may
// not apply what it cannot authorize, and wrong for an archive: the signed bytes
// are canonical history whatever this machine managed to decide about them.
//
// The cursor is (created_at, event_id) rather than input sequence because that
// is the total order retained history is canonically read in, so a paged scan
// and a single-page scan see the same sequence. ThroughInputSequence separately
// pins the arrival watermark, which is what lets two passes over a live index
// observe exactly one input set.
type ValidEventQuery struct {
	AfterCreatedAt       int64  `json:"after_created_at,omitempty"`
	AfterEventID         string `json:"after_event_id,omitempty"`
	ThroughInputSequence uint64 `json:"through_input_sequence,omitempty"`
	Limit                int    `json:"limit,omitempty"`
}

// ReplayOrder is the total order a replay scan returns rows in.
//
// It exists so a rebuild can stream. Folding one entity requires every input
// for that entity together, and the alternative to asking the store for a
// grouped order is to materialize the corpus and group it in memory -- which is
// exactly what bounded the size of a repository this host could rebuild. The
// orders below are each backed by an index, so the grouping is the B-tree's
// work rather than a sort this process has to hold.
type ReplayOrder string

const (
	// ReplayOrderArrival is (created_at, event_id): the order events happened
	// in, and the order a causal fold reads.
	ReplayOrderArrival ReplayOrder = ""
	// ReplayOrderTaskGrouped is (task_id, created_at, event_id). Within a task
	// it is still arrival order, so a grouped scan and a per-task scan present
	// one fold the same inputs in the same sequence.
	ReplayOrderTaskGrouped ReplayOrder = "task_grouped"
	// ReplayOrderMemoryGrouped is (memory_id, created_at, event_id), for the
	// same reason.
	ReplayOrderMemoryGrouped ReplayOrder = "memory_grouped"
)

// GroupColumn returns the column a grouped order groups on, and whether the
// order groups at all.
func (o ReplayOrder) GroupColumn() (string, bool) {
	switch o {
	case ReplayOrderTaskGrouped:
		return "task_id", true
	case ReplayOrderMemoryGrouped:
		return "memory_id", true
	default:
		return "", false
	}
}

// Valid reports whether the order is one this store implements.
func (o ReplayOrder) Valid() bool {
	switch o {
	case ReplayOrderArrival, ReplayOrderTaskGrouped, ReplayOrderMemoryGrouped:
		return true
	default:
		return false
	}
}

// ReplayQuery describes a store ordering request, never causal semantics.
type ReplayQuery struct {
	Repository             string     `json:"repository"`
	Task                   *TaskKey   `json:"task,omitempty"`
	Memory                 *MemoryKey `json:"memory,omitempty"`
	TeamCoordinate         string     `json:"team_coordinate,omitempty"`
	OrganizationCoordinate string     `json:"organization_coordinate,omitempty"`
	AfterInputSequence     uint64     `json:"after_input_sequence,omitempty"`
	ThroughInputSequence   uint64     `json:"through_input_sequence,omitempty"`
	// Order selects the total order the page is returned in. The zero value is
	// arrival order, which is what every non-streaming caller wants.
	Order ReplayOrder `json:"order,omitempty"`
	// Limit bounds one page. Zero returns the whole result set, which is what
	// callers that legitimately want the corpus in memory ask for.
	Limit int `json:"limit,omitempty"`
	// AfterGroup, AfterCreatedAt, and AfterEventID resume a paged scan after an
	// exact position in the requested order. They are one cursor rather than
	// three independent filters: a page boundary that fell inside a group must
	// resume inside that group, or the group would be folded twice.
	AfterGroup     string `json:"after_group,omitempty"`
	AfterCreatedAt int64  `json:"after_created_at,omitempty"`
	AfterEventID   string `json:"after_event_id,omitempty"`
	// OperationSelectors narrows a repository-wide replay to the operation
	// names a caller can act on.
	//
	// It exists because some questions are about one kind of operation across
	// every task rather than about one task: "which tasks ever named this
	// cycle" is answered by the membership operations themselves, and the
	// alternative -- replaying every task in the repository to find out -- would
	// make an answer about a handful of tasks cost the whole corpus. The filter
	// is on the selector the index already records, so it narrows rows without
	// interpreting any.
	OperationSelectors []string `json:"operation_selectors,omitempty"`
}

// CanonicalJSON returns deterministic JSON with recursively sorted object keys.
func CanonicalJSON(input []byte) (json.RawMessage, error) {
	if len(input) == 0 {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values")
		}
		return nil, err
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(canonical), nil
}

// DigestBytes returns a lowercase SHA-256 hex digest.
func DigestBytes(input []byte) string {
	digest := sha256.Sum256(input)
	return hex.EncodeToString(digest[:])
}

// CanonicalAuthorizationDecision returns stable decision bytes and their digest.
func CanonicalAuthorizationDecision(decision materializer.AuthorizationDecision) (json.RawMessage, string, error) {
	encoded, err := json.Marshal(decision)
	if err != nil {
		return nil, "", err
	}
	canonical, err := CanonicalJSON(encoded)
	if err != nil {
		return nil, "", err
	}
	return canonical, DigestBytes(canonical), nil
}

// SortedUniqueStrings returns a caller-owned canonical set projection.
func SortedUniqueStrings(input []string) []string {
	output := append([]string(nil), input...)
	sort.Strings(output)
	if len(output) == 0 {
		return []string{}
	}
	write := 1
	for read := 1; read < len(output); read++ {
		if output[read] == output[write-1] {
			continue
		}
		output[write] = output[read]
		write++
	}
	return output[:write]
}

// CanonicalTaskRecord defensively copies, sorts, canonicalizes, and digests a projection.
func CanonicalTaskRecord(input TaskRecord) (TaskRecord, error) {
	output := input
	var err error
	if output.CheckpointJSON, err = CanonicalJSON(input.CheckpointJSON); err != nil {
		return TaskRecord{}, fmt.Errorf("canonicalize checkpoint: %w", err)
	}
	if bytes.Equal(bytes.TrimSpace(input.ReplayBasisJSON), []byte("null")) {
		output.ReplayBasisJSON = nil
	} else if output.ReplayBasisJSON, err = CanonicalJSON(input.ReplayBasisJSON); err != nil {
		return TaskRecord{}, fmt.Errorf("canonicalize replay basis: %w", err)
	}
	output.Frontier = SortedUniqueStrings(input.Frontier)
	output.Conflicts = append([]ConflictRecord(nil), input.Conflicts...)
	for i := range output.Conflicts {
		output.Conflicts[i].CanonicalJSON, err = CanonicalJSON(output.Conflicts[i].CanonicalJSON)
		if err != nil {
			return TaskRecord{}, fmt.Errorf("canonicalize conflict %d: %w", i, err)
		}
	}
	sort.Slice(output.Conflicts, func(i, j int) bool {
		a, b := output.Conflicts[i], output.Conflicts[j]
		return lessStrings(
			[]string{string(a.Kind), a.Field, a.ElementID, a.WinnerEventID, a.LoserEventID, string(a.CanonicalJSON)},
			[]string{string(b.Kind), b.Field, b.ElementID, b.WinnerEventID, b.LoserEventID, string(b.CanonicalJSON)},
		)
	})
	if output.Conflicts == nil {
		output.Conflicts = []ConflictRecord{}
	}
	output.Dependencies = append([]DependencyRecord(nil), input.Dependencies...)
	for i := range output.Dependencies {
		output.Dependencies[i].CanonicalJSON, err = CanonicalJSON(output.Dependencies[i].CanonicalJSON)
		if err != nil {
			return TaskRecord{}, fmt.Errorf("canonicalize dependency %d: %w", i, err)
		}
	}
	sort.Slice(output.Dependencies, func(i, j int) bool {
		a, b := output.Dependencies[i], output.Dependencies[j]
		return lessStrings(
			[]string{a.Source.Repository, a.Source.TaskID, a.EdgeID, a.TargetTaskID, a.Type, string(a.CanonicalJSON)},
			[]string{b.Source.Repository, b.Source.TaskID, b.EdgeID, b.TargetTaskID, b.Type, string(b.CanonicalJSON)},
		)
	})
	if output.Dependencies == nil {
		output.Dependencies = []DependencyRecord{}
	}
	output.Pending = append([]PendingRecord(nil), input.Pending...)
	for i := range output.Pending {
		output.Pending[i].MissingParents = SortedUniqueStrings(output.Pending[i].MissingParents)
	}
	sort.Slice(output.Pending, func(i, j int) bool {
		a, b := output.Pending[i], output.Pending[j]
		return lessStrings(
			[]string{a.Task.Repository, a.Task.TaskID, a.EventID, string(a.Reason), strings.Join(a.MissingParents, "\n")},
			[]string{b.Task.Repository, b.Task.TaskID, b.EventID, string(b.Reason), strings.Join(b.MissingParents, "\n")},
		)
	})
	if output.Pending == nil {
		output.Pending = []PendingRecord{}
	}
	output.Comments = append([]CommentRecord(nil), input.Comments...)
	commentIDs := make(map[string]protocol.CommentMode, len(output.Comments))
	for i := range output.Comments {
		if output.Comments[i].Task != output.Key {
			return TaskRecord{}, fmt.Errorf("comment %d task does not match projection", i)
		}
		output.Comments[i], err = CanonicalCommentRecord(output.Comments[i])
		if err != nil {
			return TaskRecord{}, fmt.Errorf("canonicalize comment %d: %w", i, err)
		}
		if _, duplicate := commentIDs[output.Comments[i].ID]; duplicate {
			return TaskRecord{}, fmt.Errorf("duplicate comment %s", output.Comments[i].ID)
		}
		commentIDs[output.Comments[i].ID] = output.Comments[i].Mode
	}
	sort.Slice(output.Comments, func(i, j int) bool {
		a, b := output.Comments[i], output.Comments[j]
		if a.SortOrdinal != b.SortOrdinal {
			return a.SortOrdinal < b.SortOrdinal
		}
		return a.ID < b.ID
	})
	if output.Comments == nil {
		output.Comments = []CommentRecord{}
	}
	output.CommentRevisions = append([]CommentRevisionRecord(nil), input.CommentRevisions...)
	revisionIDs := make(map[string]string, len(output.CommentRevisions))
	revisionActions := make(map[string]protocol.CommentAction, len(output.CommentRevisions))
	for i := range output.CommentRevisions {
		revision := output.CommentRevisions[i]
		if revision.Task != output.Key {
			return TaskRecord{}, fmt.Errorf("comment revision %d task does not match projection", i)
		}
		mode, ok := commentIDs[revision.CommentID]
		if !ok {
			return TaskRecord{}, fmt.Errorf("comment revision %s has no current comment", revision.RevisionEventID)
		}
		if revision.Mode != mode {
			return TaskRecord{}, fmt.Errorf("comment revision %s mode does not match current comment", revision.RevisionEventID)
		}
		if _, duplicate := revisionIDs[revision.RevisionEventID]; duplicate {
			return TaskRecord{}, fmt.Errorf("duplicate comment revision %s", revision.RevisionEventID)
		}
		revisionIDs[revision.RevisionEventID] = revision.CommentID
		revisionActions[revision.RevisionEventID] = revision.Action
		output.CommentRevisions[i], err = CanonicalCommentRevisionRecord(revision)
		if err != nil {
			return TaskRecord{}, fmt.Errorf("canonicalize comment revision %d: %w", i, err)
		}
	}
	sort.Slice(output.CommentRevisions, func(i, j int) bool {
		a, b := output.CommentRevisions[i], output.CommentRevisions[j]
		if a.RevisionOrdinal != b.RevisionOrdinal {
			return a.RevisionOrdinal < b.RevisionOrdinal
		}
		if a.RevisionEventID != b.RevisionEventID {
			return a.RevisionEventID < b.RevisionEventID
		}
		return a.CommentID < b.CommentID
	})
	if output.CommentRevisions == nil {
		output.CommentRevisions = []CommentRevisionRecord{}
	}
	for _, comment := range output.Comments {
		if revisionIDs[comment.ID] != comment.ID || revisionActions[comment.ID] != protocol.CommentActionCreate {
			return TaskRecord{}, fmt.Errorf("comment %s has no canonical create revision", comment.ID)
		}
		if revisionIDs[comment.CurrentRevisionID] != comment.ID {
			return TaskRecord{}, fmt.Errorf("comment %s current revision is absent from history", comment.ID)
		}
		if comment.Deleted {
			if revisionIDs[comment.DeleteEventID] != comment.ID || revisionActions[comment.DeleteEventID] != protocol.CommentActionDelete {
				return TaskRecord{}, fmt.Errorf("comment %s delete revision is absent from history", comment.ID)
			}
		} else if comment.DeleteEventID != "" {
			return TaskRecord{}, fmt.Errorf("live comment %s has a delete event", comment.ID)
		}
	}

	output.PendingCount = len(output.Pending)
	output.SnapshotDigest = DigestBytes(output.CheckpointJSON)
	output.ReplayBasisDigest = DigestBytes(output.ReplayBasisJSON)
	output.FrontierDigest = protocol.FrontierDigest(output.Frontier)
	conflictsJSON, err := json.Marshal(output.Conflicts)
	if err != nil {
		return TaskRecord{}, fmt.Errorf("marshal conflicts: %w", err)
	}
	dependenciesJSON, err := json.Marshal(output.Dependencies)
	if err != nil {
		return TaskRecord{}, fmt.Errorf("marshal dependencies: %w", err)
	}
	pendingJSON, err := json.Marshal(output.Pending)
	if err != nil {
		return TaskRecord{}, fmt.Errorf("marshal pending: %w", err)
	}
	commentsJSON, err := json.Marshal(output.Comments)
	if err != nil {
		return TaskRecord{}, fmt.Errorf("marshal comments: %w", err)
	}
	commentRevisionsJSON, err := json.Marshal(output.CommentRevisions)
	if err != nil {
		return TaskRecord{}, fmt.Errorf("marshal comment revisions: %w", err)
	}
	output.ConflictsDigest = DigestBytes(conflictsJSON)
	output.DependenciesDigest = DigestBytes(dependenciesJSON)
	output.PendingDigest = DigestBytes(pendingJSON)
	output.CommentsDigest = DigestBytes(commentsJSON)
	output.CommentRevisionsDigest = DigestBytes(commentRevisionsJSON)
	_, _, output.QueryDigest, err = CanonicalTaskQueryDocument(output)
	if err != nil {
		return TaskRecord{}, fmt.Errorf("derive task query document: %w", err)
	}

	revisionBody := struct {
		Key                    TaskKey      `json:"key"`
		SnapshotDigest         string       `json:"snapshot_digest"`
		ReplayBasisDigest      string       `json:"replay_basis_digest"`
		FrontierDigest         string       `json:"frontier_digest"`
		ConflictsDigest        string       `json:"conflicts_digest"`
		DependenciesDigest     string       `json:"dependencies_digest"`
		PendingDigest          string       `json:"pending_digest"`
		CommentsDigest         string       `json:"comments_digest"`
		CommentRevisionsDigest string       `json:"comment_revisions_digest"`
		Completeness           Completeness `json:"completeness"`
		MissingSeedProvenance  bool         `json:"missing_seed_provenance"`
		ProtocolVersion        string       `json:"protocol_version"`
		MaterializerVersion    string       `json:"materializer_version"`
	}{
		Key: output.Key, SnapshotDigest: output.SnapshotDigest,
		ReplayBasisDigest: output.ReplayBasisDigest, FrontierDigest: output.FrontierDigest,
		ConflictsDigest: output.ConflictsDigest, DependenciesDigest: output.DependenciesDigest,
		PendingDigest: output.PendingDigest, CommentsDigest: output.CommentsDigest,
		CommentRevisionsDigest: output.CommentRevisionsDigest, Completeness: output.MaterializerCompleteness,
		MissingSeedProvenance: output.MissingSeedProvenance,
		ProtocolVersion:       output.ProtocolVersion, MaterializerVersion: output.MaterializerVersion,
	}
	revisionJSON, err := json.Marshal(revisionBody)
	if err != nil {
		return TaskRecord{}, fmt.Errorf("marshal projection revision: %w", err)
	}
	output.ProjectionRevision = DigestBytes(revisionJSON)
	return output, nil
}

func lessStrings(a, b []string) bool {
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		return a[i] < b[i]
	}
	return false
}
