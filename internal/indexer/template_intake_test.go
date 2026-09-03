package indexer

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
)

// The intake authorizer vouches for templates too, so one scenario can carry
// both families. Signer authority is exercised in internal/coordination.
func (a *intakeTestAuthorizer) DecideTemplate(context.Context, AuthorizedEvent, protocol.TemplateV1) (AuthorizationResult, error) {
	return a.decideWithEvidence()
}

// formTemplate is the owner-signed definition an intake request pins.
func (s *intakeScenario) formTemplate(t *testing.T, previous string, at time.Time) (*gonostr.Event, protocol.TemplateV1) {
	t.Helper()
	payload := protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: s.repository,
		TemplateID: "bug-report", Variant: protocol.TemplateVariantIntakeForm,
		Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
		Name: "Bug report",
		IntakeForm: &protocol.TemplateIntakeFormV1{Fields: []protocol.TemplateFormFieldV1{
			{Key: "severity", Name: "Severity", Type: protocol.TemplateFormFieldString,
				Required: true, Enum: []string{"high", "low"}},
			{Key: "regression", Name: "Regression", Type: protocol.TemplateFormFieldBoolean, Default: "false"},
		}},
	}
	canonical, err := protocol.CanonicalTemplateV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	event, err := nostrig.BuildTemplateEntityEvent(canonical, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(s.owner); err != nil {
		t.Fatal(err)
	}
	return event, canonical
}

// submitWithForm signs one outsider request that pins an exact form revision.
func (s *intakeScenario) submitWithForm(t *testing.T, templateEventID, severity string, at time.Time) (*gonostr.Event, string) {
	t.Helper()
	coordinate, err := protocol.TemplateCoordinate(s.ownerPub, s.repository, "bug-report")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: s.outsiderPub},
		Title:     "Login fails after upgrade",
		Form: protocol.IntakeFormV1{
			TemplateRef: coordinate, TemplateEventID: templateEventID,
			Fields: []protocol.IntakeFormFieldV1{{Key: "severity", Value: severity}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := nostrig.BuildIntakeRequestEntityEvent(payload, s.outsiderPub, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(s.outsider); err != nil {
		t.Fatal(err)
	}
	intakeCoordinate, err := protocol.IntakeRequestCoordinate(s.outsiderPub, s.repository, payload.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	return event, intakeCoordinate
}

// This is the boundary the intake workstream deliberately deferred: a submitted
// form is now validated against the definition it pinned, and the three
// outcomes stay distinct.
func TestIntakeFormConformanceAgainstThePinnedDefinition(t *testing.T) {
	s := newIntakeScenario(t)
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)

	definition, _ := s.formTemplate(t, "", s.at)
	ingestAll(t, idx, []*gonostr.Event{definition})

	conforming, conformingCoordinate := s.submitWithForm(t, definition.ID.Hex(), "high", s.at.Add(time.Minute))
	violating, violatingCoordinate := s.submitWithForm(t, definition.ID.Hex(), "catastrophic", s.at.Add(2*time.Minute))
	ingestAll(t, idx, []*gonostr.Event{conforming, violating})

	record := readIntakeTriage(t, store, s.repository, conformingCoordinate)
	if record.FormConformance == nil || record.FormConformance.Outcome != tasktemplate.FormComplete {
		t.Fatalf("conforming request = %#v", record.FormConformance)
	}
	if record.FormConformance.TemplateEventID != definition.ID.Hex() || record.FormConformance.AnswersDigest == "" {
		t.Fatalf("conformance evidence = %#v", record.FormConformance)
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("a proven conformance must not qualify the projection: %q", record.Completeness)
	}

	record = readIntakeTriage(t, store, s.repository, violatingCoordinate)
	if record.FormConformance == nil || record.FormConformance.Outcome != tasktemplate.FormInvalid {
		t.Fatalf("violating request = %#v", record.FormConformance)
	}
	if record.FormConformance.FieldKey != "severity" {
		t.Fatalf("invalid conformance must name its field: %#v", record.FormConformance)
	}
	// A badly filled form is not a disposition. The request is still admitted
	// and still listable: intake's promise is quarantine, never drop, and a
	// wrong answer must not be able to make a submission disappear.
	if record.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("an invalid form changed admission: %q", record.Disposition)
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("an invalid form is settled, not qualified: %q", record.Completeness)
	}
}

// A pin the index cannot resolve produces `incomplete` -- never a verdict, and
// never an answer borrowed from a different revision of the same coordinate.
// The template's later arrival releases exactly the requests waiting on it.
func TestIntakeFormConformanceNeverFallsBackToTheCurrentRevision(t *testing.T) {
	s := newIntakeScenario(t)
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)

	first, firstPayload := s.formTemplate(t, "", s.at)

	// The request pins the first revision, which has not arrived.
	request, coordinate := s.submitWithForm(t, first.ID.Hex(), "high", s.at.Add(time.Minute))
	ingestAll(t, idx, []*gonostr.Event{request})

	record := readIntakeTriage(t, store, s.repository, coordinate)
	if record.FormConformance == nil || record.FormConformance.Outcome != tasktemplate.FormIncomplete {
		t.Fatalf("unresolved pin = %#v", record.FormConformance)
	}
	if record.Completeness != indexstore.CompletenessPendingParents || record.Reason != indexstore.ReasonTemplateUnresolved {
		t.Fatalf("an unproven form must qualify the projection: completeness=%q reason=%q", record.Completeness, record.Reason)
	}

	// A *second* revision of the same coordinate arrives first. It would accept
	// the answer, but it is not the revision the requester read, so conformance
	// must stay unproven rather than borrow its verdict.
	successorPayload := firstPayload
	successorPayload.PreviousEventID = first.ID.Hex()
	successorPayload.Name = "Bug report v2"
	canonical, err := protocol.CanonicalTemplateV1(successorPayload)
	if err != nil {
		t.Fatal(err)
	}
	successor, err := nostrig.BuildTemplateEntityEvent(canonical, s.at.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := successor.Sign(s.owner); err != nil {
		t.Fatal(err)
	}
	ingestAll(t, idx, []*gonostr.Event{successor})
	record = readIntakeTriage(t, store, s.repository, coordinate)
	if record.FormConformance == nil || record.FormConformance.Outcome != tasktemplate.FormIncomplete {
		t.Fatalf("a different revision of the same coordinate was used as a substitute: %#v", record.FormConformance)
	}

	// Now the pinned revision itself arrives and releases the request, without
	// the request being resubmitted or rewritten.
	ingestAll(t, idx, []*gonostr.Event{first})
	record = readIntakeTriage(t, store, s.repository, coordinate)
	if record.FormConformance == nil || record.FormConformance.Outcome != tasktemplate.FormComplete {
		t.Fatalf("the pinned revision did not release its request: %#v", record.FormConformance)
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("a released request must settle: completeness=%q", record.Completeness)
	}
}

// A request that pins no form violates no definition, and its projection stays
// byte-identical to one built before templates existed.
func TestIntakeWithoutAFormPinIsUnchanged(t *testing.T) {
	s := newIntakeScenario(t)
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)
	event, coordinate := s.submit(t, s.outsider, s.outsiderPub, "No form here", s.at)
	ingestAll(t, idx, []*gonostr.Event{event})

	record := readIntakeTriage(t, store, s.repository, coordinate)
	if record.FormConformance != nil {
		t.Fatalf("an unpinned request must carry no conformance row: %#v", record.FormConformance)
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("completeness=%q", record.Completeness)
	}
}

// Live ingestion and a rebuild must agree about conformance in every arrival
// order. Templates rebuild before intake for exactly this reason: folding
// intake first would evaluate every pinned request against a projection the
// rebuild had not written yet.
func TestIntakeFormConformanceSurvivesPermutationAndRebuild(t *testing.T) {
	ctx := context.Background()
	s := newIntakeScenario(t)
	definition, _ := s.formTemplate(t, "", s.at)
	conforming, conformingCoordinate := s.submitWithForm(t, definition.ID.Hex(), "high", s.at.Add(time.Minute))
	violating, violatingCoordinate := s.submitWithForm(t, definition.ID.Hex(), "catastrophic", s.at.Add(2*time.Minute))
	events := []*gonostr.Event{definition, conforming, violating}

	want := map[string]tasktemplate.FormOutcome{
		conformingCoordinate: tasktemplate.FormComplete,
		violatingCoordinate:  tasktemplate.FormInvalid,
	}
	for index, order := range permuteEvents(events) {
		idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)
		ingestAll(t, idx, order)
		for coordinate, outcome := range want {
			record := readIntakeTriage(t, store, s.repository, coordinate)
			if record.FormConformance == nil || record.FormConformance.Outcome != outcome {
				t.Fatalf("permutation %d live %s = %#v, want %s", index, coordinate, record.FormConformance, outcome)
			}
		}
		result, err := idx.RebuildRepository(ctx, s.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil || !result.Activated {
			t.Fatalf("rebuild: result=%#v err=%v", result, err)
		}
		for coordinate, outcome := range want {
			record := readIntakeTriage(t, store, s.repository, coordinate)
			if record.FormConformance == nil || record.FormConformance.Outcome != outcome {
				t.Fatalf("permutation %d rebuilt %s = %#v, want %s", index, coordinate, record.FormConformance, outcome)
			}
		}
	}
}
