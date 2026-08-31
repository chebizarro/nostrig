package hygiene

import (
	"context"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var preflightEvaluatedAt = time.Unix(1_000_000_000, 0).UTC()

// countingGraphSource proves Preflight loads the graph exactly once.
type countingGraphSource struct {
	snapshot dependency.GraphSnapshot
	loads    int
}

func (c *countingGraphSource) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	c.loads++
	return c.snapshot, nil
}

type countingPolicyProbe struct{ calls int }

func (c *countingPolicyProbe) ResolveCurrent(context.Context, string) (RepositoryPolicyEvidence, error) {
	c.calls++
	return RepositoryPolicyEvidence{EventID: "event", PolicyCoordinate: "30910:owner:policy"}, nil
}

type countingRelayProbe struct{ calls int }

func (c *countingRelayProbe) Probe(context.Context, RelayProbeRequest) ([]RelayProbeResult, error) {
	c.calls++
	return []RelayProbeResult{{Relay: "wss://relay.example", Connected: true}}, nil
}

func preflightStore(t *testing.T) *fakeStore {
	t.Helper()
	old := int64(1)
	return newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-one", Status: "open", StatusCategory: protocol.StatusUnstarted,
			IssueType: "task", Description: "## Acceptance Criteria\ndone\n", UpdatedAt: &old}},
	)
}

func preflightService(t *testing.T, store *fakeStore, scanner GitHistoryScanner) (Service, *countingGraphSource, *countingPolicyProbe, *countingRelayProbe) {
	t.Helper()
	graph := &countingGraphSource{snapshot: statsGraph(store)}
	policy := &countingPolicyProbe{}
	relay := &countingRelayProbe{}
	return Service{
		Store:                    store,
		GitScanner:               scanner,
		SchemaInspector:          fakeSchemaInspector{inspection: SchemaInspection{State: SchemaStateCurrent, FoundVersion: 7, SupportedVersion: 7}},
		PhysicalIntegrityChecker: fakeIntegrityChecker{},
		IntegrityChecker:         fakeIntegrityChecker{},
		GraphSource:              graph,
		DependencyValidator:      fakeDependencyValidator{report: dependency.HygieneReport{SnapshotToken: "graph-token", Clean: true}},
		RepositoryPolicyProbe:    policy,
		RelayProbe:               relay,
	}, graph, policy, relay
}

func TestPreflightSharesOneSnapshotGraphScanAndProbeSet(t *testing.T) {
	store := preflightStore(t)
	scanner := &fakeGitScanner{complete: true}
	service, graph, policy, relay := preflightService(t, store, scanner)

	report, err := service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt,
		Relays: []string{"wss://relay.example"}, GitRoot: "/tmp/repo"})
	if err != nil {
		t.Fatal(err)
	}
	if store.views != 1 {
		t.Fatalf("preflight opened %d read transactions, want exactly 1", store.views)
	}
	if graph.loads != 1 {
		t.Fatalf("graph loaded %d times, want 1", graph.loads)
	}
	if scanner.scans != 1 {
		t.Fatalf("git scanned %d times, want exactly 1", scanner.scans)
	}
	if policy.calls != 1 || relay.calls != 1 {
		t.Fatalf("external probes ran policy=%d relay=%d, want 1 each", policy.calls, relay.calls)
	}
	// Every component must observe the same evaluation instant.
	if !report.EvaluatedAt.Equal(preflightEvaluatedAt) ||
		!report.Stale.EvaluatedAt.Equal(preflightEvaluatedAt) ||
		!report.Orphans.ObservedAt.Equal(preflightEvaluatedAt) ||
		!report.Doctor.ObservedAt.Equal(preflightEvaluatedAt) {
		t.Fatalf("components disagree on the evaluation instant: %s %s %s %s",
			report.EvaluatedAt, report.Stale.EvaluatedAt, report.Orphans.ObservedAt, report.Doctor.ObservedAt)
	}
}

func TestPreflightOrdersComponentsDeterministically(t *testing.T) {
	store := preflightStore(t)
	service, _, _, _ := preflightService(t, store, &fakeGitScanner{complete: true})
	report, err := service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Components) != len(preflightComponentOrder) {
		t.Fatalf("components=%#v", report.Components)
	}
	for index, name := range preflightComponentOrder {
		if report.Components[index].Name != name {
			t.Fatalf("component %d = %s, want %s", index, report.Components[index].Name, name)
		}
	}
}

func TestPreflightAggregatesComponentStatuses(t *testing.T) {
	// A stale finding is an authoritative failure of the aggregate.
	store := preflightStore(t)
	service, _, _, _ := preflightService(t, store, &fakeGitScanner{complete: true})
	report, err := service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt, Days: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportFail || report.Stale.Status != ReportFail {
		t.Fatalf("aggregate=%s stale=%s", report.Status, report.Stale.Status)
	}

	// A wide window leaves nothing stale and the aggregate passes.
	report, err = service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt, Days: MaxStaleDays})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportPass {
		t.Fatalf("aggregate status=%s components=%#v", report.Status, report.Components)
	}
}

func TestPreflightLetsIncompleteDominateFailure(t *testing.T) {
	store := preflightStore(t)
	// A stale finding would fail, but an unusable Git scan means the aggregate
	// is not proven and must report incomplete instead.
	service, _, _, _ := preflightService(t, store, &fakeGitScanner{reason: ScanGitUnavailable})
	report, err := service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt, Days: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete {
		t.Fatalf("aggregate status=%s, want incomplete", report.Status)
	}
	if report.Stale.Status != ReportFail {
		t.Fatalf("the failing component must still be visible: %s", report.Stale.Status)
	}
}

func TestPreflightMarksContentChecksNotExecutedWithoutASnapshot(t *testing.T) {
	store := preflightStore(t)
	service, _, _, _ := preflightService(t, store, &fakeGitScanner{complete: true})
	// An unusable schema means no snapshot was captured at all.
	service.SchemaInspector = fakeSchemaInspector{inspection: SchemaInspection{
		State: SchemaStateMigrationRequired, FoundVersion: 3, SupportedVersion: 7}}
	report, err := service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete {
		t.Fatalf("aggregate status=%s", report.Status)
	}
	for _, component := range report.Components {
		if component.Name == PreflightDoctor {
			if component.Status != ReportFail || component.NotExecuted {
				t.Fatalf("doctor component=%#v", component)
			}
			continue
		}
		if !component.NotExecuted || component.Status != ReportIncomplete {
			t.Fatalf("component %s must be reported as not executed: %#v", component.Name, component)
		}
	}
	if report.Lint != nil || report.Stale != nil || report.Orphans != nil {
		t.Fatal("unexecuted components must not publish reports")
	}
}

func TestPreflightReportsAMissingScannerWithoutFailingHard(t *testing.T) {
	store := preflightStore(t)
	service, _, _, _ := preflightService(t, store, nil)
	service.GitScanner = nil
	report, err := service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt, Days: MaxStaleDays})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete || report.Orphans == nil ||
		report.Orphans.ScanReason != ScanGitUnavailable || report.Orphans.ScanComplete {
		t.Fatalf("report status=%s orphans=%#v", report.Status, report.Orphans)
	}
}

func TestPreflightRejectsInvalidRequests(t *testing.T) {
	store := preflightStore(t)
	service, _, _, _ := preflightService(t, store, &fakeGitScanner{complete: true})
	if _, err := service.Preflight(context.Background(), PreflightRequest{EvaluatedAt: preflightEvaluatedAt}); err == nil {
		t.Fatal("a missing repository was accepted")
	}
	if _, err := service.Preflight(context.Background(), PreflightRequest{Repository: fakeRepository}); err == nil {
		t.Fatal("a missing evaluation time was accepted")
	}
	if _, err := service.Preflight(context.Background(), PreflightRequest{
		Repository: fakeRepository, EvaluatedAt: preflightEvaluatedAt, Days: MaxStaleDays + 1}); err == nil {
		t.Fatal("an out-of-range day window was accepted")
	}
}

func TestAggregatePreflightStatusPrecedence(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		statuses []ReportStatus
		want     ReportStatus
	}{
		{"all pass", []ReportStatus{ReportPass, ReportPass}, ReportPass},
		{"warn only", []ReportStatus{ReportPass, ReportWarn}, ReportWarn},
		{"fail beats warn", []ReportStatus{ReportWarn, ReportFail}, ReportFail},
		{"incomplete beats fail", []ReportStatus{ReportFail, ReportIncomplete}, ReportIncomplete},
		{"error beats everything", []ReportStatus{ReportIncomplete, ReportError}, ReportError},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			components := make([]PreflightComponent, 0, len(testCase.statuses))
			for _, status := range testCase.statuses {
				components = append(components, PreflightComponent{Status: status})
			}
			if got := aggregatePreflightStatus(components); got != testCase.want {
				t.Fatalf("status = %s, want %s", got, testCase.want)
			}
		})
	}
}
