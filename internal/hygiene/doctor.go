package hygiene

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// Frozen pending-operation thresholds. A handful of pending parents is normal
// relay lag; a large backlog means the repository is not converging.
const (
	PendingParentsWarnThreshold = 1
	PendingParentsFailThreshold = 100
)

// DefaultRelayConcurrency and DefaultProbeTimeout bound external observation.
const (
	DefaultRelayConcurrency = 4
	DefaultProbeTimeout     = 5 * time.Second
)

// Doctor diagnostic codes. The vocabulary is closed and additive-extensible.
const (
	CodeSchemaCurrent           = "schema_current"
	CodeSchemaMigrationRequired = "schema_migration_required"
	CodeSchemaTooNew            = "schema_too_new"
	CodeSchemaChecksumMismatch  = "schema_checksum_mismatch"
	CodeSchemaCorrupt           = "schema_corrupt"
	CodeSchemaProbeSkipped      = "schema_probe_skipped"

	CodeSQLiteIntegrityOK         = "sqlite_integrity_ok"
	CodeSQLiteIntegrityFailed     = "sqlite_integrity_failed"
	CodeProjectionIntegrityOK     = "projection_integrity_ok"
	CodeProjectionIntegrityFailed = "projection_integrity_failed"

	CodeActiveGenerationMissing = "active_generation_missing"
	CodeCoverageComplete        = "coverage_complete"
	CodeCoverageIncomplete      = "coverage_incomplete"
	CodeCoverageGap             = "coverage_gap"
	CodePendingParentsPresent   = "pending_parents_present"
	CodePendingParentBuildup    = "pending_parent_buildup"
	CodeSnapshotDrift           = "snapshot_drift"

	CodeDependencyPolicyUnconfigured = "dependency_policy_unconfigured"
	CodeDependencyPolicyUnresolved   = "dependency_policy_unresolved"
	CodeDependencyPolicyResolved     = "dependency_policy_resolved"
	CodeDependencyGraphClean         = "dependency_graph_clean"
	CodeDependencyGraphFinding       = "dependency_graph_finding"

	CodeRepositoryPolicyProbeSkipped = "repository_policy_probe_skipped"
	CodeRepositoryPolicyResolved     = "repository_policy_resolved"
	CodeRepositoryPolicyUnresolved   = "repository_policy_unresolved"

	CodeRelayProbeSkipped = "relay_probe_skipped"
	CodeRelayConnected    = "relay_connected"
	CodeRelayUnreachable  = "relay_unreachable"
)

// DoctorDiagnostic is one structured check outcome.
type DoctorDiagnostic struct {
	Code          string                  `json:"code"`
	Status        DiagnosticStatus        `json:"status"`
	Severity      Severity                `json:"severity"`
	Subject       string                  `json:"subject,omitempty"`
	Detail        string                  `json:"detail,omitempty"`
	Remediation   RemediationCode         `json:"remediation,omitempty"`
	Tasks         []string                `json:"tasks,omitempty"`
	EdgeID        string                  `json:"edge_id,omitempty"`
	Relation      string                  `json:"relation,omitempty"`
	Completeness  indexstore.Completeness `json:"completeness,omitempty"`
	SnapshotToken string                  `json:"snapshot_token,omitempty"`
	ObservedAt    *time.Time              `json:"observed_at,omitempty"`
}

// DoctorRequest selects one repository audit.
type DoctorRequest struct {
	Repository      string        `json:"repository"`
	Relays          []string      `json:"relays,omitempty"`
	ProbeTimeout    time.Duration `json:"probe_timeout,omitempty"`
	ObservedAt      time.Time     `json:"observed_at"`
	AllowIncomplete bool          `json:"allow_incomplete,omitempty"`
}

// DoctorReport is the complete structured audit.
type DoctorReport struct {
	Status        ReportStatus       `json:"status"`
	Repository    string             `json:"repository"`
	ObservedAt    time.Time          `json:"observed_at"`
	SchemaState   SchemaState        `json:"schema_state,omitempty"`
	Evidence      ReportEvidence     `json:"evidence"`
	SnapshotDrift bool               `json:"snapshot_drift"`
	PassedChecks  int                `json:"passed_checks"`
	SkippedChecks int                `json:"skipped_checks"`
	FailedChecks  int                `json:"failed_checks"`
	WarningChecks int                `json:"warning_checks"`
	Diagnostics   []DoctorDiagnostic `json:"diagnostics"`
}

// Doctor audits storage, projection, dependency, policy, and relay health.
// Unlike the other reports, incomplete index evidence is Doctor's subject
// matter rather than a disqualifier: unproven coverage is reported as a
// failing diagnostic. Only unobservable external state or snapshot drift makes
// the report itself incomplete.
// doctorSession is one storage observation shared between Doctor and
// Preflight. It exists so Preflight never inspects the schema twice, opens a
// second transaction, or reloads the graph.
type doctorSession struct {
	repository   string
	observedAt   time.Time
	schemaState  SchemaState
	schemaUsable bool
	diagnostics  []DoctorDiagnostic
	snapshot     *repositorySnapshot
}

// beginDoctor performs the schema, integrity, and repository-snapshot
// observations exactly once.
func (s Service) beginDoctor(ctx context.Context, repository string, observedAt time.Time) (doctorSession, error) {
	session := doctorSession{repository: repository, observedAt: observedAt, diagnostics: []DoctorDiagnostic{}}
	add := func(diagnostic DoctorDiagnostic) { session.diagnostics = append(session.diagnostics, diagnostic) }
	session.schemaUsable, session.schemaState = s.inspectSchemaInto(ctx, observedAt, add)
	s.checkIntegrity(ctx, session.schemaUsable, observedAt, add)

	// A nil store means the reader could not be opened at all; the integrity
	// section has already reported why, and inventing snapshot diagnostics from
	// an unopened database would be worse than reporting nothing here.
	if session.schemaUsable && s.Store != nil {
		snapshot, err := s.loadRepositorySnapshot(ctx, repository)
		switch {
		case errors.Is(err, indexstore.ErrRevisionUnavailable):
			add(DoctorDiagnostic{Code: CodeActiveGenerationMissing, Status: DiagnosticFail, Severity: SeverityCritical,
				Subject: repository, Detail: err.Error(), Remediation: RemediationRebuildIndex})
		case err != nil:
			return doctorSession{}, err
		default:
			session.snapshot = &snapshot
		}
	}
	return session, nil
}

func (s Service) Doctor(ctx context.Context, request DoctorRequest) (DoctorReport, error) {
	repository := strings.TrimSpace(request.Repository)
	if repository == "" {
		return DoctorReport{}, fmt.Errorf("repository is required")
	}
	if request.ObservedAt.IsZero() {
		return DoctorReport{}, fmt.Errorf("doctor observation time is required")
	}
	session, err := s.beginDoctor(ctx, repository, request.ObservedAt.UTC())
	if err != nil {
		return DoctorReport{}, err
	}
	return s.finishDoctor(ctx, request, session), nil
}

// finishDoctor runs the graph and external probes over one already-captured
// session and folds everything into the final status.
func (s Service) finishDoctor(ctx context.Context, request DoctorRequest, session doctorSession) DoctorReport {
	repository, observedAt := session.repository, session.observedAt
	report := DoctorReport{Repository: repository, ObservedAt: observedAt,
		SchemaState: session.schemaState, Diagnostics: append([]DoctorDiagnostic{}, session.diagnostics...)}
	add := func(diagnostic DoctorDiagnostic) { report.Diagnostics = append(report.Diagnostics, diagnostic) }
	unobservable := false

	if session.snapshot != nil {
		report.Evidence = session.snapshot.Evidence
		s.checkProjectionEvidence(*session.snapshot, add)
		if drift := s.checkDependencies(ctx, *session.snapshot, add); drift {
			report.SnapshotDrift = true
		}
	}

	s.probeRepositoryPolicy(ctx, repository, observedAt, add, &unobservable)
	s.probeRelays(ctx, repository, request, observedAt, add, &unobservable)

	sort.SliceStable(report.Diagnostics, func(i, j int) bool {
		left, right := report.Diagnostics[i], report.Diagnostics[j]
		if left.Code != right.Code {
			return left.Code < right.Code
		}
		if left.Subject != right.Subject {
			return left.Subject < right.Subject
		}
		return left.Detail < right.Detail
	})
	for _, diagnostic := range report.Diagnostics {
		switch diagnostic.Status {
		case DiagnosticPass:
			report.PassedChecks++
		case DiagnosticWarn:
			report.WarningChecks++
		case DiagnosticSkip:
			report.SkippedChecks++
		default:
			report.FailedChecks++
		}
	}
	switch {
	case report.SnapshotDrift || unobservable:
		report.Status = ReportIncomplete
	case report.FailedChecks > 0:
		report.Status = ReportFail
	case report.WarningChecks > 0:
		report.Status = ReportWarn
	default:
		report.Status = ReportPass
	}
	return report
}

// inspectSchemaInto reports migration state and returns whether current-schema
// checks may run at all, plus the observed state.
func (s Service) inspectSchemaInto(ctx context.Context, observedAt time.Time,
	add func(DoctorDiagnostic)) (bool, SchemaState) {
	if s.SchemaInspector == nil {
		add(DoctorDiagnostic{Code: CodeSchemaProbeSkipped, Status: DiagnosticSkip, Severity: SeverityInfo,
			Detail: "no schema inspector was configured"})
		return true, ""
	}
	inspection, err := s.SchemaInspector.InspectSchema(ctx)
	if err != nil {
		add(DoctorDiagnostic{Code: CodeSchemaCorrupt, Status: DiagnosticErr, Severity: SeverityCritical,
			Detail: err.Error(), Remediation: RemediationRestoreFromEvents, ObservedAt: &observedAt})
		return false, SchemaStateCorrupt
	}
	detail := inspection.Detail
	if detail == "" {
		detail = fmt.Sprintf("version %d of %d", inspection.FoundVersion, inspection.SupportedVersion)
	}
	switch inspection.State {
	case SchemaStateCurrent:
		add(DoctorDiagnostic{Code: CodeSchemaCurrent, Status: DiagnosticPass, Severity: SeverityInfo, Detail: detail})
		return true, inspection.State
	case SchemaStateMigrationRequired:
		add(DoctorDiagnostic{Code: CodeSchemaMigrationRequired, Status: DiagnosticFail, Severity: SeverityError,
			Detail: detail, Remediation: RemediationMigrateIndex})
	case SchemaStateTooNew:
		add(DoctorDiagnostic{Code: CodeSchemaTooNew, Status: DiagnosticFail, Severity: SeverityError,
			Detail: detail, Remediation: RemediationUpgradeBinary})
	case SchemaStateChecksumMismatch:
		add(DoctorDiagnostic{Code: CodeSchemaChecksumMismatch, Status: DiagnosticFail, Severity: SeverityCritical,
			Detail: detail, Remediation: RemediationRebuildIndex})
	default:
		add(DoctorDiagnostic{Code: CodeSchemaCorrupt, Status: DiagnosticFail, Severity: SeverityCritical,
			Detail: detail, Remediation: RemediationRestoreFromEvents})
	}
	return false, inspection.State
}

func (s Service) checkIntegrity(ctx context.Context, schemaUsable bool, observedAt time.Time, add func(DoctorDiagnostic)) {
	// Physical checks are valid on any schema, so they run even when the
	// database is too old or too new for the projection checks.
	if s.PhysicalIntegrityChecker != nil {
		if err := s.PhysicalIntegrityChecker.CheckPhysicalIntegrity(ctx); err != nil {
			add(DoctorDiagnostic{Code: CodeSQLiteIntegrityFailed, Status: DiagnosticFail, Severity: SeverityCritical,
				Detail: err.Error(), Remediation: RemediationRestoreFromEvents, ObservedAt: &observedAt})
		} else {
			add(DoctorDiagnostic{Code: CodeSQLiteIntegrityOK, Status: DiagnosticPass, Severity: SeverityInfo,
				ObservedAt: &observedAt})
		}
	}
	if !schemaUsable || s.IntegrityChecker == nil {
		return
	}
	if err := s.IntegrityChecker.CheckIntegrity(ctx); err != nil {
		add(DoctorDiagnostic{Code: CodeProjectionIntegrityFailed, Status: DiagnosticFail, Severity: SeverityCritical,
			Detail: err.Error(), Remediation: RemediationRebuildIndex, ObservedAt: &observedAt})
		return
	}
	add(DoctorDiagnostic{Code: CodeProjectionIntegrityOK, Status: DiagnosticPass, Severity: SeverityInfo,
		ObservedAt: &observedAt})
}

func (s Service) checkProjectionEvidence(snapshot repositorySnapshot, add func(DoctorDiagnostic)) {
	evidence := snapshot.Evidence
	if evidence.CoverageState == indexstore.CompletenessComplete && evidence.Completeness == indexstore.CompletenessComplete &&
		!evidence.MissingSeedProvenance {
		add(DoctorDiagnostic{Code: CodeCoverageComplete, Status: DiagnosticPass, Severity: SeverityInfo,
			Subject: evidence.GenerationID, Completeness: evidence.Completeness})
	} else {
		add(DoctorDiagnostic{Code: CodeCoverageIncomplete, Status: DiagnosticFail, Severity: SeverityError,
			Subject: evidence.GenerationID, Completeness: evidence.Completeness,
			Detail: fmt.Sprintf("coverage=%s completeness=%s missing_seed_provenance=%t reason=%s",
				evidence.CoverageState, evidence.Completeness, evidence.MissingSeedProvenance, evidence.CoverageReason),
			Remediation: RemediationResolveCoverageGap})
	}
	for _, gap := range evidence.OpenGaps {
		add(DoctorDiagnostic{Code: CodeCoverageGap, Status: DiagnosticFail, Severity: SeverityError,
			Subject: gap.ID, Detail: fmt.Sprintf("relay=%s stream=%s reason=%s", gap.Key.Relay, gap.Key.Stream, gap.Reason),
			Remediation: RemediationResolveCoverageGap})
	}
	switch {
	case evidence.PendingCount >= PendingParentsFailThreshold:
		add(DoctorDiagnostic{Code: CodePendingParentBuildup, Status: DiagnosticFail, Severity: SeverityError,
			Subject: evidence.GenerationID, Detail: fmt.Sprintf("%d pending operations await missing parents", evidence.PendingCount),
			Remediation: RemediationRestoreMissingParents})
	case evidence.PendingCount >= PendingParentsWarnThreshold:
		add(DoctorDiagnostic{Code: CodePendingParentsPresent, Status: DiagnosticWarn, Severity: SeverityWarning,
			Subject: evidence.GenerationID, Detail: fmt.Sprintf("%d pending operations await missing parents", evidence.PendingCount),
			Remediation: RemediationRestoreMissingParents})
	}
}

// checkDependencies composes the landed dependency validator and reports drift
// between the graph snapshot and the index snapshot this report already used.
func (s Service) checkDependencies(ctx context.Context, snapshot repositorySnapshot, add func(DoctorDiagnostic)) bool {
	if s.GraphSource == nil || s.DependencyValidator == nil {
		add(DoctorDiagnostic{Code: CodeDependencyPolicyUnconfigured, Status: DiagnosticWarn, Severity: SeverityWarning,
			Detail:      "no dependency policy was configured; graph checks were not run",
			Remediation: RemediationConfigureDependencyPolicy})
		return false
	}
	graph, err := s.GraphSource.Load(ctx, snapshot.Repository)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		add(DoctorDiagnostic{Code: CodeDependencyPolicyUnresolved, Status: DiagnosticFail, Severity: SeverityError,
			Detail: err.Error(), Remediation: RemediationConfigureDependencyPolicy})
		return false
	}
	if drift := graphDrift(snapshot, graph); drift != "" {
		add(DoctorDiagnostic{Code: CodeSnapshotDrift, Status: DiagnosticFail, Severity: SeverityError,
			Subject: snapshot.GenerationID, Detail: drift, SnapshotToken: graph.SnapshotToken,
			Remediation: RemediationRetryReport})
		return true
	}
	add(DoctorDiagnostic{Code: CodeDependencyPolicyResolved, Status: DiagnosticPass, Severity: SeverityInfo,
		Subject: graph.PolicyRevision, SnapshotToken: graph.SnapshotToken})

	// The already-proven graph is passed through, so the findings and the
	// snapshot token they are reported against cannot diverge.
	result, err := s.DependencyValidator.CheckHygieneSnapshot(ctx, graph)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		add(DoctorDiagnostic{Code: CodeDependencyPolicyUnresolved, Status: DiagnosticFail, Severity: SeverityError,
			Detail: err.Error(), Remediation: RemediationConfigureDependencyPolicy})
		return false
	}
	if len(result.Findings) == 0 {
		add(DoctorDiagnostic{Code: CodeDependencyGraphClean, Status: DiagnosticPass, Severity: SeverityInfo,
			SnapshotToken: result.SnapshotToken, Completeness: result.Completeness})
		return false
	}
	for _, finding := range result.Findings {
		add(DoctorDiagnostic{Code: CodeDependencyGraphFinding, Status: DiagnosticFail, Severity: SeverityError,
			Subject: finding.Code, Detail: dependencyFindingDetail(finding), Remediation: RemediationRepairDependencyGraph,
			Tasks: append([]string(nil), finding.Tasks...), EdgeID: finding.EdgeID, Relation: string(finding.Relation),
			Completeness: finding.Completeness, SnapshotToken: result.SnapshotToken})
	}
	return false
}

func dependencyFindingDetail(finding dependency.HygieneFinding) string {
	parts := make([]string, 0, 3)
	if finding.Detail != "" {
		parts = append(parts, finding.Detail)
	}
	if len(finding.Tasks) != 0 {
		parts = append(parts, "tasks="+strings.Join(finding.Tasks, ","))
	}
	if finding.EdgeID != "" {
		parts = append(parts, "edge="+finding.EdgeID)
	}
	return strings.Join(parts, " ")
}

// graphDrift reports the first difference between the graph snapshot and the
// index snapshot. Facts observed in two different states must never be
// combined into one verdict.
func graphDrift(snapshot repositorySnapshot, graph dependency.GraphSnapshot) string {
	if graph.GenerationID != snapshot.GenerationID {
		return fmt.Sprintf("graph generation %s does not match index generation %s", graph.GenerationID, snapshot.GenerationID)
	}
	if len(graph.Tasks) != len(snapshot.Tasks) {
		return fmt.Sprintf("graph has %d tasks and the index snapshot has %d", len(graph.Tasks), len(snapshot.Tasks))
	}
	revisions := make(map[string]string, len(snapshot.Tasks))
	frontiers := make(map[string]string, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		revisions[task.Key.TaskID] = task.ProjectionRevision
		frontiers[task.Key.TaskID] = task.FrontierDigest
	}
	for _, task := range graph.Tasks {
		revision, known := revisions[task.TaskID]
		if !known {
			return fmt.Sprintf("graph task %s is absent from the index snapshot", task.TaskID)
		}
		if revision != task.ProjectionRevision {
			return fmt.Sprintf("graph task %s projection revision disagrees with the index snapshot", task.TaskID)
		}
		if frontiers[task.TaskID] != task.FrontierDigest {
			return fmt.Sprintf("graph task %s frontier digest disagrees with the index snapshot", task.TaskID)
		}
	}
	return ""
}

func (s Service) probeRepositoryPolicy(ctx context.Context, repository string, observedAt time.Time,
	add func(DoctorDiagnostic), unobservable *bool) {
	if s.RepositoryPolicyProbe == nil {
		add(DoctorDiagnostic{Code: CodeRepositoryPolicyProbeSkipped, Status: DiagnosticSkip, Severity: SeverityInfo,
			Detail: "no coordination policy relays were configured"})
		return
	}
	evidence, err := s.RepositoryPolicyProbe.ResolveCurrent(ctx, repository)
	if err != nil {
		if ctx.Err() != nil {
			*unobservable = true
			return
		}
		add(DoctorDiagnostic{Code: CodeRepositoryPolicyUnresolved, Status: DiagnosticFail, Severity: SeverityError,
			Subject: repository, Detail: err.Error(), Remediation: RemediationConfigureRelays, ObservedAt: &observedAt})
		return
	}
	add(DoctorDiagnostic{Code: CodeRepositoryPolicyResolved, Status: DiagnosticPass, Severity: SeverityInfo,
		Subject: evidence.PolicyCoordinate, Detail: "event=" + evidence.EventID, ObservedAt: &observedAt})
}

func (s Service) probeRelays(ctx context.Context, repository string, request DoctorRequest,
	observedAt time.Time, add func(DoctorDiagnostic), unobservable *bool) {
	relays := sortedUniqueRelays(request.Relays)
	if s.RelayProbe == nil || len(relays) == 0 {
		add(DoctorDiagnostic{Code: CodeRelayProbeSkipped, Status: DiagnosticSkip, Severity: SeverityInfo,
			Detail: "no relays were configured"})
		return
	}
	limits := s.Limits.normalized()
	timeout := request.ProbeTimeout
	if timeout <= 0 {
		timeout = limits.ProbeTimeout
	}
	results, err := s.RelayProbe.Probe(ctx, RelayProbeRequest{
		Repository: repository, Relays: relays, Timeout: timeout, Concurrency: limits.RelayConcurrency})
	if err != nil {
		// The probe itself could not run, so relay health is unobserved rather
		// than observed-bad.
		*unobservable = true
		add(DoctorDiagnostic{Code: CodeRelayProbeSkipped, Status: DiagnosticErr, Severity: SeverityWarning,
			Detail: err.Error(), Remediation: RemediationRetryRelayProbe, ObservedAt: &observedAt})
		return
	}
	for _, result := range results {
		if result.Connected {
			add(DoctorDiagnostic{Code: CodeRelayConnected, Status: DiagnosticPass, Severity: SeverityInfo,
				Subject: result.Relay, Detail: fmt.Sprintf("events=%d", result.Events), ObservedAt: &observedAt})
			continue
		}
		add(DoctorDiagnostic{Code: CodeRelayUnreachable, Status: DiagnosticFail, Severity: SeverityError,
			Subject: result.Relay, Detail: result.Detail, Remediation: RemediationRetryRelayProbe, ObservedAt: &observedAt})
	}
}

func sortedUniqueRelays(values []string) []string {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			set[trimmed] = struct{}{}
		}
	}
	output := make([]string, 0, len(set))
	for value := range set {
		output = append(output, value)
	}
	sort.Strings(output)
	return output
}
