package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
)

func (f savedViewFixture) pins() NotificationRulePinsV1 {
	return NotificationRulePinsV1{
		EvaluatorRevision: NotificationEvaluatorRevisionV1,
		Rule:              NotificationRuleTaskAssigned,
		SubjectType:       NotificationSubjectTask,
		Subject:           "task-1",
		Team:              f.team,
		ActorRoot:         f.owner,
		PolicyEventID:     f.policyEvent,
		PreferenceDigest:  strings.Repeat("2", 64),
	}
}

func (f savedViewFixture) viewPins(t *testing.T) NotificationRulePinsV1 {
	t.Helper()
	pins := f.pins()
	pins.Rule = NotificationRuleViewTaskEntered
	pins.SubjectType = NotificationSubjectViewTask
	pins.ViewCoordinate = f.personal
	pins.ViewEventID = strings.Repeat("3", 64)
	pins.ViewIntentEventID = strings.Repeat("4", 64)
	pins.MembershipDeltaDigest = strings.Repeat("5", 64)
	pins.Transition = NotificationViewEntered
	return pins
}

func (f savedViewFixture) delivery(t *testing.T, pins NotificationRulePinsV1) NotificationDeliveryV1 {
	t.Helper()
	revision, err := NotificationRuleRevisionV1(pins)
	if err != nil {
		t.Fatalf("rule revision: %v", err)
	}
	recipient := strings.Repeat("6", 64)
	key, err := NotificationIdempotencyKeyV1(recipient, strings.Repeat("7", 64), revision, NotificationChannelInbox)
	if err != nil {
		t.Fatalf("idempotency key: %v", err)
	}
	return NotificationDeliveryV1{
		Schema:          SchemaNotificationDeliveryV1,
		Repository:      f.repository,
		Recipient:       recipient,
		WorkerIdentity:  "fleet-notify-1",
		SourceType:      NotificationSourceTask,
		SourceEventID:   strings.Repeat("7", 64),
		SourceCreatedAt: 1772957400,
		Rule:            pins.Rule,
		RuleRevision:    revision,
		Channel:         NotificationChannelInbox,
		SubjectType:     pins.SubjectType,
		Subject:         pins.Subject,
		Team:            pins.Team,
		IdempotencyKey:  key,
		DerivationEvidence: NotificationDerivationEvidenceV1{
			Schema:     SchemaNotificationDerivationV1,
			Repository: f.repository,
			Source: NotificationSourcePinV1{
				Type: NotificationSourceTask, EventID: strings.Repeat("7", 64), CreatedAt: 1772957400,
			},
			Pins:               pins,
			VisibilityRevision: strings.Repeat("1", 64),
			EvaluatedAt:        1772957460,
			Complete:           true,
		},
	}
}

// A delivery is evidence, not a claim. Both of its identities recompute from
// the evidence it carries, so a recipient checks a notification rather than
// trusting whoever sent it.
func TestNotificationDeliveryRecomputesItsOwnIdentity(t *testing.T) {
	f := newSavedViewFixture(t)
	delivery := f.delivery(t, f.pins())
	if err := ValidateNotificationDelivery(delivery); err != nil {
		t.Fatalf("a valid delivery was rejected: %v", err)
	}

	mutations := map[string]func(*NotificationDeliveryV1){
		"asserted rule revision": func(d *NotificationDeliveryV1) {
			d.RuleRevision = strings.Repeat("9", 64)
		},
		"asserted idempotency key": func(d *NotificationDeliveryV1) {
			d.IdempotencyKey = strings.Repeat("9", 64)
		},
		"subject changed without recomputing": func(d *NotificationDeliveryV1) {
			d.Subject = "task-2"
		},
		"recipient changed without recomputing": func(d *NotificationDeliveryV1) {
			d.Recipient = strings.Repeat("8", 64)
		},
		"channel changed without recomputing": func(d *NotificationDeliveryV1) {
			d.Channel = NotificationChannelPush
			d.TargetRef = "ops/primary"
		},
		"evidence names another source": func(d *NotificationDeliveryV1) {
			d.DerivationEvidence.Source.EventID = strings.Repeat("8", 64)
		},
		"evidence names another repository": func(d *NotificationDeliveryV1) {
			d.DerivationEvidence.Repository = f.otherRepo
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			candidate := f.delivery(t, f.pins())
			mutate(&candidate)
			if _, err := CanonicalNotificationDeliveryV1(candidate); err == nil {
				t.Fatal("a delivery whose identity does not recompute was accepted")
			}
		})
	}
}

func TestNotificationDeliveryV1PreservesLegacySourceValidation(t *testing.T) {
	f := newSavedViewFixture(t)
	delivery := f.delivery(t, f.pins())
	// V1 did not bind a rule to a source family. Tightening that validator now
	// would reject previously valid signed deliveries, so the new closed source
	// pairing is enforced only for evaluator V2.
	delivery.SourceType = NotificationSourceComment
	delivery.DerivationEvidence.Source.Type = NotificationSourceComment
	if err := ValidateNotificationDelivery(delivery); err != nil {
		t.Fatalf("an otherwise-valid legacy v1 delivery was retroactively rejected: %v", err)
	}
}

// The idempotency framing is length-prefixed, and the exact bytes are the
// cross-language contract: a port that hashes the components any other way
// produces keys that never coalesce with these.
func TestNotificationIdempotencyFramingIsExactAndUnambiguous(t *testing.T) {
	recipient, source, revision := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	key, err := NotificationIdempotencyKeyV1(recipient, source, revision, NotificationChannelInbox)
	if err != nil {
		t.Fatal(err)
	}
	framed := NotificationIdempotencyFramingV1 + "\n" +
		fmt.Sprintf("recipient=%d:%s\n", len(recipient), recipient) +
		fmt.Sprintf("source_event_id=%d:%s\n", len(source), source) +
		fmt.Sprintf("rule_revision=%d:%s\n", len(revision), revision) +
		fmt.Sprintf("channel=%d:%s\n", len("inbox"), "inbox")
	digest := sha256.Sum256([]byte(framed))
	if key != hex.EncodeToString(digest[:]) {
		t.Fatalf("idempotency key %s does not match the documented framing", key)
	}

	// Every component discriminates.
	seen := map[string]string{key: "base"}
	for name, mutated := range map[string]struct {
		recipient, source, revision string
		channel                     NotificationChannelV1
	}{
		"recipient": {strings.Repeat("d", 64), source, revision, NotificationChannelInbox},
		"source":    {recipient, strings.Repeat("d", 64), revision, NotificationChannelInbox},
		"revision":  {recipient, source, strings.Repeat("d", 64), NotificationChannelInbox},
		"channel":   {recipient, source, revision, NotificationChannelEmail},
	} {
		other, err := NotificationIdempotencyKeyV1(mutated.recipient, mutated.source, mutated.revision, mutated.channel)
		if err != nil {
			t.Fatal(err)
		}
		if previous, collision := seen[other]; collision {
			t.Fatalf("changing the %s produced the same key as %s", name, previous)
		}
		seen[other] = name
	}

	for name, invalid := range map[string][4]string{
		"short recipient":   {"abc", source, revision, "inbox"},
		"uppercase source":  {recipient, strings.ToUpper(source), revision, "inbox"},
		"unknown channel":   {recipient, source, revision, "carrier-pigeon"},
		"empty rule digest": {recipient, source, "", "inbox"},
	} {
		if _, err := NotificationIdempotencyKeyV1(invalid[0], invalid[1], invalid[2], NotificationChannelV1(invalid[3])); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}

// The rule revision commits to every fact that distinguishes one notification
// from another. Without it, one source event that moved two tasks across one
// view boundary would produce one key for two notifications, and a recipient
// would silently be told about only one of them.
func TestRuleRevisionCommitsToEveryDiscriminator(t *testing.T) {
	f := newSavedViewFixture(t)
	base := f.viewPins(t)
	baseRevision, err := NotificationRuleRevisionV1(base)
	if err != nil {
		t.Fatal(err)
	}

	mutations := map[string]func(*NotificationRulePinsV1){
		"subject": func(p *NotificationRulePinsV1) { p.Subject = "task-2" },
		"transition": func(p *NotificationRulePinsV1) {
			p.Rule = NotificationRuleViewTaskLeft
			p.Transition = NotificationViewLeft
		},
		"view revision":      func(p *NotificationRulePinsV1) { p.ViewEventID = strings.Repeat("8", 64) },
		"membership delta":   func(p *NotificationRulePinsV1) { p.MembershipDeltaDigest = strings.Repeat("8", 64) },
		"intent revision":    func(p *NotificationRulePinsV1) { p.ViewIntentEventID = strings.Repeat("8", 64) },
		"preference digest":  func(p *NotificationRulePinsV1) { p.PreferenceDigest = strings.Repeat("8", 64) },
		"preference event":   func(p *NotificationRulePinsV1) { p.PreferenceEventID = strings.Repeat("8", 64) },
		"policy revision":    func(p *NotificationRulePinsV1) { p.PolicyEventID = strings.Repeat("8", 64) },
		"route target":       func(p *NotificationRulePinsV1) { p.TargetRef = "ops/primary" },
		"actor":              func(p *NotificationRulePinsV1) { p.ActorRoot = strings.Repeat("8", 64) },
		"evaluator revision": func(p *NotificationRulePinsV1) { p.EvaluatorRevision = "manifest.notification-rules.v2" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			pins := base
			mutate(&pins)
			revision, err := NotificationRuleRevisionV1(pins)
			if name == "evaluator revision" {
				// V2 is known, but it cannot reissue a V1 view rule under a
				// different evaluator identity.
				if err == nil {
					t.Fatal("an unknown evaluator revision was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if revision == baseRevision {
				t.Fatalf("changing the %s did not change the rule revision", name)
			}
		})
	}
}

// A rule is always about one kind of subject, and view rules always pin view
// evidence. A rule that could be about anything would make a mute meaningless.
func TestRuleAndSubjectPairingIsTotalAndEnforced(t *testing.T) {
	f := newSavedViewFixture(t)
	for _, rule := range NotificationRules() {
		if _, ok := NotificationRuleSubjectType(rule); !ok {
			t.Fatalf("rule %q has no subject type", rule)
		}
		if len(NotificationRuleSourceTypes(rule)) == 0 {
			t.Fatalf("rule %q has no source family", rule)
		}
	}

	mismatched := f.pins()
	mismatched.Rule = NotificationRuleProjectHealthUpdate
	if _, err := CanonicalNotificationRulePinsV1(mismatched); err == nil {
		t.Fatal("a project-health rule about a task subject was accepted")
	}

	strayView := f.pins()
	strayView.ViewEventID = strings.Repeat("3", 64)
	if _, err := CanonicalNotificationRulePinsV1(strayView); err == nil {
		t.Fatal("a non-view rule pinning view evidence was accepted")
	}

	missingView := f.viewPins(t)
	missingView.MembershipDeltaDigest = ""
	if _, err := CanonicalNotificationRulePinsV1(missingView); err == nil {
		t.Fatal("a view rule with no membership evidence was accepted")
	}
}

// Every vocabulary is closed and enumerable, so consumers and documentation are
// checked against the contract rather than a hand-kept copy of it.
func TestNotificationVocabulariesAreClosedAndSorted(t *testing.T) {
	rules := make([]string, 0)
	for _, rule := range NotificationRules() {
		if !rule.Valid() {
			t.Fatalf("enumerated rule %q is not valid", rule)
		}
		rules = append(rules, string(rule))
	}
	if len(rules) != 6 || !sort.StringsAreSorted(rules) {
		t.Fatalf("rules = %v", rules)
	}
	if NotificationRuleV1("mention").Valid() {
		t.Fatal("a mention rule exists without a frozen mention grammar")
	}

	channels := make([]string, 0)
	for _, channel := range NotificationChannels() {
		channels = append(channels, string(channel))
	}
	if !sort.StringsAreSorted(channels) || len(channels) != 5 {
		t.Fatalf("channels = %v", channels)
	}
	if NotificationChannelInbox.RequiresTargetRef() {
		t.Fatal("the inbox channel addresses the recipient and needs no target")
	}
	for _, channel := range []NotificationChannelV1{NotificationChannelPush, NotificationChannelEmail, NotificationChannelSlack, NotificationChannelWebhook} {
		if !channel.RequiresTargetRef() {
			t.Fatalf("channel %q addresses an adapter and must name a target", channel)
		}
	}

	for _, unknown := range []string{"", "sms", "SMS"} {
		if NotificationChannelV1(unknown).Valid() || NotificationSourceTypeV1(unknown).Valid() ||
			NotificationSubjectTypeV1(unknown).Valid() {
			t.Fatalf("unknown vocabulary value %q was accepted", unknown)
		}
	}
}

func TestNotificationTimerSourceUsesRealEventProvenanceAndVersionedRules(t *testing.T) {
	owner := strings.Repeat("a", 64)
	submitter := strings.Repeat("b", 64)
	repository := "30617:" + owner + ":manifest"
	intake, err := IntakeRequestCoordinate(submitter, repository, strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	eventID := strings.Repeat("c", 64)
	source, err := CanonicalNotificationTimerSourceV1(NotificationTimerSourceV1{
		Schema: SchemaNotificationTimerSourceV1, Repository: repository, Intake: intake,
		IntakeEventID: eventID, IntakeCreatedAt: 100,
		ConfigurationEventID: strings.Repeat("d", 64), PolicyID: "standard",
		Deadline: NotificationTimerResponse, DeadlineAt: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	if source.TimerID == eventID || source.IntakeEventID != eventID {
		t.Fatalf("timer identity forged event provenance: %+v", source)
	}
	if err := ValidateNotificationTimerSourceV1(source); err != nil {
		t.Fatal(err)
	}
	mutated := source
	mutated.Deadline = NotificationTimerResolution
	if _, err := CanonicalNotificationTimerSourceV1(mutated); err == nil {
		t.Fatal("a timer kept an identity after its deadline kind changed")
	}

	v1 := NotificationRulesForEvaluator(NotificationEvaluatorRevisionV1)
	v2 := NotificationRulesForEvaluator(NotificationEvaluatorRevisionV2)
	if len(v1) != 6 || len(v2) != 2 {
		t.Fatalf("evaluator partitions v1=%v v2=%v", v1, v2)
	}
	for _, rule := range v2 {
		if subject, ok := NotificationRuleSubjectType(rule); !ok || subject != NotificationSubjectIntake {
			t.Fatalf("timer rule %q subject=%q ok=%t", rule, subject, ok)
		}
		sources := NotificationRuleSourceTypes(rule)
		if len(sources) != 1 || sources[0] != NotificationSourceIntakeSLATimer {
			t.Fatalf("timer rule %q sources=%v", rule, sources)
		}
	}
}

// Malformed deliveries are refused rather than repaired.
func TestNotificationDeliveryRejectsMalformedPayloads(t *testing.T) {
	f := newSavedViewFixture(t)
	cases := map[string]func(*NotificationDeliveryV1){
		"unknown schema":         func(d *NotificationDeliveryV1) { d.Schema = "manifest.notification-delivery.v2" },
		"unknown rule":           func(d *NotificationDeliveryV1) { d.Rule = "task-mentioned" },
		"unknown channel":        func(d *NotificationDeliveryV1) { d.Channel = "sms" },
		"unknown source type":    func(d *NotificationDeliveryV1) { d.SourceType = "workflow-operation" },
		"inbox with a target":    func(d *NotificationDeliveryV1) { d.TargetRef = "ops/primary" },
		"webhook with no target": func(d *NotificationDeliveryV1) { d.Channel = NotificationChannelWebhook },
		"target is a url": func(d *NotificationDeliveryV1) {
			d.Channel = NotificationChannelWebhook
			d.TargetRef = "https://hooks.example.com/t/secret"
		},
		"worker identity is empty":    func(d *NotificationDeliveryV1) { d.WorkerIdentity = "" },
		"worker identity is a phrase": func(d *NotificationDeliveryV1) { d.WorkerIdentity = "Fleet Notify 1" },
		"recipient is not a key":      func(d *NotificationDeliveryV1) { d.Recipient = "bob" },
		"source predates nothing":     func(d *NotificationDeliveryV1) { d.SourceCreatedAt = 0 },
		"team in another repository":  func(d *NotificationDeliveryV1) { d.Team = f.foreignTeam },
		"evidence is incomplete": func(d *NotificationDeliveryV1) {
			d.DerivationEvidence.Complete = false
		},
		"evidence carries doubts": func(d *NotificationDeliveryV1) {
			d.DerivationEvidence.Reasons = []string{"facts-incomplete"}
		},
		"evidence predates its source": func(d *NotificationDeliveryV1) {
			d.DerivationEvidence.EvaluatedAt = d.SourceCreatedAt - 1
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			candidate := f.delivery(t, f.pins())
			mutate(&candidate)
			if _, err := CanonicalNotificationDeliveryV1(candidate); err == nil {
				t.Fatal("a malformed delivery was accepted")
			}
		})
	}
}

// A project subject and a view coordinate must belong to the delivery's own
// repository. A cross-repository subject would be a notification about
// something the recipient's repository cannot even name.
func TestNotificationDeliveryRefusesCrossRepositorySubjects(t *testing.T) {
	f := newSavedViewFixture(t)
	foreignProject, err := ProjectCoordinate(EntityProject, f.owner, f.otherRepo, "apollo")
	if err != nil {
		t.Fatal(err)
	}
	pins := f.pins()
	pins.Rule = NotificationRuleProjectHealthUpdate
	pins.SubjectType = NotificationSubjectProject
	pins.Subject = foreignProject
	delivery := f.delivery(t, pins)
	delivery.SourceType = NotificationSourceProjectHealth
	delivery.DerivationEvidence.Source.Type = NotificationSourceProjectHealth
	if _, err := CanonicalNotificationDeliveryV1(delivery); err == nil {
		t.Fatal("a delivery about another repository's project was accepted")
	}
}

// The delivery envelope carries no task selector, no target coordinate, and no
// import metadata. Targets in particular become public `a` tags, and the whole
// point of the domain is that a relay cannot learn who is being told about what.
func TestNotificationDeliverEnvelopeForbidsPublicSelectors(t *testing.T) {
	f := newSavedViewFixture(t)
	delivery := f.delivery(t, f.pins())
	value, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}
	base := Operation{
		Schema: SchemaOperationV1, Domain: DomainNotification, Op: OpNotificationDeliver,
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent, Value: value,
	}
	if _, _, err := CanonicalNotificationDeliverPayload(&base, 1772957460); err != nil {
		t.Fatalf("a valid delivery envelope was rejected: %v", err)
	}

	for name, mutate := range map[string]func(*Operation){
		"task id":          func(o *Operation) { o.TaskID = "task-1" },
		"field selector":   func(o *Operation) { o.Field = "assignee" },
		"target":           func(o *Operation) { o.Targets = []string{f.personal} },
		"workflow pin":     func(o *Operation) { o.Workflow = f.repository; o.WorkflowEventID = f.policyEvent },
		"import metadata":  func(o *Operation) { o.Import = &ImportMetadata{BatchID: "b", Source: "s"} },
		"base checkpoint":  func(o *Operation) { o.BaseCheckpoint = "30911:" + f.owner + ":task:x:y" },
		"missing value":    func(o *Operation) { o.Value = nil },
		"other repository": func(o *Operation) { o.Repository = f.otherRepo },
		"other policy revision": func(o *Operation) {
			o.PolicyEventID = strings.Repeat("9", 64)
			o.Policy = f.policy
		},
	} {
		t.Run(name, func(t *testing.T) {
			operation := base
			mutate(&operation)
			if _, _, err := CanonicalNotificationDeliverPayload(&operation, 1772957460); err == nil {
				t.Fatal("a delivery envelope carrying forbidden fields was accepted")
			}
		})
	}

	t.Run("signed before it was derived", func(t *testing.T) {
		operation := base
		if _, _, err := CanonicalNotificationDeliverPayload(&operation, 1772957400); err == nil {
			t.Fatal("a delivery signed before its own derivation was accepted")
		}
	})
}
