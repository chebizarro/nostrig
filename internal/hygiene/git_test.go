package hygiene

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestContainsIdentifierRequiresExactPunctuationBoundaries(t *testing.T) {
	for _, testCase := range []struct {
		name, text, identifier string
		want                   bool
	}{
		{"whole line", "task-12", "task-12", true},
		{"surrounded by spaces", "fixes task-12 now", "task-12", true},
		{"parenthesized", "(task-12)", "task-12", true},
		{"sentence punctuation", "closes task-12.", "task-12", false},
		{"trailing hyphen extension", "task-123", "task-12", false},
		{"leading hyphen extension", "xtask-12", "task-12", false},
		{"underscore suffix", "task-12_b", "task-12", false},
		{"slash suffix", "task-12/branch", "task-12", false},
		{"colon prefix belongs to the task form", "task:abc", "abc", false},
		{"explicit task form matches", "see task:abc here", "task:abc", true},
		{"case sensitive", "TASK-12", "task-12", false},
		{"second occurrence is bounded", "task-123 and task-12 done", "task-12", true},
		{"newline boundary", "subject\ntask-12\n", "task-12", true},
		{"empty identifier", "anything", "", false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := containsIdentifier(testCase.text, testCase.identifier); got != testCase.want {
				t.Fatalf("containsIdentifier(%q, %q) = %v, want %v", testCase.text, testCase.identifier, got, testCase.want)
			}
		})
	}
}

func TestParseGitLogDeduplicatesAndRejectsMalformedOutput(t *testing.T) {
	hashA, hashB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	body := hashA + "\x00first\x00" + hashB + "\x00second\x00" + hashA + "\x00first again\x00"
	commits, err := parseGitLog([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 || commits[0].hash != hashA || commits[1].hash != hashB || commits[0].message != "first" {
		t.Fatalf("commits=%#v", commits)
	}
	if _, err := parseGitLog([]byte(hashA + "\x00only-a-message-without-a-pair\x00" + hashB + "\x00")); err == nil {
		t.Fatal("odd field count was accepted")
	}
	if _, err := parseGitLog([]byte("not-a-hash\x00message\x00")); err == nil {
		t.Fatal("invalid commit hash was accepted")
	}
	if commits, err := parseGitLog(nil); err != nil || len(commits) != 0 {
		t.Fatalf("empty log commits=%#v err=%v", commits, err)
	}
}

func TestCommandGitScannerReportsMissingGitAndNonRepositories(t *testing.T) {
	missing := CommandGitScanner{Executable: filepath.Join(t.TempDir(), "definitely-not-git")}
	result, err := missing.Scan(context.Background(), GitScanRequest{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if result.Complete || result.Reason != ScanGitUnavailable {
		t.Fatalf("missing git result=%#v", result)
	}
	requireGit(t)
	outside, err := CommandGitScanner{}.Scan(context.Background(), GitScanRequest{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if outside.Complete || outside.Reason != ScanNotARepository {
		t.Fatalf("non-repository result=%#v", outside)
	}
}

func TestCommandGitScannerScansRealReachableHistory(t *testing.T) {
	requireGit(t)
	root := newGitFixture(t)
	scanner := CommandGitScanner{}

	result, err := scanner.Scan(context.Background(), GitScanRequest{
		Root: root, Identifiers: []string{"task-open", "task-123", "task:task-open", "mf-1", "never-mentioned"}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete || result.Reason != "" || result.Shallow {
		t.Fatalf("scan evidence=%#v", result)
	}
	// The merge commit and both parents are reachable from --all.
	if result.ScannedCommits != 4 {
		t.Fatalf("scanned commits = %d, want 4", result.ScannedCommits)
	}
	if len(result.Matches["task-open"]) != 1 {
		t.Fatalf("task-open matches=%#v", result.Matches)
	}
	if len(result.Matches["task:task-open"]) != 1 {
		t.Fatalf("task: form matches=%#v", result.Matches)
	}
	if _, matched := result.Matches["task-123"]; matched {
		t.Fatalf("task-123 must not match task-1234: %#v", result.Matches)
	}
	if len(result.Matches["mf-1"]) != 1 {
		t.Fatalf("merge commit match=%#v", result.Matches)
	}
	if _, matched := result.Matches["never-mentioned"]; matched {
		t.Fatalf("unexpected match: %#v", result.Matches)
	}

	limited, err := scanner.Scan(context.Background(), GitScanRequest{Root: root, Identifiers: []string{"task-open"}, MaxCommits: 2})
	if err != nil {
		t.Fatal(err)
	}
	if limited.Complete || limited.Reason != ScanCommitLimitExceeded || limited.ScannedCommits != 2 {
		t.Fatalf("commit-limited result=%#v", limited)
	}
	truncated, err := scanner.Scan(context.Background(), GitScanRequest{Root: root, Identifiers: []string{"task-open"}, MaxOutputBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	if truncated.Complete || truncated.Reason != ScanOutputLimitExceeded {
		t.Fatalf("output-limited result=%#v", truncated)
	}
}

func TestCommandGitScannerMarksShallowRepositoriesIncomplete(t *testing.T) {
	requireGit(t)
	source := newGitFixture(t)
	shallow := filepath.Join(t.TempDir(), "shallow")
	clone := exec.Command("git", "clone", "--depth=1", "--no-local", "file://"+source, shallow)
	if output, err := clone.CombinedOutput(); err != nil {
		t.Skipf("shallow clone unavailable in this environment: %v: %s", err, output)
	}
	result, err := CommandGitScanner{}.Scan(context.Background(), GitScanRequest{Root: shallow, Identifiers: []string{"mf-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Shallow || result.Complete || result.Reason != ScanShallowHistory {
		t.Fatalf("shallow result=%#v", result)
	}
	// A shallow scan still returns the matches it did find.
	if len(result.Matches["mf-1"]) != 1 {
		t.Fatalf("shallow matches=%#v", result.Matches)
	}
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
}

// newGitFixture builds a throwaway repository whose history contains a merge
// commit, an adversarial identifier prefix, and both identifier spellings.
func newGitFixture(t *testing.T) string {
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
	commit := func(message string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte(message), 0o600); err != nil {
			t.Fatal(err)
		}
		run("add", "file.txt")
		run("commit", "-m", message)
	}
	commit("root commit")
	commit("implement task-open and reference task:task-open")
	run("checkout", "-b", "side")
	// task-1234 must never satisfy a scan for task-123.
	commit("side work for task-1234")
	run("checkout", "main")
	run("merge", "--no-ff", "-m", "merge side into main for mf-1", "side")
	return root
}

func TestCommandGitScannerRejectsUnboundedScanRequests(t *testing.T) {
	scanner := CommandGitScanner{}
	if _, err := scanner.Scan(context.Background(), GitScanRequest{Root: ".", MaxCommits: MaxGitCommits + 1}); err == nil {
		t.Fatal("an over-large commit bound was accepted")
	}
	if _, err := scanner.Scan(context.Background(), GitScanRequest{Root: ".", MaxOutputBytes: MaxGitOutputBytes + 1}); err == nil {
		t.Fatal("an over-large output bound was accepted")
	}
}

func TestLimitedWriterCapsCapturedDiagnosticText(t *testing.T) {
	var buffer bytes.Buffer
	writer := &limitedWriter{buffer: &buffer, remaining: 4}
	written, err := writer.Write([]byte("abcdefgh"))
	if err != nil || written != 8 {
		t.Fatalf("write=%d err=%v", written, err)
	}
	if _, err := writer.Write([]byte("ijkl")); err != nil {
		t.Fatal(err)
	}
	if buffer.String() != "abcd" {
		t.Fatalf("buffer=%q, want the first four bytes only", buffer.String())
	}
}
