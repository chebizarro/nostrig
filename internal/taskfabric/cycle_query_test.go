package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// stubCycleReads is the projection a read answers from. It returns prepared
// records so this file exercises the read surface -- filtering, phase
// derivation, and evidence qualification -- rather than the fold, which is
// proven in internal/indexer.
type stubCycleReads struct {
	records []indexstore.CycleRecord
	current cycle.ResolutionDecision
	pinned  cycle.ResolutionDecision
	query   indexstore.CycleQuery
	err     error
}

func (s *stubCycleReads) List(_ context.Context, query indexstore.CycleQuery) ([]indexstore.CycleRecord, error) {
	s.query = query
	if s.err != nil {
		return nil, s.err
	}
	out := make([]indexstore.CycleRecord, 0, len(s.records))
	for _, record := range s.records {
		if query.Scope != "" && record.Key.Scope != query.Scope {
			continue
		}
		if !query.IncludeClosed && record.Closed() {
			continue
		}
		out = append(out, record)
	}
	return out, nil
}

func (s *stubCycleReads) ResolveCurrent(context.Context, cycle.ResolutionRequest) (cycle.ResolutionDecision, error) {
	return s.current, s.err
}

func (s *stubCycleReads) ResolveRevision(context.Context, cycle.ResolutionRequest) (cycle.ResolutionDecision, error) {
	return s.pinned, s.err
}

func (f *cycleMutationFixture) record(t *testing.T, team, id string, sequence uint32, start, end string, eventID string, completeness indexstore.Completeness, reason, chainReason indexstore.ReasonCode) indexstore.CycleRecord {
	t.Helper()
	scope, err := protocol.CycleScope(f.repository, team)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.CycleCoordinate(f.lead, scope, id)
	if err != nil {
		t.Fatal(err)
	}
	payload := f.payload()
	payload.Team = team
	payload.ID = id
	payload.CycleCoordinate = coordinate
	payload.Sequence = sequence
	payload.StartDate, payload.EndDate = start, end
	if sequence > protocol.MinCycleSequence {
		// The pin only has to be well-formed here: whether it resolves is the
		// indexer fold's question, and these rows are written directly.
		predecessor, err := protocol.CycleCoordinate(f.lead, scope, id+"-prev")
		if err != nil {
			t.Fatal(err)
		}
		payload.PredecessorCycle = predecessor
		payload.PredecessorEventID = strings.Repeat("e", 64)
	}
	key, err := indexstore.CycleKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
		Key: key, ProjectionGeneration: "gen-1", Cycle: payload, EventID: eventID,
		Author: f.lead, CreatedAt: 1_700_000_000, Completeness: completeness,
		Reason: reason, ChainReason: chainReason,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// A cycle read refuses rather than reporting an empty schedule when no
// projection is attached: "this repository plans no cycles" and "this deployment
// does not index cycles" are different answers.
func TestCycleReadsRefuseAnUnavailableProjection(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	handler := &Handler{Audit: discardAudit{}}
	for _, method := range []string{"cycle/list", "cycle/get"} {
		descriptor, ok := descriptorForMethod(method)
		if !ok {
			t.Fatalf("%s is not registered", method)
		}
		if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{"repo_addr": f.repository}, f.at); err == nil {
			t.Fatalf("%s answered with no projection attached", method)
		}
	}
}

// The listing filters by scope and phase, derives every phase at one reported
// instant, and refuses qualified evidence unless the caller accepted it.
func TestCycleListFiltersAndQualifiesEvidence(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	descriptor, _ := descriptorForMethod("cycle/list")

	first := f.record(t, "", "c-2026-01", 1, "2026-01-05", "2026-01-19", strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	second := f.record(t, "", "c-2026-02", 2, "2026-01-21", "2026-02-04", strings.Repeat("2", 64), indexstore.CompletenessComplete, "", "")
	teamCycle := f.record(t, f.team, "c-2026-01", 1, "2026-01-05", "2026-01-19", strings.Repeat("3", 64), indexstore.CompletenessComplete, "", "")
	reads := &stubCycleReads{records: []indexstore.CycleRecord{first, second, teamCycle}}
	handler := &Handler{Audit: discardAudit{}, CycleResolver: reads}

	during := "2026-01-08T20:00:00Z"
	result, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "at": during,
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	listed, ok := result.(CycleListResult)
	if !ok || listed.Schema != CycleListSchema || len(listed.Cycles) != 3 {
		t.Fatalf("result=%#v", result)
	}
	// The evaluation instant is reported, because a phase is a function of the
	// clock and a reader comparing two listings has to know which clock each used.
	if listed.EvaluatedAt != time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("evaluated at %d", listed.EvaluatedAt)
	}
	phases := map[string]protocol.CyclePhase{}
	for _, view := range listed.Cycles {
		phases[view.Coordinate] = view.Phase
	}
	if phases[first.Coordinate] != protocol.CyclePhaseCurrent || phases[second.Coordinate] != protocol.CyclePhaseUpcoming {
		t.Fatalf("phases=%#v", phases)
	}

	// The phase filter is applied over derived phases, not in the store.
	currentOnly, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "at": during, "phase": "current",
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if listed, _ := currentOnly.(CycleListResult); len(listed.Cycles) != 2 {
		t.Fatalf("current cycles=%#v", listed.Cycles)
	}

	// A team scope is validated against the repository and passed to the store as
	// the entity's own address.
	scoped, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "team": f.team, "at": during,
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if reads.query.Scope != f.team {
		t.Fatalf("store was asked for scope %q", reads.query.Scope)
	}
	if listed, _ := scoped.(CycleListResult); len(listed.Cycles) != 1 {
		t.Fatalf("team cycles=%#v", listed.Cycles)
	}

	// Asking for closed cycles cannot exclude them, or the answer would look
	// like an empty history.
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "phase": "closed",
	}, f.at); err != nil {
		t.Fatal(err)
	}
	if !reads.query.IncludeClosed {
		t.Fatal("a closed-phase listing excluded closed cycles")
	}

	for name, params := range map[string]map[string]any{
		"unknown phase":   {"repo_addr": f.repository, "phase": "retired"},
		"foreign team":    {"repo_addr": f.repository, "team": "30617:" + f.lead + ":other"},
		"bad limit":       {"repo_addr": f.repository, "limit": "0"},
		"bad instant":     {"repo_addr": f.repository, "at": "yesterday"},
		"no repository":   {},
		"empty repo_addr": {"repo_addr": ""},
	} {
		if _, err := handler.dispatchCycleQuery(ctx, descriptor, params, f.at); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// Qualified evidence is reported and refused unless accepted, and the chain
// qualification is reported apart from the record's own.
func TestCycleListReportsChainEvidenceSeparately(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	descriptor, _ := descriptorForMethod("cycle/list")
	pending := f.record(t, "", "c-2026-02", 2, "2026-01-21", "2026-02-04", strings.Repeat("2", 64),
		indexstore.CompletenessPendingParents, indexstore.ReasonCyclePredecessorUnresolved, indexstore.ReasonCyclePredecessorUnresolved)
	handler := &Handler{Audit: discardAudit{}, CycleResolver: &stubCycleReads{records: []indexstore.CycleRecord{pending}}}

	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{"repo_addr": f.repository}, f.at); err == nil {
		t.Fatal("qualified evidence was reported as settled")
	}
	result, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "allow_incomplete": "true",
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	listed, _ := result.(CycleListResult)
	if len(listed.Cycles) != 1 {
		t.Fatalf("cycles=%#v", listed.Cycles)
	}
	view := listed.Cycles[0]
	if view.ChainReason != indexstore.ReasonCyclePredecessorUnresolved || view.Generation != "gen-1" {
		t.Fatalf("view=%#v", view)
	}
	if view.PredecessorCycle == "" || view.PredecessorEventID == "" {
		t.Fatal("the view drops the pin the chain verdict is about")
	}
}

// A read of one cycle answers from the same projection, reports the derived
// phase, and distinguishes absent from unresolved.
func TestCycleGetAnswersFromTheProjection(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	descriptor, _ := descriptorForMethod("cycle/get")
	record := f.record(t, "", "c-2026-01", 1, "2026-01-05", "2026-01-19", strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	reads := &stubCycleReads{current: cycle.ResolutionDecision{
		Resolution: indexstore.AuthorizationAllowed, Repository: f.repository,
		Coordinate: record.Coordinate, Found: true, Cycle: record.Cycle,
		EventID: record.EventID, Phase: protocol.CyclePhaseCurrent,
		Evidence: cycle.Evidence{
			Generation: "gen-1", RecordCompleteness: indexstore.CompletenessComplete,
			SequenceCompleteness: indexstore.CompletenessComplete,
		},
	}}
	handler := &Handler{Audit: discardAudit{}, CycleResolver: reads}

	result, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "cycle": record.Coordinate, "at": "2026-01-08T20:00:00Z",
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	read, ok := result.(CycleReadResult)
	if !ok || read.Schema != CycleReadSchema || !read.Found || read.Cycle == nil {
		t.Fatalf("result=%#v", result)
	}
	if read.Cycle.Phase != protocol.CyclePhaseCurrent || read.Cycle.Coordinate != record.Coordinate {
		t.Fatalf("view=%#v", read.Cycle)
	}

	// An absent cycle is a decided no, not an error.
	reads.current = cycle.ResolutionDecision{
		Resolution: indexstore.AuthorizationDenied, Repository: f.repository,
		Coordinate: record.Coordinate, Evidence: cycle.Evidence{Reason: cycle.ReasonCycleAbsent},
	}
	absent, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "cycle": record.Coordinate,
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if read, _ := absent.(CycleReadResult); read.Found {
		t.Fatalf("absent read=%#v", read)
	}

	// Unresolved evidence is refused unless the caller accepted it: an
	// unprojected repository is not an empty one.
	reads.current = cycle.ResolutionDecision{
		Resolution: indexstore.AuthorizationUnresolved, Repository: f.repository,
		Coordinate: record.Coordinate,
		Evidence:   cycle.Evidence{Reason: indexstore.ReasonProjectionUnavailable, Detail: "no active generation"},
	}
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "cycle": record.Coordinate,
	}, f.at); err == nil {
		t.Fatal("unresolved evidence was reported as an empty answer")
	}

	// A coordinate anchored elsewhere is refused before the projection is read.
	other, err := protocol.CycleCoordinate(f.lead, "30617:"+f.lead+":other", "c-2026-01")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "cycle": other,
	}, f.at); err == nil {
		t.Fatal("a foreign cycle coordinate was accepted")
	}
}

// A read of one cycle demands settled evidence unless the caller accepted
// otherwise. Without this the resolver is asked a question it answers
// permissively, and a gapped or contested cycle reads as authoritative.
func TestCycleGetDemandsSettledEvidenceByDefault(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	descriptor, _ := descriptorForMethod("cycle/get")
	record := f.record(t, "", "c-2026-01", 1, "2026-01-05", "2026-01-19", strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	reads := &stubCycleReads{}
	handler := &Handler{Audit: discardAudit{}, CycleResolver: reads}

	captured := &capturingCycleReads{stubCycleReads: reads}
	handler.CycleResolver = captured
	captured.current = cycle.ResolutionDecision{
		Resolution: indexstore.AuthorizationAllowed, Repository: f.repository,
		Coordinate: record.Coordinate, Found: true, Cycle: record.Cycle, EventID: record.EventID,
		Author: f.lead, CreatedAt: 1_700_000_000, Phase: protocol.CyclePhaseCurrent,
		Evidence: cycle.Evidence{
			Generation: "gen-1", RecordCompleteness: indexstore.CompletenessComplete,
			SequenceCompleteness: indexstore.CompletenessComplete,
		},
	}
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "cycle": record.Coordinate,
	}, f.at); err != nil {
		t.Fatal(err)
	}
	if !captured.request.RequireComplete {
		t.Fatal("a default read did not demand settled evidence")
	}
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "cycle": record.Coordinate, "allow_incomplete": "true",
	}, f.at); err != nil {
		t.Fatal(err)
	}
	if captured.request.RequireComplete {
		t.Fatal("a caller that accepted qualified evidence was still refused it")
	}
}

// The rendered view carries the resolved revision's own provenance, and its
// phase is derived at the instant the response reports.
func TestCycleGetViewIsFaithfulToTheResolvedRevision(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	descriptor, _ := descriptorForMethod("cycle/get")
	record := f.record(t, "", "c-2026-01", 1, "2026-01-05", "2026-01-19", strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	reads := &stubCycleReads{current: cycle.ResolutionDecision{
		Resolution: indexstore.AuthorizationAllowed, Repository: f.repository,
		Coordinate: record.Coordinate, Found: true, Cycle: record.Cycle, EventID: record.EventID,
		PreviousEventID: strings.Repeat("d", 64), Author: f.lead, CreatedAt: 1_700_000_000,
		// The resolver evaluated at its own wall clock; the read must not echo it.
		Phase: protocol.CyclePhasePast,
		Evidence: cycle.Evidence{
			Generation: "gen-1", RecordCompleteness: indexstore.CompletenessComplete,
			SequenceCompleteness: indexstore.CompletenessComplete,
		},
	}}
	handler := &Handler{Audit: discardAudit{}, CycleResolver: reads}

	result, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "cycle": record.Coordinate, "at": "2026-01-08T20:00:00Z",
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	read, _ := result.(CycleReadResult)
	if read.Cycle == nil {
		t.Fatal("no cycle in the response")
	}
	if read.Cycle.Author != f.lead || read.Cycle.CreatedAt != 1_700_000_000 {
		t.Fatalf("provenance = %q/%d", read.Cycle.Author, read.Cycle.CreatedAt)
	}
	if read.Cycle.PreviousEventID != strings.Repeat("d", 64) || read.Cycle.Generation != "gen-1" {
		t.Fatalf("view=%#v", read.Cycle)
	}
	if read.Cycle.Phase != protocol.CyclePhaseCurrent {
		t.Fatalf("phase = %q, want the phase at the reported instant", read.Cycle.Phase)
	}
	if read.EvaluatedAt != time.Date(2026, 1, 8, 20, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("evaluated at %d", read.EvaluatedAt)
	}
}

// A limit must not be able to hide the rows a phase filter is asking for. The
// store cannot evaluate a phase, so a limited scan could return only cycles the
// filter then discards.
func TestCycleListAppliesTheLimitAfterThePhaseFilter(t *testing.T) {
	ctx := context.Background()
	f := newCycleMutationFixture(t)
	descriptor, _ := descriptorForMethod("cycle/list")
	// Two past cycles ahead of the current one in scope order.
	first := f.record(t, "", "c-2025-51", 1, "2025-12-08", "2025-12-22", strings.Repeat("1", 64), indexstore.CompletenessComplete, "", "")
	second := f.record(t, "", "c-2025-52", 2, "2025-12-24", "2026-01-07", strings.Repeat("2", 64), indexstore.CompletenessComplete, "", "")
	current := f.record(t, "", "c-2026-01", 3, "2026-01-08", "2026-01-22", strings.Repeat("3", 64), indexstore.CompletenessComplete, "", "")
	reads := &stubCycleReads{records: []indexstore.CycleRecord{first, second, current}}
	handler := &Handler{Audit: discardAudit{}, CycleResolver: reads}

	result, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "at": "2026-01-12T20:00:00Z", "phase": "current", "limit": "1",
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if reads.query.Limit != 0 {
		t.Fatalf("the limit was pushed into the store as %d, hiding rows the filter needs", reads.query.Limit)
	}
	listed, _ := result.(CycleListResult)
	if len(listed.Cycles) != 1 || listed.Cycles[0].Coordinate != current.Coordinate {
		t.Fatalf("cycles=%#v", listed.Cycles)
	}

	// With no phase filter the store applies the limit, which is the cheaper path.
	if _, err := handler.dispatchCycleQuery(ctx, descriptor, map[string]any{
		"repo_addr": f.repository, "limit": "2",
	}, f.at); err != nil {
		t.Fatal(err)
	}
	if reads.query.Limit != 2 {
		t.Fatalf("store limit = %d, want the caller's", reads.query.Limit)
	}
}

// capturingCycleReads records the resolution request a read made.
type capturingCycleReads struct {
	*stubCycleReads
	request cycle.ResolutionRequest
}

func (c *capturingCycleReads) ResolveCurrent(ctx context.Context, request cycle.ResolutionRequest) (cycle.ResolutionDecision, error) {
	c.request = request
	return c.stubCycleReads.ResolveCurrent(ctx, request)
}

func (c *capturingCycleReads) ResolveRevision(ctx context.Context, request cycle.ResolutionRequest) (cycle.ResolutionDecision, error) {
	c.request = request
	return c.stubCycleReads.ResolveRevision(ctx, request)
}
