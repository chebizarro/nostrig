package notification

import (
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	"github.com/chebizarro/nostrig/internal/search"
)

// evaluatedAt is 2026-03-08T09:30:00Z. Every instant below is derived from it
// explicitly; nothing in these tests reads a clock, for the same reason the
// evaluator does not.
var evaluatedAt = time.Date(2026, 3, 8, 9, 30, 0, 0, time.UTC).Unix()

const sourceCreatedAt = 1772957400

type fixture struct {
	owner        string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	project      string
	otherProject string

	alice string
	bob   string
	carol string

	sourceEventID  string
	visibility     string
	preferenceID   string
	grantID        string
	viewEventID    string
	intentEventID  string
	viewCoordinate string
	view           protocol.SavedViewV1
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	f := fixture{
		owner:         strings.Repeat("a", 64),
		alice:         strings.Repeat("b", 64),
		bob:           strings.Repeat("c", 64),
		carol:         strings.Repeat("d", 64),
		sourceEventID: strings.Repeat("e", 64),
		policyEvent:   strings.Repeat("f", 64),
		visibility:    strings.Repeat("0", 64),
		preferenceID:  strings.Repeat("1", 64),
		grantID:       strings.Repeat("2", 64),
		viewEventID:   strings.Repeat("3", 64),
		intentEventID: strings.Repeat("4", 64),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	if f.project, err = protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "apollo"); err != nil {
		t.Fatal(err)
	}
	if f.otherProject, err = protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "borealis"); err != nil {
		t.Fatal(err)
	}
	// The subscribed view belongs to the subscriber: a personal view is the
	// smallest complete example, and the membership evidence below is computed
	// by the saved-view evaluator itself rather than written down here.
	if f.viewCoordinate, err = protocol.SavedViewCoordinate(f.bob, protocol.ViewScopePersonal, f.repository, "my-work"); err != nil {
		t.Fatal(err)
	}
	f.view, err = protocol.CanonicalSavedViewV1(protocol.SavedViewV1{
		Schema:         protocol.SchemaSavedViewV1,
		Repository:     f.repository,
		Scope:          protocol.ViewScopePersonal,
		ScopeToken:     f.repository,
		ID:             "my-work",
		ViewCoordinate: f.viewCoordinate,
		Action:         protocol.SavedViewActionCreate,
		Owner:          f.bob,
		Visibility:     protocol.ViewVisibilityPersonal,
		Policy:         f.policy,
		PolicyEventID:  f.policyEvent,
		Name:           "My work",
		TimeZone:       "America/Vancouver",
		Display: &protocol.ViewDisplayV1{
			Layout:  protocol.ViewLayoutList,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus},
			Density: protocol.ViewDensityComfortable,
		},
		Filter: &protocol.ViewExpressionV1{
			Kind: protocol.ViewNodePredicate,
			Predicate: &protocol.ViewPredicateV1{
				Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
			},
		},
	})
	if err != nil {
		t.Fatalf("test view is not valid: %v", err)
	}
	return f
}

// preferences builds a canonical preference document for one principal: enabled,
// one immediate inbox route, and whatever the caller adds.
func (f fixture) preferences(t *testing.T, principal string, mutate func(*protocol.NotificationPreferencesV1)) protocol.NotificationPreferencesV1 {
	t.Helper()
	payload := protocol.NotificationPreferencesV1{
		Schema:        protocol.SchemaNotificationPreferencesV1,
		Repository:    f.repository,
		Owner:         principal,
		Action:        protocol.NotificationPreferenceActionSet,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		Enabled:       true,
		Routes: []protocol.NotificationRouteV1{{
			Channel:  protocol.NotificationChannelInbox,
			Enabled:  true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
	}
	if mutate != nil {
		mutate(&payload)
	}
	canonical, err := protocol.CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		t.Fatalf("test preferences are not valid: %v", err)
	}
	return canonical
}

// recipient describes one candidate recipient. A nil mutator means the
// principal has published nothing and the virtual default applies.
func (f fixture) recipient(t *testing.T, principal string, mutate func(*protocol.NotificationPreferencesV1)) RecipientFacts {
	t.Helper()
	facts := RecipientFacts{
		Principal:          principal,
		SourceVisibility:   Visibility{Readable: true, Complete: true},
		CurrentVisibility:  Visibility{Readable: true, Complete: true},
		VisibilityRevision: f.visibility,
	}
	if mutate != nil {
		preferences := f.preferences(t, principal, mutate)
		facts.Preferences = &preferences
		facts.PreferenceEventID = f.preferenceID
	}
	return facts
}

// input is a complete, valid derivation question with an assignee change as its
// source. Every test narrows it rather than assembling one from nothing.
func (f fixture) input(recipients ...RecipientFacts) EvaluationInput {
	return EvaluationInput{
		Repository:  f.repository,
		Policy:      PolicyPin{Coordinate: f.policy, EventID: f.policyEvent},
		EvaluatedAt: evaluatedAt,
		Source: SourceEvent{
			Type:       protocol.NotificationSourceTask,
			EventID:    f.sourceEventID,
			CreatedAt:  sourceCreatedAt,
			Signer:     f.alice,
			ActorRoot:  f.alice,
			Authorized: true,
			Team:       f.team,
			Task: &TaskTransition{
				TaskID:        "task-1",
				Complete:      true,
				AssigneeAfter: f.bob,
			},
		},
		Facts: Facts{Complete: true, Recipients: recipients},
	}
}

// membershipDelta computes real manifest.view-membership-delta.v1 evidence with
// the saved-view reference evaluator.
//
// The delta is never hand-written in these tests. The whole point of the r2y
// boundary is that notification derivation consumes evidence somebody else
// produced; a fabricated delta would test the consumption of a shape rather
// than of an answer.
func (f fixture) membershipDelta(t *testing.T, before, after map[string]string) savedview.MembershipDelta {
	t.Helper()
	side := func(generation string, statuses map[string]string, at int64) savedview.EvaluationInput {
		tasks := make([]savedview.TaskFact, 0, len(statuses))
		for id, status := range statuses {
			state := protocol.TaskStateV3{
				ID: id, Title: id, Status: status, StatusCategory: protocol.StatusUnstarted,
			}
			document, err := search.Build(state.Title, state.Description, state.Design, state.Notes, nil)
			if err != nil {
				t.Fatal(err)
			}
			tasks = append(tasks, savedview.TaskFact{
				TaskID: id, State: state, Document: document, TextComplete: true, Complete: true,
			})
		}
		return savedview.EvaluationInput{
			View: f.view, ViewEventID: f.viewEventID, EvaluatedAt: at,
			Facts: savedview.FactSnapshot{
				Repository: f.repository, GenerationID: generation, Tasks: tasks,
				Projects: savedview.ScopeFacts{Complete: true},
				Cycles:   savedview.ScopeFacts{Complete: true},
				Teams:    savedview.ScopeFacts{Complete: true},
				Graph:    savedview.GraphFacts{Complete: true},
			},
		}
	}
	delta, err := savedview.EvaluateMembershipDelta(
		side("gen-1", before, sourceCreatedAt-1),
		side("gen-2", after, sourceCreatedAt),
	)
	if err != nil {
		t.Fatalf("membership delta: %v", err)
	}
	return delta
}

func (f fixture) viewTransition(t *testing.T, delta savedview.MembershipDelta) ViewTransitionFact {
	t.Helper()
	return ViewTransitionFact{
		Owner:          f.bob,
		IntentEventID:  f.intentEventID,
		ViewCoordinate: f.viewCoordinate,
		ViewEventID:    f.viewEventID,
		TargetType:     protocol.ViewTargetPrincipal,
		Delta:          delta,
	}
}

func mustEvaluate(t *testing.T, input EvaluationInput) EvaluationResult {
	t.Helper()
	result, err := Evaluate(input)
	if err != nil {
		t.Fatalf("evaluation failed: %v", err)
	}
	return result
}

func candidateRules(result EvaluationResult) []string {
	out := make([]string, 0, len(result.Candidates))
	for _, candidate := range result.Candidates {
		out = append(out, candidate.Recipient[:4]+"/"+string(candidate.Rule)+"/"+candidate.Subject)
	}
	return out
}

func omissionReasons(result EvaluationResult) []string {
	out := make([]string, 0, len(result.Omissions))
	for _, omission := range result.Omissions {
		out = append(out, omission.Reason)
	}
	return out
}
