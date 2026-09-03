package nostr

import (
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type notificationFixture struct {
	owner       string
	recipient   string
	repository  string
	policy      string
	policyEvent string
	sourceEvent string
	team        string
	at          time.Time
}

func newNotificationFixture(t *testing.T) notificationFixture {
	t.Helper()
	f := notificationFixture{
		owner:       strings.Repeat("a", 64),
		recipient:   strings.Repeat("b", 64),
		policyEvent: strings.Repeat("c", 64),
		sourceEvent: strings.Repeat("d", 64),
		at:          time.Unix(1_772_957_460, 0),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f notificationFixture) delivery(t *testing.T) protocol.NotificationDeliveryV1 {
	t.Helper()
	pins := protocol.NotificationRulePinsV1{
		EvaluatorRevision: protocol.NotificationEvaluatorRevisionV1,
		Rule:              protocol.NotificationRuleTaskAssigned,
		SubjectType:       protocol.NotificationSubjectTask,
		Subject:           "task-1",
		Team:              f.team,
		ActorRoot:         f.owner,
		PolicyEventID:     f.policyEvent,
		PreferenceDigest:  strings.Repeat("2", 64),
	}
	revision, err := protocol.NotificationRuleRevisionV1(pins)
	if err != nil {
		t.Fatal(err)
	}
	key, err := protocol.NotificationIdempotencyKeyV1(f.recipient, f.sourceEvent, revision, protocol.NotificationChannelInbox)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.NotificationDeliveryV1{
		Schema:          protocol.SchemaNotificationDeliveryV1,
		Repository:      f.repository,
		Recipient:       f.recipient,
		WorkerIdentity:  "fleet-notify-1",
		SourceType:      protocol.NotificationSourceTask,
		SourceEventID:   f.sourceEvent,
		SourceCreatedAt: 1_772_957_400,
		Rule:            protocol.NotificationRuleTaskAssigned,
		RuleRevision:    revision,
		Channel:         protocol.NotificationChannelInbox,
		SubjectType:     protocol.NotificationSubjectTask,
		Subject:         "task-1",
		Team:            f.team,
		IdempotencyKey:  key,
		DerivationEvidence: protocol.NotificationDerivationEvidenceV1{
			Schema:     protocol.SchemaNotificationDerivationV1,
			Repository: f.repository,
			Source: protocol.NotificationSourcePinV1{
				Type: protocol.NotificationSourceTask, EventID: f.sourceEvent, CreatedAt: 1_772_957_400,
			},
			Pins:               pins,
			VisibilityRevision: strings.Repeat("1", 64),
			EvaluatedAt:        1_772_957_430,
			Complete:           true,
		},
	}
}

// The delivery rumor addresses exactly one recipient, and the tag is derived
// from the payload rather than accepted from the caller. A delivery addressed
// to somebody other than the recipient it names would be a leak that still
// validated.
func TestNotificationDeliveryEventAddressesExactlyItsRecipient(t *testing.T) {
	f := newNotificationFixture(t)
	event, err := BuildNotificationDeliveryEvent(f.delivery(t), f.policy, "", f.at)
	if err != nil {
		t.Fatal(err)
	}
	if int(event.Kind) != protocol.KindOperation {
		t.Fatalf("kind = %d", event.Kind)
	}

	var recipients, addresses []string
	for _, tag := range event.Tags {
		switch tag[0] {
		case protocol.TagPubKey:
			recipients = append(recipients, tag[1])
		case protocol.TagAddress:
			addresses = append(addresses, tag[1])
		}
	}
	if len(recipients) != 1 || recipients[0] != f.recipient {
		t.Fatalf("recipient tags = %v", recipients)
	}
	// The subject never reaches a tag. A relay that stores the wrap forever
	// should learn nothing about who is being told what.
	for _, address := range addresses {
		if address != f.repository && address != f.policy {
			t.Fatalf("delivery event exposes %q as a public address tag", address)
		}
	}

	if _, err := protocol.ValidateOperationEvent(event); err != nil {
		t.Fatalf("a built delivery event does not validate: %v", err)
	}

	// A second recipient tag, or one naming somebody else, is refused.
	tampered := *event
	tampered.Tags = append(gonostr.Tags{}, event.Tags...)
	tampered.Tags = append(tampered.Tags, gonostr.Tag{protocol.TagPubKey, f.owner})
	if _, err := protocol.ValidateOperationEvent(&tampered); err == nil {
		t.Fatal("a delivery addressed to two recipients was accepted")
	}
}

// A delivery cannot claim to derive from a source that had not happened when it
// was signed.
func TestNotificationDeliveryEventRefusesImpossibleInstants(t *testing.T) {
	f := newNotificationFixture(t)
	if _, err := BuildNotificationDeliveryEvent(f.delivery(t), f.policy, "", time.Unix(1_772_957_000, 0)); err == nil {
		t.Fatal("a delivery signed before its own source event was built")
	}
}

// Preferences and inbox state are ordinary owner-signed kind-30910 entities:
// the same publication path everything else uses, with no service-owned state
// anywhere in it.
func TestNotificationEntityEventsAreOwnerSignedCollaborationEntities(t *testing.T) {
	f := newNotificationFixture(t)
	preferences, err := protocol.DefaultNotificationPreferencesV1(f.repository, f.recipient, f.policy, f.policyEvent)
	if err != nil {
		t.Fatal(err)
	}
	preferencesEvent, err := BuildNotificationPreferencesEntityEvent(preferences, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := protocol.ValidateCollaborationEntityEvent(preferencesEvent); err != nil {
		t.Fatalf("a built preferences event does not validate: %v", err)
	}

	bucket, err := protocol.InboxItemBucket(strings.Repeat("7", 64))
	if err != nil {
		t.Fatal(err)
	}
	readAt := f.at.Unix()
	inbox := protocol.InboxStateV1{
		Schema: protocol.SchemaInboxStateV1, Repository: f.repository, Owner: f.recipient,
		Bucket: bucket, Action: protocol.InboxActionRead,
		Policy: f.policy, PolicyEventID: f.policyEvent, ReadAt: &readAt,
	}
	inboxEvent, err := BuildInboxStateEntityEvent(inbox, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := protocol.ValidateCollaborationEntityEvent(inboxEvent); err != nil {
		t.Fatalf("a built inbox event does not validate: %v", err)
	}

	// The read mark is measured against the signature that carried it, so
	// building one at another instant is refused rather than silently accepted.
	if _, err := BuildInboxStateEntityEvent(inbox, f.at.Add(time.Minute)); err == nil {
		t.Fatal("a read mark disagreeing with its own signed instant was built")
	}
}
