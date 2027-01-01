// Package protocol defines the versioned Manifest Task Collaboration Protocol
// wire schemas and signature-agnostic structural validation.
package protocol

import (
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
)

const (
	// KindOperation is a regular, immutable event containing a durable operation.
	KindOperation = 1900
	// KindRepositoryAnnouncement is the NIP-34 kind-30617 repository anchor,
	// sourced from the gonostr registry so this package and the wire never carry
	// two encodings of the same kind that can drift apart.
	KindRepositoryAnnouncement = int(gonostr.KindRepositoryAnnouncement)
	// KindCollaborationEntity is a parameterized-replaceable collaboration entity.
	KindCollaborationEntity = 30910
	// KindTaskCheckpoint is a parameterized-replaceable TaskCheckpointV3.
	KindTaskCheckpoint = 30911
	// KindPresence is an ephemeral presence or synchronization hint.
	KindPresence = 20900
	// KindGiftWrap is the NIP-59 wrap a private notification delivery travels
	// in. It carries no Manifest schema of its own -- it is a transport
	// envelope -- but it is named here so the query that asks for one and the
	// receiver that opens one cannot drift apart.
	KindGiftWrap = 1059
	// KindAppInstallChallenge is the NIP-98-shaped authorization artifact an
	// installing principal signs to consent to one app installation.
	//
	// Like KindGiftWrap it carries no Manifest STATE: it is never ingested,
	// never projected, and confers nothing by itself. It is named here so the
	// signer and the verifier cannot drift apart about which kind a consent
	// lives in. The NIP-98 kind is reused rather than minted fresh because this
	// is exactly what that kind is for -- a short-lived signed authorization
	// artifact -- and cross-protocol confusion is blocked in the direction that
	// matters: this verifier requires manifest.app-install-challenge.v1 content,
	// which no HTTP-auth token carries.
	KindAppInstallChallenge = 27235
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
	// TagNonce is the NIP-13 proof-of-work commitment. Manifest constrains its
	// shape but never its presence: a repository that does not require work
	// gains nothing from one, and a submission that fails the work test is
	// quarantined rather than made structurally invalid.
	TagNonce = "nonce"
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
	// DomainConversation is the signed link stream for external conversation
	// references attached to tasks and intake requests.
	DomainConversation OperationDomain = "conversation"
	// DomainTriage is the triage decision stream over intake requests.
	//
	// Triage transitions are immutable operations rather than successor
	// revisions of the intake entity, and that is a structural consequence
	// rather than a preference. An intake request is authored by its requester,
	// who may be an outside non-writer, so its replaceable coordinate is keyed
	// on the requester's public key: a triager cannot publish a successor there
	// at all. Nor would a triager-authored replaceable record do, because a
	// decision is an audit fact -- who decided, when, against which revision,
	// and why -- and a replaceable entity retains only its latest revision, so
	// new -> snoozed -> declined -> accepted would be unrecoverable.
	DomainTriage OperationDomain = "triage"
	// DomainRetention is the compaction-record stream: one signed record per
	// compaction, stating which retained events a repository owner authorized
	// deleting and which projection that deletion preserved.
	//
	// It is an append-only operation domain rather than a replaceable entity,
	// and that is forced rather than preferred. The obvious alternative -- a
	// `compaction` entity under kind 30910, matching the retention-policy
	// entity that authorizes it -- retains only its latest revision. An archive
	// built from a repository compacted three times would then carry only the
	// third record, and a restore replaying it would reproduce only the third
	// pruning: every event removed by the first two compactions would be
	// re-admissible, and a restored reader that later met a relay still serving
	// them would fold a corpus its source could not. The audit argument (a
	// compaction is a fact that accumulates, and "what was deleted, when, by
	// whom" must stay recoverable) points the same way, but the reconstruction
	// property is what makes it a correctness requirement.
	//
	// It reuses kind 1900. A compaction record is an operation in every respect
	// that matters -- signed, repository-scoped, append-only, folded from the
	// retained corpus -- so a new kind would add a wire surface without adding
	// a distinction.
	DomainRetention OperationDomain = "retention"
)

func (d OperationDomain) Valid() bool {
	switch d {
	case DomainTask, DomainComment, DomainMemory, DomainGate, DomainSecurity, DomainProjectHealth, DomainNotification, DomainConversation, DomainTriage, DomainRetention:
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
	FamilyConversation  OperationFamily = "conversation"
	FamilyTriage        OperationFamily = "triage"
	FamilyRetention     OperationFamily = "retention"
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
	// The agent-session family is the execution family's counterpart for the
	// session an agent works within: one session spans the attempts made inside
	// it, so it starts, changes status, and ends on its own timeline. The task
	// state has always declared these; nothing could write them (nostrig-i6q).
	OpSessionStart  OperationName = "session/start"
	OpSessionUpdate OperationName = "session/update"
	OpSessionEnd    OperationName = "session/end"
	// The quality family is the review family's counterpart: a requirement and
	// an answer are different statements, and only the answer could be made.
	// `gate/respond` is the molecule gate domain and remains untouched.
	OpQualityRequire    OperationName = "quality/require"
	OpQualityRespond    OperationName = "quality/respond"
	OpDeleteSoft        OperationName = "delete/soft"
	OpDeleteRestore     OperationName = "delete/restore"
	OpDeletePurgeMarker OperationName = "delete/purge-marker"
	OpCommentAppend     OperationName = "comment/append"
	OpMemoryAppend      OperationName = "memory/append"
	OpGateRespond       OperationName = "gate/respond"
	OpSecurityGrant     OperationName = "security/grant"
	OpSecurityRevoke    OperationName = "security/revoke"
	// The delegation family is the grant family's counterpart: proposing a
	// narrowed scope and committing it are different statements by different
	// signers. A delegate proposal never activates a grant on its own.
	OpSecurityDelegate OperationName = "security/delegate"
	// Key rotation and key distribution are the private-team group-key
	// counterparts: the coordination authority commits to an epoch publicly and
	// delivers that epoch's key to each authorized recipient privately.
	// security/key-distribute exists only inside NIP-59 delivery.
	OpSecurityKeyRotate     OperationName = "security/key-rotate"
	OpSecurityKeyDistribute OperationName = "security/key-distribute"
	OpProjectHealthAppend   OperationName = "project-health/append"
	OpNotificationDeliver   OperationName = "notification/deliver"
	OpConversationLink      OperationName = "conversation/link"
	OpConversationUnlink    OperationName = "conversation/unlink"
	// The triage family decides one intake request. Every member names the
	// exact intake revision it decided, so a later correction submitted under a
	// new identity can never inherit somebody else's decision.
	OpTriageAccept  OperationName = "triage/accept"
	OpTriageDecline OperationName = "triage/decline"
	OpTriageMerge   OperationName = "triage/merge"
	OpTriageSnooze  OperationName = "triage/snooze"
	OpTriageRoute   OperationName = "triage/route"
	// OpTriageWithdraw is the requester-authored lifecycle action introduced by
	// the second triage vocabulary revision. Unlike every other triage action,
	// it is authorized only by exact authorship of the targeted intake.
	OpTriageWithdraw OperationName = "triage/withdraw"
	// OpTriageAdmissionSet is the moderation override, and it is deliberately
	// not a synonym for accepting. Baseline admission is derived from signed
	// policy so two honest evaluators agree on it, but a triager still needs to
	// release a false-positive quarantine without creating a task, and to
	// quarantine an allowlisted submission that turned out to be abuse. Folding
	// either into `triage/accept` would make the audit trail say a team took on
	// work when all it did was moderate a queue.
	//
	// It is frozen now rather than added later because the operation vocabulary
	// is closed: a reader of this revision refuses names it does not know, so a
	// later addition is a forward-incompatible change for every deployed
	// reader, not an additive one.
	OpTriageAdmissionSet OperationName = "triage/admission-set"
	// OpRetentionCompact records one completed compaction. It is the only
	// operation in this system whose subject is the corpus itself rather than
	// anything projected out of it, and the only signed authority under which
	// retained history may be removed.
	//
	// The record is published AFTER a compaction has proved the projection
	// unchanged without the events it names, never as an instruction to go and
	// delete them. That ordering is what keeps a forged or replayed record from
	// being a deletion primitive: a reader that folds one still re-proves the
	// byte-identity criterion before it removes a single event.
	OpRetentionCompact OperationName = "retention/compact"
	// OpRetentionBlobSweep records one completed blob retention sweep under the
	// same retention policy that authorizes compaction. It names which ciphertext
	// blobs were deleted, why (orphaned/expired/purged), and when. A blob-sweep
	// record is signed, published, and then honoured at --apply time after a
	// grace period, imitating compaction's plan/sign/apply cadence but without
	// the shadow-fold proof that is vacuous for blobs.
	OpRetentionBlobSweep OperationName = "retention/blob-sweep"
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
	OpSessionStart: DomainTask, OpSessionUpdate: DomainTask, OpSessionEnd: DomainTask,
	OpQualityRequire: DomainTask, OpQualityRespond: DomainTask,
	OpDeleteSoft: DomainTask, OpDeleteRestore: DomainTask, OpDeletePurgeMarker: DomainTask,
	OpCommentAppend: DomainComment,
	OpMemoryAppend:  DomainMemory,
	OpGateRespond:   DomainGate,
	OpSecurityGrant: DomainSecurity, OpSecurityRevoke: DomainSecurity,
	OpSecurityDelegate: DomainSecurity, OpSecurityKeyRotate: DomainSecurity,
	OpSecurityKeyDistribute: DomainSecurity,
	OpProjectHealthAppend:   DomainProjectHealth,
	OpNotificationDeliver:   DomainNotification,
	OpConversationLink:      DomainConversation,
	OpConversationUnlink:    DomainConversation,
	OpTriageAccept:          DomainTriage,
	OpTriageDecline:         DomainTriage,
	OpTriageMerge:           DomainTriage,
	OpTriageSnooze:          DomainTriage,
	OpTriageRoute:           DomainTriage,
	OpTriageWithdraw:        DomainTriage,
	OpTriageAdmissionSet:    DomainTriage,
	OpRetentionCompact:      DomainRetention,
	OpRetentionBlobSweep:    DomainRetention,
}

// TaskDomainOperations lists every operation in the task domain, sorted, so a
// consumer of the vocabulary can be checked against it rather than against a
// hand-maintained copy of it.
func TaskDomainOperations() []OperationName {
	return DomainOperations(DomainTask)
}

// DomainOperations lists every operation in a domain, sorted, so a consumer of
// the vocabulary can be checked against it rather than against a
// hand-maintained copy of it.
func DomainOperations(domain OperationDomain) []OperationName {
	out := make([]OperationName, 0, len(operationDomains))
	for name, candidate := range operationDomains {
		if candidate == domain {
			out = append(out, name)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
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
	EntityPolicy  EntityType = "policy"
	EntityProject EntityType = "project"
	// EntityCustomer is a repository-scoped customer directory record. Customer
	// metadata and its request links share one signed revision lineage so there
	// is exactly one writable copy of each relationship.
	EntityCustomer            EntityType = "customer"
	EntityConversationOrigins EntityType = "conversation-origins"
	// EntitySLAPolicy is the repository-wide, owner-or-admin-signed customer
	// SLA target table keyed by customer tier. Like conversation-origins it is
	// one replaceable "current" lineage per repository.
	EntitySLAPolicy EntityType = "sla-policy"
	// Identity entities are identification metadata only. They never confer a
	// role, permission, or other authorization capability.
	EntityIdentityAuthority EntityType = "identity-authority"
	EntityIdentityBinding   EntityType = "identity-binding"
	// EntityRoutingRules is the repository-wide ordered routing table mapping
	// (customer, tier, intake source) to a triage queue and its owning team or
	// triager principal. One replaceable "current" lineage per repository.
	EntityRoutingRules EntityType = "routing-rules"
	// EntityAbuseBudget is the repository-wide, owner-signed ceiling table for
	// high-cost operations. One replaceable "current" lineage per repository,
	// exactly as sla-policy and routing-rules are.
	//
	// It is signed state rather than local configuration because it is a
	// per-repository authority limit that every coordinator must honour equally,
	// and because raising a ceiling above the built-in default GRANTS capacity --
	// and a grant is precisely what signed state exists to make verifiable. The
	// per-installation API rate limit in internal/api/graphql is deliberately the
	// other case and stays operator configuration; see its DECISION comment.
	EntityAbuseBudget EntityType = "abuse-budget"
	// EntityRetentionPolicy is the repository-wide, owner-signed retention
	// window table that authorizes index compaction. One replaceable "current"
	// lineage per repository, exactly as abuse-budget is.
	//
	// It is owner-signed and cannot be granted, because it is the only
	// authority under which retained signed history may be deleted, and
	// deletion is the one operation in this system that no later correction can
	// undo. An absent policy keeps everything forever.
	EntityRetentionPolicy EntityType = "retention-policy"
	EntityInitiative      EntityType = "initiative"
	EntityCycle           EntityType = "cycle"
	EntitySavedView       EntityType = "saved-view"
	// EntityDashboard is a named, ordered widget composition following the
	// saved-view scope/lineage model: per-dashboard replaceable lineage under a
	// namespaced `d` value, never a repository singleton. It stores questions;
	// answers derive at render.
	EntityDashboard EntityType = "dashboard"
	// EntityViewUserIntent is one principal's own state about one saved view:
	// whether they favorited it and whether they subscribed to it. It is a
	// separate owner-authored entity rather than a field of the view because a
	// shared view has one signed revision and many readers: putting a favorite
	// in it would make marking your own favorite a rewrite of everybody else's
	// view.
	EntityViewUserIntent EntityType = "view-user-intent"
	// EntityAppRegistration is one third-party application's signed
	// registration: bounded public metadata (name, allowlisted homepage,
	// https-only redirect patterns, contact key) plus the closed scope profiles
	// it may ever ask for. It carries no client secret -- secrets stay local
	// per the identity-authority precedent -- and it confers nothing by itself:
	// authority arrives only when a principal signs an installation grant that
	// references one of these profiles.
	EntityAppRegistration   EntityType = "app-registration"
	EntityOrganization      EntityType = "organization"
	EntityTeam              EntityType = "team"
	EntityRoleGrantSnapshot EntityType = "role-grant-snapshot"
	EntityTemplate          EntityType = "template"
	// EntityIntake is one intake request: the submission surface, and the only
	// entity family a non-writer may author. That is its purpose -- an outside
	// contributor with no grant and no relationship to the coordination service
	// has to be able to state a request in signed form -- and it is bounded by
	// the repository policy's intake settings rather than by the writer list.
	EntityIntake EntityType = "intake"
	// EntityIntakeConfiguration is the owner-signed intake configuration:
	// service-level windows and the default a submission is measured against.
	//
	// It lives in its own replaceable entity rather than in the repository
	// policy for the same reason workflow configuration does: shortening a
	// response window is routine operational configuration, and folding it into
	// the owner-signed authorization anchor would make every such edit a policy
	// revision that every authorization decision then has to be re-pinned
	// against.
	EntityIntakeConfiguration     EntityType = "intake-configuration"
	EntityFormula                 EntityType = "formula"
	EntityMoleculeRun             EntityType = "molecule-run"
	EntityMemorySnapshot          EntityType = "memory-snapshot"
	EntityWorkflowConfiguration   EntityType = "workflow-configuration"
	EntityNotificationPreferences EntityType = "notification-preferences"
	EntityInboxState              EntityType = "inbox-state"
)

var entityNamespaces = map[EntityType]string{
	EntityPolicy: "policy", EntityProject: "project", EntityCustomer: "customer", EntityConversationOrigins: "conversation-origins", EntitySLAPolicy: "sla-policy", EntityRoutingRules: "routing-rules", EntityAbuseBudget: "abuse-budget", EntityRetentionPolicy: "policy", EntityInitiative: "initiative",
	EntityIdentityAuthority: "identity-authority", EntityIdentityBinding: "identity-binding",
	EntityCycle: "cycle", EntitySavedView: "view", EntityViewUserIntent: "view-intent",
	EntityDashboard: "dashboard", EntityAppRegistration: "app",
	EntityOrganization: "org",
	EntityTeam:         "team", EntityRoleGrantSnapshot: "grant", EntityTemplate: "template",
	EntityIntake: "intake", EntityIntakeConfiguration: "intake-config",
	EntityFormula: "formula", EntityMoleculeRun: "molecule",
	EntityMemorySnapshot: "memory", EntityNotificationPreferences: "notification-prefs",
	EntityInboxState: "inbox", EntityWorkflowConfiguration: "workflow",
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
