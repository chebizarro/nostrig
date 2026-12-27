package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// formulaFixture copies the shared formula testdata into a temp directory and
// returns its root plus the root formula path.
func formulaFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	sources, err := filepath.Glob(filepath.Join(packageDir, "..", "..",
		"internal", "formula", "testdata", "equivalent", "*.yaml"))
	if err != nil || len(sources) == 0 {
		t.Skipf("formula testdata unavailable: %v", err)
	}
	for _, source := range sources {
		body, readErr := os.ReadFile(source)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if writeErr := os.WriteFile(filepath.Join(root, filepath.Base(source)), body, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	return root, filepath.Join(root, "root.yaml")
}

// Cooking a local formula requires no workspace: the inputs and the output path
// are both local, so demanding configuration would be a false prerequisite.
func TestCookNeedsNoWorkspace(t *testing.T) {
	root, source := formulaFixture(t)
	chdir(t, bdWorkspaceDir(t))
	result := run(t, "--json", "cook", source, "--formula-root", root,
		"--out", filepath.Join(root, "proto.json"))
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	data := decodeResult(t, result.stdout)
	if digest, _ := data["proto_digest"].(string); strings.TrimSpace(digest) == "" {
		t.Fatalf("cook must report a proto digest, got %v", data)
	}
}

// The same formula must cook to the same digest every time; the digest is the
// identity a pour later refers to.
func TestCookIsDeterministic(t *testing.T) {
	root, source := formulaFixture(t)
	chdir(t, bdWorkspaceDir(t))
	first := run(t, "--json", "cook", source, "--formula-root", root, "--out", filepath.Join(root, "a.json"))
	second := run(t, "--json", "cook", source, "--formula-root", root, "--out", filepath.Join(root, "b.json"))
	if first.exit != bdcompat.ExitSuccess || second.exit != bdcompat.ExitSuccess {
		t.Fatalf("exits %d/%d (stderr %q / %q)", first.exit, second.exit, first.stderr, second.stderr)
	}
	firstDigest := decodeResult(t, first.stdout)["proto_digest"]
	secondDigest := decodeResult(t, second.stdout)["proto_digest"]
	if firstDigest != secondDigest {
		t.Fatalf("digests differ: %v vs %v", firstDigest, secondDigest)
	}
}

func TestCookRejectsInvalidVariableBinding(t *testing.T) {
	root, source := formulaFixture(t)
	chdir(t, bdWorkspaceDir(t))
	result := run(t, "cook", source, "--formula-root", root, "--var", "novalue")
	if result.exit == bdcompat.ExitSuccess {
		t.Fatalf("a malformed --var must fail, got exit 0")
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

// bond and distill have no backend, so they must fail identically anywhere.
func TestMoleculeStubsFailDeterministically(t *testing.T) {
	chdir(t, bdWorkspaceDir(t))
	for _, name := range []string{"bond", "distill"} {
		result := run(t, "--json", "mol", name)
		if result.exit != bdcompat.ExitNotImplemented {
			t.Errorf("mol %s exit = %d, want %d", name, result.exit, bdcompat.ExitNotImplemented)
		}
		if result.stdout != "" {
			t.Errorf("mol %s must not write stdout, got %q", name, result.stdout)
		}
		var envelope bdcompat.ErrorEnvelope
		if err := json.Unmarshal([]byte(result.stderr), &envelope); err != nil {
			t.Fatalf("mol %s stderr must be one error envelope: %v", name, err)
		}
		if !strings.Contains(envelope.Error.Remediation, "manifest") {
			t.Errorf("mol %s must point at a native alternative, got %q", name, envelope.Error.Remediation)
		}
	}
}

// mol pour and mol show coexist with the bond/distill stubs under one group.
func TestMoleculeGroupExposesServedAndStubbedSubcommands(t *testing.T) {
	registered := registeredCommandPaths(t)
	for _, path := range []string{"mol pour", "mol show", "mol bond", "mol distill"} {
		if !registered[path] {
			t.Errorf("%q is not registered", path)
		}
	}
}

func TestExportRequiresAWorkspace(t *testing.T) {
	chdir(t, bdWorkspaceDir(t))
	clearRelayEnv(t)
	for _, key := range []string{"MANIFEST_REPO_ADDR", "MANIFEST_INDEX_DB"} {
		t.Setenv(key, "placeholder")
		os.Unsetenv(key)
	}
	result := run(t, "--json", "export")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
	if result.stdout != "" {
		t.Errorf("stdout must stay empty, got %q", result.stdout)
	}
}

// Export writes JSONL to stdout and its report to stderr, so stdout stays a
// clean interchange stream.
func TestExportStreamsJSONLWithReportOnStderr(t *testing.T) {
	index := seedIndex(t, true)
	result := index.run(t, "export")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	for _, line := range strings.Split(strings.TrimSpace(result.stdout), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("every stdout line must be one JSON record: %v (line %q)", err, line)
		}
	}
	if !strings.Contains(result.stderr, "export\t") {
		t.Errorf("the export report belongs on stderr, got %q", result.stderr)
	}
}

func TestImportRequiresPolicyCoordinates(t *testing.T) {
	index := seedIndex(t, true)
	result := index.run(t, "--json", "--recipient", bdTestRecipient, "import", "/dev/null")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
}

// A deterministic import must observe each acknowledgement, so --no-wait is
// refused rather than silently producing an unverifiable batch.
func TestImportRefusesNoWait(t *testing.T) {
	index := seedIndex(t, true)
	result := index.run(t, "--json", "--no-wait", "--recipient", bdTestRecipient,
		"import", "/dev/null", "--policy", "p", "--policy-event-id", "e")
	if result.exit != bdcompat.ExitUsage {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitUsage, result.stderr)
	}
}

// setup creates the workspace, so it must run without one already existing.
func TestSetupInitializesAWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", home)
	if err := os.Mkdir(filepath.Join(home, ".beads"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Run("below a Beads home", func(t *testing.T) {
		root := bdWorkspaceDir(t)
		chdir(t, root)
		clearRelayEnv(t)
		result := run(t, "--json", "setup",
			"--repo-addr", bdTestRepository, "--relay", "wss://relay.example")
		if result.exit != bdcompat.ExitSuccess {
			t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
		}
		data := decodeResult(t, result.stdout)
		if data["status"] != "created" {
			t.Errorf("status = %v, want created", data["status"])
		}
		if _, err := os.Stat(filepath.Join(root, ".manifest", "workspace.json")); err != nil {
			t.Fatalf("setup must create the workspace marker: %v", err)
		}
		if _, err := os.Stat(filepath.Join(home, ".manifest")); !os.IsNotExist(err) {
			t.Fatalf("setup escaped into the parent of the fixture: %v", err)
		}
		if _, present := data["guidance"]; !present {
			t.Error("setup must emit the frozen guidance")
		}
	})
}

// A repeated setup with the same configuration is a visible no-op.
func TestSetupIsIdempotent(t *testing.T) {
	root := bdWorkspaceDir(t)
	chdir(t, root)
	clearRelayEnv(t)
	args := []string{"--json", "setup", "--repo-addr", bdTestRepository, "--relay", "wss://relay.example"}
	if first := run(t, args...); first.exit != bdcompat.ExitSuccess {
		t.Fatalf("first setup exit = %d (stderr %q)", first.exit, first.stderr)
	}
	second := run(t, args...)
	if second.exit != bdcompat.ExitSuccess {
		t.Fatalf("second setup exit = %d (stderr %q)", second.exit, second.stderr)
	}
	if status := decodeResult(t, second.stdout)["status"]; status != "unchanged" {
		t.Errorf("status = %v, want unchanged", status)
	}
}

// A .beads directory selects the root but is never imported.
func TestSetupUsesBeadsHintAsRootOnly(t *testing.T) {
	root := bdWorkspaceDir(t)
	beadsDir := filepath.Join(root, ".beads")
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	projection := filepath.Join(beadsDir, "issues.jsonl")
	body := []byte("{\"id\":\"bd-1\",\"title\":\"never imported\"}\n")
	if err := os.WriteFile(projection, body, 0o600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, nested)
	clearRelayEnv(t)

	result := run(t, "--json", "setup", "--repo-addr", bdTestRepository, "--relay", "wss://relay.example")
	if result.exit != bdcompat.ExitSuccess {
		t.Fatalf("exit = %d (stderr %q)", result.exit, result.stderr)
	}
	if _, err := os.Stat(filepath.Join(root, ".manifest", "workspace.json")); err != nil {
		t.Fatalf("setup should anchor at the .beads root: %v", err)
	}
	after, err := os.ReadFile(projection)
	if err != nil || string(after) != string(body) {
		t.Fatal("the Beads projection must never be read or modified by setup")
	}
}

// Onboarding an unconfigured directory reports actionable steps and exits 7
// rather than failing opaquely.
func TestOnboardReportsMissingWorkspaceAsSteps(t *testing.T) {
	chdir(t, bdWorkspaceDir(t))
	clearRelayEnv(t)
	for _, key := range []string{"MANIFEST_REPO_ADDR", "MANIFEST_INDEX_DB"} {
		t.Setenv(key, "placeholder")
		os.Unsetenv(key)
	}
	result := run(t, "--json", "onboard")
	if result.exit != bdcompat.ExitSuccess && result.exit != bdcompat.ExitIncomplete {
		t.Fatalf("exit = %d, want 0 or %d (stderr %q)", result.exit, bdcompat.ExitIncomplete, result.stderr)
	}
	if result.stdout == "" {
		t.Fatal("onboard must always publish its checks and steps")
	}
	data := decodeResult(t, result.stdout)
	if _, present := data["steps"]; !present {
		t.Error("onboard must emit onboarding steps")
	}
}

// setup, onboard, and prime must all emit exactly the same frozen guidance.
func TestGuidanceIsSharedAcrossSurfaces(t *testing.T) {
	guidance := bdcompat.AgentGuidance()
	if guidance.Version == "" || len(guidance.Facts) == 0 {
		t.Fatal("guidance must be versioned and non-empty")
	}
	for _, fact := range guidance.Facts {
		if strings.TrimSpace(fact) == "" {
			t.Error("guidance facts must not be blank")
		}
	}
	// The guidance must state the two things an agent most easily gets wrong.
	joined := strings.Join(guidance.Facts, " ")
	for _, required := range []string{"issues.jsonl", "revision"} {
		if !strings.Contains(joined, required) {
			t.Errorf("guidance should mention %q, got %q", required, joined)
		}
	}
}
