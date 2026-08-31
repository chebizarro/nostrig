package hygiene

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

var orphanObservedAt = time.Unix(1_000_000_000, 0).UTC()

// fakeGitScanner replays a canned commit corpus through the production
// identifier-matching rules, so orphan tests exercise real boundary semantics
// without requiring git.
type fakeGitScanner struct {
	commits  []gitCommit
	shallow  bool
	complete bool
	reason   ScanReason
	err      error
	seen     []string
	scans    int
}

func (f *fakeGitScanner) Scan(_ context.Context, request GitScanRequest) (GitScanResult, error) {
	if f.err != nil {
		return GitScanResult{}, f.err
	}
	f.scans++
	f.seen = append([]string(nil), request.Identifiers...)
	result := GitScanResult{Root: request.Root, Complete: f.complete, Shallow: f.shallow,
		Reason: f.reason, ScannedCommits: len(f.commits), Matches: map[string][]string{}}
	for _, commit := range f.commits {
		for _, identifier := range request.Identifiers {
			if !containsIdentifier(commit.message, identifier) {
				continue
			}
			if !containsString(result.Matches[identifier], commit.hash) {
				result.Matches[identifier] = append(result.Matches[identifier], commit.hash)
			}
		}
	}
	for identifier := range result.Matches {
		sort.Strings(result.Matches[identifier])
	}
	return result, nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func commit(hash, message string) gitCommit {
	return gitCommit{hash: strings.Repeat(hash, 40), message: message}
}

func TestOrphansMatchesCanonicalIDsAliasesAndCandidateStatusesOnly(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-open", Status: "open", StatusCategory: protocol.StatusUnstarted}},
		fixtureTask{State: protocol.TaskStateV3{ID: "task-active", Status: "In-Progress", StatusCategory: protocol.StatusStarted,
			Aliases: []string{"MAN-7"}}},
		fixtureTask{State: protocol.TaskStateV3{ID: "task-blocked", Status: "blocked", StatusCategory: protocol.StatusStarted}},
		fixtureTask{State: protocol.TaskStateV3{ID: "task-deferred", Status: "deferred", StatusCategory: protocol.StatusBacklog}},
		fixtureTask{State: protocol.TaskStateV3{ID: "task-closed", Status: "closed", StatusCategory: protocol.StatusCompleted}},
	)
	scanner := &fakeGitScanner{complete: true, commits: []gitCommit{
		commit("a", "implement task-open"),
		commit("b", "more work on task:task-open"),
		commit("c", "ship MAN-7 finally"),
		commit("d", "also touched task-blocked and task-deferred and task-closed"),
		commit("e", "unrelated task-opened work"),
	}}
	report, err := Service{Store: store, GitScanner: scanner}.Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, GitRoot: "/tmp/repo", ObservedAt: orphanObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportFail || !report.ScanComplete || report.CandidateTasks != 2 {
		t.Fatalf("report status=%s complete=%v candidates=%d", report.Status, report.ScanComplete, report.CandidateTasks)
	}
	if report.ObservedAt != orphanObservedAt || report.GitRoot != "/tmp/repo" {
		t.Fatalf("observation=%s root=%s", report.ObservedAt, report.GitRoot)
	}
	// Blocked, deferred, and closed tasks are never scanned.
	for _, identifier := range scanner.seen {
		if strings.Contains(identifier, "blocked") || strings.Contains(identifier, "deferred") || strings.Contains(identifier, "closed") {
			t.Fatalf("non-candidate identifier %q was scanned", identifier)
		}
	}
	want := []struct {
		taskID, identifier string
		kind               OrphanReferenceKind
		commits            int
	}{
		{"task-active", "MAN-7", OrphanAliasReference, 1},
		{"task-open", "task-open", OrphanCanonicalIDReference, 1},
		{"task-open", "task:task-open", OrphanCanonicalIDReference, 1},
	}
	if len(report.Findings) != len(want) {
		t.Fatalf("findings=%#v", report.Findings)
	}
	for index, expected := range want {
		got := report.Findings[index]
		if got.TaskID != expected.taskID || got.Identifier != expected.identifier ||
			got.Kind != expected.kind || len(got.Commits) != expected.commits {
			t.Fatalf("finding %d = %#v, want %#v", index, got, expected)
		}
		if got.Severity != SeverityError || got.Remediation != RemediationReviewCommittedOpenTask {
			t.Fatalf("finding %d severity/remediation = %#v", index, got)
		}
	}
}

func TestOrphansDeduplicatesCommitsAndSortsThem(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-one", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
	scanner := &fakeGitScanner{complete: true, commits: []gitCommit{
		commit("c", "task-one"), commit("a", "task-one again"), commit("b", "task-one once more"),
		{hash: strings.Repeat("a", 40), message: "duplicate hash for task-one"},
	}}
	report, err := Service{Store: store, GitScanner: scanner}.Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("findings=%#v", report.Findings)
	}
	commits := report.Findings[0].Commits
	if len(commits) != 3 || !sort.StringsAreSorted(commits) {
		t.Fatalf("commits=%#v", commits)
	}
	if report.GitRoot != "." {
		t.Fatalf("default git root = %q", report.GitRoot)
	}
}

func TestOrphansTreatsSharedAliasesAsAmbiguousAndIncomplete(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-one", Status: "open", StatusCategory: protocol.StatusUnstarted,
			Aliases: []string{"SHARED-1"}}},
		fixtureTask{State: protocol.TaskStateV3{ID: "task-two", Status: "open", StatusCategory: protocol.StatusUnstarted,
			Aliases: []string{"SHARED-1"}}},
	)
	scanner := &fakeGitScanner{complete: true, commits: []gitCommit{commit("a", "work on SHARED-1")}}
	report, err := Service{Store: store, GitScanner: scanner}.Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete || report.ScanComplete || report.ScanReason != ScanAmbiguousIdentifier {
		t.Fatalf("ambiguous report status=%s complete=%v reason=%s", report.Status, report.ScanComplete, report.ScanReason)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("an ambiguous alias must resolve to no task: %#v", report.Findings)
	}
	if len(report.Diagnostics) == 0 || report.Diagnostics[0].Code != "ambiguous_alias_reference" {
		t.Fatalf("diagnostics=%#v", report.Diagnostics)
	}
	for _, identifier := range scanner.seen {
		if identifier == "SHARED-1" {
			t.Fatal("an ambiguous alias must not be scanned")
		}
	}
}

func TestOrphansPrefersCanonicalIdentityOverAnAlias(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-one", Status: "open", StatusCategory: protocol.StatusUnstarted}},
		// task-two claims task-one's canonical ID as an alias; canonical wins.
		fixtureTask{State: protocol.TaskStateV3{ID: "task-two", Status: "open", StatusCategory: protocol.StatusUnstarted,
			Aliases: []string{"task-one"}}},
	)
	scanner := &fakeGitScanner{complete: true, commits: []gitCommit{commit("a", "touching task-one")}}
	report, err := Service{Store: store, GitScanner: scanner}.Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].TaskID != "task-one" ||
		report.Findings[0].Kind != OrphanCanonicalIDReference {
		t.Fatalf("findings=%#v", report.Findings)
	}
	if report.ScanReason != "" {
		t.Fatalf("canonical precedence must not be reported as ambiguity: %s", report.ScanReason)
	}
}

func TestOrphansNeverReportsCleanOnIncompleteScanEvidence(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		scanner *fakeGitScanner
	}{
		{"missing git", &fakeGitScanner{reason: ScanGitUnavailable}},
		{"not a repository", &fakeGitScanner{reason: ScanNotARepository}},
		{"shallow", &fakeGitScanner{shallow: true, reason: ScanShallowHistory}},
		{"commit limit", &fakeGitScanner{reason: ScanCommitLimitExceeded}},
		{"output limit", &fakeGitScanner{reason: ScanOutputLimitExceeded}},
		{"malformed output", &fakeGitScanner{reason: ScanMalformedOutput}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			store := newFakeStore(t,
				fixtureTask{State: protocol.TaskStateV3{ID: "task-one", Status: "open", StatusCategory: protocol.StatusUnstarted}},
			)
			report, err := Service{Store: store, GitScanner: testCase.scanner}.Orphans(context.Background(),
				OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt})
			if err != nil {
				t.Fatal(err)
			}
			if report.Status != ReportIncomplete || report.ScanComplete {
				t.Fatalf("report status=%s complete=%v", report.Status, report.ScanComplete)
			}
			if report.ScanReason != testCase.scanner.reason {
				t.Fatalf("scan reason = %s, want %s", report.ScanReason, testCase.scanner.reason)
			}
		})
	}
}

func TestOrphansNeverReportsCleanOnUnprovenIndexEvidence(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-one", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
	store.coverage = nil
	report, err := Service{Store: store, GitScanner: &fakeGitScanner{complete: true}}.Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete {
		t.Fatalf("report status = %s", report.Status)
	}
}

func TestOrphansRejectsInvalidRequestsAndScanFailures(t *testing.T) {
	store := newFakeStore(t)
	if _, err := (Service{Store: store}).Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt}); err == nil {
		t.Fatal("a missing scanner was accepted")
	}
	if _, err := (Service{Store: store, GitScanner: &fakeGitScanner{complete: true}}).Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository}); err == nil {
		t.Fatal("a missing observation time was accepted")
	}
	sentinel := errors.New("scanner exploded")
	if _, err := (Service{Store: store, GitScanner: &fakeGitScanner{err: sentinel}}).Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt}); !errors.Is(err, sentinel) {
		t.Fatalf("scan failure error = %v", err)
	}
}

func TestOrphansLetsTerminalTasksReserveTheirCanonicalIdentity(t *testing.T) {
	store := newFakeStore(t,
		// A completed task keeps its canonical identity in the namespace even
		// though it can never itself be reported.
		fixtureTask{State: protocol.TaskStateV3{ID: "TASK-1", Status: "closed", StatusCategory: protocol.StatusCompleted}},
		// An open task that claims the closed task's ID as an alias must not
		// capture the closed task's commits.
		fixtureTask{State: protocol.TaskStateV3{ID: "task-open", Status: "open", StatusCategory: protocol.StatusUnstarted,
			Aliases: []string{"TASK-1"}}},
	)
	scanner := &fakeGitScanner{complete: true, commits: []gitCommit{commit("a", "finish TASK-1")}}
	report, err := Service{Store: store, GitScanner: scanner}.Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("a terminal task's canonical ID was captured by an open task's alias: %#v", report.Findings)
	}
	for _, identifier := range scanner.seen {
		if identifier == "TASK-1" {
			t.Fatal("a terminal task's canonical identifier must not be scanned as a candidate alias")
		}
	}
	if report.Status != ReportPass {
		t.Fatalf("report status = %s, want pass", report.Status)
	}
}

func TestOrphansStillReportsCandidatesAlongsideTerminalTasks(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "task-done", Status: "closed", StatusCategory: protocol.StatusCompleted}},
		fixtureTask{State: protocol.TaskStateV3{ID: "task-open", Status: "open", StatusCategory: protocol.StatusUnstarted}},
	)
	scanner := &fakeGitScanner{complete: true, commits: []gitCommit{commit("a", "touch task-done and task-open")}}
	report, err := Service{Store: store, GitScanner: scanner}.Orphans(context.Background(),
		OrphansRequest{Repository: fakeRepository, ObservedAt: orphanObservedAt})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].TaskID != "task-open" {
		t.Fatalf("findings=%#v", report.Findings)
	}
	if report.CandidateTasks != 1 {
		t.Fatalf("candidate tasks = %d, want 1", report.CandidateTasks)
	}
}
