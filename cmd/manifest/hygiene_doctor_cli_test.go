package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/chebizarro/nostrig/internal/hygiene"
)

// cliHygieneDependencyPolicy writes a minimal valid policy for the fixture
// repository so doctor can exercise the resolved-policy path.
func cliHygieneDependencyPolicy(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.json")
	body := `{
		"schema": "manifest.dependency-policy.v1",
		"repository": "` + cliHistoryRepository + `",
		"relations": [
			{"relation":"blocked-by","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["none"]},
			{"relation":"blocks","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["none"]},
			{"relation":"parent-child","acyclic":true,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]}
		],
		"ready_status_categories": ["backlog","started","triage","unstarted"],
		"canceled_target_satisfies": false,
		"require_review_gate": false,
		"require_quality_gate": false,
		"require_claim_resolver": false
	}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOrphansCLIEmitsVersionedEnvelopeTextAndHygieneExit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	path := seedCLIHygieneIndex(t, true)
	root := newCLIGitFixture(t)

	output, err := runHistoryCLI(t, "orphans", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--git-repo", root, "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("orphans exit = %d err=%v out=%s", commandErrorExitCode(err), err, output)
	}
	var report orphansEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if report.Schema != "nostrig.orphans.v1" || report.Status != hygiene.ReportFail || !report.ScanComplete {
		t.Fatalf("orphans envelope=%#v", report)
	}
	if !report.Evidence.Authoritative || report.GitRoot != root || report.CandidateTasks != 2 {
		t.Fatalf("orphans evidence=%#v candidates=%d", report.Evidence, report.CandidateTasks)
	}
	// task-one is open and mentioned; task-two is closed and must never appear.
	if len(report.Findings) != 1 || report.Findings[0].TaskID != "task-one" ||
		report.Findings[0].Kind != hygiene.OrphanCanonicalIDReference || len(report.Findings[0].Commits) != 1 {
		t.Fatalf("orphans findings=%#v", report.Findings)
	}

	text, err := runHistoryCLI(t, "orphans", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--git-repo", root, "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("orphans text exit = %d err=%v", commandErrorExitCode(err), err)
	}
	if !strings.HasPrefix(text, "task_id\tstatus\tkind\tidentifier\tcommits\tremediation\n") ||
		!strings.Contains(text, "task-one\topen\tcanonical_id_reference\ttask-one\t") {
		t.Fatalf("orphans text=%q", text)
	}
}

func TestOrphansCLIReportsIncompleteGitEvidence(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	// A directory that is not a Git repository can never yield a clean report.
	output, err := runHistoryCLI(t, "orphans", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--git-repo", t.TempDir(), "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("orphans exit = %d err=%v", commandErrorExitCode(err), err)
	}
	if strings.TrimSpace(output) != "" {
		t.Fatalf("incomplete scan must not render by default: %q", output)
	}
	allowed, err := runHistoryCLI(t, "orphans", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--git-repo", t.TempDir(), "--at", cliHygieneEvaluatedAt, "--allow-incomplete")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("allow-incomplete exit = %d err=%v", commandErrorExitCode(err), err)
	}
	var report orphansEnvelope
	if err := json.Unmarshal([]byte(allowed), &report); err != nil {
		t.Fatal(err)
	}
	if report.Status != hygiene.ReportIncomplete || report.ScanComplete || report.ScanReason == "" {
		t.Fatalf("best-effort orphans report=%#v", report)
	}
	if _, err := runHistoryCLI(t, "orphans", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--max-commits", "0"); commandErrorExitCode(err) != exitUsage {
		t.Fatalf("max-commits validation exit = %d", commandErrorExitCode(err))
	}
}

func TestDoctorCLIAuditsAHealthyIndex(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	policy := cliHygieneDependencyPolicy(t)

	output, err := runHistoryCLI(t, "doctor", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--dependency-policy", policy, "--at", cliHygieneEvaluatedAt)
	if err != nil {
		t.Fatalf("doctor err=%v out=%s", err, output)
	}
	var report doctorEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if report.Schema != "nostrig.doctor.v1" || report.Status != hygiene.ReportPass || report.SnapshotDrift {
		t.Fatalf("doctor envelope status=%s drift=%v", report.Status, report.SnapshotDrift)
	}
	if report.SchemaState != hygiene.SchemaStateCurrent || report.FailedChecks != 0 {
		t.Fatalf("doctor schema=%s failed=%d", report.SchemaState, report.FailedChecks)
	}
	present := map[string]hygiene.DoctorDiagnostic{}
	for _, diagnostic := range report.Diagnostics {
		present[diagnostic.Code] = diagnostic
	}
	for _, code := range []string{hygiene.CodeSchemaCurrent, hygiene.CodeSQLiteIntegrityOK,
		hygiene.CodeProjectionIntegrityOK, hygiene.CodeCoverageComplete,
		hygiene.CodeDependencyPolicyResolved, hygiene.CodeDependencyGraphClean} {
		if _, ok := present[code]; !ok {
			t.Fatalf("missing diagnostic %s in %#v", code, present)
		}
	}
	// Unconfigured optional probes are explicit skips, never silent passes.
	for _, code := range []string{hygiene.CodeRepositoryPolicyProbeSkipped, hygiene.CodeRelayProbeSkipped} {
		if present[code].Status != hygiene.DiagnosticSkip {
			t.Fatalf("diagnostic %s = %#v", code, present[code])
		}
	}

	text, err := runHistoryCLI(t, "doctor", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--dependency-policy", policy, "--at", cliHygieneEvaluatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "code\tstatus\tseverity\tsubject\tremediation\tdetail\n") ||
		!strings.Contains(text, "schema_current\tpass\t") || !strings.Contains(text, "summary\tpass\t") {
		t.Fatalf("doctor text=%q", text)
	}
}

func TestDoctorCLIReportsUnconfiguredDependencyPolicyAsWarning(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	t.Setenv("MANIFEST_DEPENDENCY_POLICY", "")
	output, err := runHistoryCLI(t, "doctor", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt)
	if err != nil {
		t.Fatalf("doctor err=%v out=%s", err, output)
	}
	var report doctorEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.Status != hygiene.ReportWarn || report.WarningChecks == 0 {
		t.Fatalf("doctor status=%s warnings=%d", report.Status, report.WarningChecks)
	}
	found := false
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Code == hygiene.CodeDependencyPolicyUnconfigured {
			found = diagnostic.Status == hygiene.DiagnosticWarn &&
				diagnostic.Remediation == hygiene.RemediationConfigureDependencyPolicy
		}
	}
	if !found {
		t.Fatalf("diagnostics=%#v", report.Diagnostics)
	}
}

func TestDoctorCLIReportsIncompleteCoverageAsAnAuthoritativeFailure(t *testing.T) {
	path := seedCLIHygieneIndex(t, false)
	output, err := runHistoryCLI(t, "doctor", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("doctor exit = %d err=%v", commandErrorExitCode(err), err)
	}
	var report doctorEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	// Unproven coverage is doctor's subject matter, so it fails rather than
	// suppressing the whole report.
	if report.Status != hygiene.ReportFail {
		t.Fatalf("doctor status = %s, want fail", report.Status)
	}
	found := false
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Code == hygiene.CodeCoverageIncomplete {
			found = diagnostic.Status == hygiene.DiagnosticFail
		}
	}
	if !found {
		t.Fatalf("diagnostics=%#v", report.Diagnostics)
	}
}

func TestDoctorCLIDiagnosesOldAndCorruptDatabasesWithoutModifyingThem(t *testing.T) {
	old := seedCLIHygieneIndex(t, true)
	// Roll the recorded schema back so the ordinary reader would refuse it.
	rollbackSchema(t, old)
	before, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}

	output, err := runHistoryCLI(t, "doctor", "--json", "--index-db", old, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("doctor exit = %d err=%v out=%s", commandErrorExitCode(err), err, output)
	}
	var report doctorEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.SchemaState != hygiene.SchemaStateMigrationRequired {
		t.Fatalf("schema state = %s", report.SchemaState)
	}
	migration, physical := false, false
	for _, diagnostic := range report.Diagnostics {
		switch diagnostic.Code {
		case hygiene.CodeSchemaMigrationRequired:
			migration = diagnostic.Remediation == hygiene.RemediationMigrateIndex
		case hygiene.CodeSQLiteIntegrityOK:
			physical = true
		case hygiene.CodeProjectionIntegrityOK, hygiene.CodeCoverageComplete, hygiene.CodeCoverageIncomplete:
			t.Fatalf("current-schema checks ran on an old database: %s", diagnostic.Code)
		}
	}
	if !migration || !physical {
		t.Fatalf("diagnostics=%#v", report.Diagnostics)
	}
	after, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("doctor modified the old database it diagnosed")
	}

	corrupt := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("not a sqlite database at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err = runHistoryCLI(t, "doctor", "--json", "--index-db", corrupt, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("corrupt doctor exit = %d err=%v out=%s", commandErrorExitCode(err), err, output)
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.SchemaState != hygiene.SchemaStateCorrupt {
		t.Fatalf("corrupt schema state = %s", report.SchemaState)
	}
}

func TestDoctorCLIValidatesFlags(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	if _, err := runHistoryCLI(t, "doctor", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--probe-timeout", "0s"); commandErrorExitCode(err) != exitUsage {
		t.Fatalf("probe-timeout validation exit = %d", commandErrorExitCode(err))
	}
	if _, err := runHistoryCLI(t, "doctor", "--index-db", path, "--repo-addr", ""); commandErrorExitCode(err) != exitUsage {
		t.Fatalf("missing repository exit = %d", commandErrorExitCode(err))
	}
	if _, err := runHistoryCLI(t, "doctor", "--repo-addr", cliHistoryRepository,
		"--index-db", ""); commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("missing index exit = %d", commandErrorExitCode(err))
	}
}

func TestHygieneDoctorCommandsAreRegistered(t *testing.T) {
	registered := make(map[string]bool)
	for _, command := range newRootCmd().Commands() {
		registered[command.Name()] = true
	}
	for _, name := range []string{"orphans", "doctor"} {
		if !registered[name] {
			t.Fatalf("root command is missing %q", name)
		}
	}
}

// newCLIGitFixture builds a repository whose history mentions the open fixture
// task and a closed one that must never be reported.
func newCLIGitFixture(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		command := exec.Command("git", args...)
		command.Dir = root
		command.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Hygiene", "GIT_AUTHOR_EMAIL=hygiene@example.com",
			"GIT_COMMITTER_NAME=Hygiene", "GIT_COMMITTER_EMAIL=hygiene@example.com",
			"GIT_AUTHOR_DATE=2001-09-09T01:46:40+00:00", "GIT_COMMITTER_DATE=2001-09-09T01:46:40+00:00")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.name", "Hygiene")
	run("config", "user.email", "hygiene@example.com")
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("work"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "file.txt")
	run("commit", "-m", "implement task-one and finish task-two")
	return root
}

// rollbackSchema removes the newest recorded migration so the fixture looks
// like a database written by an older binary. Only the migration ledger is
// edited; every projection row stays intact.
func rollbackSchema(t *testing.T, path string) {
	t.Helper()
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(absolute)+"?_pragma=busy_timeout%285000%29")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE version=(SELECT MAX(version) FROM schema_migrations)`); err != nil {
		t.Fatal(err)
	}
}
