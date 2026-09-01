package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gateScript is the release gate that blocks distributing a binary named `bd`
// until the naming/trademark review is externally approved.
func gateScript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(packageDir, "..", "..", "scripts", "validate-bd-name-release.sh")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("release gate script unavailable: %v", err)
	}
	return path
}

func runGate(t *testing.T, document string) (string, int) {
	t.Helper()
	cmd := exec.Command("/usr/bin/env", "bash", gateScript(t), document)
	output, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run gate: %v", err)
		}
		code = exitErr.ExitCode()
	}
	return string(output), code
}

func writeReview(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "review.md")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The committed review must be pending, so release packaging is blocked until
// someone accountable approves the name.
func TestCommittedNamingReviewBlocksRelease(t *testing.T) {
	document := filepath.Join(packageDir, "..", "..", "docs", "legal", "bd-binary-name-review.md")
	if _, err := os.Stat(document); err != nil {
		t.Skipf("review document unavailable: %v", err)
	}
	output, code := runGate(t, document)
	if code == 0 {
		t.Fatalf("the committed review must block release, got exit 0: %s", output)
	}
	if !strings.Contains(output, "pending") {
		t.Errorf("the gate should explain that review is pending, got %q", output)
	}
}

// An approval with a named reviewer and a decision date passes.
func TestApprovedNamingReviewPassesTheGate(t *testing.T) {
	document := writeReview(t, "status: approved\nreviewer: Jane Counsel\ndecided_on: 2026-09-01\n")
	output, code := runGate(t, document)
	if code != 0 {
		t.Fatalf("an attributed approval must pass, got exit %d: %s", code, output)
	}
}

// The gate fails closed on every ambiguous state: an approval nobody signed, a
// missing status line, an unrecognized status, and a missing document.
func TestNamingGateFailsClosed(t *testing.T) {
	cases := map[string]string{
		"approved without attribution": "status: approved\nreviewer: TBD\ndecided_on: TBD\n",
		"no status line":               "# review\n\nnothing machine readable here\n",
		"unrecognized status":          "status: probably_fine\nreviewer: X\ndecided_on: 2026-01-01\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, code := runGate(t, writeReview(t, body)); code == 0 {
				t.Fatalf("%s must block release", name)
			}
		})
	}
	t.Run("missing document", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "absent.md")
		if _, code := runGate(t, missing); code == 0 {
			t.Fatal("a missing review document must block release")
		}
	})
}
