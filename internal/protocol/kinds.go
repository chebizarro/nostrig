// Package protocol defines the versioned Manifest Task Collaboration Protocol
// wire schemas and signature-agnostic structural validation.
package protocol

import "strings"

const (
	// KindOperation is a regular, immutable event containing a durable operation.
	KindOperation = 1900
	// KindCollaborationEntity is a parameterized-replaceable collaboration entity.
	KindCollaborationEntity = 30910
	// KindTaskCheckpoint is a parameterized-replaceable TaskCheckpointV3.
	KindTaskCheckpoint = 30911
	// KindPresence is an ephemeral presence or synchronization hint.
	KindPresence = 20900
)

const (
	SchemaOperationV1           = "manifest.operation.v1"
	SchemaCollaborationEntityV1 = "manifest.collaboration-entity.v1"
	SchemaTaskCheckpointV3      = "manifest.task-checkpoint.v3"
	SchemaPresenceV1            = "manifest.presence.v1"
)

const (
	TagAddress = "a"
	TagD       = "d"
	TagOp      = "o"
	TagPubKey  = "p"
	TagSchema  = "s"
	TagTopic   = "t"
)

// OperationDomain is the durable operation stream selected by a manifest:* t tag.
type OperationDomain string

const (
	DomainTask          OperationDomain = "task"
	DomainComment       OperationDomain = "comment"
	DomainMemory        OperationDomain = "memory"
	DomainGate          OperationDomain = "gate"
	DomainSecurity      OperationDomain = "security"
	DomainProjectHealth OperationDomain = "project-health"
	DomainNotification  OperationDomain = "notification"
)

func (d OperationDomain) Valid() bool {
	switch d {
	case DomainTask, DomainComment, DomainMemory, DomainGate, DomainSecurity, DomainProjectHealth, DomainNotification:
		return true
	default:
		return false
	}
}

func (d OperationDomain) Topic() string { return "manifest:" + string(d) }

// OperationFamily groups operations that share mutation semantics.
type OperationFamily string

const (
	FamilyField         OperationFamily = "field"
	FamilySet           OperationFamily = "set"
	FamilyDependency    OperationFamily = "dependency"
	FamilyCheckpoint    OperationFamily = "checkpoint"
	FamilyLifecycle     OperationFamily = "lifecycle"
	FamilyClaim         OperationFamily = "claim"
	FamilyReview        OperationFamily = "review"
	FamilyEvidence      OperationFamily = "evidence"
	FamilyExecution     OperationFamily = "execution"
	FamilyDelete        OperationFamily = "delete"
	FamilyComment       OperationFamily = "comment"
	FamilyMemory        OperationFamily = "memory"
	FamilyGate          OperationFamily = "gate"
	FamilySecurity      OperationFamily = "security"
	FamilyProjectHealth OperationFamily = "project-health"
	FamilyNotification  OperationFamily = "notification"
)

// OperationName is a closed operation vocabulary. Unknown values fail closed.
type OperationName string

const (
	OpFieldSet            OperationName = "field/set"
	OpFieldClear          OperationName = "field/clear"
	OpSetAdd              OperationName = "set/add"
	OpSetRemove           OperationName = "set/remove"
	OpDependencyAdd       OperationName = "dependency/add"
	OpDependencyRemove    OperationName = "dependency/remove"
	OpCheckpointAppend    OperationName = "checkpoint/append"
	OpLifecycleTransition OperationName = "lifecycle/transition"
	OpClaimRequest        OperationName = "claim/request"
	OpClaimGrant          OperationName = "claim/grant"
	OpClaimRelease        OperationName = "claim/release"
	OpReviewRequest       OperationName = "review/request"
	OpReviewApprove       OperationName = "review/approve"
	OpReviewReject        OperationName = "review/reject"
	OpEvidenceAttach      OperationName = "evidence/attach"
	OpExecutionStart      OperationName = "execution/start"
	OpExecutionUpdate     OperationName = "execution/update"
	OpExecutionEnd        OperationName = "execution/end"
	OpDeleteSoft          OperationName = "delete/soft"
	OpDeleteRestore       OperationName = "delete/restore"
	OpDeletePurgeMarker   OperationName = "delete/purge-marker"
	OpCommentAppend       OperationName = "comment/append"
	OpMemoryAppend        OperationName = "memory/append"
	OpGateRespond         OperationName = "gate/respond"
	OpSecurityGrant       OperationName = "security/grant"
	OpSecurityRevoke      OperationName = "security/revoke"
	OpProjectHealthAppend OperationName = "project-health/append"
	OpNotificationDeliver OperationName = "notification/deliver"
)

var operationDomains = map[OperationName]OperationDomain{
	OpFieldSet: DomainTask, OpFieldClear: DomainTask,
	OpSetAdd: DomainTask, OpSetRemove: DomainTask,
	OpDependencyAdd: DomainTask, OpDependencyRemove: DomainTask,
	OpCheckpointAppend: DomainTask, OpLifecycleTransition: DomainTask,
	OpClaimRequest: DomainTask, OpClaimGrant: DomainTask, OpClaimRelease: DomainTask,
	OpReviewRequest: DomainTask, OpReviewApprove: DomainTask, OpReviewReject: DomainTask,
	OpEvidenceAttach: DomainTask,
	OpExecutionStart: DomainTask, OpExecutionUpdate: DomainTask, OpExecutionEnd: DomainTask,
	OpDeleteSoft: DomainTask, OpDeleteRestore: DomainTask, OpDeletePurgeMarker: DomainTask,
	OpCommentAppend: DomainComment,
	OpMemoryAppend:  DomainMemory,
	OpGateRespond:   DomainGate,
	OpSecurityGrant: DomainSecurity, OpSecurityRevoke: DomainSecurity,
	OpProjectHealthAppend: DomainProjectHealth,
	OpNotificationDeliver: DomainNotification,
}

func (o OperationName) Valid() bool {
	_, ok := operationDomains[o]
	return ok
}

func (o OperationName) Domain() (OperationDomain, bool) {
	domain, ok := operationDomains[o]
	return domain, ok
}

func (o OperationName) Family() (OperationFamily, bool) {
	if !o.Valid() {
		return "", false
	}
	family, _, _ := strings.Cut(string(o), "/")
	return OperationFamily(family), true
}

// EntityType is the closed collaboration-entity vocabulary.
type EntityType string

const (
	EntityPolicy                  EntityType = "policy"
	EntityProject                 EntityType = "project"
	EntityInitiative              EntityType = "initiative"
	EntityCycle                   EntityType = "cycle"
	EntitySavedView               EntityType = "saved-view"
	EntityOrganization            EntityType = "organization"
	EntityTeam                    EntityType = "team"
	EntityRoleGrantSnapshot       EntityType = "role-grant-snapshot"
	EntityTemplate                EntityType = "template"
	EntityIntake                  EntityType = "intake"
	EntityFormula                 EntityType = "formula"
	EntityMoleculeRun             EntityType = "molecule-run"
	EntityMemorySnapshot          EntityType = "memory-snapshot"
	EntityNotificationPreferences EntityType = "notification-preferences"
	EntityInboxState              EntityType = "inbox-state"
)

var entityNamespaces = map[EntityType]string{
	EntityPolicy: "policy", EntityProject: "project", EntityInitiative: "initiative",
	EntityCycle: "cycle", EntitySavedView: "view", EntityOrganization: "org",
	EntityTeam: "team", EntityRoleGrantSnapshot: "grant", EntityTemplate: "template",
	EntityIntake: "intake", EntityFormula: "formula", EntityMoleculeRun: "molecule",
	EntityMemorySnapshot: "memory", EntityNotificationPreferences: "notification-prefs",
	EntityInboxState: "inbox",
}

func (e EntityType) Valid() bool {
	_, ok := entityNamespaces[e]
	return ok
}

func (e EntityType) Namespace() (string, bool) {
	ns, ok := entityNamespaces[e]
	return ns, ok
}

func (e EntityType) Topic() string { return "manifest:" + string(e) }

// StatusCategory is the policy-independent lifecycle category indexed by checkpoints.
type StatusCategory string

const (
	StatusTriage    StatusCategory = "triage"
	StatusBacklog   StatusCategory = "backlog"
	StatusUnstarted StatusCategory = "unstarted"
	StatusStarted   StatusCategory = "started"
	StatusCompleted StatusCategory = "completed"
	StatusCanceled  StatusCategory = "canceled"
)

func (s StatusCategory) Valid() bool {
	switch s {
	case StatusTriage, StatusBacklog, StatusUnstarted, StatusStarted, StatusCompleted, StatusCanceled:
		return true
	default:
		return false
	}
}

// PresenceOperation is a closed ephemeral operation vocabulary.
type PresenceOperation string

const (
	PresenceViewing  PresenceOperation = "viewing"
	PresenceTyping   PresenceOperation = "typing"
	PresenceFrontier PresenceOperation = "frontier"
)

func (o PresenceOperation) Valid() bool {
	switch o {
	case PresenceViewing, PresenceTyping, PresenceFrontier:
		return true
	default:
		return false
	}
}
