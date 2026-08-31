package main

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/spf13/cobra"
)

func TestStatsCLIEmitsVersionedEnvelopeAndReadinessDerivedCount(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	policy := cliHygieneDependencyPolicy(t)

	output, err := runHistoryCLI(t, "stats", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--dependency-policy", policy, "--at", cliHygieneEvaluatedAt)
	if err != nil {
		t.Fatalf("stats err=%v out=%s", err, output)
	}
	var report statsEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if report.Schema != "nostrig.stats.v1" || report.Status != hygiene.ReportPass || report.SnapshotDrift {
		t.Fatalf("stats envelope status=%s drift=%v", report.Status, report.SnapshotDrift)
	}
	if report.TotalTasks != 3 {
		t.Fatalf("total tasks = %d, want 3", report.TotalTasks)
	}
	// The ready count comes from the dependency engine, not a status guess.
	if report.ReadyCount == nil || report.ExcludedCount == nil {
		t.Fatalf("ready=%v excluded=%v", report.ReadyCount, report.ExcludedCount)
	}
	if *report.ReadyCount+*report.ExcludedCount != report.TotalTasks {
		t.Fatalf("ready %d + excluded %d != %d tasks", *report.ReadyCount, *report.ExcludedCount, report.TotalTasks)
	}
	if report.GraphToken == "" || report.PolicyRevision == "" {
		t.Fatalf("missing readiness proof coordinates: %#v", report)
	}
	// Groupings are sorted arrays with explicit sentinels, never maps.
	for name, counts := range map[string][]hygiene.Count{
		"by_status": report.ByStatus, "by_status_category": report.ByStatusCategory,
		"by_priority": report.ByPriority, "by_issue_type": report.ByIssueType, "by_assignee": report.ByAssignee,
	} {
		if counts == nil {
			t.Fatalf("%s serialized as null instead of an array", name)
		}
	}
	if len(report.RecentActivity) != 6 {
		t.Fatalf("recent activity buckets=%#v", report.RecentActivity)
	}
	unassigned := 0
	for _, count := range report.ByAssignee {
		if count.Key == hygiene.StatsUnassignedKey {
			unassigned = count.Count
		}
	}
	if unassigned != 3 {
		t.Fatalf("by_assignee=%#v", report.ByAssignee)
	}

	text, err := runHistoryCLI(t, "stats", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--dependency-policy", policy, "--at", cliHygieneEvaluatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "grouping\tkey\tcount\n") || !strings.Contains(text, "summary\tpass\ttotal=3\tready=") {
		t.Fatalf("stats text=%q", text)
	}
}

func TestStatsCLIWithoutAPolicyIsIncompleteRatherThanInferred(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	t.Setenv("MANIFEST_DEPENDENCY_POLICY", "")
	output, err := runHistoryCLI(t, "stats", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--at", cliHygieneEvaluatedAt, "--allow-incomplete")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("stats exit = %d err=%v", commandErrorExitCode(err), err)
	}
	var report statsEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.Status != hygiene.ReportIncomplete || report.ReadyCount != nil {
		t.Fatalf("status=%s ready=%v", report.Status, report.ReadyCount)
	}
	// The grouped counts remain usable even without a readiness verdict.
	if report.TotalTasks != 3 {
		t.Fatalf("total tasks = %d", report.TotalTasks)
	}
}

func TestPreflightCLIAggregatesEveryComponent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	path := seedCLIHygieneIndex(t, true)
	policy := cliHygieneDependencyPolicy(t)
	root := newCLIGitFixture(t)

	output, err := runHistoryCLI(t, "preflight", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--dependency-policy", policy, "--git-repo", root, "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("preflight exit = %d err=%v out=%s", commandErrorExitCode(err), err, output)
	}
	var report preflightEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if report.Schema != "nostrig.preflight.v1" || report.Status != hygiene.ReportFail {
		t.Fatalf("preflight envelope status=%s", report.Status)
	}
	want := []string{hygiene.PreflightDoctor, hygiene.PreflightLint, hygiene.PreflightOrphans, hygiene.PreflightStale}
	if len(report.Components) != len(want) {
		t.Fatalf("components=%#v", report.Components)
	}
	for index, name := range want {
		if report.Components[index].Name != name {
			t.Fatalf("component %d = %s, want %s", index, report.Components[index].Name, name)
		}
	}
	// Every component report is published and shares one evaluation instant.
	if report.Doctor == nil || report.Lint == nil || report.Orphans == nil || report.Stale == nil {
		t.Fatalf("missing component reports: %#v", report)
	}
	if !report.Stale.EvaluatedAt.Equal(report.EvaluatedAt) || !report.Orphans.ObservedAt.Equal(report.EvaluatedAt) ||
		!report.Doctor.ObservedAt.Equal(report.EvaluatedAt) || !report.Lint.EvaluatedAt.Equal(report.EvaluatedAt) {
		t.Fatalf("components disagree on the evaluation instant")
	}
	if report.Doctor.Status != hygiene.ReportPass {
		t.Fatalf("doctor component = %s", report.Doctor.Status)
	}

	text, err := runHistoryCLI(t, "preflight", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--dependency-policy", policy, "--git-repo", root, "--at", cliHygieneEvaluatedAt)
	if commandErrorExitCode(err) != exitHygiene {
		t.Fatalf("preflight text exit = %d err=%v", commandErrorExitCode(err), err)
	}
	if !strings.HasPrefix(text, "component\tstatus\tfindings\tdetail\n") || !strings.Contains(text, "summary\tfail\n") {
		t.Fatalf("preflight text=%q", text)
	}
	for _, name := range want {
		if !strings.Contains(text, name+"\t") {
			t.Fatalf("preflight text is missing component %s: %q", name, text)
		}
	}
}

func TestPreflightCLILetsIncompleteDominateFailure(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	policy := cliHygieneDependencyPolicy(t)
	// A non-repository Git root means the aggregate is not proven, so it must
	// exit 7 even though the stale component found real work.
	output, err := runHistoryCLI(t, "preflight", "--json", "--index-db", path, "--repo-addr", cliHistoryRepository,
		"--dependency-policy", policy, "--git-repo", t.TempDir(), "--at", cliHygieneEvaluatedAt, "--allow-incomplete")
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("preflight exit = %d err=%v", commandErrorExitCode(err), err)
	}
	var report preflightEnvelope
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.Status != hygiene.ReportIncomplete {
		t.Fatalf("status=%s", report.Status)
	}
	if report.Stale == nil || report.Stale.Status != hygiene.ReportFail {
		t.Fatalf("the failing component must stay visible: %#v", report.Stale)
	}
}

func TestPreflightCLIValidatesFlags(t *testing.T) {
	path := seedCLIHygieneIndex(t, true)
	for _, args := range [][]string{
		{"preflight", "--days", "0"},
		{"preflight", "--max-commits", "0"},
		{"preflight", "--probe-timeout", "0s"},
		{"preflight", "--at", "not-a-time"},
	} {
		full := append(append([]string(nil), args...), "--index-db", path, "--repo-addr", cliHistoryRepository)
		if _, err := runHistoryCLI(t, full...); commandErrorExitCode(err) != exitUsage {
			t.Fatalf("args %v exit = %d", args, commandErrorExitCode(err))
		}
	}
	if _, err := runHistoryCLI(t, "preflight", "--repo-addr", cliHistoryRepository,
		"--index-db", ""); commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("missing index exit = %d", commandErrorExitCode(err))
	}
}

func TestAllSixHygieneCommandsAreRegistered(t *testing.T) {
	registered := make(map[string]bool)
	for _, command := range newRootCmd().Commands() {
		registered[command.Name()] = true
	}
	for _, name := range []string{"stale", "lint", "orphans", "doctor", "stats", "preflight"} {
		if !registered[name] {
			t.Fatalf("root command is missing %q", name)
		}
	}
	// Every hygiene command must accept the same shared flag surface.
	for _, name := range []string{"stale", "lint", "orphans", "doctor", "stats", "preflight"} {
		var command *cobra.Command
		for _, candidate := range newRootCmd().Commands() {
			if candidate.Name() == name {
				command = candidate
			}
		}
		if command == nil {
			t.Fatalf("command %q was not found", name)
		}
		for _, flag := range []string{"index-db", "repo-addr", "timeout", "allow-incomplete", "at", "json"} {
			if command.Flags().Lookup(flag) == nil {
				t.Fatalf("command %q is missing the shared --%s flag", name, flag)
			}
		}
	}
}
