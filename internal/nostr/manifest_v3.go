package nostr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// BuildManifestOperationEvent constructs an unsigned, structurally valid kind-1900
// event. Signing is deliberately owned by the caller so causal operation chains
// can use each preceding signed event ID as a parent.
func BuildManifestOperationEvent(operation protocol.Operation, at time.Time) (*gonostr.Event, error) {
	return buildManifestOperationEventAs(operation, "", at)
}

// buildManifestOperationEventAs declares the outer author before structural
// validation for the few operation families whose wire validity is itself
// author-bound. Signing still belongs to the caller and must use the same key.
func buildManifestOperationEventAs(operation protocol.Operation, author string, at time.Time) (*gonostr.Event, error) {
	operation.Parents = sortedStrings(operation.Parents)
	operation.ObservedAdds = sortedStrings(operation.ObservedAdds)
	operation.Targets = sortedStrings(operation.Targets)
	if operation.Op == protocol.OpMemoryAppend {
		_, canonical, err := protocol.CanonicalMemoryAppendPayload(&operation, "")
		if err != nil {
			return nil, fmt.Errorf("canonicalize memory operation value: %w", err)
		}
		operation.Value = canonical
	}
	if len(operation.Value) != 0 {
		canonical, err := canonicalManifestJSON(operation.Value)
		if err != nil {
			return nil, fmt.Errorf("canonicalize operation value: %w", err)
		}
		operation.Value = canonical
	}
	if operation.Edge != nil && len(operation.Edge.Metadata) != 0 {
		canonical, err := canonicalManifestJSON(operation.Edge.Metadata)
		if err != nil {
			return nil, fmt.Errorf("canonicalize dependency metadata: %w", err)
		}
		operation.Edge.Metadata = canonical
	}
	content, err := json.Marshal(operation)
	if err != nil {
		return nil, fmt.Errorf("encode manifest operation: %w", err)
	}
	tags := gonostr.Tags{
		{protocol.TagSchema, operation.Schema},
		{protocol.TagTopic, operation.Domain.Topic()},
		{protocol.TagOp, string(operation.Op)},
		{protocol.TagAddress, operation.Repository},
		{protocol.TagAddress, operation.Policy},
	}
	for _, target := range operation.Targets {
		tags = append(tags, gonostr.Tag{protocol.TagAddress, target})
	}
	if operation.Workflow != "" {
		tags = append(tags, gonostr.Tag{protocol.TagAddress, operation.Workflow})
	}
	if operation.Domain == protocol.DomainNotification {
		// The recipient tag is derived from the payload rather than accepted
		// from the caller: a delivery addressed to somebody other than the
		// recipient it names would be a leak that still validated.
		delivery, err := protocol.DecodeNotificationDelivery(operation, at.UTC().Unix())
		if err != nil {
			return nil, fmt.Errorf("build notification delivery tags: %w", err)
		}
		tags = append(tags, gonostr.Tag{protocol.TagPubKey, delivery.Recipient})
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindOperation),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags:      tags,
		Content:   string(content),
	}
	if author != "" {
		pubkey, err := gonostr.PubKeyFromHex(author)
		if err != nil {
			return nil, fmt.Errorf("operation author: %w", err)
		}
		event.PubKey = pubkey
	}
	if _, err := protocol.ValidateOperationEvent(event); err != nil {
		return nil, fmt.Errorf("validate manifest operation event: %w", err)
	}
	return event, nil
}

// BuildManifestCollaborationEntityEvent constructs an unsigned, structurally
// valid kind-30910 event. Entity-specific typed data is validated by protocol.
func BuildManifestCollaborationEntityEvent(entity protocol.CollaborationEntity, at time.Time) (*gonostr.Event, error) {
	return BuildManifestCollaborationEntityEventAs(entity, "", at)
}

// BuildManifestCollaborationEntityEventAs constructs an unsigned kind-30910
// event whose author is already declared.
//
// Some entity families carry a rule only the signature can settle -- an intake
// request's self-asserted requester must be its submitter, and an intake
// configuration must come from the repository owner. Those rules are enforced
// where the public key is, which means an unsigned event has to already know
// which key will sign it or the builder would be validating against nobody.
// Declaring the author here rather than after signing is what lets the caller
// find out that a request is wrongly attributed before it spends a signature --
// or, in the proof-of-work case, before it spends the work.
func BuildManifestCollaborationEntityEventAs(entity protocol.CollaborationEntity, author string, at time.Time) (*gonostr.Event, error) {
	if len(entity.Data) != 0 {
		canonical, err := canonicalManifestJSON(entity.Data)
		if err != nil {
			return nil, fmt.Errorf("canonicalize collaboration entity data: %w", err)
		}
		entity.Data = canonical
	}
	content, err := json.Marshal(entity)
	if err != nil {
		return nil, fmt.Errorf("encode manifest collaboration entity: %w", err)
	}
	d, err := protocol.EntityDValue(entity.Type, entity.Scope, entity.ID)
	if err != nil {
		return nil, fmt.Errorf("build collaboration entity coordinate: %w", err)
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindCollaborationEntity),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags: gonostr.Tags{
			{protocol.TagSchema, entity.Schema},
			{protocol.TagD, d},
			{protocol.TagTopic, entity.Type.Topic()},
			{protocol.TagAddress, entity.Scope},
		},
		Content: string(content),
	}
	if author != "" {
		key, err := gonostr.PubKeyFromHex(author)
		if err != nil {
			return nil, fmt.Errorf("collaboration entity author: %w", err)
		}
		event.PubKey = key
	}
	if _, err := protocol.ValidateCollaborationEntityEvent(event); err != nil {
		return nil, fmt.Errorf("validate manifest collaboration entity event: %w", err)
	}
	return event, nil
}

// BuildFormulaEntityEvent constructs an unsigned typed kind-30910 formula entity.
func BuildFormulaEntityEvent(formula protocol.FormulaV1, repository string, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildFormulaEntity(formula, repository)
	if err != nil {
		return nil, fmt.Errorf("build formula entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildMoleculeRunEntityEvent constructs an unsigned typed kind-30910 run entity.
func BuildMoleculeRunEntityEvent(run protocol.MoleculeRunV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildMoleculeRunEntity(run)
	if err != nil {
		return nil, fmt.Errorf("build molecule run entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildWorkflowConfigurationEntityEvent constructs an unsigned typed kind-30910
// workflow-configuration entity. The caller signs it, so a configuration is
// always the statement of an identified author rather than of the service.
func BuildWorkflowConfigurationEntityEvent(configuration protocol.WorkflowConfigurationV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildWorkflowConfigurationEntity(configuration)
	if err != nil {
		return nil, fmt.Errorf("build workflow configuration entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildTemplateEntityEvent constructs an unsigned typed kind-30910 template
// entity. The caller signs it, so what a task starts as -- and what an outsider
// is allowed to say on a form -- is always the statement of an identified
// author rather than of the service.
func BuildTemplateEntityEvent(payload protocol.TemplateV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildTemplateEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build template entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildProjectEntityEvent constructs an unsigned typed kind-30910
// project-family entity. The caller signs it, so a project is always the
// statement of an identified author rather than of the service.
func BuildProjectEntityEvent(payload protocol.ProjectV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildProjectEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build project entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildCustomerEntityEvent constructs an unsigned typed kind-30910 customer
// entity. The caller signs every directory and link revision.
func BuildCustomerEntityEvent(payload protocol.CustomerV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildCustomerEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build customer entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildConversationOriginsEntityEvent constructs the unsigned repository-owner
// signed origin allowlist under the existing kind 30910.
func BuildConversationOriginsEntityEvent(payload protocol.ConversationOriginsV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildConversationOriginsEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build conversation origins entity: %w", err)
	}
	// The author is not a parameter, because it is not a choice: the origin
	// allowlist is repository egress policy, so the only key that could validly
	// sign it is the owner the repository coordinate already names.
	owner, err := protocol.RepositoryCoordinateOwner(payload.Repository)
	if err != nil {
		return nil, fmt.Errorf("build conversation origins entity: %w", err)
	}
	return BuildManifestCollaborationEntityEventAs(entity, owner, at)
}

// BuildSLAPolicyEntityEvent constructs the unsigned per-tier SLA target table
// under the existing kind 30910. The caller signs it: the owner directly, or a
// granted admin whose authority the coordinator and indexer resolve — which is
// why, unlike conversation origins, no author is pre-declared here.
func BuildSLAPolicyEntityEvent(payload protocol.SLAPolicyV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildSLAPolicyEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build sla policy entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildAbuseBudgetEntityEvent constructs the owner-signed ceiling table event.
func BuildAbuseBudgetEntityEvent(payload protocol.AbuseBudgetV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildAbuseBudgetEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build abuse budget entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildRetentionPolicyEntityEvent constructs the owner-authored retention
// window table under the existing kind 30910.
func BuildRetentionPolicyEntityEvent(payload protocol.RetentionPolicyV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildRetentionPolicyEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build retention policy entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildIdentityAuthorityEntityEvent constructs owner-authored repository
// identity authority state under the existing kind 30910.
func BuildIdentityAuthorityEntityEvent(payload protocol.IdentityAuthorityV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildIdentityAuthorityEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build identity authority entity: %w", err)
	}
	owner, err := protocol.RepositoryCoordinateOwner(payload.Repository)
	if err != nil {
		return nil, err
	}
	return BuildManifestCollaborationEntityEventAs(entity, owner, at)
}

// BuildIdentityBindingEntityEvent constructs an authority-authored binding.
// The entity contains only a salted subject hash, never the raw subject.
func BuildIdentityBindingEntityEvent(payload protocol.IdentityBindingV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildIdentityBindingEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build identity binding entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildRoutingRulesEntityEvent constructs the unsigned ordered routing table
// under the existing kind 30910. Owner or granted admin signs it, so like the
// sla policy no author is pre-declared.
func BuildRoutingRulesEntityEvent(payload protocol.RoutingRulesV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildRoutingRulesEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build routing rules entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildCycleEntityEvent constructs an unsigned typed kind-30910 cycle entity.
// The caller signs it, so a cycle's schedule, targets, and close facts are
// always the statement of an identified author rather than of the service.
func BuildCycleEntityEvent(payload protocol.CycleV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildCycleEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build cycle entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildSavedViewEntityEvent constructs an unsigned typed kind-30910 saved-view
// entity. The caller signs it, so the question a team looks at is always the
// statement of an identified author rather than of the service -- which is also
// what lets a relay-direct client verify it without asking anyone.
func BuildSavedViewEntityEvent(payload protocol.SavedViewV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildSavedViewEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build saved view entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildDashboardEntityEvent constructs an unsigned typed kind-30910 dashboard
// entity. The caller signs it, so a dashboard's questions are always the
// statement of an identified author rather than of the service.
func BuildDashboardEntityEvent(payload protocol.DashboardV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildDashboardEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build dashboard entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildAppRegistrationEntityEvent constructs an unsigned typed kind-30910 app
// registration. The caller signs it, so an app's declared identity and scope
// profiles are always the statement of the repository owner rather than of the
// service.
func BuildAppRegistrationEntityEvent(payload protocol.AppRegistrationV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildAppRegistrationEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build app registration entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildAppInstallChallengeEvent constructs an unsigned consent challenge.
//
// It is NOT a kind-30910 entity and never becomes manifest state: it is the
// short-lived artifact an installing principal signs to say yes, once, to one
// exact installation. The coordinator verifies it at submission; the grant that
// results pins its event ID so the moment of consent stays auditable.
func BuildAppInstallChallengeEvent(payload protocol.AppInstallChallengeV1, at time.Time) (*gonostr.Event, error) {
	canonical, err := protocol.CanonicalAppInstallChallengeV1(payload)
	if err != nil {
		return nil, fmt.Errorf("build app install challenge: %w", err)
	}
	content, err := json.Marshal(canonical)
	if err != nil {
		return nil, fmt.Errorf("encode app install challenge: %w", err)
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindAppInstallChallenge),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags: gonostr.Tags{
			{protocol.TagSchema, canonical.Schema},
			{protocol.TagTopic, protocol.EntityAppRegistration.Topic()},
			{protocol.TagAddress, canonical.AppCoordinate},
			{protocol.TagPubKey, canonical.TargetPubKey},
		},
		Content: string(content),
	}
	if _, err := protocol.DecodeAppInstallChallengeEvent(event); err != nil {
		return nil, fmt.Errorf("validate app install challenge event: %w", err)
	}
	return event, nil
}

// BuildViewUserIntentEntityEvent constructs an unsigned typed kind-30910
// per-user view intent. It is signed by its owner, so a favorite is one
// principal's own statement rather than a row somebody wrote for them.
func BuildViewUserIntentEntityEvent(payload protocol.ViewUserIntentV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildViewUserIntentEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build view user intent entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildNotificationPreferencesEntityEvent constructs an unsigned typed
// kind-30910 notification-preferences entity. It is signed by its owner, so
// what somebody wants to hear about is their own statement rather than a row a
// service kept for them -- which is also what lets a relay-direct client read
// its own preferences and derive its own inbox.
func BuildNotificationPreferencesEntityEvent(payload protocol.NotificationPreferencesV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildNotificationPreferencesEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build notification preferences entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildInboxStateEntityEvent constructs an unsigned typed kind-30910
// inbox-state entity. The signed instant is what a read mark, a dismissal, and
// a snooze boundary are all measured against, so the caller's chosen time is
// validated here rather than trusted later.
func BuildInboxStateEntityEvent(payload protocol.InboxStateV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildInboxStateEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build inbox state entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildNotificationDeliveryEvent constructs the unsigned inner kind-1900 rumor
// of one notification delivery.
//
// It is built here and nowhere else so that the `p` tag, the recipient in the
// payload, and the idempotency key can never disagree. The event returned is a
// rumor: the caller signs it and seals it in a NIP-59 gift wrap. Publishing it
// unwrapped would put a recipient, a repository, and a rule on a relay in
// plaintext, which is the one thing this domain exists to avoid.
func BuildNotificationDeliveryEvent(delivery protocol.NotificationDeliveryV1, policy, grantEventID string, at time.Time) (*gonostr.Event, error) {
	operation, err := protocol.BuildNotificationDeliverOperation(delivery, policy, grantEventID)
	if err != nil {
		return nil, fmt.Errorf("build notification delivery operation: %w", err)
	}
	event, err := BuildManifestOperationEvent(operation, at)
	if err != nil {
		return nil, err
	}
	return event, nil
}

// BuildMemorySnapshotEvent constructs an unsigned kind-30910 memory snapshot.
func BuildMemorySnapshotEvent(snapshot protocol.MemorySnapshotV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildMemorySnapshotEntity(snapshot)
	if err != nil {
		return nil, fmt.Errorf("build memory snapshot entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildManifestCheckpointEvent constructs an unsigned, structurally valid
// kind-30911 event from a frozen-materializer snapshot.
func BuildManifestCheckpointEvent(checkpoint protocol.TaskCheckpointV3, at time.Time) (*gonostr.Event, error) {
	content, err := json.Marshal(checkpoint)
	if err != nil {
		return nil, fmt.Errorf("encode manifest checkpoint: %w", err)
	}
	d, err := protocol.TaskCheckpointDValue(checkpoint.Repository, checkpoint.Task.ID)
	if err != nil {
		return nil, fmt.Errorf("build checkpoint coordinate: %w", err)
	}
	tags := gonostr.Tags{
		{protocol.TagSchema, checkpoint.Schema},
		{protocol.TagD, d},
		{protocol.TagTopic, "manifest:task-checkpoint"},
		{protocol.TagAddress, checkpoint.Repository},
		{protocol.TagAddress, checkpoint.Policy},
	}
	for _, indexed := range []struct{ tag, value string }{
		{"status", checkpoint.Task.Status},
		{"status-category", string(checkpoint.Task.StatusCategory)},
		{"team", checkpoint.Task.TeamID},
		{"workflow-state", checkpoint.Task.WorkflowStateID},
		{"assignee", checkpoint.Task.Assignee},
		{"cycle", checkpoint.Task.CycleID},
	} {
		if indexed.value != "" {
			tags = append(tags, gonostr.Tag{indexed.tag, indexed.value})
		}
	}
	for _, projectID := range sortedStrings(checkpoint.Task.ProjectIDs) {
		tags = append(tags, gonostr.Tag{"project", projectID})
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindTaskCheckpoint),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags:      tags,
		Content:   string(content),
	}
	if _, err := protocol.ValidateTaskCheckpointEvent(event); err != nil {
		return nil, fmt.Errorf("validate manifest checkpoint event: %w", err)
	}
	return event, nil
}

func canonicalManifestJSON(raw json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values")
		}
		return nil, err
	}
	return json.Marshal(value)
}

func sortedStrings(input []string) []string {
	if len(input) == 0 {
		return nil
	}
	output := append([]string(nil), input...)
	sort.Strings(output)
	return output
}
