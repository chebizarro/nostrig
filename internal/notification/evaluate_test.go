package notification

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// A new assignee is told; nobody else is, and no other rule fires.
func TestAssigneeChangeNotifiesTheNewAssignee(t *testing.T) {
	f := newFixture(t)
	input := f.input(f.recipient(t, f.bob, nil), f.recipient(t, f.carol, nil))
	result := mustEvaluate(t, input)

	if got := candidateRules(result); !reflect.DeepEqual(got, []string{f.bob[:4] + "/task-assigned/task-1"}) {
		t.Fatalf("candidates = %v", got)
	}
	candidate := result.Candidates[0]
	if candidate.Channel != protocol.NotificationChannelInbox || candidate.TargetRef != "" {
		t.Fatalf("default routing = %s/%s", candidate.Channel, candidate.TargetRef)
	}
	if candidate.SubjectType != protocol.NotificationSubjectTask || candidate.Team != f.team {
		t.Fatalf("subject = %s/%s team = %s", candidate.SubjectType, candidate.Subject, candidate.Team)
	}
	// The recipient with no signed preferences was derived under the virtual
	// default, and the evidence says so rather than leaving a field blank.
	if candidate.Evidence.Pins.PreferenceEventID != "" || len(candidate.Evidence.Pins.PreferenceDigest) != 64 {
		t.Fatalf("default preference pins = %+v", candidate.Evidence.Pins)
	}
}

// Clearing an assignee, or setting the one already there, tells nobody. There
// is no principal an unassignment is about.
func TestAssigneeClearAndNoOpNotifyNobody(t *testing.T) {
	f := newFixture(t)
	for name, mutate := range map[string]func(*TaskTransition){
		"cleared":   func(task *TaskTransition) { task.AssigneeBefore = f.bob; task.AssigneeAfter = "" },
		"unchanged": func(task *TaskTransition) { task.AssigneeBefore = f.bob; task.AssigneeAfter = f.bob },
	} {
		t.Run(name, func(t *testing.T) {
			input := f.input(f.recipient(t, f.bob, nil))
			mutate(input.Source.Task)
			if result := mustEvaluate(t, input); len(result.Candidates) != 0 {
				t.Fatalf("candidates = %v", candidateRules(result))
			}
		})
	}
}

// Assigning yourself is not news. The comparison is between resolved root
// principals, so acting from a delegated device does not notify you either.
func TestSelfNotificationIsSuppressed(t *testing.T) {
	f := newFixture(t)
	input := f.input(f.recipient(t, f.bob, nil))
	input.Source.ActorRoot = f.bob
	input.Source.Signer = strings.Repeat("9", 64)

	result := mustEvaluate(t, input)
	if len(result.Candidates) != 0 {
		t.Fatalf("candidates = %v", candidateRules(result))
	}
	if got := omissionReasons(result); !reflect.DeepEqual(got, []string{OmissionSelf}) {
		t.Fatalf("omissions = %v", got)
	}
}

// A comment notifies the people who subscribed to that task and nobody else.
// Corrections and notes are deliberately silent: an edit is a change to
// something the subscriber was already told about, and a note is not a
// conversation.
func TestCommentNotifiesSubscribersOnly(t *testing.T) {
	f := newFixture(t)
	subscribe := func(payload *protocol.NotificationPreferencesV1) {
		payload.TaskSubscriptions = []string{"task-1"}
	}
	base := func() EvaluationInput {
		input := f.input(
			f.recipient(t, f.bob, subscribe),
			f.recipient(t, f.carol, nil),
		)
		input.Source.Type = protocol.NotificationSourceComment
		input.Source.Task = nil
		input.Source.Comment = &CommentFact{
			TaskID: "task-1", Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		}
		return input
	}

	result := mustEvaluate(t, base())
	if got := candidateRules(result); !reflect.DeepEqual(got, []string{f.bob[:4] + "/task-comment-created/task-1"}) {
		t.Fatalf("candidates = %v", got)
	}

	for name, mutate := range map[string]func(*CommentFact){
		"edit":   func(c *CommentFact) { c.Action = protocol.CommentActionEdit },
		"delete": func(c *CommentFact) { c.Action = protocol.CommentActionDelete },
		"note":   func(c *CommentFact) { c.Mode = protocol.CommentModeNote },
	} {
		t.Run(name, func(t *testing.T) {
			input := base()
			mutate(input.Source.Comment)
			if result := mustEvaluate(t, input); len(result.Candidates) != 0 {
				t.Fatalf("candidates = %v", candidateRules(result))
			}
		})
	}
}

// Mentions are deferred, and the deferral is structural rather than a decision
// somebody could quietly revisit: there is no comment body in the facts at all,
// so no rule could inspect one even by accident.
func TestMentionsAreDeferredStructurally(t *testing.T) {
	for _, field := range reflect.VisibleFields(reflect.TypeOf(CommentFact{})) {
		switch field.Name {
		case "TaskID", "Action", "Mode":
		default:
			t.Fatalf("comment facts grew a %q field; a mention grammar is a separate, deliberate decision", field.Name)
		}
	}
	for _, rule := range protocol.NotificationRules() {
		if strings.Contains(string(rule), "mention") {
			t.Fatalf("rule %q exists without a frozen mention grammar", rule)
		}
	}
}

// Membership evidence produced by the saved-view evaluator becomes one
// notification per transition, and entering and leaving are different rules.
func TestViewMembershipTransitionsNotifyTheSubscriber(t *testing.T) {
	f := newFixture(t)
	delta := f.membershipDelta(t,
		map[string]string{"task-1": "todo", "task-2": "done", "task-3": "todo"},
		map[string]string{"task-1": "done", "task-2": "todo", "task-3": "todo"},
	)
	if !reflect.DeepEqual(delta.Entered, []string{"task-2"}) || !reflect.DeepEqual(delta.Left, []string{"task-1"}) {
		t.Fatalf("delta entered=%v left=%v", delta.Entered, delta.Left)
	}

	input := f.input(f.recipient(t, f.bob, nil))
	input.Facts.ViewTransitions = []ViewTransitionFact{f.viewTransition(t, delta)}
	result := mustEvaluate(t, input)

	// Candidates are ordered by the frozen key components -- recipient, source
	// event, rule revision, channel, target, subject -- so the rule revision
	// digest decides the order between two rules. The set is what this test is
	// about; the ordering contract has its own test.
	got := candidateRules(result)
	sort.Strings(got)
	want := []string{
		f.bob[:4] + "/task-assigned/task-1",
		f.bob[:4] + "/view-task-entered/task-2",
		f.bob[:4] + "/view-task-left/task-1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
	for _, candidate := range result.Candidates {
		if candidate.SubjectType != protocol.NotificationSubjectViewTask {
			continue
		}
		pins := candidate.Evidence.Pins
		if pins.ViewCoordinate != f.viewCoordinate || pins.ViewEventID != f.viewEventID ||
			pins.ViewIntentEventID != f.intentEventID || pins.MembershipDeltaDigest != delta.Digest {
			t.Fatalf("view pins = %+v", pins)
		}
	}
}

// One source event, one recipient, one channel, two transitions: the frozen
// four-field key must still name two different notifications, or one of them
// silently disappears.
func TestTwoViewTransitionsDoNotShareAnIdempotencyKey(t *testing.T) {
	f := newFixture(t)
	delta := f.membershipDelta(t,
		map[string]string{"task-1": "done", "task-2": "done"},
		map[string]string{"task-1": "todo", "task-2": "todo"},
	)
	input := f.input(f.recipient(t, f.bob, nil))
	input.Source.Task.AssigneeAfter = ""
	input.Facts.ViewTransitions = []ViewTransitionFact{f.viewTransition(t, delta)}

	result := mustEvaluate(t, input)
	if len(result.Candidates) != 2 {
		t.Fatalf("candidates = %v", candidateRules(result))
	}
	if result.Candidates[0].IdempotencyKey == result.Candidates[1].IdempotencyKey {
		t.Fatal("two transitions in one delta collided into one idempotency key")
	}
}

// Two routes on one channel differ only by where they point. Without the target
// in the rule commitment they would produce one key for two deliveries.
func TestTwoRoutesOnOneChannelDoNotShareAnIdempotencyKey(t *testing.T) {
	f := newFixture(t)
	input := f.input(f.recipient(t, f.bob, func(payload *protocol.NotificationPreferencesV1) {
		payload.Routes = []protocol.NotificationRouteV1{
			{Channel: protocol.NotificationChannelWebhook, TargetRef: "ops/primary", Enabled: true,
				Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}},
			{Channel: protocol.NotificationChannelWebhook, TargetRef: "ops/secondary", Enabled: true,
				Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}},
		}
	}))
	result := mustEvaluate(t, input)
	if len(result.Candidates) != 2 {
		t.Fatalf("candidates = %d", len(result.Candidates))
	}
	if result.Candidates[0].IdempotencyKey == result.Candidates[1].IdempotencyKey {
		t.Fatal("two routes on one channel collided into one idempotency key")
	}
}

// A subscription aimed at a Slack channel is a valid intent this workstream
// cannot resolve. It is reported as an omission rather than dropped, so nothing
// looks like it simply did not happen.
func TestSlackPreferenceRouteProducesCandidate(t *testing.T) {
	f := newFixture(t)
	input := f.input(f.recipient(t, f.bob, func(payload *protocol.NotificationPreferencesV1) {
		payload.Routes = []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelSlack, TargetRef: "ops/alerts", Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}}
	}))
	result := mustEvaluate(t, input)
	if len(result.Candidates) != 1 || result.Candidates[0].Channel != protocol.NotificationChannelSlack || result.Candidates[0].TargetRef != "ops/alerts" {
		t.Fatalf("candidates=%#v", result.Candidates)
	}
}

func TestSlackChannelSubscriptionIsAnOmission(t *testing.T) {
	f := newFixture(t)
	delta := f.membershipDelta(t,
		map[string]string{"task-2": "done"},
		map[string]string{"task-2": "todo"},
	)
	transition := f.viewTransition(t, delta)
	transition.TargetType = protocol.ViewTargetSlackChannel
	transition.ChannelRef = "ops/alerts"

	input := f.input(f.recipient(t, f.bob, nil))
	input.Source.Task.AssigneeAfter = ""
	input.Facts.ViewTransitions = []ViewTransitionFact{transition}

	result := mustEvaluate(t, input)
	if len(result.Candidates) != 0 {
		t.Fatalf("candidates = %v", candidateRules(result))
	}
	if got := omissionReasons(result); !reflect.DeepEqual(got, []string{OmissionUnsupportedTarget}) {
		t.Fatalf("omissions = %v", got)
	}
}

// A project health update reaches the people who follow that project.
func TestProjectHealthNotifiesFollowers(t *testing.T) {
	f := newFixture(t)
	input := f.input(
		f.recipient(t, f.bob, func(payload *protocol.NotificationPreferencesV1) {
			payload.ProjectFollows = []string{f.project}
		}),
		f.recipient(t, f.carol, func(payload *protocol.NotificationPreferencesV1) {
			payload.ProjectFollows = []string{f.otherProject}
		}),
	)
	input.Source.Type = protocol.NotificationSourceProjectHealth
	input.Source.Task = nil
	input.Source.ProjectHealth = &ProjectHealthFact{Project: f.project, ProjectEventID: f.policyEvent}

	result := mustEvaluate(t, input)
	if got := candidateRules(result); !reflect.DeepEqual(got, []string{f.bob[:4] + "/project-health-updated/" + f.project}) {
		t.Fatalf("candidates = %v", got)
	}
}

// A grant change tells the principal whose authority moved -- and the principal
// comes from the projection, never from a field the operation's signer chose.
func TestGrantChangeNotifiesTheAffectedPrincipal(t *testing.T) {
	f := newFixture(t)
	input := f.input(f.recipient(t, f.bob, nil))
	input.Source.Type = protocol.NotificationSourceSecurity
	input.Source.Task = nil
	input.Source.Grant = &GrantTransition{
		GrantID: f.grantID, Team: f.team, Principal: f.bob, Changed: true, Complete: true,
	}

	result := mustEvaluate(t, input)
	if got := candidateRules(result); !reflect.DeepEqual(got, []string{f.bob[:4] + "/grant-changed/" + f.grantID}) {
		t.Fatalf("candidates = %v", got)
	}

	input.Source.Grant.Changed = false
	if result := mustEvaluate(t, input); len(result.Candidates) != 0 {
		t.Fatalf("an unchanged grant notified %v", candidateRules(result))
	}
}

// The precedence is frozen: visibility, then self, then the master switch, then
// mutes, then routes, then schedules. Each row here is the first rule that
// stops the notification, and only that one is reported.
func TestPreferencePrecedenceTruthTable(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name    string
		mutate  func(*EvaluationInput, *RecipientFacts)
		reasons []string
	}{
		{
			name: "unreadable at the source instant",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.SourceVisibility = Visibility{Readable: false, Complete: true}
			},
			reasons: []string{OmissionNotVisible},
		},
		{
			name: "removed from the scope since",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.CurrentVisibility = Visibility{Readable: false, Complete: true}
			},
			reasons: []string{OmissionNotVisible},
		},
		{
			name:    "master switch off",
			mutate:  func(_ *EvaluationInput, r *RecipientFacts) { r.Preferences.Enabled = false; r.Preferences.Routes = nil },
			reasons: []string{OmissionPreferencesDisabled},
		},
		{
			name: "task muted",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.Preferences.Mutes = []protocol.NotificationMuteV1{{SubjectType: protocol.NotificationMuteTask, Subject: "task-1"}}
			},
			reasons: []string{OmissionMuted},
		},
		{
			name: "actor muted",
			mutate: func(input *EvaluationInput, r *RecipientFacts) {
				r.Preferences.Mutes = []protocol.NotificationMuteV1{{SubjectType: protocol.NotificationMuteActor, Subject: input.Source.ActorRoot}}
			},
			reasons: []string{OmissionMuted},
		},
		{
			name: "everything muted",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.Preferences.Mutes = []protocol.NotificationMuteV1{{SubjectType: protocol.NotificationMuteAll}}
			},
			reasons: []string{OmissionMuted},
		},
		{
			name: "mute names another rule",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.Preferences.Mutes = []protocol.NotificationMuteV1{{
					SubjectType: protocol.NotificationMuteAll,
					Rules:       []protocol.NotificationRuleV1{protocol.NotificationRuleGrantChanged},
				}}
			},
			reasons: nil,
		},
		{
			name: "route switched off",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.Preferences.Routes[0].Enabled = false
			},
			reasons: []string{OmissionRouteDisabled},
		},
		{
			name: "no route covers the rule",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.Preferences.Routes[0].Rules = []protocol.NotificationRuleV1{protocol.NotificationRuleGrantChanged}
			},
			reasons: []string{OmissionNoMatchingRoute},
		},
		{
			name: "paused",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				r.Preferences.Routes[0].Schedule = protocol.NotificationScheduleV1{Mode: protocol.NotificationSchedulePaused}
			},
			reasons: []string{OmissionSchedulePaused},
		},
		{
			name: "declared daily, not executed",
			mutate: func(_ *EvaluationInput, r *RecipientFacts) {
				minute := int32(540)
				r.Preferences.Routes[0].Schedule = protocol.NotificationScheduleV1{
					Mode: protocol.NotificationScheduleDaily, TimeZone: "America/Vancouver", Minute: &minute,
				}
			},
			reasons: []string{OmissionScheduleNotSupported},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recipient := f.recipient(t, f.bob, func(*protocol.NotificationPreferencesV1) {})
			input := f.input()
			testCase.mutate(&input, &recipient)
			if recipient.Preferences != nil {
				canonical, err := protocol.CanonicalNotificationPreferencesV1(*recipient.Preferences)
				if err != nil {
					t.Fatalf("mutated preferences are not valid: %v", err)
				}
				recipient.Preferences = &canonical
			}
			input.Facts.Recipients = []RecipientFacts{recipient}

			result := mustEvaluate(t, input)
			if testCase.reasons == nil {
				if len(result.Candidates) != 1 || len(result.Omissions) != 0 {
					t.Fatalf("candidates = %v omissions = %v", candidateRules(result), omissionReasons(result))
				}
				return
			}
			if len(result.Candidates) != 0 {
				t.Fatalf("candidates = %v", candidateRules(result))
			}
			if got := omissionReasons(result); !reflect.DeepEqual(got, testCase.reasons) {
				t.Fatalf("omissions = %v, want %v", got, testCase.reasons)
			}
		})
	}
}

// Incomplete evidence produces nothing at all -- not a partial answer with a
// warning attached. A caller that published the candidates it did get would
// leave the ones it missed to nobody.
func TestIncompleteEvidenceProducesNoCandidates(t *testing.T) {
	f := newFixture(t)
	cases := map[string]struct {
		mutate func(*EvaluationInput)
		reason string
	}{
		"unsettled recipient enumeration": {
			mutate: func(input *EvaluationInput) {
				input.Facts.Complete = false
				input.Facts.Reasons = []string{"open-coverage-gaps"}
			},
			reason: ReasonFactsIncomplete,
		},
		"unauthorized source": {
			mutate: func(input *EvaluationInput) { input.Source.Authorized = false },
			reason: ReasonSourceUnauthorized,
		},
		"unsettled task projection": {
			mutate: func(input *EvaluationInput) { input.Source.Task.Complete = false },
			reason: ReasonSourceFactsIncomplete,
		},
		"recipient never described": {
			mutate: func(input *EvaluationInput) { input.Facts.Recipients = nil },
			reason: ReasonRecipientFactsMissing,
		},
		"visibility undecided": {
			mutate: func(input *EvaluationInput) {
				input.Facts.Recipients[0].CurrentVisibility = Visibility{Readable: true, Complete: false}
			},
			reason: ReasonVisibilityIncomplete,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			input := f.input(f.recipient(t, f.bob, nil))
			testCase.mutate(&input)

			result, err := Evaluate(input)
			if !errors.Is(err, ErrIncompleteEvidence) {
				t.Fatalf("err = %v, want incomplete evidence", err)
			}
			if len(result.Candidates) != 0 || len(result.Omissions) != 0 {
				t.Fatalf("an incomplete run produced %d candidates and %d omissions",
					len(result.Candidates), len(result.Omissions))
			}
			if result.Evidence.Complete {
				t.Fatal("incomplete evidence claims to be complete")
			}
			if !contains(result.Evidence.IncompleteReasons, testCase.reason) {
				t.Fatalf("reasons = %v, want %q", result.Evidence.IncompleteReasons, testCase.reason)
			}
		})
	}
}

// Membership evidence for a view somebody has since edited answers a different
// question. Attaching it to a source it was not computed against is a refusal,
// not a delta.
func TestMismatchedViewEvidenceIsRefused(t *testing.T) {
	f := newFixture(t)
	delta := f.membershipDelta(t,
		map[string]string{"task-2": "done"},
		map[string]string{"task-2": "todo"},
	)

	t.Run("delta computed against another view revision", func(t *testing.T) {
		transition := f.viewTransition(t, delta)
		transition.ViewEventID = strings.Repeat("7", 64)
		input := f.input(f.recipient(t, f.bob, nil))
		input.Facts.ViewTransitions = []ViewTransitionFact{transition}
		if _, err := Evaluate(input); err == nil {
			t.Fatal("a delta against another view revision was accepted")
		}
	})

	t.Run("delta attached to a source that cannot move membership", func(t *testing.T) {
		input := f.input(f.recipient(t, f.bob, nil))
		input.Source.Type = protocol.NotificationSourceSecurity
		input.Source.Task = nil
		input.Source.Grant = &GrantTransition{
			GrantID: f.grantID, Team: f.team, Principal: f.carol, Changed: true, Complete: true,
		}
		input.Facts.ViewTransitions = []ViewTransitionFact{f.viewTransition(t, delta)}

		result, err := Evaluate(input)
		if !errors.Is(err, ErrIncompleteEvidence) {
			t.Fatalf("err = %v", err)
		}
		if !contains(result.Evidence.IncompleteReasons, ReasonViewEvidenceMismatched) {
			t.Fatalf("reasons = %v", result.Evidence.IncompleteReasons)
		}
	})
}

// Two readers holding the same facts in different orders derive the same
// notifications, byte for byte, including every key and digest.
func TestEvaluationIsPermutationIndependent(t *testing.T) {
	f := newFixture(t)
	delta := f.membershipDelta(t,
		map[string]string{"task-1": "todo", "task-2": "done"},
		map[string]string{"task-1": "done", "task-2": "todo"},
	)
	subscribe := func(payload *protocol.NotificationPreferencesV1) {
		payload.ProjectFollows = []string{f.otherProject, f.project}
		payload.TaskSubscriptions = []string{"task-2", "task-1"}
	}
	build := func(recipients []RecipientFacts) EvaluationInput {
		input := f.input(recipients...)
		input.Facts.ViewTransitions = []ViewTransitionFact{f.viewTransition(t, delta)}
		return input
	}
	forward := []RecipientFacts{
		f.recipient(t, f.bob, subscribe),
		f.recipient(t, f.carol, subscribe),
	}
	reversed := []RecipientFacts{forward[1], forward[0]}

	first := mustEvaluate(t, build(forward))
	second := mustEvaluate(t, build(reversed))
	if !reflect.DeepEqual(first, second) {
		t.Fatal("two evaluations of one question in different fact orders disagree")
	}
	if first.Evidence.InputDigest != second.Evidence.InputDigest {
		t.Fatal("the input digest depends on fact arrival order")
	}
}

// The same evaluation run twice is the same answer. This is the property the
// dual-derivation architecture rests on: a client and a worker running this
// package over the same facts produce the same keys, so their results coalesce.
func TestEvaluationIsDeterministicAndRendersAValidDelivery(t *testing.T) {
	f := newFixture(t)
	input := f.input(f.recipient(t, f.bob, nil))

	first := mustEvaluate(t, input)
	second := mustEvaluate(t, input)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("two runs of one evaluation disagree")
	}

	delivery, err := first.Candidates[0].Delivery("fleet-notify-1")
	if err != nil {
		t.Fatalf("candidate does not render a valid delivery: %v", err)
	}
	if err := protocol.ValidateNotificationDelivery(delivery); err != nil {
		t.Fatalf("rendered delivery is not canonical: %v", err)
	}
	if delivery.IdempotencyKey != first.Candidates[0].IdempotencyKey {
		t.Fatal("rendering a delivery changed the idempotency key a client already derived")
	}
	// The worker identity is the only thing publication adds. Everything a
	// recipient dedupes on was decided by the pure evaluation.
	other, err := first.Candidates[0].Delivery("fleet-notify-2")
	if err != nil {
		t.Fatal(err)
	}
	if other.IdempotencyKey != delivery.IdempotencyKey {
		t.Fatal("two workers deriving one notification produced two keys")
	}
}

// A delivery carries identifiers and revisions. It never carries a title, a
// body, or any other renderable content: the wrap protects it in transit, but
// the relay that stores it forever should learn nothing from it either.
func TestDeliveryCarriesNoSourceContent(t *testing.T) {
	f := newFixture(t)
	result := mustEvaluate(t, f.input(f.recipient(t, f.bob, nil)))
	delivery, err := result.Candidates[0].Delivery("fleet-notify-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range reflect.VisibleFields(reflect.TypeOf(delivery)) {
		switch field.Name {
		case "Schema", "Repository", "Recipient", "WorkerIdentity", "SourceType", "SourceEventID",
			"SourceCreatedAt", "Rule", "RuleRevision", "Channel", "TargetRef", "SubjectType",
			"Subject", "Team", "IdempotencyKey", "DerivationEvidence":
		default:
			t.Fatalf("the delivery payload grew a %q field; source content belongs to the source", field.Name)
		}
	}
}

// Candidate order is the frozen key order: recipient, source event, rule
// revision, channel, target, subject. It is checked directly rather than
// inferred from a readable label, because a port has to reproduce this exact
// sequence to compare its output against a stored vector.
func TestCandidateOrderFollowsTheFrozenKeyComponents(t *testing.T) {
	f := newFixture(t)
	delta := f.membershipDelta(t,
		map[string]string{"task-1": "done", "task-2": "done"},
		map[string]string{"task-1": "todo", "task-2": "todo"},
	)
	input := f.input(f.recipient(t, f.bob, nil), f.recipient(t, f.carol, nil))
	input.Facts.ViewTransitions = []ViewTransitionFact{f.viewTransition(t, delta)}
	result := mustEvaluate(t, input)

	if len(result.Candidates) < 3 {
		t.Fatalf("candidates = %v", candidateRules(result))
	}
	for index := 1; index < len(result.Candidates); index++ {
		previous, current := result.Candidates[index-1], result.Candidates[index]
		key := func(c Candidate) []string {
			return []string{c.Recipient, c.SourceEventID, c.RuleRevision, string(c.Channel), c.TargetRef, c.Subject}
		}
		if !sortedBefore(key(previous), key(current)) {
			t.Fatalf("candidate %d does not follow candidate %d in key order", index, index-1)
		}
	}
}

func sortedBefore(left, right []string) bool {
	for index := range left {
		if left[index] != right[index] {
			return left[index] < right[index]
		}
	}
	return false
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
