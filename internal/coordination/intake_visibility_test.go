package coordination

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func visibilityRecord(t *testing.T, submitter, intakeID string, disposition protocol.IntakeDispositionV1) indexstore.IntakeTriageRecord {
	t.Helper()
	repository := "30617:be55e82474fd49b25a0722bc8325bf89eaa91a297b7d41ac350d338101cb48f5:manifest"
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, repository, intakeID)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
		Coordinate: coordinate, ProjectionGeneration: "live-v1",
		HasRequest: true, Submitter: submitter, SubmittedAt: 1_700_000_000,
		State: protocol.IntakeStateNew, Disposition: disposition,
		BaselineDisposition:  disposition,
		EvidenceCompleteness: intake.Completeness{RequestObserved: true, AdmissionResolved: disposition != "", ConfigurationResolved: true, DecisionsSettled: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// Quarantine visibility is a service read rule, and these are the exact edges
// of it. It is not confidentiality -- the events are public -- so what it must
// get right is that ordinary queries do not surface unmoderated submissions,
// and that a submitter is never left unable to ask about their own.
func TestIntakeReadRuleGovernsQuarantineVisibility(t *testing.T) {
	submitter := "b45fbbc9adbce5d0bcd52a8582789672a222c58ead84bbe656cf0a7132735420"
	stranger := "7d9fa451d60bea2158cd409d1c1cfcad20e6da815d8b8e076a09752a1ca3ffbb"
	admitted := visibilityRecord(t, submitter, "1111111111111111111111111111111111111111111111111111111111111111", protocol.IntakeDispositionAdmitted)
	quarantined := visibilityRecord(t, submitter, "2222222222222222222222222222222222222222222222222222222222222222", protocol.IntakeDispositionQuarantined)
	unresolved := visibilityRecord(t, submitter, "3333333333333333333333333333333333333333333333333333333333333333", "")
	all := []indexstore.IntakeTriageRecord{admitted, quarantined, unresolved}

	triager := IntakeReadRule{Authority: IntakeReadTriager, Caller: stranger}
	if visible := VisibleIntakes(triager, all); len(visible) != 3 {
		t.Fatalf("a triager saw %d of 3", len(visible))
	}
	if triager.Filter() != indexstore.IntakeDispositionFilterAll {
		t.Fatalf("triager filter = %q", triager.Filter())
	}

	// An unrelated ordinary caller sees the admitted one only. In particular an
	// intake whose admission is UNRESOLVED is not shown: presenting it would
	// pass off an unmoderated submission as an accepted one on the strength of
	// the index not yet knowing either way.
	ordinary := IntakeReadRule{Authority: IntakeReadOrdinary, Caller: stranger}
	visible := VisibleIntakes(ordinary, all)
	if len(visible) != 1 || visible[0].Coordinate != admitted.Coordinate {
		t.Fatalf("an ordinary caller saw %d rows: %+v", len(visible), visible)
	}
	if ordinary.Filter() != indexstore.IntakeDispositionFilterAdmitted {
		t.Fatalf("ordinary filter = %q", ordinary.Filter())
	}

	// The submitter sees all of their own, whatever the disposition. Without
	// this an outside contributor can never learn why their request went
	// nowhere, which is a worse failure than telling a spammer what they can
	// already read off a relay.
	own := IntakeReadRule{Authority: IntakeReadOrdinary, Caller: submitter}
	if visible = VisibleIntakes(own, all); len(visible) != 3 {
		t.Fatalf("the submitter saw %d of their own 3", len(visible))
	}
	if !VisibleIntake(own, quarantined) || VisibleIntake(ordinary, quarantined) {
		t.Fatal("the own-submission carve out is not exact")
	}

	// An "admitted" that rests on neither a triager's decision nor a resolved
	// baseline is the index not knowing either way, and must not be shown as an
	// acceptance.
	untrusted := admitted
	untrusted.EvidenceCompleteness.AdmissionResolved = false
	untrusted.DispositionEventID = ""
	if VisibleIntake(ordinary, untrusted) {
		t.Fatal("an intake admitted on unresolved evidence was shown as accepted")
	}
	decided := untrusted
	decided.DispositionEventID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if !VisibleIntake(ordinary, decided) {
		t.Fatal("an intake a triager explicitly admitted was hidden")
	}

	// An anonymous caller gets no carve out at all: the rule keys on an
	// authenticated public key, never on a parameter somebody could supply.
	anonymous := IntakeReadRule{Authority: IntakeReadOrdinary}
	if anonymous.OwnSubmissions() {
		t.Fatal("an unauthenticated caller was granted own-submission access")
	}
	if visible = VisibleIntakes(anonymous, all); len(visible) != 1 {
		t.Fatalf("an anonymous caller saw %d rows", len(visible))
	}
}

// The own-submission carve out is a second narrow query rather than a widened
// first one. Widening would also widen every count and page boundary, which
// leaks the quarantined population by arithmetic instead of by row.
func TestIntakeListQueryKeepsTheCarveOutNarrow(t *testing.T) {
	repository := "30617:be55e82474fd49b25a0722bc8325bf89eaa91a297b7d41ac350d338101cb48f5:manifest"
	submitter := "b45fbbc9adbce5d0bcd52a8582789672a222c58ead84bbe656cf0a7132735420"

	// One query, not two. Two would each apply their own limit and return
	// overlapping rows whose page boundaries cannot be reassembled -- and any
	// total derived from them would still count what the rule withholds.
	own := IntakeReadRule{Authority: IntakeReadOrdinary, Caller: submitter}
	query := IntakeListQuery(own, repository, 50)
	if query.Disposition != indexstore.IntakeDispositionFilterAdmitted || query.OrSubmitter != submitter {
		t.Fatalf("ordinary query = %+v", query)
	}
	if err := query.Validate(); err != nil {
		t.Fatalf("query is not acceptable to the store: %v", err)
	}
	// The predicate admits the caller's own quarantined row and nobody else's.
	if !query.AdmitsRecord(protocol.IntakeDispositionQuarantined, submitter) {
		t.Fatal("the caller's own quarantined submission is excluded")
	}
	if query.AdmitsRecord(protocol.IntakeDispositionQuarantined, "7d9fa451d60bea2158cd409d1c1cfcad20e6da815d8b8e076a09752a1ca3ffbb") {
		t.Fatal("somebody else's quarantined submission is admitted")
	}

	triager := IntakeReadRule{Authority: IntakeReadTriager, Caller: submitter}
	triagerQuery := IntakeListQuery(triager, repository, 50)
	if triagerQuery.Disposition != indexstore.IntakeDispositionFilterAll || triagerQuery.OrSubmitter != "" {
		t.Fatalf("a triager needs no widening: %+v", triagerQuery)
	}

	anonymous := IntakeReadRule{Authority: IntakeReadOrdinary}
	if anonymousQuery := IntakeListQuery(anonymous, repository, 50); anonymousQuery.OrSubmitter != "" {
		t.Fatal("an unauthenticated caller got an own-submission widening")
	}
}

// The duplicate hint is TASK data hanging off an intake, so the rule that
// governs it is not the rule that governs the intake. These are the four
// callers the distinction matters for.
func TestIntakeDuplicateSuggestionsAreTriagerOnly(t *testing.T) {
	submitter := "b45fbbc9adbce5d0bcd52a8582789672a222c58ead84bbe656cf0a7132735420"
	stranger := "7d9fa451d60bea2158cd409d1c1cfcad20e6da815d8b8e076a09752a1ca3ffbb"
	admitted := visibilityRecord(t, submitter, "1111111111111111111111111111111111111111111111111111111111111111", protocol.IntakeDispositionAdmitted)
	quarantined := visibilityRecord(t, submitter, "2222222222222222222222222222222222222222222222222222222222222222", protocol.IntakeDispositionQuarantined)

	// A repository owner resolves to triager authority, and a triager is the
	// caller the hint is for.
	triager := IntakeReadRule{Authority: IntakeReadTriager, Caller: stranger}
	if !IntakeDuplicateSuggestionsVisible(triager, admitted) || !IntakeDuplicateSuggestionsVisible(triager, quarantined) {
		t.Fatal("a triager must be shown duplicate hints for the queue they moderate")
	}

	// The submitter may read their own quarantined request -- and must NOT be
	// handed the repository's task corpus by having filed it. This is the leak
	// the separate rule exists to close.
	own := IntakeReadRule{Authority: IntakeReadOrdinary, Caller: submitter}
	if !VisibleIntake(own, quarantined) {
		t.Fatal("the fixture is wrong: a submitter can always see their own request")
	}
	if IntakeDuplicateSuggestionsVisible(own, quarantined) || IntakeDuplicateSuggestionsVisible(own, admitted) {
		t.Fatal("filing a request must not buy the filer a keyword-shaped read of the task corpus")
	}

	// An ordinary caller who may see an admitted intake still may not see what
	// it resembles, and a caller who may not see the intake at all is refused
	// at the first gate rather than the second.
	ordinary := IntakeReadRule{Authority: IntakeReadOrdinary, Caller: stranger}
	if IntakeDuplicateSuggestionsVisible(ordinary, admitted) {
		t.Fatal("an ordinary reader of an admitted intake is not a triager")
	}
	if IntakeDuplicateSuggestionsVisible(ordinary, quarantined) {
		t.Fatal("an intake a caller cannot see must never carry hints for them")
	}
	anonymous := IntakeReadRule{Authority: IntakeReadOrdinary}
	if IntakeDuplicateSuggestionsVisible(anonymous, admitted) {
		t.Fatal("an unauthenticated caller is shown nothing derived from the task corpus")
	}
}
