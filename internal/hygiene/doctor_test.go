package hygiene

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var doctorObservedAt = time.Unix(1_000_000_000, 0).UTC()

type fakeSchemaInspector struct {
	inspection SchemaInspection
	err        error
}

func (f fakeSchemaInspector) InspectSchema(context.Context) (SchemaInspection, error) {
	return f.inspection, f.err
}

type fakeIntegrityChecker struct{ err error }

func (f fakeIntegrityChecker) CheckIntegrity(context.Context) error         { return f.err }
func (f fakeIntegrityChecker) CheckPhysicalIntegrity(context.Context) error { return f.err }

type fakeGraphSource struct {
	snapshot dependency.GraphSnapshot
	err      error
}

func (f fakeGraphSource) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return f.snapshot, f.err
}

type fakeDependencyValidator struct {
	report dependency.HygieneReport
	err    error
}

func (f fakeDependencyValidator) CheckHygieneSnapshot(context.Context, dependency.GraphSnapshot) (dependency.HygieneReport, error) {
	return f.report, f.err
}

type fakePolicyProbe struct {
	evidence RepositoryPolicyEvidence
	err      error
}

func (f fakePolicyProbe) ResolveCurrent(context.Context, string) (RepositoryPolicyEvidence, error) {
	return f.evidence, f.err
}

type fakeRelayProbe struct {
	results []RelayProbeResult
	err     error
	request RelayProbeRequest
}

func (f *fakeRelayProbe) Probe(_ context.Context, request RelayProbeRequest) ([]RelayProbeResult, error) {
	f.request = request
	return f.results, f.err
}

// healthyDoctorService wires every adapter to a passing fixture.
func healthyDoctorService(t *testing.T, store *fakeStore) Service {
	t.Helper()
	graph := dependency.GraphSnapshot{Repository: fakeRepository, GenerationID: store.generationID,
		SnapshotToken: "graph-token", PolicyRevision: "policy-revision", Completeness: indexstore.CompletenessComplete}
	for _, task := range store.tasks {
		graph.Tasks = append(graph.Tasks, dependency.GraphTask{TaskID: task.Key.TaskID,
			ProjectionRevision: task.ProjectionRevision, FrontierDigest: task.FrontierDigest})
	}
	return Service{
		Store:                    store,
		SchemaInspector:          fakeSchemaInspector{inspection: SchemaInspection{State: SchemaStateCurrent, FoundVersion: 7, SupportedVersion: 7}},
		PhysicalIntegrityChecker: fakeIntegrityChecker{},
		IntegrityChecker:         fakeIntegrityChecker{},
		GraphSource:              fakeGraphSource{snapshot: graph},
		DependencyValidator:      fakeDependencyValidator{report: dependency.HygieneReport{SnapshotToken: "graph-token", Clean: true}},
		RepositoryPolicyProbe:    fakePolicyProbe{evidence: RepositoryPolicyEvidence{EventID: "event", PolicyCoordinate: "30910:owner:policy"}},
		RelayProbe:               &fakeRelayProbe{results: []RelayProbeResult{{Relay: "wss://relay.example", Connected: true}}},
	}
}

func doctorCodes(report DoctorReport) []string {
	codes := make([]string, 0, len(report.Diagnostics))
	for _, diagnostic := range report.Diagnostics {
		codes = append(codes, diagnostic.Code)
	}
	return codes
}

func hasCode(report DoctorReport, code string) *DoctorDiagnostic {
	for index := range report.Diagnostics {
		if report.Diagnostics[index].Code == code {
			return &report.Diagnostics[index]
		}
	}
	return nil
}

func healthyStore(t *testing.T) *fakeStore {
	t.Helper()
	return newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-one", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
}

func TestDoctorPassesAHealthyRepositoryAndOrdersDiagnostics(t *testing.T) {
	service := healthyDoctorService(t, healthyStore(t))
	report, err := service.Doctor(context.Background(), DoctorRequest{
		Repository: fakeRepository, Relays: []string{"wss://relay.example"}, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportPass || report.FailedChecks != 0 || report.WarningChecks != 0 {
		t.Fatalf("report=%#v", report)
	}
	if report.SchemaState != SchemaStateCurrent || report.SnapshotDrift {
		t.Fatalf("schema=%s drift=%v", report.SchemaState, report.SnapshotDrift)
	}
	codes := doctorCodes(report)
	if !sort.StringsAreSorted(codes) {
		t.Fatalf("diagnostics are not ordered by code: %v", codes)
	}
	for _, required := range []string{CodeSchemaCurrent, CodeSQLiteIntegrityOK, CodeProjectionIntegrityOK,
		CodeCoverageComplete, CodeDependencyPolicyResolved, CodeDependencyGraphClean,
		CodeRepositoryPolicyResolved, CodeRelayConnected} {
		if hasCode(report, required) == nil {
			t.Fatalf("missing diagnostic %s in %v", required, codes)
		}
	}
	// External observations must publish their own instant.
	if relay := hasCode(report, CodeRelayConnected); relay.ObservedAt == nil || !relay.ObservedAt.Equal(doctorObservedAt) {
		t.Fatalf("relay diagnostic observation=%#v", relay)
	}
	// Index-derived diagnostics are not external observations.
	if coverage := hasCode(report, CodeCoverageComplete); coverage.ObservedAt != nil {
		t.Fatalf("index diagnostic must not claim an external observation instant: %#v", coverage)
	}
}

func TestDoctorReportsEverySchemaState(t *testing.T) {
	for _, testCase := range []struct {
		state       SchemaState
		wantCode    string
		remediation RemediationCode
	}{
		{SchemaStateMigrationRequired, CodeSchemaMigrationRequired, RemediationMigrateIndex},
		{SchemaStateTooNew, CodeSchemaTooNew, RemediationUpgradeBinary},
		{SchemaStateChecksumMismatch, CodeSchemaChecksumMismatch, RemediationRebuildIndex},
		{SchemaStateCorrupt, CodeSchemaCorrupt, RemediationRestoreFromEvents},
	} {
		t.Run(string(testCase.state), func(t *testing.T) {
			service := healthyDoctorService(t, healthyStore(t))
			service.SchemaInspector = fakeSchemaInspector{inspection: SchemaInspection{State: testCase.state, FoundVersion: 3, SupportedVersion: 7}}
			report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
			if err != nil {
				t.Fatal(err)
			}
			diagnostic := hasCode(report, testCase.wantCode)
			if diagnostic == nil || diagnostic.Status != DiagnosticFail || diagnostic.Remediation != testCase.remediation {
				t.Fatalf("diagnostic=%#v codes=%v", diagnostic, doctorCodes(report))
			}
			if report.Status != ReportFail {
				t.Fatalf("report status = %s", report.Status)
			}
			// An unusable schema must not run current-schema projection checks.
			if hasCode(report, CodeProjectionIntegrityOK) != nil || hasCode(report, CodeCoverageComplete) != nil {
				t.Fatalf("projection checks ran on an unusable schema: %v", doctorCodes(report))
			}
			// Physical integrity is still valid on any schema.
			if hasCode(report, CodeSQLiteIntegrityOK) == nil {
				t.Fatalf("physical integrity was skipped: %v", doctorCodes(report))
			}
		})
	}
}

func TestDoctorReportsIntegrityFailures(t *testing.T) {
	service := healthyDoctorService(t, healthyStore(t))
	service.PhysicalIntegrityChecker = fakeIntegrityChecker{err: indexstore.ErrIntegrityViolation}
	service.IntegrityChecker = fakeIntegrityChecker{err: errors.New("digest mismatch")}
	report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	physical := hasCode(report, CodeSQLiteIntegrityFailed)
	projection := hasCode(report, CodeProjectionIntegrityFailed)
	if physical == nil || physical.Remediation != RemediationRestoreFromEvents {
		t.Fatalf("physical=%#v", physical)
	}
	if projection == nil || projection.Remediation != RemediationRebuildIndex {
		t.Fatalf("projection=%#v", projection)
	}
	if report.Status != ReportFail {
		t.Fatalf("report status = %s", report.Status)
	}
}

func TestDoctorReportsCoverageGapsAndPendingThresholds(t *testing.T) {
	base := healthyStore(t)
	base.coverage = nil
	base.gaps = []indexstore.CoverageGap{{ID: "gap-1", Reason: indexstore.ReasonSubscriptionLost,
		Key:         indexstore.CursorKey{Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations},
		DetailsJSON: json.RawMessage(`{}`)}}
	service := healthyDoctorService(t, base)
	report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(report, CodeCoverageIncomplete) == nil || hasCode(report, CodeCoverageGap) == nil {
		t.Fatalf("codes=%v", doctorCodes(report))
	}
	// Incomplete coverage is Doctor's subject matter: it fails rather than
	// disqualifying the report.
	if report.Status != ReportFail {
		t.Fatalf("report status = %s, want fail", report.Status)
	}

	for _, testCase := range []struct {
		pending  int
		wantCode string
		status   ReportStatus
	}{
		{0, "", ReportPass},
		{PendingParentsWarnThreshold, CodePendingParentsPresent, ReportWarn},
		{PendingParentsFailThreshold - 1, CodePendingParentsPresent, ReportWarn},
		{PendingParentsFailThreshold, CodePendingParentBuildup, ReportFail},
	} {
		store := healthyStore(t)
		store.tasks[0].PendingCount = testCase.pending
		service := healthyDoctorService(t, store)
		report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
		if err != nil {
			t.Fatal(err)
		}
		if testCase.wantCode != "" && hasCode(report, testCase.wantCode) == nil {
			t.Fatalf("pending %d codes=%v", testCase.pending, doctorCodes(report))
		}
		if testCase.pending == 0 && (hasCode(report, CodePendingParentsPresent) != nil || hasCode(report, CodePendingParentBuildup) != nil) {
			t.Fatalf("zero pending emitted a pending diagnostic: %v", doctorCodes(report))
		}
		if report.Status != testCase.status {
			t.Fatalf("pending %d status = %s, want %s", testCase.pending, report.Status, testCase.status)
		}
	}
}

func TestDoctorReportsMissingActiveGeneration(t *testing.T) {
	store := healthyStore(t)
	store.missing = true
	service := healthyDoctorService(t, store)
	report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := hasCode(report, CodeActiveGenerationMissing)
	if diagnostic == nil || diagnostic.Status != DiagnosticFail || report.Status != ReportFail {
		t.Fatalf("diagnostic=%#v status=%s", diagnostic, report.Status)
	}
}

func TestDoctorReportsDependencyPolicyStatesAndGraphFindings(t *testing.T) {
	unconfigured := healthyDoctorService(t, healthyStore(t))
	unconfigured.GraphSource, unconfigured.DependencyValidator = nil, nil
	report, err := unconfigured.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := hasCode(report, CodeDependencyPolicyUnconfigured)
	if diagnostic == nil || diagnostic.Status != DiagnosticWarn || report.Status != ReportWarn {
		t.Fatalf("unconfigured diagnostic=%#v status=%s", diagnostic, report.Status)
	}

	unresolved := healthyDoctorService(t, healthyStore(t))
	unresolved.GraphSource = fakeGraphSource{err: errors.New("policy unreadable")}
	report, err = unresolved.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if hasCode(report, CodeDependencyPolicyUnresolved) == nil || report.Status != ReportFail {
		t.Fatalf("unresolved codes=%v status=%s", doctorCodes(report), report.Status)
	}

	store := healthyStore(t)
	findings := healthyDoctorService(t, store)
	findings.DependencyValidator = fakeDependencyValidator{report: dependency.HygieneReport{
		SnapshotToken: "graph-token", Completeness: indexstore.CompletenessComplete,
		Findings: []dependency.HygieneFinding{
			{Code: "dependency_cycle", Tasks: []string{"task-one", "task-two"}, Completeness: indexstore.CompletenessComplete},
			{Code: "missing_local_target", EdgeID: "edge-1", Relation: dependency.RelationBlockedBy, Tasks: []string{"task-one"}, Detail: "task-nine"},
		}}}
	report, err = findings.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	graphFindings := 0
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Code != CodeDependencyGraphFinding {
			continue
		}
		graphFindings++
		if diagnostic.Remediation != RemediationRepairDependencyGraph || diagnostic.SnapshotToken != "graph-token" {
			t.Fatalf("graph diagnostic=%#v", diagnostic)
		}
	}
	if graphFindings != 2 || report.Status != ReportFail {
		t.Fatalf("graph findings=%d status=%s codes=%v", graphFindings, report.Status, doctorCodes(report))
	}
	// The graph finding's own code, tasks, edge, and relation survive.
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Code == CodeDependencyGraphFinding && diagnostic.Subject == "missing_local_target" {
			if diagnostic.EdgeID != "edge-1" || diagnostic.Relation != string(dependency.RelationBlockedBy) || len(diagnostic.Tasks) != 1 {
				t.Fatalf("graph finding detail lost: %#v", diagnostic)
			}
		}
	}
}

func TestDoctorReportsSnapshotDriftAsIncomplete(t *testing.T) {
	store := healthyStore(t)
	service := healthyDoctorService(t, store)
	drifted := dependency.GraphSnapshot{Repository: fakeRepository, GenerationID: store.generationID, SnapshotToken: "graph-token",
		Tasks: []dependency.GraphTask{{TaskID: "task-one", ProjectionRevision: "forged", FrontierDigest: "forged"}}}
	service.GraphSource = fakeGraphSource{snapshot: drifted}
	report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if !report.SnapshotDrift || report.Status != ReportIncomplete || hasCode(report, CodeSnapshotDrift) == nil {
		t.Fatalf("drift=%v status=%s codes=%v", report.SnapshotDrift, report.Status, doctorCodes(report))
	}
	// Drifted graph facts must never be composed into a verdict.
	if hasCode(report, CodeDependencyGraphClean) != nil {
		t.Fatalf("a drifted graph was still evaluated: %v", doctorCodes(report))
	}

	generationDrift := healthyDoctorService(t, store)
	generationDrift.GraphSource = fakeGraphSource{snapshot: dependency.GraphSnapshot{
		Repository: fakeRepository, GenerationID: "other-generation"}}
	report, err = generationDrift.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if !report.SnapshotDrift || report.Status != ReportIncomplete {
		t.Fatalf("generation drift=%v status=%s", report.SnapshotDrift, report.Status)
	}
}

func TestDoctorReportsOptionalProbeSkipsWithoutFailing(t *testing.T) {
	service := healthyDoctorService(t, healthyStore(t))
	service.RepositoryPolicyProbe, service.RelayProbe = nil, nil
	report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{CodeRepositoryPolicyProbeSkipped, CodeRelayProbeSkipped} {
		diagnostic := hasCode(report, code)
		if diagnostic == nil || diagnostic.Status != DiagnosticSkip {
			t.Fatalf("diagnostic %s = %#v", code, diagnostic)
		}
	}
	if report.Status != ReportPass || report.SkippedChecks != 2 {
		t.Fatalf("status=%s skipped=%d", report.Status, report.SkippedChecks)
	}
}

func TestDoctorFailsAConfiguredButUnresolvedPolicyProbe(t *testing.T) {
	service := healthyDoctorService(t, healthyStore(t))
	service.RepositoryPolicyProbe = fakePolicyProbe{err: errors.New("no policy evidence")}
	report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	diagnostic := hasCode(report, CodeRepositoryPolicyUnresolved)
	if diagnostic == nil || diagnostic.Status != DiagnosticFail || report.Status != ReportFail {
		t.Fatalf("diagnostic=%#v status=%s", diagnostic, report.Status)
	}
}

func TestDoctorReportsPerRelayConnectivityAndUnobservableProbes(t *testing.T) {
	service := healthyDoctorService(t, healthyStore(t))
	probe := &fakeRelayProbe{results: []RelayProbeResult{
		{Relay: "wss://a.example", Connected: true, Events: 1},
		{Relay: "wss://b.example", Detail: "dial timeout"},
	}}
	service.RelayProbe = probe
	report, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository,
		Relays:       []string{"wss://b.example", "wss://a.example", " wss://a.example ", ""},
		ProbeTimeout: 2 * time.Second, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if len(probe.request.Relays) != 2 || probe.request.Relays[0] != "wss://a.example" {
		t.Fatalf("relays must be sorted and deduplicated: %#v", probe.request.Relays)
	}
	if probe.request.Timeout != 2*time.Second || probe.request.Concurrency != DefaultRelayConcurrency {
		t.Fatalf("probe bounds=%#v", probe.request)
	}
	if hasCode(report, CodeRelayConnected) == nil || hasCode(report, CodeRelayUnreachable) == nil {
		t.Fatalf("codes=%v", doctorCodes(report))
	}
	if report.Status != ReportFail {
		t.Fatalf("an unreachable relay must fail doctor: %s", report.Status)
	}

	unobservable := healthyDoctorService(t, healthyStore(t))
	unobservable.RelayProbe = &fakeRelayProbe{err: errors.New("probe could not start")}
	report, err = unobservable.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository,
		Relays: []string{"wss://a.example"}, ObservedAt: doctorObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete {
		t.Fatalf("an unrunnable probe must be incomplete, not a failure: %s", report.Status)
	}
}

func TestDoctorRejectsInvalidRequests(t *testing.T) {
	service := healthyDoctorService(t, healthyStore(t))
	if _, err := service.Doctor(context.Background(), DoctorRequest{ObservedAt: doctorObservedAt}); err == nil {
		t.Fatal("a missing repository was accepted")
	}
	if _, err := service.Doctor(context.Background(), DoctorRequest{Repository: fakeRepository}); err == nil {
		t.Fatal("a missing observation time was accepted")
	}
}
