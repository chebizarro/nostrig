package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Notifications are derived, never authored.
//
// Nothing in this file lets anybody state that somebody should be notified. A
// delivery is the *conclusion* of a rule applied to an authoritative source
// event, and it carries the complete evidence of that derivation so a recipient
// can check it rather than trust it. That is what makes the same conclusion
// reachable two ways: a relay-direct client evaluates the rules over the signed
// facts it already holds, and a worker evaluates the same rules for a recipient
// who is offline. Both arrive at the same idempotency key, so the two paths
// coalesce into one inbox entry instead of two.
//
// Consequently there is no title, no body, no rendered summary, and no preview
// anywhere in this schema. A delivery names identifiers and revisions; whoever
// reads it already has -- or does not have -- the right to read the source it
// points at. Putting a task title in a notification would publish task content
// to every relay that ever stores the wrap, which is exactly the leak the
// private-data rules exist to prevent.
const (
	// SchemaNotificationDeliveryV1 is the typed value of notification/deliver.
	SchemaNotificationDeliveryV1 = "manifest.notification-delivery.v1"
	// SchemaNotificationDerivationV1 names the evidence envelope a delivery
	// carries: why this recipient, under which rule, against which revisions.
	SchemaNotificationDerivationV1 = "manifest.notification-derivation.v1"
	// NotificationEvaluatorRevisionV1 is the versioned identity of the original
	// event-driven rule semantics. It remains frozen so existing rule revisions
	// and inbox keys never move.
	NotificationEvaluatorRevisionV1 = "manifest.notification-rules.v1"
	// NotificationEvaluatorRevisionV2 identifies the timer-driven SLA rules.
	// Keeping them in a distinct evaluator revision is the additive extension
	// point promised by the frozen V1 vocabulary.
	NotificationEvaluatorRevisionV2 = "manifest.notification-rules.v2"
	// NotificationEvaluatorRevisionV3 identifies the customer-tier SLA rules
	// derived from the signed manifest.sla-policy.v1 table. They live in their
	// own evaluator revision for the same reason the V2 timer rules do: the V1
	// and V2 vocabularies stay frozen and their rule revisions never move.
	NotificationEvaluatorRevisionV3 = "manifest.notification-rules.v3"
	// SchemaNotificationTimerSourceV1 names a deterministic timer occurrence
	// anchored to a real retained intake request event.
	SchemaNotificationTimerSourceV1 = "manifest.notification-timer-source.v1"
	// NotificationIdempotencyFramingV1 is the frozen domain separator of the
	// delivery idempotency digest.
	NotificationIdempotencyFramingV1 = "manifest.notification-idempotency.v1"
	// NotificationTimerSourceFramingV1 separates timer identities from every
	// other digest in the protocol.
	NotificationTimerSourceFramingV1 = "manifest.notification-timer-source-id.v1"
	// SchemaNotificationTimerSourceV2 names a customer-tier SLA timer derived
	// from a signed sla-policy revision matched through the request's linked
	// customer's tier. The V1 identity is frozen; a source that carries tier
	// evidence is a different versioned fact, not new fields on the old one.
	SchemaNotificationTimerSourceV2 = "manifest.notification-timer-source.v2"
	// NotificationTimerSourceFramingV2 separates V2 timer identities from V1
	// digests: the two families can never collide byte-for-byte.
	NotificationTimerSourceFramingV2 = "manifest.notification-timer-source-id.v2"
)

// NotificationTimerApproachingPercentV1 is the frozen approaching-breach
// threshold: an approaching timer fires when this percentage of the window has
// elapsed unanswered. Changing the percentage would change every approaching
// deadline honest derivers agree on, so a different threshold is a new
// derivation vocabulary rather than a knob.
const NotificationTimerApproachingPercentV1 = int64(80)

// Frozen notification bounds.
const (
	// MaxNotificationTargetRefBytes bounds an opaque delivery target. Like a
	// view channel reference it is a reference and nothing else: the grammar
	// cannot express a URL, a credential, or whitespace, so a signed preference
	// can never become a place to keep a webhook secret.
	MaxNotificationTargetRefBytes = 128
	// MaxNotificationEvidenceReasons bounds the stable reason codes evidence
	// may carry.
	MaxNotificationEvidenceReasons = 32
	// MaxNotificationRecipients bounds how many principals one evaluation may
	// consider.
	MaxNotificationRecipients = 4096
	// MaxNotificationCandidates bounds how many candidates one evaluation may
	// produce.
	MaxNotificationCandidates = 16384
)

// NotificationRuleV1 is the closed derivation vocabulary. Unknown rules fail
// closed: a reader that cannot name why it was notified cannot check it either.
//
// Mentions are deliberately absent. No canonical mention grammar is landed, and
// inventing one here would mean the worker and a browser port each guessed at
// what "@alice" means in a Markdown body. Text containing an at-sign therefore
// produces no notification at all, which is a decision rather than an omission.
type NotificationRuleV1 string

const (
	NotificationRuleTaskAssigned              NotificationRuleV1 = "task-assigned"
	NotificationRuleTaskCommentCreated        NotificationRuleV1 = "task-comment-created"
	NotificationRuleViewTaskEntered           NotificationRuleV1 = "view-task-entered"
	NotificationRuleViewTaskLeft              NotificationRuleV1 = "view-task-left"
	NotificationRuleProjectHealthUpdate       NotificationRuleV1 = "project-health-updated"
	NotificationRuleGrantChanged              NotificationRuleV1 = "grant-changed"
	NotificationRuleIntakeSLAResponseBreach   NotificationRuleV1 = "intake-sla-response-breached"
	NotificationRuleIntakeSLAResolutionBreach NotificationRuleV1 = "intake-sla-resolution-breached"

	// The customer-tier SLA family. Breach and approaching are separate rules
	// because they are separate statements with separate idempotent streams.
	NotificationRuleCustomerSLAResponseBreach          NotificationRuleV1 = "customer-sla-response-breached"
	NotificationRuleCustomerSLAResolutionBreach        NotificationRuleV1 = "customer-sla-resolution-breached"
	NotificationRuleCustomerSLAResponseApproaching     NotificationRuleV1 = "customer-sla-response-approaching"
	NotificationRuleCustomerSLAResolutionApproaching   NotificationRuleV1 = "customer-sla-resolution-approaching"
)

var notificationRules = map[NotificationRuleV1]struct{}{
	NotificationRuleTaskAssigned: {}, NotificationRuleTaskCommentCreated: {},
	NotificationRuleViewTaskEntered: {}, NotificationRuleViewTaskLeft: {},
	NotificationRuleProjectHealthUpdate: {}, NotificationRuleGrantChanged: {},
	NotificationRuleIntakeSLAResponseBreach: {}, NotificationRuleIntakeSLAResolutionBreach: {},
	NotificationRuleCustomerSLAResponseBreach: {}, NotificationRuleCustomerSLAResolutionBreach: {},
	NotificationRuleCustomerSLAResponseApproaching: {}, NotificationRuleCustomerSLAResolutionApproaching: {},
}

func (r NotificationRuleV1) Valid() bool {
	_, ok := notificationRules[r]
	return ok
}

// NotificationRules returns the frozen V1 rule vocabulary. Existing consumers
// and V1 preference documents must not silently acquire rules introduced by a
// later evaluator revision.
func NotificationRules() []NotificationRuleV1 {
	return NotificationRulesForEvaluator(NotificationEvaluatorRevisionV1)
}

// NotificationRulesForEvaluator returns the closed rule set owned by one
// evaluator revision. Unknown revisions return no rules and therefore fail
// closed at validation.
func NotificationRulesForEvaluator(revision string) []NotificationRuleV1 {
	var out []NotificationRuleV1
	for rule := range notificationRules {
		if expected, ok := NotificationRuleEvaluatorRevision(rule); ok && expected == revision {
			out = append(out, rule)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// NotificationRuleEvaluatorRevision returns the only evaluator revision that
// may assert a rule. The V2 timer rules cannot be smuggled into V1 pins, and a
// V1 rule cannot be reissued under V2 to manufacture a second inbox key.
func NotificationRuleEvaluatorRevision(rule NotificationRuleV1) (string, bool) {
	switch rule {
	case NotificationRuleTaskAssigned, NotificationRuleTaskCommentCreated,
		NotificationRuleViewTaskEntered, NotificationRuleViewTaskLeft,
		NotificationRuleProjectHealthUpdate, NotificationRuleGrantChanged:
		return NotificationEvaluatorRevisionV1, true
	case NotificationRuleIntakeSLAResponseBreach, NotificationRuleIntakeSLAResolutionBreach:
		return NotificationEvaluatorRevisionV2, true
	case NotificationRuleCustomerSLAResponseBreach, NotificationRuleCustomerSLAResolutionBreach,
		NotificationRuleCustomerSLAResponseApproaching, NotificationRuleCustomerSLAResolutionApproaching:
		return NotificationEvaluatorRevisionV3, true
	default:
		return "", false
	}
}

// NotificationRuleValidForEvaluator reports whether one rule belongs to the
// named closed evaluator vocabulary.
func NotificationRuleValidForEvaluator(revision string, rule NotificationRuleV1) bool {
	expected, ok := NotificationRuleEvaluatorRevision(rule)
	return ok && expected == revision
}

// NotificationChannelV1 is the closed routing vocabulary.
type NotificationChannelV1 string

const (
	// NotificationChannelInbox is the only channel this protocol delivers by
	// itself: the recipient's own signed inbox state. It has no target because
	// the recipient is the target.
	NotificationChannelInbox NotificationChannelV1 = "inbox"
	// The remaining channels are adapter destinations. They name an opaque
	// reference some adapter resolves out of band; nothing about that adapter,
	// and no credential of it, is ever in signed state.
	NotificationChannelPush    NotificationChannelV1 = "push"
	NotificationChannelEmail   NotificationChannelV1 = "email"
	NotificationChannelSlack   NotificationChannelV1 = "slack"
	NotificationChannelWebhook NotificationChannelV1 = "webhook"
)

var notificationChannels = map[NotificationChannelV1]struct{}{
	NotificationChannelInbox: {}, NotificationChannelPush: {},
	NotificationChannelEmail: {}, NotificationChannelSlack: {}, NotificationChannelWebhook: {},
}

func (c NotificationChannelV1) Valid() bool {
	_, ok := notificationChannels[c]
	return ok
}

// RequiresTargetRef reports whether a channel addresses something other than
// the recipient themselves.
func (c NotificationChannelV1) RequiresTargetRef() bool {
	return c.Valid() && c != NotificationChannelInbox
}

// NotificationChannels returns the complete sorted channel vocabulary.
func NotificationChannels() []NotificationChannelV1 {
	out := make([]NotificationChannelV1, 0, len(notificationChannels))
	for channel := range notificationChannels {
		out = append(out, channel)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// NotificationSourceTypeV1 is the closed vocabulary of what kind of
// authoritative event a notification was derived from.
type NotificationSourceTypeV1 string

const (
	NotificationSourceTask          NotificationSourceTypeV1 = "task-operation"
	NotificationSourceComment       NotificationSourceTypeV1 = "comment-operation"
	NotificationSourceProjectHealth NotificationSourceTypeV1 = "project-health-operation"
	NotificationSourceSecurity      NotificationSourceTypeV1 = "security-operation"
	// NotificationSourceIntakeSLATimer is elapsed-time derivation anchored to
	// the real retained intake request named by source_event_id.
	NotificationSourceIntakeSLATimer NotificationSourceTypeV1 = "intake-sla-timer"
	// NotificationSourceCustomerSLATimer is elapsed-time derivation for a
	// customer-tier deadline. It is still anchored to the real retained intake
	// request event; the tier, customer, and policy evidence live in the pins.
	NotificationSourceCustomerSLATimer NotificationSourceTypeV1 = "customer-sla-timer"
)

var notificationSourceTypes = map[NotificationSourceTypeV1]struct{}{
	NotificationSourceTask: {}, NotificationSourceComment: {},
	NotificationSourceProjectHealth: {}, NotificationSourceSecurity: {},
	NotificationSourceIntakeSLATimer: {}, NotificationSourceCustomerSLATimer: {},
}

func (t NotificationSourceTypeV1) Valid() bool {
	_, ok := notificationSourceTypes[t]
	return ok
}

// NotificationSourceTypes returns the complete sorted source vocabulary.
func NotificationSourceTypes() []NotificationSourceTypeV1 {
	out := make([]NotificationSourceTypeV1, 0, len(notificationSourceTypes))
	for sourceType := range notificationSourceTypes {
		out = append(out, sourceType)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// NotificationSubjectTypeV1 is the closed vocabulary of what a notification is
// about, which is not the same as what caused it: a view membership change is
// caused by a task operation and is about a task's place in a view.
type NotificationSubjectTypeV1 string

const (
	NotificationSubjectTask     NotificationSubjectTypeV1 = "task"
	NotificationSubjectProject  NotificationSubjectTypeV1 = "project"
	NotificationSubjectViewTask NotificationSubjectTypeV1 = "view-task"
	NotificationSubjectGrant    NotificationSubjectTypeV1 = "grant"
	NotificationSubjectIntake   NotificationSubjectTypeV1 = "intake"
)

var notificationSubjectTypes = map[NotificationSubjectTypeV1]struct{}{
	NotificationSubjectTask: {}, NotificationSubjectProject: {},
	NotificationSubjectViewTask: {}, NotificationSubjectGrant: {},
	NotificationSubjectIntake: {},
}

func (t NotificationSubjectTypeV1) Valid() bool {
	_, ok := notificationSubjectTypes[t]
	return ok
}

// NotificationSubjectTypes returns the complete sorted subject vocabulary.
func NotificationSubjectTypes() []NotificationSubjectTypeV1 {
	out := make([]NotificationSubjectTypeV1, 0, len(notificationSubjectTypes))
	for subjectType := range notificationSubjectTypes {
		out = append(out, subjectType)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// NotificationViewTransitionV1 is the direction of one membership transition.
type NotificationViewTransitionV1 string

const (
	NotificationViewEntered NotificationViewTransitionV1 = "entered"
	NotificationViewLeft    NotificationViewTransitionV1 = "left"
)

func (t NotificationViewTransitionV1) Valid() bool {
	return t == NotificationViewEntered || t == NotificationViewLeft
}

// Rule returns the notification rule a transition direction derives.
func (t NotificationViewTransitionV1) Rule() (NotificationRuleV1, bool) {
	switch t {
	case NotificationViewEntered:
		return NotificationRuleViewTaskEntered, true
	case NotificationViewLeft:
		return NotificationRuleViewTaskLeft, true
	default:
		return "", false
	}
}

// NotificationTimerDeadlineV1 is the closed set of intake SLA clocks a timer
// source may represent.
type NotificationTimerDeadlineV1 string

const (
	NotificationTimerResponse   NotificationTimerDeadlineV1 = "response"
	NotificationTimerResolution NotificationTimerDeadlineV1 = "resolution"
)

func (d NotificationTimerDeadlineV1) Valid() bool {
	return d == NotificationTimerResponse || d == NotificationTimerResolution
}

// NotificationTimerThresholdV1 distinguishes a breach timer from the frozen
// 80% approaching-breach timer within one clock.
type NotificationTimerThresholdV1 string

const (
	NotificationTimerThresholdBreach      NotificationTimerThresholdV1 = "breach"
	NotificationTimerThresholdApproaching NotificationTimerThresholdV1 = "approaching"
)

func (t NotificationTimerThresholdV1) Valid() bool {
	return t == NotificationTimerThresholdBreach || t == NotificationTimerThresholdApproaching
}

// CustomerSLATimerRule returns the V3 rule owned by one customer-tier clock
// and threshold.
func CustomerSLATimerRule(deadline NotificationTimerDeadlineV1, threshold NotificationTimerThresholdV1) (NotificationRuleV1, bool) {
	switch {
	case deadline == NotificationTimerResponse && threshold == NotificationTimerThresholdBreach:
		return NotificationRuleCustomerSLAResponseBreach, true
	case deadline == NotificationTimerResolution && threshold == NotificationTimerThresholdBreach:
		return NotificationRuleCustomerSLAResolutionBreach, true
	case deadline == NotificationTimerResponse && threshold == NotificationTimerThresholdApproaching:
		return NotificationRuleCustomerSLAResponseApproaching, true
	case deadline == NotificationTimerResolution && threshold == NotificationTimerThresholdApproaching:
		return NotificationRuleCustomerSLAResolutionApproaching, true
	default:
		return "", false
	}
}

// Rule returns the V2 rule owned by one SLA clock.
func (d NotificationTimerDeadlineV1) Rule() (NotificationRuleV1, bool) {
	switch d {
	case NotificationTimerResponse:
		return NotificationRuleIntakeSLAResponseBreach, true
	case NotificationTimerResolution:
		return NotificationRuleIntakeSLAResolutionBreach, true
	default:
		return "", false
	}
}

// NotificationTimerSourceV1 is the durable, deterministic identity of one SLA
// deadline. It is derived from n75's pinned request/configuration facts; it is
// not a Nostr event and its timer_id must never be placed in source_event_id.
// IntakeEventID is the real retained kind-30910 event that remains the source
// component of the frozen four-field notification key.
type NotificationTimerSourceV1 struct {
	Schema               string                      `json:"schema"`
	TimerID              string                      `json:"timer_id"`
	Repository           string                      `json:"repository"`
	Intake               string                      `json:"intake"`
	IntakeEventID        string                      `json:"intake_event_id"`
	IntakeCreatedAt      int64                       `json:"intake_created_at"`
	ConfigurationEventID string                      `json:"configuration_event_id,omitempty"`
	PolicyID             string                      `json:"policy_id,omitempty"`
	Deadline             NotificationTimerDeadlineV1 `json:"deadline"`
	DeadlineAt           int64                       `json:"deadline_at"`

	// The V2 (manifest.notification-timer-source.v2) customer-tier evidence.
	// Every field is required under the V2 schema and must be empty under V1,
	// so the frozen V1 identity bytes and timer IDs never move.
	SLAPolicyEventID string                       `json:"sla_policy_event_id,omitempty"`
	Customer         string                       `json:"customer,omitempty"`
	CustomerEventID  string                       `json:"customer_event_id,omitempty"`
	Tier             string                       `json:"tier,omitempty"`
	Threshold        NotificationTimerThresholdV1 `json:"threshold,omitempty"`
}

// CanonicalNotificationTimerSourceV1 validates and completes a timer identity.
// TimerID is the digest of every other field under a versioned domain
// separator. The V1 identity bytes are frozen; the V2 schema digests its
// customer-tier evidence under its own framing so the families never collide.
func CanonicalNotificationTimerSourceV1(input NotificationTimerSourceV1) (NotificationTimerSourceV1, error) {
	source := input
	if source.Schema != SchemaNotificationTimerSourceV1 && source.Schema != SchemaNotificationTimerSourceV2 {
		return NotificationTimerSourceV1{}, fmt.Errorf("notification timer source schema must be %s or %s", SchemaNotificationTimerSourceV1, SchemaNotificationTimerSourceV2)
	}
	if err := validateRepositoryCoordinate(source.Repository); err != nil {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer repository: %w", err)
	}
	submitter, repository, _, err := ParseIntakeRequestCoordinate(source.Intake)
	if err != nil {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer intake: %w", err)
	}
	if repository != source.Repository {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer intake is not anchored in repository %s", source.Repository)
	}
	if !lowerHexID(submitter) {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer intake submitter is not a lowercase public key")
	}
	if !lowerHexID(source.IntakeEventID) {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer intake_event_id must be a real lowercase event ID")
	}
	if source.IntakeCreatedAt <= 0 {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer intake_created_at must be positive")
	}
	if !source.Deadline.Valid() {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer deadline must be response or resolution")
	}
	if source.DeadlineAt <= source.IntakeCreatedAt || source.DeadlineAt == int64(^uint64(0)>>1) {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer deadline_at must be after the intake instant and leave one second for strict breach evaluation")
	}
	if source.Schema == SchemaNotificationTimerSourceV2 {
		if source.ConfigurationEventID != "" || source.PolicyID != "" {
			return NotificationTimerSourceV1{}, fmt.Errorf("a customer-tier timer pins sla policy evidence, not intake configuration")
		}
		if !lowerHexID(source.SLAPolicyEventID) {
			return NotificationTimerSourceV1{}, fmt.Errorf("timer sla_policy_event_id must be a lowercase event ID")
		}
		_, customerRepository, _, err := ParseCustomerCoordinate(source.Customer)
		if err != nil || customerRepository != source.Repository {
			return NotificationTimerSourceV1{}, fmt.Errorf("timer customer coordinate is invalid or belongs to another repository")
		}
		if !lowerHexID(source.CustomerEventID) {
			return NotificationTimerSourceV1{}, fmt.Errorf("timer customer_event_id must be a lowercase event ID")
		}
		if !teamPolicyIdentifier(source.Tier) {
			return NotificationTimerSourceV1{}, fmt.Errorf("timer tier must be a canonical lowercase identifier")
		}
		if !source.Threshold.Valid() {
			return NotificationTimerSourceV1{}, fmt.Errorf("timer threshold must be breach or approaching")
		}
		identity := struct {
			Schema           string                       `json:"schema"`
			Repository       string                       `json:"repository"`
			Intake           string                       `json:"intake"`
			IntakeEventID    string                       `json:"intake_event_id"`
			IntakeCreatedAt  int64                        `json:"intake_created_at"`
			SLAPolicyEventID string                       `json:"sla_policy_event_id"`
			Customer         string                       `json:"customer"`
			CustomerEventID  string                       `json:"customer_event_id"`
			Tier             string                       `json:"tier"`
			Threshold        NotificationTimerThresholdV1 `json:"threshold"`
			Deadline         NotificationTimerDeadlineV1  `json:"deadline"`
			DeadlineAt       int64                        `json:"deadline_at"`
		}{source.Schema, source.Repository, source.Intake, source.IntakeEventID, source.IntakeCreatedAt,
			source.SLAPolicyEventID, source.Customer, source.CustomerEventID, source.Tier, source.Threshold,
			source.Deadline, source.DeadlineAt}
		encoded, err := json.Marshal(identity)
		if err != nil {
			return NotificationTimerSourceV1{}, fmt.Errorf("encode notification timer identity: %w", err)
		}
		framed := append([]byte(NotificationTimerSourceFramingV2+"\n"), encoded...)
		digest := sha256.Sum256(framed)
		expected := hex.EncodeToString(digest[:])
		if source.TimerID != "" && source.TimerID != expected {
			return NotificationTimerSourceV1{}, fmt.Errorf("timer_id is not the digest of the timer source")
		}
		source.TimerID = expected
		return source, nil
	}
	if source.SLAPolicyEventID != "" || source.Customer != "" || source.CustomerEventID != "" || source.Tier != "" || source.Threshold != "" {
		return NotificationTimerSourceV1{}, fmt.Errorf("a v1 timer source must not carry customer-tier evidence")
	}
	if !lowerHexID(source.ConfigurationEventID) {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer configuration_event_id must be a lowercase event ID")
	}
	if !teamPolicyIdentifier(source.PolicyID) {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer policy_id must be a canonical lowercase identifier")
	}

	identity := struct {
		Schema               string                      `json:"schema"`
		Repository           string                      `json:"repository"`
		Intake               string                      `json:"intake"`
		IntakeEventID        string                      `json:"intake_event_id"`
		IntakeCreatedAt      int64                       `json:"intake_created_at"`
		ConfigurationEventID string                      `json:"configuration_event_id"`
		PolicyID             string                      `json:"policy_id"`
		Deadline             NotificationTimerDeadlineV1 `json:"deadline"`
		DeadlineAt           int64                       `json:"deadline_at"`
	}{source.Schema, source.Repository, source.Intake, source.IntakeEventID, source.IntakeCreatedAt,
		source.ConfigurationEventID, source.PolicyID, source.Deadline, source.DeadlineAt}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return NotificationTimerSourceV1{}, fmt.Errorf("encode notification timer identity: %w", err)
	}
	framed := append([]byte(NotificationTimerSourceFramingV1+"\n"), encoded...)
	digest := sha256.Sum256(framed)
	expected := hex.EncodeToString(digest[:])
	if source.TimerID != "" && source.TimerID != expected {
		return NotificationTimerSourceV1{}, fmt.Errorf("timer_id is not the digest of the timer source")
	}
	source.TimerID = expected
	return source, nil
}

// CustomerSLATimerDeadlineAt returns one clock's absolute instant for one
// threshold under the frozen V1 calendar-seconds semantics. Every honest
// deriver computes deadlines through this one function, so a snapshot and a
// re-evaluation can never disagree about where a clock ends.
func CustomerSLATimerDeadlineAt(intakeCreatedAt, targetSeconds int64, threshold NotificationTimerThresholdV1) (int64, error) {
	if intakeCreatedAt <= 0 {
		return 0, fmt.Errorf("customer sla deadline requires the intake instant")
	}
	if targetSeconds < 1 || targetSeconds > MaxSLATargetSeconds {
		return 0, fmt.Errorf("customer sla target must be between 1 and %d seconds", MaxSLATargetSeconds)
	}
	offset := targetSeconds
	switch threshold {
	case NotificationTimerThresholdBreach:
	case NotificationTimerThresholdApproaching:
		offset = targetSeconds * NotificationTimerApproachingPercentV1 / 100
		if offset < 1 {
			offset = 1
		}
	default:
		return 0, fmt.Errorf("customer sla threshold must be breach or approaching")
	}
	return intakeCreatedAt + offset, nil
}

// ValidateNotificationTimerSourceV1 reports whether a timer source is valid and
// already carries its canonical identity.
func ValidateNotificationTimerSourceV1(source NotificationTimerSourceV1) error {
	canonical, err := CanonicalNotificationTimerSourceV1(source)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, source) {
		return fmt.Errorf("notification timer source is not canonical")
	}
	return nil
}

// NotificationSourcePinV1 pins the exact authoritative event a notification was
// derived from. Timer-driven rules still pin the real intake request event here;
// a timer identity is never disguised as a syntactically valid event ID.
type NotificationSourcePinV1 struct {
	Type      NotificationSourceTypeV1 `json:"type"`
	EventID   string                   `json:"event_id"`
	CreatedAt int64                    `json:"created_at"`
}

// NotificationRulePinsV1 is every revision one rule decision was made against.
//
// Its digest is the rule revision, and the rule revision is one of the four
// components of the idempotency key. That indirection is what keeps the frozen
// four-field key honest: one source event can legitimately produce several
// distinct notifications for one recipient on one channel -- two tasks crossing
// one view boundary, or one channel routed to two opaque targets -- and without
// a commitment to the discriminating pins those would collide into a single key
// and one of them would silently disappear.
type NotificationRulePinsV1 struct {
	EvaluatorRevision string                    `json:"evaluator_revision"`
	Rule              NotificationRuleV1        `json:"rule"`
	SubjectType       NotificationSubjectTypeV1 `json:"subject_type"`
	Subject           string                    `json:"subject"`
	Team              string                    `json:"team,omitempty"`
	// TargetRef discriminates two routes on one channel. It is empty for the
	// inbox channel, which addresses the recipient themselves.
	TargetRef string `json:"target_ref,omitempty"`
	// ActorRoot is the resolved root principal of the source signer, never the
	// raw delegated device key and never a field of the source payload.
	ActorRoot string `json:"actor_root"`
	// PolicyEventID pins the repository policy revision the derivation was made
	// under. It belongs in the identity because it is signed state every
	// deriver reads identically: two honest derivers cannot disagree about it.
	//
	// The recipient's visibility revision deliberately does *not* live here. It
	// is the one input two honest derivers can legitimately differ on -- a
	// relay-direct client decides its own readability from the events it holds,
	// a worker decides everyone's from projected grants -- and anything the two
	// can differ on would give them different keys and stop their results from
	// coalescing. It travels in the evidence instead, where a difference is
	// visible without being an identity.
	PolicyEventID string `json:"policy_event_id"`
	// PreferenceEventID is the exact signed preference revision applied, or
	// empty when the recipient has published none and the virtual default
	// applies. PreferenceDigest is always set, including for that default, so
	// "no preferences" is a stated fact rather than an absence.
	PreferenceEventID string `json:"preference_event_id,omitempty"`
	PreferenceDigest  string `json:"preference_digest"`
	// The view pins are present exactly for the two view-membership rules. The
	// delta digest is r2y's frozen manifest.view-membership-delta.v1 identity:
	// notification code consumes that evidence and never recomputes a different
	// view question.
	ViewCoordinate        string                       `json:"view_coordinate,omitempty"`
	ViewEventID           string                       `json:"view_event_id,omitempty"`
	ViewIntentEventID     string                       `json:"view_intent_event_id,omitempty"`
	MembershipDeltaDigest string                       `json:"membership_delta_digest,omitempty"`
	Transition            NotificationViewTransitionV1 `json:"transition,omitempty"`
	// The customer-tier SLA pins are present exactly for the four V3 rules.
	// The rule revision digests these pins, so a policy revision change or a
	// tier change mid-clock produces a different rule_revision, a different
	// idempotency key, and therefore an honestly separate alert stream.
	SLAPolicyEventID string                       `json:"sla_policy_event_id,omitempty"`
	CustomerEventID  string                       `json:"customer_event_id,omitempty"`
	Tier             string                       `json:"tier,omitempty"`
	Threshold        NotificationTimerThresholdV1 `json:"threshold,omitempty"`
}

// NotificationDerivationEvidenceV1 is the reproducible proof of one delivery.
//
// Complete is always true on the wire: an incomplete derivation emits no
// delivery at all, because "I could not settle whether you should be told" and
// "you should be told" are different statements and only one of them is worth
// waking somebody for.
type NotificationDerivationEvidenceV1 struct {
	Schema     string                  `json:"schema"`
	Repository string                  `json:"repository"`
	Source     NotificationSourcePinV1 `json:"source"`
	Pins       NotificationRulePinsV1  `json:"pins"`
	// VisibilityRevision is the authorization state this deriver decided the
	// recipient's readability against. It is evidence rather than identity: two
	// derivers that reached the same conclusion from different evidence have
	// produced the same notification, and their results must coalesce.
	VisibilityRevision string   `json:"visibility_revision"`
	EvaluatedAt        int64    `json:"evaluated_at"`
	Complete           bool     `json:"complete"`
	Reasons            []string `json:"reasons,omitempty"`
}

// NotificationDeliveryV1 is the typed value of a notification/deliver
// operation. It only ever exists inside a NIP-59 gift wrap addressed to its
// recipient; it is never published as plaintext to a repository stream.
type NotificationDeliveryV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	Recipient  string `json:"recipient"`
	// WorkerIdentity is the notification worker that derived and published this
	// delivery. It must equal the worker identity of the signed grant that
	// authorized it, so a delivery names the machine accountable for it.
	WorkerIdentity  string                    `json:"worker_identity"`
	SourceType      NotificationSourceTypeV1  `json:"source_type"`
	SourceEventID   string                    `json:"source_event_id"`
	SourceCreatedAt int64                     `json:"source_created_at"`
	Rule            NotificationRuleV1        `json:"rule"`
	RuleRevision    string                    `json:"rule_revision"`
	Channel         NotificationChannelV1     `json:"channel"`
	TargetRef       string                    `json:"target_ref,omitempty"`
	SubjectType     NotificationSubjectTypeV1 `json:"subject_type"`
	Subject         string                    `json:"subject"`
	Team            string                    `json:"team,omitempty"`
	IdempotencyKey  string                    `json:"idempotency_key"`
	// DerivationEvidence lets the recipient recompute the rule revision and the
	// idempotency key from the delivery itself rather than believing them.
	DerivationEvidence NotificationDerivationEvidenceV1 `json:"derivation_evidence"`
}

// NotificationIdempotencyKeyV1 is the frozen delivery identity: recipient,
// source event, rule revision, and channel.
//
// The framing is length-prefixed so no two different component tuples can be
// concatenated into one string. At-least-once delivery means a recipient will
// sometimes see this key twice; it must never see two different notifications
// under it once.
func NotificationIdempotencyKeyV1(recipient, sourceEventID, ruleRevision string, channel NotificationChannelV1) (string, error) {
	if !lowerHexID(recipient) {
		return "", fmt.Errorf("idempotency recipient must be a lowercase public key")
	}
	if !lowerHexID(sourceEventID) {
		return "", fmt.Errorf("idempotency source_event_id must be a lowercase event ID")
	}
	if !lowerHexID(ruleRevision) {
		return "", fmt.Errorf("idempotency rule_revision must be a lowercase SHA-256 digest")
	}
	if !channel.Valid() {
		return "", fmt.Errorf("idempotency channel %q is unknown", channel)
	}
	var builder strings.Builder
	builder.WriteString(NotificationIdempotencyFramingV1)
	builder.WriteByte('\n')
	for _, field := range []struct{ name, value string }{
		{"recipient", recipient},
		{"source_event_id", sourceEventID},
		{"rule_revision", ruleRevision},
		{"channel", string(channel)},
	} {
		fmt.Fprintf(&builder, "%s=%d:%s\n", field.name, len(field.value), field.value)
	}
	digest := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(digest[:]), nil
}

// CanonicalNotificationRulePinsV1 validates one rule commitment and returns its
// canonical form.
func CanonicalNotificationRulePinsV1(input NotificationRulePinsV1) (NotificationRulePinsV1, error) {
	pins := input
	expectedEvaluator, knownRule := NotificationRuleEvaluatorRevision(pins.Rule)
	if !knownRule {
		return NotificationRulePinsV1{}, fmt.Errorf("unknown notification rule %q", pins.Rule)
	}
	if pins.EvaluatorRevision != expectedEvaluator {
		return NotificationRulePinsV1{}, fmt.Errorf("rule %q requires evaluator_revision %s", pins.Rule, expectedEvaluator)
	}
	if !pins.SubjectType.Valid() {
		return NotificationRulePinsV1{}, fmt.Errorf("unknown notification subject type %q", pins.SubjectType)
	}
	if !lowerHexID(pins.ActorRoot) {
		return NotificationRulePinsV1{}, fmt.Errorf("actor_root must be a lowercase public key")
	}
	if !lowerHexID(pins.PolicyEventID) {
		return NotificationRulePinsV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if pins.PreferenceEventID != "" && !lowerHexID(pins.PreferenceEventID) {
		return NotificationRulePinsV1{}, fmt.Errorf("preference_event_id must be a lowercase event ID")
	}
	if !lowerHexID(pins.PreferenceDigest) {
		return NotificationRulePinsV1{}, fmt.Errorf("preference_digest must be a lowercase SHA-256 digest")
	}
	if pins.TargetRef != "" && !OpaqueReference(pins.TargetRef, MaxNotificationTargetRefBytes) {
		return NotificationRulePinsV1{}, fmt.Errorf("target_ref must be an opaque lowercase reference no longer than %d bytes", MaxNotificationTargetRefBytes)
	}
	if pins.Team != "" {
		if _, _, err := ParseTeamCoordinate(pins.Team); err != nil {
			return NotificationRulePinsV1{}, fmt.Errorf("team: %w", err)
		}
	}
	if err := validateNotificationSubject(pins.SubjectType, pins.Subject); err != nil {
		return NotificationRulePinsV1{}, err
	}
	if err := validateNotificationRuleSubjectAgreement(pins.Rule, pins.SubjectType); err != nil {
		return NotificationRulePinsV1{}, err
	}

	viewRule := pins.Rule == NotificationRuleViewTaskEntered || pins.Rule == NotificationRuleViewTaskLeft
	if viewRule {
		if _, _, _, _, _, _, err := ParseSavedViewCoordinate(pins.ViewCoordinate); err != nil {
			return NotificationRulePinsV1{}, fmt.Errorf("view_coordinate: %w", err)
		}
		if !lowerHexID(pins.ViewEventID) {
			return NotificationRulePinsV1{}, fmt.Errorf("view_event_id must be a lowercase event ID")
		}
		if !lowerHexID(pins.ViewIntentEventID) {
			return NotificationRulePinsV1{}, fmt.Errorf("view_intent_event_id must be a lowercase event ID")
		}
		if !lowerHexID(pins.MembershipDeltaDigest) {
			return NotificationRulePinsV1{}, fmt.Errorf("membership_delta_digest must be a lowercase SHA-256 digest")
		}
		if !pins.Transition.Valid() {
			return NotificationRulePinsV1{}, fmt.Errorf("transition must be entered or left")
		}
		if rule, _ := pins.Transition.Rule(); rule != pins.Rule {
			return NotificationRulePinsV1{}, fmt.Errorf("transition %q does not derive rule %q", pins.Transition, pins.Rule)
		}
	} else if pins.ViewCoordinate != "" || pins.ViewEventID != "" || pins.ViewIntentEventID != "" ||
		pins.MembershipDeltaDigest != "" || pins.Transition != "" {
		return NotificationRulePinsV1{}, fmt.Errorf("rule %q must not pin view membership evidence", pins.Rule)
	}

	if expectedEvaluator == NotificationEvaluatorRevisionV3 {
		if !lowerHexID(pins.SLAPolicyEventID) {
			return NotificationRulePinsV1{}, fmt.Errorf("sla_policy_event_id must be a lowercase event ID")
		}
		if !lowerHexID(pins.CustomerEventID) {
			return NotificationRulePinsV1{}, fmt.Errorf("customer_event_id must be a lowercase event ID")
		}
		if !teamPolicyIdentifier(pins.Tier) {
			return NotificationRulePinsV1{}, fmt.Errorf("tier must be a canonical lowercase identifier")
		}
		if !pins.Threshold.Valid() {
			return NotificationRulePinsV1{}, fmt.Errorf("threshold must be breach or approaching")
		}
	} else if pins.SLAPolicyEventID != "" || pins.CustomerEventID != "" || pins.Tier != "" || pins.Threshold != "" {
		return NotificationRulePinsV1{}, fmt.Errorf("rule %q must not pin customer sla evidence", pins.Rule)
	}
	return pins, nil
}

// NotificationRuleRevisionV1 is the digest of one canonical rule commitment.
func NotificationRuleRevisionV1(pins NotificationRulePinsV1) (string, error) {
	canonical, err := CanonicalNotificationRulePinsV1(pins)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode notification rule pins: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// CanonicalNotificationDerivationEvidenceV1 validates derivation evidence and
// returns its canonical form.
func CanonicalNotificationDerivationEvidenceV1(input NotificationDerivationEvidenceV1) (NotificationDerivationEvidenceV1, error) {
	evidence := input
	if evidence.Schema != SchemaNotificationDerivationV1 {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("derivation evidence schema must be %s", SchemaNotificationDerivationV1)
	}
	if err := validateRepositoryCoordinate(evidence.Repository); err != nil {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("repository: %w", err)
	}
	if !evidence.Source.Type.Valid() {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("unknown notification source type %q", evidence.Source.Type)
	}
	if !lowerHexID(evidence.Source.EventID) {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("source.event_id must be a lowercase event ID")
	}
	if evidence.Source.CreatedAt <= 0 {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("source.created_at must be positive")
	}
	if evidence.EvaluatedAt < evidence.Source.CreatedAt {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("evidence was evaluated before its source event")
	}
	pins, err := CanonicalNotificationRulePinsV1(evidence.Pins)
	if err != nil {
		return NotificationDerivationEvidenceV1{}, err
	}
	// Source/rule pairing was not part of the frozen V1 validator. Enforce the
	// new closed pairing only for V2 so previously valid V1 deliveries remain
	// valid byte-for-byte and semantically.
	if pins.EvaluatorRevision == NotificationEvaluatorRevisionV2 || pins.EvaluatorRevision == NotificationEvaluatorRevisionV3 {
		if err := validateNotificationRuleSourceAgreement(pins.Rule, evidence.Source.Type); err != nil {
			return NotificationDerivationEvidenceV1{}, err
		}
	}
	evidence.Pins = pins
	if evidence.VisibilityRevision == "" {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("derivation evidence must name the visibility revision it decided against")
	}
	if pins.SubjectType == NotificationSubjectProject {
		repository, err := ProjectCoordinateRepository(pins.Subject)
		if err != nil {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("subject: %w", err)
		}
		if repository != evidence.Repository {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("subject project is not anchored in repository %s", evidence.Repository)
		}
	}
	if pins.SubjectType == NotificationSubjectIntake {
		_, repository, _, err := ParseIntakeRequestCoordinate(pins.Subject)
		if err != nil {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("subject: %w", err)
		}
		if repository != evidence.Repository {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("subject intake is not anchored in repository %s", evidence.Repository)
		}
	}
	if pins.ViewCoordinate != "" {
		repository, err := SavedViewCoordinateRepository(pins.ViewCoordinate)
		if err != nil {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("view_coordinate: %w", err)
		}
		if repository != evidence.Repository {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("view_coordinate is not anchored in repository %s", evidence.Repository)
		}
	}
	if pins.Team != "" {
		repository, err := TeamAnchorRepository(pins.Team)
		if err != nil {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("team: %w", err)
		}
		if repository != evidence.Repository {
			return NotificationDerivationEvidenceV1{}, fmt.Errorf("team is not anchored in repository %s", evidence.Repository)
		}
	}
	reasons, err := sortedUniqueReasons(evidence.Reasons)
	if err != nil {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("reasons: %w", err)
	}
	evidence.Reasons = reasons
	if !evidence.Complete {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("a delivery may only carry complete derivation evidence")
	}
	if len(evidence.Reasons) != 0 {
		return NotificationDerivationEvidenceV1{}, fmt.Errorf("complete derivation evidence must carry no incompleteness reasons")
	}
	return evidence, nil
}

// CanonicalNotificationDeliveryV1 validates a delivery payload on its own terms
// and returns its canonical form. The recomputation of the rule revision and
// the idempotency key is the whole check: a delivery that merely asserts them
// would be a claim rather than evidence.
func CanonicalNotificationDeliveryV1(input NotificationDeliveryV1) (NotificationDeliveryV1, error) {
	payload := input
	if payload.Schema != SchemaNotificationDeliveryV1 {
		return NotificationDeliveryV1{}, fmt.Errorf("notification delivery schema must be %s", SchemaNotificationDeliveryV1)
	}
	if err := validateRepositoryCoordinate(payload.Repository); err != nil {
		return NotificationDeliveryV1{}, fmt.Errorf("repository: %w", err)
	}
	if !lowerHexID(payload.Recipient) {
		return NotificationDeliveryV1{}, fmt.Errorf("recipient must be a lowercase public key")
	}
	if !teamPolicyIdentifier(payload.WorkerIdentity) {
		return NotificationDeliveryV1{}, fmt.Errorf("worker_identity must be a canonical lowercase identifier no longer than %d bytes", MaxTeamPolicyIdentifierBytes)
	}
	if !payload.SourceType.Valid() {
		return NotificationDeliveryV1{}, fmt.Errorf("unknown notification source type %q", payload.SourceType)
	}
	if !lowerHexID(payload.SourceEventID) {
		return NotificationDeliveryV1{}, fmt.Errorf("source_event_id must be a lowercase event ID")
	}
	if payload.SourceCreatedAt <= 0 {
		return NotificationDeliveryV1{}, fmt.Errorf("source_created_at must be positive")
	}
	if !payload.Rule.Valid() {
		return NotificationDeliveryV1{}, fmt.Errorf("unknown notification rule %q", payload.Rule)
	}
	if !payload.Channel.Valid() {
		return NotificationDeliveryV1{}, fmt.Errorf("unknown notification channel %q", payload.Channel)
	}
	if payload.Channel.RequiresTargetRef() {
		if !OpaqueReference(payload.TargetRef, MaxNotificationTargetRefBytes) {
			return NotificationDeliveryV1{}, fmt.Errorf("channel %q requires an opaque lowercase target_ref no longer than %d bytes", payload.Channel, MaxNotificationTargetRefBytes)
		}
	} else if payload.TargetRef != "" {
		return NotificationDeliveryV1{}, fmt.Errorf("channel %q addresses the recipient and forbids a target_ref", payload.Channel)
	}
	if !payload.SubjectType.Valid() {
		return NotificationDeliveryV1{}, fmt.Errorf("unknown notification subject type %q", payload.SubjectType)
	}
	if err := validateNotificationSubject(payload.SubjectType, payload.Subject); err != nil {
		return NotificationDeliveryV1{}, err
	}
	if err := validateNotificationRuleSubjectAgreement(payload.Rule, payload.SubjectType); err != nil {
		return NotificationDeliveryV1{}, err
	}
	if payload.Team != "" {
		if _, _, err := ParseTeamCoordinate(payload.Team); err != nil {
			return NotificationDeliveryV1{}, fmt.Errorf("team: %w", err)
		}
	}

	evidence, err := CanonicalNotificationDerivationEvidenceV1(payload.DerivationEvidence)
	if err != nil {
		return NotificationDeliveryV1{}, fmt.Errorf("derivation_evidence: %w", err)
	}
	payload.DerivationEvidence = evidence
	if evidence.Repository != payload.Repository {
		return NotificationDeliveryV1{}, fmt.Errorf("derivation_evidence names another repository")
	}
	if evidence.Source.Type != payload.SourceType || evidence.Source.EventID != payload.SourceEventID ||
		evidence.Source.CreatedAt != payload.SourceCreatedAt {
		return NotificationDeliveryV1{}, fmt.Errorf("derivation_evidence names another source event")
	}
	if evidence.Pins.Rule != payload.Rule || evidence.Pins.SubjectType != payload.SubjectType ||
		evidence.Pins.Subject != payload.Subject || evidence.Pins.Team != payload.Team ||
		evidence.Pins.TargetRef != payload.TargetRef {
		return NotificationDeliveryV1{}, fmt.Errorf("derivation_evidence does not commit to this delivery")
	}
	ruleRevision, err := NotificationRuleRevisionV1(evidence.Pins)
	if err != nil {
		return NotificationDeliveryV1{}, err
	}
	if payload.RuleRevision != ruleRevision {
		return NotificationDeliveryV1{}, fmt.Errorf("rule_revision is not the digest of derivation_evidence.pins")
	}
	key, err := NotificationIdempotencyKeyV1(payload.Recipient, payload.SourceEventID, ruleRevision, payload.Channel)
	if err != nil {
		return NotificationDeliveryV1{}, err
	}
	if payload.IdempotencyKey != key {
		return NotificationDeliveryV1{}, fmt.Errorf("idempotency_key does not recompute from recipient, source event, rule revision, and channel")
	}
	return payload, nil
}

// ValidateNotificationDelivery reports whether a delivery is valid and already
// canonical.
func ValidateNotificationDelivery(payload NotificationDeliveryV1) error {
	canonical, err := CanonicalNotificationDeliveryV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("notification delivery is not canonically ordered")
	}
	return nil
}

// CanonicalNotificationDeliverPayload validates a notification/deliver envelope
// together with its typed value and returns the canonical value bytes.
//
// createdAt is the outer signed instant of the inner rumor. A delivery may not
// claim to have been derived from a source that had not happened yet.
func CanonicalNotificationDeliverPayload(operation *Operation, createdAt int64) (NotificationDeliveryV1, json.RawMessage, error) {
	if operation == nil {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("operation is nil")
	}
	if operation.Domain != DomainNotification || operation.Op != OpNotificationDeliver {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("operation %q is not a notification delivery", operation.Op)
	}
	if createdAt <= 0 {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("notification deliveries require a positive created_at")
	}
	// A delivery points at a task; it is never itself a task mutation. Admitting
	// a task selector would create a second, unreduced meaning for fields the
	// task materializer owns.
	if operation.TaskID != "" || operation.BaseCheckpoint != "" || operation.Field != "" ||
		operation.ElementID != "" || len(operation.ObservedAdds) != 0 || operation.EdgeID != "" ||
		operation.Edge != nil {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("notification/deliver forbids task-only selectors")
	}
	if len(operation.Targets) != 0 {
		// Targets become public `a` tags. A delivery's subject is inside the
		// encrypted payload precisely so a relay cannot learn who is being told
		// about what.
		return NotificationDeliveryV1{}, nil, fmt.Errorf("notification/deliver forbids targets")
	}
	if operation.Workflow != "" || operation.WorkflowEventID != "" {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("notification/deliver forbids a workflow pin")
	}
	if operation.Import != nil {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("notification/deliver forbids import metadata")
	}
	if len(operation.Value) == 0 {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("notification/deliver requires value")
	}

	var payload NotificationDeliveryV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("decode notification delivery payload: %w", err)
	}
	canonical, err := CanonicalNotificationDeliveryV1(payload)
	if err != nil {
		return NotificationDeliveryV1{}, nil, err
	}
	if canonical.Repository != operation.Repository {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("delivery repository must equal the operation repository")
	}
	if canonical.DerivationEvidence.Pins.PolicyEventID != operation.PolicyEventID {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("delivery evidence pins another policy revision than the operation")
	}
	if canonical.SourceCreatedAt > createdAt {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("delivery precedes the source event it claims to derive from")
	}
	if canonical.DerivationEvidence.EvaluatedAt > createdAt {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("delivery was signed before it was derived")
	}

	encoded, err := json.Marshal(canonical)
	if err != nil {
		return NotificationDeliveryV1{}, nil, fmt.Errorf("encode notification delivery payload: %w", err)
	}
	return canonical, encoded, nil
}

// DecodeNotificationDelivery strictly decodes the typed value of one
// notification/deliver operation. createdAt is the outer signed instant.
func DecodeNotificationDelivery(operation Operation, createdAt int64) (NotificationDeliveryV1, error) {
	local := operation
	payload, _, err := CanonicalNotificationDeliverPayload(&local, createdAt)
	return payload, err
}

// BuildNotificationDeliverOperation assembles the inner kind-1900 operation for
// one delivery. The caller signs it and wraps it; nothing here publishes.
func BuildNotificationDeliverOperation(delivery NotificationDeliveryV1, policy, grantEventID string) (Operation, error) {
	canonical, err := CanonicalNotificationDeliveryV1(delivery)
	if err != nil {
		return Operation{}, err
	}
	if err := validatePolicyCoordinate(policy, canonical.Repository); err != nil {
		return Operation{}, fmt.Errorf("policy: %w", err)
	}
	if grantEventID != "" && !lowerHexID(grantEventID) {
		return Operation{}, fmt.Errorf("grant must be a lowercase event ID")
	}
	value, err := json.Marshal(canonical)
	if err != nil {
		return Operation{}, fmt.Errorf("encode notification delivery payload: %w", err)
	}
	return Operation{
		Schema:        SchemaOperationV1,
		Domain:        DomainNotification,
		Op:            OpNotificationDeliver,
		Repository:    canonical.Repository,
		Policy:        policy,
		PolicyEventID: canonical.DerivationEvidence.Pins.PolicyEventID,
		Grant:         grantEventID,
		Value:         value,
	}, nil
}

// validateNotificationSubject enforces the grammar each subject type requires.
func validateNotificationSubject(subjectType NotificationSubjectTypeV1, subject string) error {
	switch subjectType {
	case NotificationSubjectTask, NotificationSubjectViewTask:
		if !validIdentifier(subject) {
			return fmt.Errorf("subject must be a canonical task identifier")
		}
	case NotificationSubjectProject:
		if _, _, _, _, err := ParseProjectCoordinate(subject); err != nil {
			return fmt.Errorf("subject: %w", err)
		}
	case NotificationSubjectGrant:
		if !lowerHexID(subject) {
			return fmt.Errorf("subject must be a lowercase grant event ID")
		}
	case NotificationSubjectIntake:
		if _, _, _, err := ParseIntakeRequestCoordinate(subject); err != nil {
			return fmt.Errorf("subject: %w", err)
		}
	default:
		return fmt.Errorf("unknown notification subject type %q", subjectType)
	}
	return nil
}

// notificationRuleSubjects is the frozen rule/subject pairing. A rule that could
// be about anything would make a mute meaningless: you cannot silence a subject
// you cannot name.
var notificationRuleSubjects = map[NotificationRuleV1]NotificationSubjectTypeV1{
	NotificationRuleTaskAssigned:              NotificationSubjectTask,
	NotificationRuleTaskCommentCreated:        NotificationSubjectTask,
	NotificationRuleViewTaskEntered:           NotificationSubjectViewTask,
	NotificationRuleViewTaskLeft:              NotificationSubjectViewTask,
	NotificationRuleProjectHealthUpdate:       NotificationSubjectProject,
	NotificationRuleGrantChanged:              NotificationSubjectGrant,
	NotificationRuleIntakeSLAResponseBreach:   NotificationSubjectIntake,
	NotificationRuleIntakeSLAResolutionBreach: NotificationSubjectIntake,
	NotificationRuleCustomerSLAResponseBreach:        NotificationSubjectIntake,
	NotificationRuleCustomerSLAResolutionBreach:      NotificationSubjectIntake,
	NotificationRuleCustomerSLAResponseApproaching:   NotificationSubjectIntake,
	NotificationRuleCustomerSLAResolutionApproaching: NotificationSubjectIntake,
}

// NotificationRuleSubjectType returns the subject type a rule is always about.
func NotificationRuleSubjectType(rule NotificationRuleV1) (NotificationSubjectTypeV1, bool) {
	subjectType, ok := notificationRuleSubjects[rule]
	return subjectType, ok
}

// NotificationRuleSourceType returns the source family a rule always derives
// from. View membership rules are caused by whichever operation moved the task,
// so they are reported under that operation's own source type.
var notificationRuleSources = map[NotificationRuleV1][]NotificationSourceTypeV1{
	NotificationRuleTaskAssigned:              {NotificationSourceTask},
	NotificationRuleTaskCommentCreated:        {NotificationSourceComment},
	NotificationRuleViewTaskEntered:           {NotificationSourceTask, NotificationSourceComment},
	NotificationRuleViewTaskLeft:              {NotificationSourceTask, NotificationSourceComment},
	NotificationRuleProjectHealthUpdate:       {NotificationSourceProjectHealth},
	NotificationRuleGrantChanged:              {NotificationSourceSecurity},
	NotificationRuleIntakeSLAResponseBreach:   {NotificationSourceIntakeSLATimer},
	NotificationRuleIntakeSLAResolutionBreach: {NotificationSourceIntakeSLATimer},
	NotificationRuleCustomerSLAResponseBreach:        {NotificationSourceCustomerSLATimer},
	NotificationRuleCustomerSLAResolutionBreach:      {NotificationSourceCustomerSLATimer},
	NotificationRuleCustomerSLAResponseApproaching:   {NotificationSourceCustomerSLATimer},
	NotificationRuleCustomerSLAResolutionApproaching: {NotificationSourceCustomerSLATimer},
}

// NotificationRuleSourceTypes returns the sorted source families a rule may be
// derived from.
func NotificationRuleSourceTypes(rule NotificationRuleV1) []NotificationSourceTypeV1 {
	sources := notificationRuleSources[rule]
	out := append([]NotificationSourceTypeV1(nil), sources...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func validateNotificationRuleSubjectAgreement(rule NotificationRuleV1, subjectType NotificationSubjectTypeV1) error {
	expected, ok := notificationRuleSubjects[rule]
	if !ok {
		return fmt.Errorf("unknown notification rule %q", rule)
	}
	if expected != subjectType {
		return fmt.Errorf("rule %q is always about a %s subject, not a %s", rule, expected, subjectType)
	}
	return nil
}

func validateNotificationRuleSourceAgreement(rule NotificationRuleV1, sourceType NotificationSourceTypeV1) error {
	for _, allowed := range notificationRuleSources[rule] {
		if allowed == sourceType {
			return nil
		}
	}
	if !rule.Valid() {
		return fmt.Errorf("unknown notification rule %q", rule)
	}
	return fmt.Errorf("rule %q cannot derive from source type %q", rule, sourceType)
}

func sortedUniqueReasons(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > MaxNotificationEvidenceReasons {
		return nil, fmt.Errorf("at most %d reason codes are allowed", MaxNotificationEvidenceReasons)
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	for index, value := range out {
		if !notificationReasonCode(value) {
			return nil, fmt.Errorf("reason %q is not a stable lowercase reason code", value)
		}
		if index > 0 && out[index-1] == value {
			return nil, fmt.Errorf("reason %q is repeated", value)
		}
	}
	return out, nil
}

// notificationReasonCode bounds a stable machine-readable reason code. Callers
// branch on these; a free-text message would make that impossible.
func notificationReasonCode(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-':
			if index == 0 || index == len(value)-1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
