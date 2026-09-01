package beads

import (
	"encoding/json"
	"strings"
	"testing"
)

func validManifest(t *testing.T) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(Scenario{
		Schema: ScenarioSchema, Name: "solo-lifecycle", Tier: TierHermetic,
		Backend:  BackendSpec{Profile: ProfileCompleteIndex},
		Criteria: []string{"a solo agent can drive one issue through its whole lifecycle"},
		Steps: []Step{{
			ID: "show", Argv: []string{"--json", "show", "bd-a3f8"}, ExpectedExit: 0,
			Stdout:   Expectation{Golden: "golden/solo/show.stdout"},
			Stderr:   Expectation{Empty: true},
			Coverage: []CoverageDeclaration{{Command: "show", Asserts: []Assertion{AssertExit, AssertStdout}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(encoded, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func decodeManifest(t *testing.T, manifest map[string]any) (Scenario, error) {
	t.Helper()
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return DecodeScenario(encoded)
}

func TestAValidManifestDecodes(t *testing.T) {
	scenario, err := decodeManifest(t, validManifest(t))
	if err != nil {
		t.Fatalf("a valid manifest must decode: %v", err)
	}
	if scenario.Name != "solo-lifecycle" || scenario.Tier != TierHermetic {
		t.Errorf("decoded = %#v", scenario)
	}
}

// An unrecognized field is drift between the corpus and the harness, so it
// fails rather than being ignored.
func TestUnknownFieldsAreRejected(t *testing.T) {
	manifest := validManifest(t)
	manifest["retries"] = 3
	if _, err := decodeManifest(t, manifest); err == nil {
		t.Fatal("an unknown scenario field must be rejected")
	}

	manifest = validManifest(t)
	steps := manifest["steps"].([]any)
	steps[0].(map[string]any)["timeout_seconds"] = 5
	if _, err := decodeManifest(t, manifest); err == nil {
		t.Fatal("an unknown step field must be rejected")
	}
}

// Every rule below turns a manifest the runner could not execute
// deterministically into a load-time failure instead of a confusing run.
func TestInvalidManifestsAreRejected(t *testing.T) {
	cases := map[string]func(map[string]any){
		"wrong schema": func(m map[string]any) { m["schema"] = "manifest.bd.compat-scenario.v2" },
		"unknown tier": func(m map[string]any) { m["tier"] = "staging" },
		"no criteria":  func(m map[string]any) { m["criteria"] = []any{} },
		"no steps":     func(m map[string]any) { m["steps"] = []any{} },
		"relay backend outside the live tier": func(m map[string]any) {
			m["backend"] = map[string]any{"profile": "relay"}
		},
		"live tier without a relay backend": func(m map[string]any) {
			m["tier"] = "live"
		},
		"unknown backend profile": func(m map[string]any) {
			m["backend"] = map[string]any{"profile": "sqlite-memory"}
		},
		"state asserted but not pinned": func(m map[string]any) {
			step(m)["coverage"] = []any{map[string]any{"command": "show", "asserts": []any{"state"}}}
		},
		"state pinned but not asserted": func(m map[string]any) {
			step(m)["state"] = map[string]any{"exists": []any{".manifest/workspace.json"}}
		},
		"state path escaping the workspace": func(m map[string]any) {
			step(m)["state"] = map[string]any{"exists": []any{"../../etc/passwd"}}
			step(m)["coverage"] = []any{map[string]any{"command": "show", "asserts": []any{"state"}}}
		},
		"duplicate step id": func(m map[string]any) {
			steps := m["steps"].([]any)
			m["steps"] = []any{steps[0], steps[0]}
		},
		"argv naming the executable": func(m map[string]any) {
			step(m)["argv"] = []any{"bd", "show"}
		},
		"empty argv": func(m map[string]any) { step(m)["argv"] = []any{} },
		"absolute stdin fixture": func(m map[string]any) {
			step(m)["stdin_fixture"] = "/etc/passwd"
		},
		"escaping golden path": func(m map[string]any) {
			step(m)["stdout"] = map[string]any{"golden": "../../../etc/passwd"}
		},
		"stream with no expectation": func(m map[string]any) {
			step(m)["stdout"] = map[string]any{}
		},
		"stream with two expectations": func(m map[string]any) {
			step(m)["stdout"] = map[string]any{"golden": "golden/x.stdout", "empty": true}
		},
		"unsafe environment name": func(m map[string]any) {
			step(m)["env"] = map[string]any{"set": map[string]any{"path": "/tmp"}}
		},
		"variable both set and unset": func(m map[string]any) {
			step(m)["env"] = map[string]any{"set": map[string]any{"CI": "1"}, "unset": []any{"CI"}}
		},
		"no coverage": func(m map[string]any) { step(m)["coverage"] = []any{} },
		"duplicate coverage in one step": func(m map[string]any) {
			declaration := map[string]any{"command": "show", "asserts": []any{"exit"}}
			step(m)["coverage"] = []any{declaration, declaration}
		},
		"unknown assertion": func(m map[string]any) {
			step(m)["coverage"] = []any{map[string]any{"command": "show", "asserts": []any{"vibes"}}}
		},
		"normalization without a selector": func(m map[string]any) {
			step(m)["normalize"] = []any{map[string]any{
				"stream": "stdout", "kind": "json-pointer", "replacement": "<x>",
			}}
		},
		"workspace normalization with a selector": func(m map[string]any) {
			step(m)["normalize"] = []any{map[string]any{
				"stream": "stdout", "kind": "workspace-path", "selector": "/a", "replacement": "<x>",
			}}
		},
		"regex normalization": func(m map[string]any) {
			step(m)["normalize"] = []any{map[string]any{
				"stream": "stdout", "kind": "regexp", "selector": "/a", "replacement": "<x>",
			}}
		},
		"forward semantic reference": func(m map[string]any) {
			step(m)["semantic_jsonl"] = map[string]any{"compare_with_step": "later"}
		},
		"exit code outside the usable range": func(m map[string]any) {
			step(m)["expected_exit"] = 300
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			manifest := validManifest(t)
			mutate(manifest)
			if _, err := decodeManifest(t, manifest); err == nil {
				t.Fatal("the manifest must be rejected")
			}
		})
	}
}

// The coverage gate reads this, so it must report every declared command once.
func TestCoveredCommandsAreDeduplicatedAndSorted(t *testing.T) {
	scenario, err := decodeManifest(t, validManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	second := scenario.Steps[0]
	second.ID = "show-again"
	second.Coverage = []CoverageDeclaration{
		{Command: "show", Asserts: []Assertion{AssertExit}},
		{Command: "dep add", Asserts: []Assertion{AssertExit}},
	}
	scenario.Steps = append(scenario.Steps, second)

	if got := strings.Join(scenario.CoveredCommands(), "|"); got != "dep add|show" {
		t.Errorf("covered commands = %s, want dep add|show", got)
	}
}

// Secret-bearing values never reach a capture, and ordinary configuration is
// preserved so an artifact is still diagnosable.
func TestSanitizeEnvRedactsOnlySecretBearingNames(t *testing.T) {
	sanitized := sanitizeEnv(map[string]string{
		"MANIFEST_REPO_ADDR":     "30617:aa:corpus",
		"MANIFEST_SIGNER_SECRET": "shhh",
		"NOSTR_NSEC":             "nsec1...",
		"GITHUB_TOKEN":           "ghp_x",
	})
	if sanitized["MANIFEST_REPO_ADDR"] != "30617:aa:corpus" {
		t.Errorf("ordinary configuration must survive, got %q", sanitized["MANIFEST_REPO_ADDR"])
	}
	for _, name := range []string{"MANIFEST_SIGNER_SECRET", "NOSTR_NSEC", "GITHUB_TOKEN"} {
		if sanitized[name] != "[redacted]" {
			t.Errorf("%s = %q, want it redacted", name, sanitized[name])
		}
	}
}

func step(manifest map[string]any) map[string]any {
	return manifest["steps"].([]any)[0].(map[string]any)
}

// controlManifest is a two-step scenario: one backend action followed by the
// command it prepared for. A control step alone would never be legal.
func controlManifest(t *testing.T) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(Scenario{
		Schema: ScenarioSchema, Name: "live-relay-roundtrip", Tier: TierLive,
		Backend:  BackendSpec{Profile: ProfileRelay},
		Criteria: []string{"a fresh repository receives a signed import and re-exports the same interchange data"},
		Steps: []Step{
			{
				ID: "create-destination", ExpectedExit: 0,
				Control: &BackendAction{
					Kind: BackendCreateWorkspace, Workspace: "destination",
					Repository: "30617:aa:destination",
				},
				Stdout: Expectation{Golden: "golden/live-relay-roundtrip/create-destination.stdout"},
				Stderr: Expectation{Empty: true},
			},
			{
				ID: "export", Argv: []string{"export"}, ExpectedExit: 0,
				Stdout:   Expectation{Golden: "golden/live-relay-roundtrip/export.stdout"},
				Stderr:   Expectation{Empty: true},
				Coverage: []CoverageDeclaration{{Command: "export", Asserts: []Assertion{AssertExit, AssertStdout}}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(encoded, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestAControlStepDecodesAlongsideCommandSteps(t *testing.T) {
	scenario, err := decodeManifest(t, controlManifest(t))
	if err != nil {
		t.Fatalf("a valid control manifest must decode: %v", err)
	}
	control := scenario.Steps[0].Control
	if control == nil || control.Kind != BackendCreateWorkspace || control.Workspace != "destination" {
		t.Fatalf("decoded control = %#v", control)
	}
	if len(scenario.Steps[0].Argv) != 0 {
		t.Error("a control step must carry no argv")
	}
}

// A control step drives the backend; it never invokes bd. Every rule below
// exists so a manifest cannot quietly claim otherwise.
func TestInvalidControlStepsAreRejected(t *testing.T) {
	cases := map[string]func(map[string]any){
		"both argv and control": func(m map[string]any) {
			step(m)["argv"] = []any{"show", "bd-a3f8"}
		},
		"neither argv nor control": func(m map[string]any) {
			delete(step(m), "control")
		},
		"unknown control kind": func(m map[string]any) {
			step(m)["control"] = map[string]any{"kind": "restart-relay", "workspace": "destination"}
		},
		"control without a workspace": func(m map[string]any) {
			step(m)["control"] = map[string]any{"kind": "sync"}
		},
		"unsafe workspace name": func(m map[string]any) {
			step(m)["control"] = map[string]any{"kind": "sync", "workspace": "../escape"}
		},
		"workspace-create without a repository": func(m map[string]any) {
			step(m)["control"] = map[string]any{"kind": "workspace-create", "workspace": "destination"}
		},
		"workspace-create requiring complete coverage": func(m map[string]any) {
			step(m)["control"] = map[string]any{
				"kind": "workspace-create", "workspace": "destination",
				"repository": "30617:aa:destination", "require_complete": true,
			}
		},
		"sync declaring a repository": func(m map[string]any) {
			step(m)["control"] = map[string]any{
				"kind": "sync", "workspace": "destination", "repository": "30617:aa:destination",
			}
		},
		"control declaring catalog coverage": func(m map[string]any) {
			step(m)["coverage"] = []any{map[string]any{"command": "sync", "asserts": []any{"exit"}}}
		},
		"control reading a stdin fixture": func(m map[string]any) {
			step(m)["stdin_fixture"] = "inputs/issues.jsonl"
		},
		"control reading a prior stream": func(m map[string]any) {
			step(m)["stdin_from_step"] = "export"
		},
		"control declaring a working directory": func(m map[string]any) {
			step(m)["cwd"] = "nested"
		},
		"control declaring an environment delta": func(m map[string]any) {
			step(m)["env"] = map[string]any{"set": map[string]any{"CI": "1"}}
		},
		"control comparing interchange streams": func(m map[string]any) {
			step(m)["semantic_jsonl"] = map[string]any{"compare_with_step": "export"}
		},
		"control leaving a stream undeclared": func(m map[string]any) {
			step(m)["stderr"] = map[string]any{}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			manifest := controlManifest(t)
			mutate(manifest)
			if _, err := decodeManifest(t, manifest); err == nil {
				t.Fatal("the manifest must be rejected")
			}
		})
	}
}

// A scenario made only of control actions would drive the backend and certify
// no bd behavior at all, while still appearing in the corpus as a scenario.
func TestAScenarioOfOnlyControlStepsIsRejected(t *testing.T) {
	manifest := controlManifest(t)
	manifest["steps"] = []any{manifest["steps"].([]any)[0]}
	if _, err := decodeManifest(t, manifest); err == nil {
		t.Fatal("a scenario with no command step must be rejected")
	}
}

// A stream can only be piped from a step that produced one, and only after it
// ran.
func TestStdinFromStepMustReferenceAPrecedingCommandStep(t *testing.T) {
	valid := controlManifest(t)
	steps := valid["steps"].([]any)
	importStep := map[string]any{
		"id": "import", "argv": []any{"import", "-"}, "stdin_from_step": "export",
		"expected_exit": 0,
		"stdout":        map[string]any{"golden": "golden/live-relay-roundtrip/import.stdout"},
		"stderr":        map[string]any{"empty": true},
		"coverage":      []any{map[string]any{"command": "import", "asserts": []any{"exit", "stdout"}}},
	}
	valid["steps"] = []any{steps[0], steps[1], importStep}
	if _, err := decodeManifest(t, valid); err != nil {
		t.Fatalf("a backward reference to a command step must decode: %v", err)
	}

	cases := map[string]string{
		"forward reference":      "not-yet-run",
		"reference to a control": "create-destination",
		"reference to itself":    "import",
		"reference to no step":   "absent",
	}
	for name, reference := range cases {
		t.Run(name, func(t *testing.T) {
			manifest := controlManifest(t)
			steps := manifest["steps"].([]any)
			broken := map[string]any{}
			for key, value := range importStep {
				broken[key] = value
			}
			broken["stdin_from_step"] = reference
			manifest["steps"] = []any{steps[0], steps[1], broken}
			if _, err := decodeManifest(t, manifest); err == nil {
				t.Fatal("the manifest must be rejected")
			}
		})
	}

	// Two stdin sources have no defined winner.
	manifest := controlManifest(t)
	steps = manifest["steps"].([]any)
	both := map[string]any{}
	for key, value := range importStep {
		both[key] = value
	}
	both["stdin_fixture"] = "inputs/issues.jsonl"
	manifest["steps"] = []any{steps[0], steps[1], both}
	if _, err := decodeManifest(t, manifest); err == nil {
		t.Fatal("declaring two stdin sources must be rejected")
	}
}

// A live scenario is validated everywhere and executed only behind Docker, so
// its declarations must never satisfy the mandatory catalog gate. If they did,
// adding a live manifest would mark a command as certified that nothing in the
// untagged build had run.
func TestLiveDeclarationsAreSupplementalNotMandatoryCoverage(t *testing.T) {
	live, err := decodeManifest(t, controlManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := live.CoveredCommands(); len(got) != 0 {
		t.Errorf("live mandatory coverage = %v, want none", got)
	}
	if got := strings.Join(live.DeclaredCommands(), "|"); got != "export" {
		t.Errorf("live declared coverage = %s, want export", got)
	}

	hermetic, err := decodeManifest(t, validManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(hermetic.CoveredCommands(), "|"); got != "show" {
		t.Errorf("hermetic mandatory coverage = %s, want show", got)
	}
	if got := strings.Join(hermetic.DeclaredCommands(), "|"); got != "show" {
		t.Errorf("hermetic declared coverage = %s, want show", got)
	}
}

// A live run's coordinator, policy, and repositories are generated per run, so
// a committed manifest can only reference them. The vocabulary is closed and
// carries no secret: a signing key reaches a command through the process
// environment, never through a manifest.
func TestPlaceholdersAreClosedAndLiveOnly(t *testing.T) {
	for _, name := range []Placeholder{
		PlaceholderRecipient, PlaceholderPolicy, PlaceholderPolicyEventID,
		PlaceholderSourceRepo, PlaceholderDestinationRepo,
	} {
		if !name.Valid() {
			t.Errorf("%s must be a recognized runtime value", name)
		}
	}
	for _, name := range []Placeholder{"", "secret", "nsec", "private_key", "repo", "Recipient"} {
		if Placeholder(name).Valid() {
			t.Errorf("%q must not be a recognized runtime value", name)
		}
	}

	// A live manifest may reference them.
	live := controlManifest(t)
	steps := live["steps"].([]any)
	steps[1].(map[string]any)["argv"] = []any{"export", "--recipient", "{{recipient}}"}
	if _, err := decodeManifest(t, live); err != nil {
		t.Fatalf("a live manifest must be allowed to reference runtime values: %v", err)
	}

	// A hermetic manifest may not: there is nothing to resolve against, and the
	// literal text would otherwise reach bd as a flag value.
	hermetic := validManifest(t)
	step(hermetic)["argv"] = []any{"show", "{{recipient}}"}
	if _, err := decodeManifest(t, hermetic); err == nil {
		t.Fatal("a non-live manifest referencing a runtime value must be rejected")
	}

	cases := map[string]func(map[string]any){
		"unknown placeholder": func(m map[string]any) {
			m["steps"].([]any)[1].(map[string]any)["argv"] = []any{"export", "{{signer_secret}}"}
		},
		"malformed placeholder": func(m map[string]any) {
			m["steps"].([]any)[1].(map[string]any)["argv"] = []any{"export", "{{recipient"}
		},
		"placeholder in an environment value": func(m map[string]any) {
			m["steps"].([]any)[1].(map[string]any)["env"] = map[string]any{
				"set": map[string]any{"MANIFEST_REPO_ADDR": "{{not_a_value}}"},
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			manifest := controlManifest(t)
			mutate(manifest)
			if _, err := decodeManifest(t, manifest); err == nil {
				t.Fatal("the manifest must be rejected")
			}
		})
	}
}

type fakeResolver map[Placeholder]string

func (f fakeResolver) ResolvePlaceholder(name Placeholder) (string, bool) {
	value, ok := f[name]
	return value, ok
}

// An unresolved reference must fail loudly. Expanding it to an empty string
// would hand bd an empty --recipient and produce a diagnostic about the
// transport rather than about the harness.
func TestExpandPlaceholdersResolvesOrFails(t *testing.T) {
	resolver := fakeResolver{
		PlaceholderRecipient:  "fa11f5b3",
		PlaceholderSourceRepo: "30617:aa:source",
	}
	expanded, err := ExpandPlaceholders("{{recipient}}", resolver)
	if err != nil || expanded != "fa11f5b3" {
		t.Errorf("expanded = %q, err = %v", expanded, err)
	}
	// Several references in one value, and surrounding text preserved.
	expanded, err = ExpandPlaceholders("addr={{repo.source}};to={{recipient}}", resolver)
	if err != nil || expanded != "addr=30617:aa:source;to=fa11f5b3" {
		t.Errorf("expanded = %q, err = %v", expanded, err)
	}
	// A value with no reference is returned unchanged, resolver or not.
	for _, r := range []PlaceholderResolver{resolver, nil} {
		if got, err := ExpandPlaceholders("export", r); err != nil || got != "export" {
			t.Errorf("plain value = %q, err = %v", got, err)
		}
	}

	for name, value := range map[string]string{
		"unresolved by this run": "{{policy}}",
		"not in the vocabulary":  "{{signer_secret}}",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ExpandPlaceholders(value, resolver); err == nil {
				t.Fatal("an unresolved reference must fail")
			}
		})
	}
	// A tier with no resolver refuses rather than silently emptying the value.
	if _, err := ExpandPlaceholders("{{recipient}}", nil); err == nil {
		t.Fatal("a reference with no resolver must fail")
	}
	// An empty resolution is treated as unresolved.
	if _, err := ExpandPlaceholders("{{recipient}}", fakeResolver{PlaceholderRecipient: ""}); err == nil {
		t.Fatal("an empty resolution must fail")
	}
}
