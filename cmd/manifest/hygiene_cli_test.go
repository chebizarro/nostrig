package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// cliHygieneEvaluatedAt is a fixed UTC evaluation instant so every assertion in
// this file is independent of wall-clock time.
const cliHygieneEvaluatedAt = "2001-09-09T01:46:40Z"

// seedCLIHygieneIndex builds a small repository whose tasks exercise every
// stale and lint branch the CLI has to render.
func seedCLIHygieneIndex(t testing.TB, complete bool) string {
	t.Helper()
	path := t.TempDir() + "/hygiene.db"
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	idx, err := indexer.New(store, cliHistoryAuthorizer{}, nil,
		indexer.Options{Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "cli-hygiene-test"}})
	if err != nil {
		store.Close()
		t.Fatal(err)
	}

	// task-one: an open bug whose description satisfies the frozen template.
	oneTitle := cliHistoryOperation(t, "task-one", 100, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"Open bug"`)})
	oneOpen := cliHistoryOperation(t, "task-one", 110, protocol.Operation{Op: protocol.OpLifecycleTransition,
		Value: mustCLIJSON(t, materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}), Parents: []string{oneTitle.ID.Hex()}})
	oneType := cliHistoryOperation(t, "task-one", 120, protocol.Operation{Op: protocol.OpFieldSet, Field: "issue_type",
		Value: json.RawMessage(`"bug"`), Parents: []string{oneOpen.ID.Hex()}})
	oneDescription := cliHistoryOperation(t, "task-one", 130, protocol.Operation{Op: protocol.OpFieldSet, Field: "description",
		Value: json.RawMessage(`"## Reproduction\nrun it twice\n\n## Expected Behavior\nit works\n"`), Parents: []string{oneType.ID.Hex()}})

	// task-two: a completed task with no description. Closed work is still
	// linted but is never stale.
	twoTitle := cliHistoryOperation(t, "task-two", 140, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"Closed task"`)})
	twoType := cliHistoryOperation(t, "task-two", 150, protocol.Operation{Op: protocol.OpFieldSet, Field: "issue_type",
		Value: json.RawMessage(`"task"`), Parents: []string{twoTitle.ID.Hex()}})
	twoClosed := cliHistoryOperation(t, "task-two", 160, protocol.Operation{Op: protocol.OpLifecycleTransition,
		Value: mustCLIJSON(t, materializer.LifecycleTransitionPayload{Status: "closed", StatusCategory: protocol.StatusCompleted}), Parents: []string{twoType.ID.Hex()}})

	// task-three: an open task whose issue type has no template.
	threeTitle := cliHistoryOperation(t, "task-three", 170, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"Custom type"`)})
	threeOpen := cliHistoryOperation(t, "task-three", 180, protocol.Operation{Op: protocol.OpLifecycleTransition,
		Value: mustCLIJSON(t, materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}), Parents: []string{threeTitle.ID.Hex()}})
	threeType := cliHistoryOperation(t, "task-three", 190, protocol.Operation{Op: protocol.OpFieldSet, Field: "issue_type",
		Value: json.RawMessage(`"widget"`), Parents: []string{threeOpen.ID.Hex()}})

	for _, event := range []*gonostr.Event{oneTitle, oneOpen, oneType, oneDescription,
		twoTitle, twoType, twoClosed, threeTitle, threeOpen, threeType} {
		raw, err := json.Marshal(event)
		if err != nil {
			store.Close()
			t.Fatal(err)
		}
		if _, err := idx.Ingest(context.Background(), indexer.SourceEnvelope{Relay: "wss://relay.example", Event: event, Raw: raw,
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: indexstore.RelayStreamOperations,
			FilterDigest: "cli-hygiene", ScanGeneration: "cli-hygiene", ReceivedAt: time.Unix(200, 0).UTC()}); err != nil {
			store.Close()
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
	}
	if complete {
		key := indexstore.CursorKey{Relay: "wss://relay.example", Repository: cliHistoryRepository,
			Stream: indexstore.RelayStreamOperations, FilterDigest: "cli-hygiene"}
		if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
			return tx.PutCoverage(context.Background(), indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
				SemanticState: indexstore.CompletenessComplete, ScanGeneration: "cli-hygiene", LowerBound: 0, UpperBound: 1000,
				Cursor: indexstore.RelayCursor{Key: key, ScanGeneration: "cli-hygiene", LowerBound: 0, UpperBound: 1000,
					LastSuccessAt: time.Unix(1000, 0).UTC()}, ObservedAt: time.Unix(1000, 0).UTC()})
		}); err != nil {
			store.Close()
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStaleCLIEmitsVersionedEnvelopeTextAndHygieneExit(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)

	output, err := runHistoryCLI(t, "stale", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository, "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("stale exit = %d err=%v out=%s", commandErrorExitCode(err), err, output)
	}
	var report staleEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if report.Schema != "nostrig.stale.v1" || report.Status != hygiene.ReportFail || report.Days != hygiene.DefaultStaleDays {
		t.Fatalf("stale envelope=%#v", report)
	}
	if !report.Evidence.Authoritative || report.Evidence.IndexProofToken == "" || report.Repository != cliHistoryRepository {
		t.Fatalf("stale evidence=%#v", report.Evidence)
	}
	evaluatedAt, err := time.Parse(time.RFC3339, cliHygieneEvaluatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !report.EvaluatedAt.Equal(evaluatedAt) || report.CutoffAt != evaluatedAt.Add(-30*24*time.Hour).Unix() {
		t.Fatalf("stale evaluation window: at=%s cutoff=%d", report.EvaluatedAt, report.CutoffAt)
	}
	// Only the two open tasks qualify; the completed task is never stale.
	if len(report.Findings) != 2 || report.Findings[0].TaskID != "task-one" || report.Findings[1].TaskID != "task-three" {
		t.Fatalf("stale findings=%#v", report.Findings)
	}
	for _, finding := range report.Findings {
		if finding.Reason != hygiene.StaleOlderThanCutoff || finding.ActivitySource == "" || finding.LastActivityAt == nil {
			t.Fatalf("stale finding=%#v", finding)
		}
	}

	text, err := runHistoryCLI(t, "stale", "--index-db", path, "--repo-addr", cliHistoryRepository, "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("stale text exit = %d err=%v", commandErrorExitCode(err), err)
	}
	if !strings.HasPrefix(text, "task_id\tstatus\treason\tseverity\tlast_activity_at\tactivity_source\tremediation\n") {
		t.Fatalf("stale text header=%q", text)
	}
	if !strings.Contains(text, "task-one\topen\tolder_than_cutoff\terror\t") {
		t.Fatalf("stale text rows=%q", text)
	}
}

func TestStaleCLIDayWindowAndUsageValidation(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)

	// A window wide enough to cover the whole fixture history passes cleanly.
	output, err := runHistoryCLI(t, "stale", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt, "--days", "36500")
	if err != nil {
		t.Fatalf("wide window err=%v out=%s", err, output)
	}
	var report staleEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.Status != hygiene.ReportPass || len(report.Findings) != 0 || report.Days != 36500 {
		t.Fatalf("wide window report=%#v", report)
	}

	for _, args := range [][]string{
		{"stale", "--days", "0"},
		{"stale", "--days", "36501"},
		{"stale", "--at", "not-a-time"},
	} {
		full := append(append([]string(nil), args...), "--index-db", path, "--repo-addr", cliHistoryRepository)
		if _, err := runHistoryCLI(t, full...); commandErrorExitCode(err) != exitUsage {
			t.Fatalf("args %v exit = %d err=%v", args, commandErrorExitCode(err), err)
		}
	}
}

func TestStaleCLIRefusesUnprovenEvidenceUnlessAllowed(t *testing.T) {
	path := seedCLIHygieneIndex(t, false)

	output, err := runHistoryCLI(t, "stale", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository, "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("incomplete exit = %d err=%v", commandErrorExitCode(err), err)
	}
	if strings.TrimSpace(output) != "" {
		t.Fatalf("unproven evidence must not render a report by default: %q", output)
	}

	allowed, err := runHistoryCLI(t, "stale", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt, "--allow-incomplete")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("allow-incomplete exit = %d err=%v", commandErrorExitCode(err), err)
	}
	var report staleEnvelope
	if err := json.Unmarshal([]byte(allowed), &report); err != nil {
		t.Fatalf("decode %q: %v", allowed, err)
	}
	if report.Status != hygiene.ReportIncomplete || report.Evidence.Authoritative {
		t.Fatalf("best-effort report must stay incomplete: %#v", report)
	}
}

func TestLintCLIEmitsVersionedEnvelopeTextAndHygieneExit(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)

	output, err := runHistoryCLI(t, "lint", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("lint exit = %d err=%v out=%s", commandErrorExitCode(err), err, output)
	}
	var report lintEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if report.Schema != "nostrig.lint.v1" || report.Status != hygiene.ReportFail ||
		report.RuleSetVersion != hygiene.LintRuleSetVersion || report.EvaluatedTasks != 3 {
		t.Fatalf("lint envelope=%#v", report)
	}
	if len(report.Findings) != 2 {
		t.Fatalf("lint findings=%#v", report.Findings)
	}
	// task-one satisfies the bug template; the closed task and the custom type
	// do not, and findings are ordered by task ID.
	if report.Findings[0].TaskID != "task-three" || report.Findings[0].Code != hygiene.LintUnknownIssueType ||
		report.Findings[0].Severity != hygiene.SeverityWarning {
		t.Fatalf("lint finding 0=%#v", report.Findings[0])
	}
	if report.Findings[1].TaskID != "task-two" || report.Findings[1].Code != hygiene.LintMissingDescription ||
		report.Findings[1].Severity != hygiene.SeverityError {
		t.Fatalf("lint finding 1=%#v", report.Findings[1])
	}

	text, err := runHistoryCLI(t, "lint", "--index-db", path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("lint text exit = %d err=%v", commandErrorExitCode(err), err)
	}
	if !strings.HasPrefix(text, "task_id\tcode\tseverity\tissue_type\tsection\tremediation\tmessage\n") {
		t.Fatalf("lint text header=%q", text)
	}
	if !strings.Contains(text, "task-two\tmissing_description\terror\ttask\t\tcomplete_description_template\t") {
		t.Fatalf("lint text rows=%q", text)
	}
}

func TestLintCLIAcceptsTheSharedEvaluationInstantAndRequiresIndex(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	// Every hygiene command accepts one `--at` so an aggregate run can stamp
	// all of its components identically. Lint records it as provenance only.
	output, err := runHistoryCLI(t, "lint", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("lint --at exit = %d err=%v", commandErrorExitCode(err), err)
	}
	var stamped lintEnvelope
	if err := json.Unmarshal([]byte(output), &stamped); err != nil {
		t.Fatal(err)
	}
	evaluatedAt, err := time.Parse(time.RFC3339, cliHygieneEvaluatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !stamped.EvaluatedAt.Equal(evaluatedAt) {
		t.Fatalf("lint evaluated_at = %s, want %s", stamped.EvaluatedAt, evaluatedAt)
	}
	// The recorded instant must not change any rule outcome.
	plain, err := runHistoryCLI(t, "lint", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("lint exit = %d err=%v", commandErrorExitCode(err), err)
	}
	var unstamped lintEnvelope
	if err := json.Unmarshal([]byte(plain), &unstamped); err != nil {
		t.Fatal(err)
	}
	if len(unstamped.Findings) != len(stamped.Findings) || unstamped.Status != stamped.Status {
		t.Fatalf("--at changed lint results: %#v vs %#v", unstamped.Status, stamped.Status)
	}
	if _, err := runHistoryCLI(t, "lint", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--at", "not-a-time"); commandErrorExitCode(err) != exitUsage {
		t.Fatalf("invalid --at exit = %d", commandErrorExitCode(err))
	}
	if _, err := runHistoryCLI(t, "lint", "--repo-addr", cliHistoryRepository, "--index-db", ""); commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("missing index exit = %d err=%v", commandErrorExitCode(err), err)
	}
	if _, err := runHistoryCLI(t, "stale", "--index-db", path, "--repo-addr", ""); commandErrorExitCode(err) != exitUsage {
		t.Fatalf("missing repository exit = %d err=%v", commandErrorExitCode(err), err)
	}
}

func TestHygieneCommandsAreRegisteredOnTheRootCommand(t *testing.T) {
	registered := make(map[string]bool)
	for _, command := range newRootCmd().Commands() {
		registered[command.Name()] = true
	}
	for _, name := range []string{"stale", "lint"} {
		if !registered[name] {
			t.Fatalf("root command is missing %q", name)
		}
	}
}
