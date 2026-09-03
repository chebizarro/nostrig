package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func intakeQueryRecord(t *testing.T, repository, submitter, intakeID string, disposition protocol.IntakeDispositionV1, resolved bool) indexstore.IntakeTriageRecord {
	t.Helper()
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, repository, intakeID)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
		Coordinate: coordinate, ProjectionGeneration: "live-v1",
		HasRequest: true, Submitter: submitter, SubmittedAt: 1_700_000_000,
		CurrentEventID: strings.Repeat("e", 64),
		State:          protocol.IntakeStateNew, Disposition: disposition, BaselineDisposition: disposition,
		EvidenceCompleteness: intake.Completeness{
			RequestObserved: true, AdmissionResolved: resolved,
			ConfigurationResolved: true, DecisionsSettled: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// The read commands apply the item-2 visibility rule against the authenticated
// caller. What a caller sees is decided by their key, never by a parameter.
func TestIntakeReadCommandsApplyTheVisibilityRule(t *testing.T) {
	owner := strings.Repeat("a", 63) + "1"
	submitter := strings.Repeat("b", 63) + "2"
	stranger := strings.Repeat("c", 63) + "3"
	repository := "30617:" + owner + ":manifest"

	admitted := intakeQueryRecord(t, repository, submitter, strings.Repeat("1", 64), protocol.IntakeDispositionAdmitted, true)
	quarantined := intakeQueryRecord(t, repository, submitter, strings.Repeat("2", 64), protocol.IntakeDispositionQuarantined, true)
	unresolved := intakeQueryRecord(t, repository, submitter, strings.Repeat("3", 64), "", false)

	state := &stubIntakeState{list: []indexstore.IntakeTriageRecord{admitted, quarantined, unresolved}}
	handler := &Handler{Audit: discardAudit{}, Intakes: state}
	descriptor, _ := methodDescriptor("intake/list")
	params := map[string]any{"repo_addr": repository, "allow_incomplete": "true"}
	ctx := context.Background()
	now := time.Unix(1_700_100_000, 0).UTC()

	// The repository owner sees everything, and the store query says so rather
	// than filtering afterwards.
	result, err := handler.dispatchIntakeQuery(ctx, descriptor, params, owner, now)
	if err != nil {
		t.Fatal(err)
	}
	listed := result.(IntakeListResult)
	if listed.Authority != string(intakeReadTriager) || len(listed.Intakes) != 3 {
		t.Fatalf("owner saw %d rows as %q", len(listed.Intakes), listed.Authority)
	}
	if state.lastQuery.Disposition != indexstore.IntakeDispositionFilterAll {
		t.Fatalf("owner query = %+v", state.lastQuery)
	}

	// The submitter sees their own, whatever the disposition, through one
	// widened predicate rather than a second query.
	result, err = handler.dispatchIntakeQuery(ctx, descriptor, params, submitter, now)
	if err != nil {
		t.Fatal(err)
	}
	listed = result.(IntakeListResult)
	if listed.Authority != string(intakeReadOrdinary) || len(listed.Intakes) != 3 {
		t.Fatalf("submitter saw %d rows", len(listed.Intakes))
	}
	if state.lastQuery.Disposition != indexstore.IntakeDispositionFilterAdmitted || state.lastQuery.OrSubmitter != submitter {
		t.Fatalf("submitter query = %+v", state.lastQuery)
	}

	// An unrelated caller sees the admitted one only. The unresolved row is not
	// shown: presenting it would pass an unmoderated submission off as an
	// accepted one on the strength of the index not knowing either way.
	result, err = handler.dispatchIntakeQuery(ctx, descriptor, params, stranger, now)
	if err != nil {
		t.Fatal(err)
	}
	listed = result.(IntakeListResult)
	if len(listed.Intakes) != 1 || listed.Intakes[0].Coordinate != admitted.Coordinate {
		t.Fatalf("stranger saw %+v", listed.Intakes)
	}

	// An explicit filter means what it says. `admitted` must not quietly keep
	// returning the caller's own quarantined rows through the default union.
	explicit := map[string]any{"repo_addr": repository, "disposition": "admitted", "allow_incomplete": "true"}
	if _, err := handler.dispatchIntakeQuery(ctx, descriptor, explicit, submitter, now); err != nil {
		t.Fatal(err)
	}
	if state.lastQuery.OrSubmitter != "" {
		t.Fatalf("an explicit admitted filter kept the own-submission widening: %+v", state.lastQuery)
	}

	// `quarantined` is not refused to somebody asking only about their own; it
	// is narrowed to them. A caller may always ask what became of what they
	// submitted, and never what became of anybody else's.
	quarantinedOnly := map[string]any{"repo_addr": repository, "disposition": "quarantined", "allow_incomplete": "true"}
	if _, err := handler.dispatchIntakeQuery(ctx, descriptor, quarantinedOnly, submitter, now); err != nil {
		t.Fatalf("a submitter could not ask about their own quarantined requests: %v", err)
	}
	if state.lastQuery.Submitter != submitter || state.lastQuery.OrSubmitter != "" {
		t.Fatalf("the quarantined query was not narrowed to the caller: %+v", state.lastQuery)
	}
	// And it cannot be pointed at anybody else.
	somebodyElse := map[string]any{
		"repo_addr": repository, "disposition": "quarantined",
		"submitter": stranger, "allow_incomplete": "true",
	}
	if _, err := handler.dispatchIntakeQuery(ctx, descriptor, somebodyElse, submitter, now); err == nil {
		t.Fatal("an ordinary caller listed somebody else's quarantined intake")
	}
	// A triager needs no narrowing.
	if _, err := handler.dispatchIntakeQuery(ctx, descriptor, quarantinedOnly, owner, now); err != nil {
		t.Fatalf("the owner could not list quarantined intake: %v", err)
	}
	if state.lastQuery.Submitter != "" {
		t.Fatalf("a triager's quarantined query was narrowed: %+v", state.lastQuery)
	}

	// An invisible intake and a nonexistent one have the same shape: telling a
	// caller a request exists but is not for their eyes is itself the
	// disclosure.
	show, _ := methodDescriptor("intake/show")
	state.record, state.found = quarantined, true
	hidden, err := handler.dispatchIntakeQuery(ctx, show,
		map[string]any{"repo_addr": repository, "intake": quarantined.Coordinate, "allow_incomplete": "true"}, stranger, now)
	if err != nil {
		t.Fatal(err)
	}
	if shown := hidden.(IntakeShowResult); shown.Found || shown.Intake != nil {
		t.Fatalf("a stranger read somebody else's quarantined submission: %+v", shown)
	}
	visible, err := handler.dispatchIntakeQuery(ctx, show,
		map[string]any{"repo_addr": repository, "intake": quarantined.Coordinate, "allow_incomplete": "true"}, submitter, now)
	if err != nil {
		t.Fatal(err)
	}
	if shown := visible.(IntakeShowResult); !shown.Found {
		t.Fatal("a submitter could not read their own quarantined submission")
	}
}

// Evidence travels on every row and reads fail closed by default, so a caller
// acting on one intake is told whether that intake's answer is settled.
func TestIntakeReadCommandsFailClosedOnIncompleteEvidence(t *testing.T) {
	owner := strings.Repeat("a", 63) + "1"
	submitter := strings.Repeat("b", 63) + "2"
	repository := "30617:" + owner + ":manifest"
	record := intakeQueryRecord(t, repository, submitter, strings.Repeat("1", 64), protocol.IntakeDispositionAdmitted, true)
	record.Completeness = indexstore.CompletenessPendingParents
	record.Reason = indexstore.ReasonMissingParent

	state := &stubIntakeState{list: []indexstore.IntakeTriageRecord{record}}
	handler := &Handler{Audit: discardAudit{}, Intakes: state}
	descriptor, _ := methodDescriptor("intake/list")
	ctx := context.Background()
	now := time.Unix(1_700_100_000, 0).UTC()

	if _, err := handler.dispatchIntakeQuery(ctx, descriptor, map[string]any{"repo_addr": repository}, owner, now); err == nil {
		t.Fatal("an unqualified read succeeded without --allow-incomplete")
	}
	result, err := handler.dispatchIntakeQuery(ctx, descriptor,
		map[string]any{"repo_addr": repository, "allow_incomplete": "true"}, owner, now)
	if err != nil {
		t.Fatalf("an explicitly qualified read failed: %v", err)
	}
	if listed := result.(IntakeListResult); len(listed.Intakes) != 1 || listed.Intakes[0].Completeness != indexstore.CompletenessPendingParents {
		t.Fatalf("evidence did not travel on the row: %+v", listed.Intakes)
	}
}

// A read returns the frontier the next decision has to extend, and derives
// breach at the instant of the read rather than reporting a stored answer.
func TestIntakeViewCarriesTheObservedFrontierAndDerivesBreach(t *testing.T) {
	owner := strings.Repeat("a", 63) + "1"
	submitter := strings.Repeat("b", 63) + "2"
	repository := "30617:" + owner + ":manifest"
	record := intakeQueryRecord(t, repository, submitter, strings.Repeat("1", 64), protocol.IntakeDispositionAdmitted, true)
	head := strings.Repeat("7", 64)
	record.ObservedFrontier = []string{head}
	record.SLA = intake.SLAStatus{
		Applies: true, PolicyID: "standard", RespondBy: 1_700_000_100, ResolveBy: 1_700_001_000, Settled: true,
	}

	before := NewIntakeView(record, time.Unix(1_700_000_050, 0).UTC())
	if before.RespondBreached {
		t.Fatal("a deadline that has not fallen due was reported breached")
	}
	after := NewIntakeView(record, time.Unix(1_700_000_150, 0).UTC())
	if !after.RespondBreached || after.ResolveBreached {
		t.Fatalf("breach at 150 = %+v", after)
	}
	if after.ObservedFrontierDigest != protocol.FrontierDigest([]string{head}) {
		t.Fatalf("the read does not name the frontier a decision must extend: %q", after.ObservedFrontierDigest)
	}
	// The two reads differ only in the instant, which is the whole point: the
	// projection stored one answer and the reader derived two.
	if before.SLA.RespondBy != after.SLA.RespondBy {
		t.Fatal("the stored deadline moved between reads")
	}
}
