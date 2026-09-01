package beads

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// workspaceToken is replaced with the live workspace root in scripted output,
// so a fake command can produce the same volatility a real one does.
const workspaceToken = "{{WORKSPACE}}"

type scriptedResponse struct {
	stdout string
	stderr string
	exit   int
	err    error
	// cancel is invoked after the step runs, to exercise cancellation between
	// steps rather than mid-command.
	cancel context.CancelFunc
}

// fakeExecutor records every invocation and replays scripted output. The
// harness must be provable without a real binary, or the corpus tests would
// depend on the behavior they are meant to certify.
type fakeExecutor struct {
	responses map[string]scriptedResponse
	seen      []Invocation
}

func (f *fakeExecutor) Execute(ctx context.Context, invocation Invocation) (Capture, error) {
	f.seen = append(f.seen, invocation)
	response, ok := f.responses[invocation.StepID]
	if !ok {
		return Capture{}, nil
	}
	if response.err != nil {
		return Capture{}, response.err
	}
	if response.cancel != nil {
		response.cancel()
	}
	return Capture{
		Argv:     invocation.Argv,
		Cwd:      invocation.Dir,
		Stdin:    invocation.Stdin,
		Stdout:   []byte(strings.ReplaceAll(response.stdout, workspaceToken, invocation.Dir)),
		Stderr:   []byte(strings.ReplaceAll(response.stderr, workspaceToken, invocation.Dir)),
		ExitCode: response.exit,
	}, nil
}

func (f *fakeExecutor) stepIDs() []string {
	ids := make([]string, 0, len(f.seen))
	for _, invocation := range f.seen {
		ids = append(ids, invocation.StepID)
	}
	return ids
}

type tempWorkspace struct {
	root string
	env  map[string]string
}

func (w tempWorkspace) Root() string           { return w.root }
func (w tempWorkspace) Env() map[string]string { return w.env }
func (w tempWorkspace) Close() error           { return nil }

type tempWorkspaceFactory struct {
	base    string
	created int
	env     map[string]string
}

func (f *tempWorkspaceFactory) Create(context.Context, Scenario) (Workspace, error) {
	f.created++
	// Each run gets its own root, exactly as a real scenario does. Output that
	// names the workspace is therefore genuinely volatile across runs.
	root := filepath.Join(f.base, "ws", string(rune('a'+f.created)))
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		return nil, err
	}
	return tempWorkspace{root: root, env: f.env}, nil
}

// corpus is a temporary corpus root holding one scenario manifest.
type corpus struct {
	root string
}

func newCorpus(t *testing.T) corpus {
	t.Helper()
	return corpus{root: t.TempDir()}
}

func (c corpus) writeScenario(t *testing.T, scenario Scenario) Scenario {
	t.Helper()
	encoded, err := json.MarshalIndent(scenario, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.root, ScenarioDir, scenario.Name+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeScenario(encoded)
	if err != nil {
		t.Fatalf("the written manifest must decode: %v", err)
	}
	decoded.SourcePath = path
	return decoded
}

func (c corpus) writeStdin(t *testing.T, name, body string) {
	t.Helper()
	path := filepath.Join(c.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (c corpus) golden(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(c.root, name))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return string(body)
}

// multiStepScenario is the synthetic workflow the harness itself is certified
// against: it exercises argv, stdin, cwd, an environment delta, both streams,
// and a non-zero exit.
func multiStepScenario() Scenario {
	return Scenario{
		Schema: ScenarioSchema, Name: "harness-self-check", Tier: TierHermetic,
		Backend:  BackendSpec{Profile: ProfileCompleteIndex, DryRun: true},
		Criteria: []string{"the harness captures and compares every part of an invocation"},
		Steps: []Step{
			{
				ID: "import", Argv: []string{"import", "-"}, StdinFixture: "inputs/issues.jsonl",
				Cwd: "sub", Env: EnvDelta{Set: map[string]string{"MANIFEST_SIGNER_SECRET": "shhh"}, Unset: []string{"CI"}},
				ExpectedExit: 0,
				Stdout:       Expectation{Golden: "golden/import.stdout"},
				Stderr:       Expectation{Empty: true},
				Coverage:     []CoverageDeclaration{{Command: "import", Asserts: []Assertion{AssertExit, AssertStdout}}},
			},
			{
				ID: "show", Argv: []string{"--json", "show", "bd-a3f8"}, ExpectedExit: 0,
				Stdout: Expectation{Golden: "golden/show.stdout"},
				Stderr: Expectation{Empty: true},
				Coverage: []CoverageDeclaration{
					{Command: "show", Asserts: []Assertion{AssertExit, AssertStdout, AssertJSONEnvelope}},
				},
			},
			{
				ID: "stub", Argv: []string{"dolt", "push"}, ExpectedExit: 9,
				Stdout:   Expectation{Empty: true},
				Stderr:   Expectation{Golden: "golden/stub.stderr"},
				Coverage: []CoverageDeclaration{{Command: "dolt", Asserts: []Assertion{AssertExit, AssertStderr}}},
			},
		},
	}
}

func multiStepResponses() map[string]scriptedResponse {
	return map[string]scriptedResponse{
		"import": {stdout: "imported\t1\n"},
		"show":   {stdout: `{"schema":"manifest.bd.command.v1","data":{"task":{"canonical_id":"task-alpha"}}}` + "\n"},
		"stub":   {stderr: "dolt: not implemented\n", exit: 9},
	}
}

func runScenario(t *testing.T, ctx context.Context, c corpus, scenario Scenario,
	executor *fakeExecutor, update bool) ScenarioResult {
	t.Helper()
	factory := &tempWorkspaceFactory{base: t.TempDir(), env: map[string]string{"MANIFEST_REPO_ADDR": "30617:aa:corpus"}}
	return Runner{}.Run(ctx, scenario, executor, RunOptions{
		CorpusRoot: c.root, Factory: factory, Update: update,
	})
}

// The work item's acceptance criterion: a synthetic multi-step scenario
// captures argv, stdin, cwd, the environment delta, both streams, and the exit
// code; a deliberately changed output then fails without rewriting its golden,
// while an explicit local refresh updates it.
func TestMultiStepScenarioCapturesAndComparesEveryPart(t *testing.T) {
	c := newCorpus(t)
	c.writeStdin(t, "inputs/issues.jsonl", `{"_type":"issue","id":"bd-a3f8"}`+"\n")
	scenario := c.writeScenario(t, multiStepScenario())

	authored := &fakeExecutor{responses: multiStepResponses()}
	if result := runScenario(t, context.Background(), c, scenario, authored, true); result.Failed() {
		t.Fatalf("authoring the goldens must succeed:\n%s", result.FailureSummary())
	}

	verified := &fakeExecutor{responses: multiStepResponses()}
	result := runScenario(t, context.Background(), c, scenario, verified, false)
	if result.Failed() {
		t.Fatalf("the authored corpus must verify:\n%s", result.FailureSummary())
	}

	// Every part of the invocation reached the capture.
	if got := strings.Join(verified.stepIDs(), ","); got != "import,show,stub" {
		t.Errorf("step order = %s, want import,show,stub", got)
	}
	importCapture := result.Steps[0].Capture
	if strings.Join(importCapture.Argv, " ") != "import -" {
		t.Errorf("argv = %v, want [import -]", importCapture.Argv)
	}
	if string(importCapture.Stdin) != `{"_type":"issue","id":"bd-a3f8"}`+"\n" {
		t.Errorf("stdin = %q, want the declared fixture", importCapture.Stdin)
	}
	if filepath.Base(importCapture.Cwd) != "sub" {
		t.Errorf("cwd = %q, want the declared relative directory", importCapture.Cwd)
	}
	if len(importCapture.EnvUnset) != 1 || importCapture.EnvUnset[0] != "CI" {
		t.Errorf("env unset = %v, want [CI]", importCapture.EnvUnset)
	}
	// A secret-bearing variable is applied to the command but never recorded.
	if importCapture.EnvSet["MANIFEST_SIGNER_SECRET"] != "[redacted]" {
		t.Errorf("captured secret = %q, want it redacted", importCapture.EnvSet["MANIFEST_SIGNER_SECRET"])
	}
	if verified.seen[0].Env["MANIFEST_SIGNER_SECRET"] != "shhh" {
		t.Error("redaction must apply to the record, not to the invocation")
	}
	if result.Steps[2].Capture.ExitCode != 9 {
		t.Errorf("stub exit = %d, want 9", result.Steps[2].Capture.ExitCode)
	}

	// A deliberately changed output fails and leaves its golden untouched.
	before := c.golden(t, "golden/show.stdout")
	drifted := &fakeExecutor{responses: multiStepResponses()}
	drifted.responses["show"] = scriptedResponse{stdout: `{"schema":"manifest.bd.command.v1","data":{"task":{"canonical_id":"task-beta"}}}` + "\n"}
	drift := runScenario(t, context.Background(), c, scenario, drifted, false)
	if !drift.Failed() {
		t.Fatal("changed output must fail the corpus")
	}
	if after := c.golden(t, "golden/show.stdout"); after != before {
		t.Fatal("a failing comparison must never rewrite its golden")
	}

	// An explicit refresh accepts the new output, atomically.
	refresh := runScenario(t, context.Background(), c, scenario, &fakeExecutor{responses: drifted.responses}, true)
	if refresh.Failed() {
		t.Fatalf("an explicit refresh must succeed:\n%s", refresh.FailureSummary())
	}
	if after := c.golden(t, "golden/show.stdout"); after == before {
		t.Fatal("an explicit refresh must rewrite the golden")
	}
	entries, err := os.ReadDir(filepath.Join(c.root, "golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".golden-") {
			t.Errorf("refresh left a temporary file behind: %s", entry.Name())
		}
	}
}

// Volatility must be declared. Output that names the workspace differs between
// runs, so it fails until the scenario says which value it may erase.
func TestUndeclaredVolatilityFailsUntilItIsDeclared(t *testing.T) {
	c := newCorpus(t)
	scenario := multiStepScenario()
	scenario.Steps = scenario.Steps[1:2]
	scenario.Steps[0].Stdout = Expectation{Golden: "golden/path.stdout"}
	scenario.Steps[0].Argv = []string{"doctor"}
	written := c.writeScenario(t, scenario)

	responses := map[string]scriptedResponse{"show": {stdout: "index\t" + workspaceToken + "/index.db\n"}}
	if result := runScenario(t, context.Background(), c, written, &fakeExecutor{responses: responses}, true); result.Failed() {
		t.Fatalf("authoring must succeed:\n%s", result.FailureSummary())
	}
	// A second run gets a different workspace, so the undeclared path breaks.
	failing := runScenario(t, context.Background(), c, written, &fakeExecutor{responses: responses}, false)
	if !failing.Failed() {
		t.Fatal("an undeclared workspace path must fail across runs")
	}

	declared := scenario
	declared.Name = "harness-self-check-normalized"
	declared.Steps[0].Normalize = []Normalization{
		{Stream: StreamStdout, Kind: NormalizeWorkspacePath, Replacement: "<workspace>"},
	}
	declared.Steps[0].Stdout = Expectation{Golden: "golden/path-normalized.stdout"}
	normalized := c.writeScenario(t, declared)
	if result := runScenario(t, context.Background(), c, normalized, &fakeExecutor{responses: responses}, true); result.Failed() {
		t.Fatalf("authoring the normalized golden must succeed:\n%s", result.FailureSummary())
	}
	if result := runScenario(t, context.Background(), c, normalized, &fakeExecutor{responses: responses}, false); result.Failed() {
		t.Fatalf("a declared normalization must survive a new workspace:\n%s", result.FailureSummary())
	}
	if body := c.golden(t, "golden/path-normalized.stdout"); !strings.Contains(body, "<workspace>") {
		t.Errorf("the golden must carry the fixed token, got %q", body)
	}
}

// Cancellation stops before the next command and keeps what already ran.
func TestCancellationStopsBeforeTheNextStepAndRetainsCaptures(t *testing.T) {
	c := newCorpus(t)
	c.writeStdin(t, "inputs/issues.jsonl", "{}\n")
	scenario := c.writeScenario(t, multiStepScenario())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	responses := multiStepResponses()
	first := responses["import"]
	first.cancel = cancel
	responses["import"] = first

	executor := &fakeExecutor{responses: responses}
	result := runScenario(t, ctx, c, scenario, executor, true)
	if !result.Aborted {
		t.Fatal("a cancelled run must report that it stopped early")
	}
	if len(executor.seen) != 1 {
		t.Errorf("executed %d steps after cancellation, want 1", len(executor.seen))
	}
	if len(result.Steps) != 1 || result.Steps[0].Capture.StepID != "import" {
		t.Errorf("completed captures = %#v, want the first step retained", result.Steps)
	}
}

// A step that fails stops the run by default: later steps depend on the state
// the failed one was supposed to establish, so their failures are noise.
func TestAFailedStepStopsTheRunUnlessAskedToContinue(t *testing.T) {
	c := newCorpus(t)
	c.writeStdin(t, "inputs/issues.jsonl", "{}\n")
	scenario := c.writeScenario(t, multiStepScenario())
	if result := runScenario(t, context.Background(), c, scenario, &fakeExecutor{responses: multiStepResponses()}, true); result.Failed() {
		t.Fatalf("authoring must succeed:\n%s", result.FailureSummary())
	}

	responses := multiStepResponses()
	responses["import"] = scriptedResponse{stdout: "imported\t2\n"}
	executor := &fakeExecutor{responses: responses}
	result := runScenario(t, context.Background(), c, scenario, executor, false)
	if !result.Failed() || !result.Aborted {
		t.Fatal("a failing first step must fail and stop the run")
	}
	if len(executor.seen) != 1 {
		t.Errorf("ran %d steps after a failure, want 1", len(executor.seen))
	}
}

// An empty expectation is an assertion, not an absence.
func TestUnexpectedOutputOnAStreamDeclaredEmptyFails(t *testing.T) {
	c := newCorpus(t)
	c.writeStdin(t, "inputs/issues.jsonl", "{}\n")
	scenario := c.writeScenario(t, multiStepScenario())
	if result := runScenario(t, context.Background(), c, scenario, &fakeExecutor{responses: multiStepResponses()}, true); result.Failed() {
		t.Fatalf("authoring must succeed:\n%s", result.FailureSummary())
	}

	responses := multiStepResponses()
	responses["import"] = scriptedResponse{stdout: "imported\t1\n", stderr: "warning: something\n"}
	result := runScenario(t, context.Background(), c, scenario, &fakeExecutor{responses: responses}, false)
	if !result.Failed() {
		t.Fatal("output on a stream declared empty must fail")
	}
}

// CI must never rewrite the expectations it verifies.
func TestGoldenRefreshIsRefusedInCI(t *testing.T) {
	if err := EnsureUpdateAllowed(func(string) string { return "true" }); err == nil {
		t.Error("a refresh must be refused when CI is set")
	}
	if err := EnsureUpdateAllowed(func(string) string { return "" }); err != nil {
		t.Errorf("a local refresh must be allowed: %v", err)
	}
}

// Loading validates the whole corpus, not one manifest at a time.
func TestLoadCorpusValidatesEveryManifest(t *testing.T) {
	c := newCorpus(t)
	c.writeStdin(t, "inputs/issues.jsonl", "{}\n")
	c.writeScenario(t, multiStepScenario())

	scenarios, err := LoadCorpus(c.root)
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	if len(scenarios) != 1 || scenarios[0].Name != "harness-self-check" {
		t.Fatalf("loaded %#v, want the one scenario", scenarios)
	}
	if got := strings.Join(scenarios[0].CoveredCommands(), ","); got != "dolt,import,show" {
		t.Errorf("covered commands = %s", got)
	}

	// A named stdin fixture that does not exist would otherwise be read as an
	// empty stdin, which is a different test.
	missing := multiStepScenario()
	missing.Name = "missing-input"
	missing.Steps[0].StdinFixture = "input/absent.jsonl"
	c.writeScenario(t, missing)
	if _, err := LoadCorpus(c.root); err == nil {
		t.Fatal("a missing stdin fixture must fail the load")
	}
}

// A golden nothing references is residue that makes the corpus look broader
// than it is.
func TestOrphanedGoldensAreReported(t *testing.T) {
	c := newCorpus(t)
	c.writeStdin(t, "inputs/issues.jsonl", "{}\n")
	scenario := c.writeScenario(t, multiStepScenario())
	if result := runScenario(t, context.Background(), c, scenario, &fakeExecutor{responses: multiStepResponses()}, true); result.Failed() {
		t.Fatalf("authoring must succeed:\n%s", result.FailureSummary())
	}
	if orphans, err := OrphanedGoldens(c.root, []Scenario{scenario}); err != nil || len(orphans) != 0 {
		t.Fatalf("orphans = %v, err = %v, want none", orphans, err)
	}

	if err := os.WriteFile(filepath.Join(c.root, "golden", "stale.stdout"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	orphans, err := OrphanedGoldens(c.root, []Scenario{scenario})
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 1 || !strings.HasSuffix(orphans[0], "stale.stdout") {
		t.Errorf("orphans = %v, want the stale golden", orphans)
	}
}

// Failure artifacts must be safe to attach to a build.
func TestFailureArtifactsRecordStreamsWithoutSecrets(t *testing.T) {
	c := newCorpus(t)
	c.writeStdin(t, "inputs/issues.jsonl", "{}\n")
	scenario := c.writeScenario(t, multiStepScenario())
	result := runScenario(t, context.Background(), c, scenario, &fakeExecutor{responses: multiStepResponses()}, false)
	if !result.Failed() {
		t.Fatal("a corpus with no goldens must fail")
	}

	dir := t.TempDir()
	if err := WriteFailureArtifacts(dir, result); err != nil {
		t.Fatalf("write artifacts: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "harness-self-check", "00-import.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "shhh") {
		t.Error("an artifact must not carry a secret-bearing value")
	}
	if !strings.Contains(string(body), "[redacted]") {
		t.Error("an artifact must record that a value was redacted")
	}
	if _, err := os.Stat(filepath.Join(dir, "harness-self-check", "00-import.stdout")); err != nil {
		t.Errorf("the captured stdout must be written: %v", err)
	}
}

func TestArtifactDirDefaultsUnderBuild(t *testing.T) {
	if got := ArtifactDir(func(string) string { return "" }); got != DefaultArtifactDir {
		t.Errorf("artifact dir = %q, want %q", got, DefaultArtifactDir)
	}
	if got := ArtifactDir(func(string) string { return "/tmp/elsewhere" }); got != "/tmp/elsewhere" {
		t.Errorf("artifact dir = %q, want the configured directory", got)
	}
}
