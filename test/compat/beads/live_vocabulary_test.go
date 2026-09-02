package beads

import (
	"strings"
	"testing"
)

// The live vocabulary is closed on purpose: a scenario may only name values the
// harness generated or an earlier step bound, and only in the tier that has
// them. These tests pin the edges of that vocabulary, because every one of them
// is a way a manifest could otherwise erase or invent evidence.

func TestBoundRuntimeValuesAreConfinedToTheLiveTierAndToDeclaredBindings(t *testing.T) {
	base := `{"schema":"manifest.bd.compat-scenario.v1","name":"s","tier":"%s","backend":{"profile":"%s"},
		"criteria":["c"],"steps":[%s]}`
	create := `{"id":"create","argv":["create","t"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},
		"binds":[{"name":"task.a","pointer":"/data/result/task_id"}],"coverage":[{"command":"create","asserts":["exit"]}]}`
	use := `{"id":"show","argv":["show","{{task.a}}"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},
		"coverage":[{"command":"show","asserts":["exit"]}]}`

	if _, err := DecodeScenario([]byte(strings.Replace(strings.Replace(base, "%s", "live", 1), "%s", "relay", 1))); err == nil {
		t.Fatal("a scenario with no steps was accepted")
	}
	if _, err := DecodeScenario(scenario(t, "live", "relay", create, use)); err != nil {
		t.Fatalf("a bound value used after it is bound was rejected: %v", err)
	}
	// A forward reference would reach bd as an empty argument and fail
	// somewhere unrelated to the missing binding.
	if _, err := DecodeScenario(scenario(t, "live", "relay", use, create)); err == nil ||
		!strings.Contains(err.Error(), "no preceding step binds") {
		t.Fatalf("a forward reference was accepted: %v", err)
	}
	if _, err := DecodeScenario(scenario(t, "live", "relay", create, create)); err == nil {
		t.Fatal("a duplicate step ID was accepted")
	}
	if _, err := DecodeScenario(scenario(t, "hermetic", "complete-index", create)); err == nil ||
		!strings.Contains(err.Error(), "only the live tier") {
		t.Fatalf("a hermetic scenario bound a runtime value: %v", err)
	}
	rebind := strings.Replace(create, `"id":"create"`, `"id":"create-again"`, 1)
	if _, err := DecodeScenario(scenario(t, "live", "relay", create, rebind)); err == nil ||
		!strings.Contains(err.Error(), "rebinds") {
		t.Fatalf("a rebinding was accepted: %v", err)
	}
}

func TestRuntimeValueNormalizationNamesOnlyKnownValues(t *testing.T) {
	step := `{"id":"list","argv":["list"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},
		"normalize":[{"stream":"stdout","kind":"runtime-value","selector":"%s","replacement":"[x]"}],
		"coverage":[{"command":"list","asserts":["exit"]}]}`
	if _, err := DecodeScenario(scenario(t, "live", "relay", strings.Replace(step, "%s", "recipient", 1))); err != nil {
		t.Fatalf("erasing the coordinator key was rejected: %v", err)
	}
	if _, err := DecodeScenario(scenario(t, "live", "relay", strings.Replace(step, "%s", "whatever", 1))); err == nil ||
		!strings.Contains(err.Error(), "not a runtime value") {
		t.Fatalf("an unknown runtime value was accepted: %v", err)
	}
	if _, err := DecodeScenario(scenario(t, "live", "relay", strings.Replace(step, "%s", "task.a", 1))); err == nil ||
		!strings.Contains(err.Error(), "no binding of its own defines") {
		t.Fatalf("erasing an unbound task identifier was accepted: %v", err)
	}
	// A step may erase what it just bound: the runner binds before it compares,
	// and some identifiers can be read nowhere earlier.
	selfBinding := `{"id":"list","argv":["--json","list"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},
		"normalize":[{"stream":"stdout","kind":"runtime-value","selector":"task.a","replacement":"{{task.a}}"}],
		"binds":[{"name":"task.a","pointer":"/data/tasks/0/canonical_id"}],
		"coverage":[{"command":"list","asserts":["exit"]}]}`
	if _, err := DecodeScenario(scenario(t, "live", "relay", selfBinding)); err != nil {
		t.Fatalf("a step that erased the value it bound was rejected: %v", err)
	}
	// Argv is different: a reference resolved after the process starts would
	// reach bd as an empty argument.
	selfArgv := `{"id":"show","argv":["show","{{task.a}}"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},
		"binds":[{"name":"task.a","pointer":"/data/result/task_id"}],
		"coverage":[{"command":"show","asserts":["exit"]}]}`
	if _, err := DecodeScenario(scenario(t, "live", "relay", selfArgv)); err == nil ||
		!strings.Contains(err.Error(), "no preceding step binds") {
		t.Fatalf("argv referenced a value the same step binds: %v", err)
	}
}

func TestRuntimeValueNormalizationErasesTextAndFailsWhenAbsent(t *testing.T) {
	ctx := NormalizeContext{Runtime: map[string]string{"task.a": "live-so-abcd1234"}}
	rule := Normalization{Stream: StreamStdout, Kind: NormalizeRuntimeValue, Selector: "task.a", Replacement: "{{task.a}}"}
	got, err := Normalize([]byte("id\tstatus\nlive-so-abcd1234\topen\n"), StreamStdout, []Normalization{rule}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "id\tstatus\n{{task.a}}\topen\n" {
		t.Fatalf("text normalization = %q", got)
	}
	// A rule that matches nothing is stale, or the output stopped naming what
	// it was written to hide. Both deserve a failure rather than a pass.
	if _, err := Normalize([]byte("id\tstatus\n"), StreamStdout, []Normalization{rule}, ctx); err == nil {
		t.Fatal("a runtime-value rule that matched nothing was accepted")
	}
	if _, err := Normalize([]byte("live-so-abcd1234"), StreamStdout,
		[]Normalization{{Stream: StreamStdout, Kind: NormalizeRuntimeValue, Selector: "task.b", Replacement: "x"}}, ctx); err == nil {
		t.Fatal("an unresolved runtime value was erased anyway")
	}
}

func TestJSONLOrderNormalizationHidesOrderAndNothingElse(t *testing.T) {
	rule := Normalization{Stream: StreamStdout, Kind: NormalizeJSONLOrder}
	first := []byte(`{"_type":"issue","id":"b"}` + "\n" + `{"_type":"issue","id":"a"}` + "\n")
	second := []byte(`{"_type":"issue","id":"a"}` + "\n" + `{"_type":"issue","id":"b"}` + "\n")
	left, err := Normalize(first, StreamStdout, []Normalization{rule}, NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	right, err := Normalize(second, StreamStdout, []Normalization{rule}, NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if string(left) != string(right) {
		t.Fatalf("order was not normalized:\n%s\n%s", left, right)
	}
	changed, err := Normalize([]byte(`{"_type":"issue","id":"a"}`+"\n"+`{"_type":"issue","id":"c"}`+"\n"),
		StreamStdout, []Normalization{rule}, NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if string(changed) == string(left) {
		t.Fatal("a changed record survived order normalization")
	}
}

func TestSemanticComparisonScopesIgnoresAndSkippedFamilies(t *testing.T) {
	source := []byte(`{"_type":"issue","id":"a","created_at":"t1"}` + "\n" +
		`{"_type":"manifest.dependency","issue_id":"a","depends_on_id":"b","type":"blocks","created_at":"t1"}` + "\n")
	destination := []byte(`{"_type":"issue","id":"a","created_at":"t1"}` + "\n" +
		`{"_type":"manifest.dependency","issue_id":"a","depends_on_id":"b","type":"blocks","created_at":"t2"}` + "\n" +
		`{"_type":"manifest.import-batch","batch_id":"imp-1"}` + "\n")
	if err := CompareSemanticJSONL(source, destination, SemanticOptions{}); err == nil {
		t.Fatal("an unequal round trip compared equal with nothing ignored")
	}
	options := SemanticOptions{
		IgnoreFields:      []string{"manifest.dependency:/created_at"},
		IgnoreRecordTypes: []string{"manifest.import-batch"},
	}
	if err := CompareSemanticJSONL(source, destination, options); err != nil {
		t.Fatalf("declared provenance was not tolerated: %v", err)
	}
	// The scope is real: the same pointer left unscoped would also erase the
	// issue's own timestamp, which is data rather than provenance.
	drifted := []byte(`{"_type":"issue","id":"a","created_at":"t9"}` + "\n" +
		`{"_type":"manifest.dependency","issue_id":"a","depends_on_id":"b","type":"blocks","created_at":"t2"}` + "\n")
	if err := CompareSemanticJSONL(source, drifted, options); err == nil {
		t.Fatal("a scoped ignore erased a field outside its record type")
	}
}

func TestCoordinatorSyncControlNamesARepositoryAndNoWorkspace(t *testing.T) {
	ok := `{"id":"index","control":{"kind":"coordinator-sync","repository":"{{repo.source}}"},
		"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true}}`
	if _, err := DecodeScenario(scenario(t, "live", "relay", ok, `{"id":"list","argv":["list"],"expected_exit":0,
		"stdout":{"empty":true},"stderr":{"empty":true},"coverage":[{"command":"list","asserts":["exit"]}]}`)); err != nil {
		t.Fatalf("a coordinator sync was rejected: %v", err)
	}
	missing := strings.Replace(ok, `,"repository":"{{repo.source}}"`, "", 1)
	if _, err := DecodeScenario(scenario(t, "live", "relay", missing)); err == nil ||
		!strings.Contains(err.Error(), "must name the repository") {
		t.Fatalf("a coordinator sync without a repository was accepted: %v", err)
	}
	workspace := strings.Replace(ok, `"kind":"coordinator-sync"`, `"kind":"coordinator-sync","workspace":"source"`, 1)
	if _, err := DecodeScenario(scenario(t, "live", "relay", workspace)); err == nil ||
		!strings.Contains(err.Error(), "applies to the coordinator") {
		t.Fatalf("a coordinator sync claimed a workspace: %v", err)
	}
}

// A JSONL selector may name the record type it applies to. Without the scope,
// the identity every interchange record calls "id" could not be erased on the
// one family whose identity is per-run without erasing it everywhere.
func TestJSONLNormalizationScopesASelectorToOneRecordType(t *testing.T) {
	stream := []byte(`{"_type":"issue","id":"task-a"}` + "\n" + `{"_type":"manifest.comment","id":"ffee","issue_id":"task-a"}` + "\n")
	scoped := Normalization{Stream: StreamStdout, Kind: NormalizeJSONLPointer, Selector: "manifest.comment:/id", Replacement: "[comment]"}
	got, err := Normalize(stream, StreamStdout, []Normalization{scoped}, NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"id":"task-a"`) || !strings.Contains(string(got), `"id":"[comment]"`) {
		t.Fatalf("scoped normalization = %s", got)
	}
	// Unscoped, the same pointer erases the issue identity too, which is data.
	unscoped := Normalization{Stream: StreamStdout, Kind: NormalizeJSONLPointer, Selector: "/id", Replacement: "[any]"}
	got, err = Normalize(stream, StreamStdout, []Normalization{unscoped}, NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), `"id":"task-a"`) {
		t.Fatalf("unscoped normalization spared a record: %s", got)
	}
	// A scope no record carries is stale, exactly like a pointer none carries.
	absent := Normalization{Stream: StreamStdout, Kind: NormalizeJSONLPointer, Selector: "manifest.label:/id", Replacement: "[x]"}
	if _, err := Normalize(stream, StreamStdout, []Normalization{absent}, NormalizeContext{}); err == nil {
		t.Fatal("a scope no record carries was accepted")
	}
	step := `{"id":"export","argv":["export"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},
		"normalize":[{"stream":"stdout","kind":"jsonl-pointer","selector":"manifest.comment/id","replacement":"[x]"}],
		"coverage":[{"command":"export","asserts":["exit"]}]}`
	if _, err := DecodeScenario(scenario(t, "live", "relay", step)); err == nil ||
		!strings.Contains(err.Error(), "type:pointer") {
		t.Fatalf("a malformed scoped selector was accepted: %v", err)
	}
}

// A comment arrives on its own schedule, so a step that is about to read one
// states how many it expects, exactly as it does for tasks.
func TestSyncControlRequiresProjectedComments(t *testing.T) {
	ok := `{"id":"sync","control":{"kind":"sync","workspace":"source","require_complete":true,"require_comments":1},
		"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true}}`
	list := `{"id":"list","argv":["list"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},"coverage":[{"command":"list","asserts":["exit"]}]}`
	if _, err := DecodeScenario(scenario(t, "live", "relay", ok, list)); err != nil {
		t.Fatalf("a sync requiring comment evidence was rejected: %v", err)
	}
	negative := strings.Replace(ok, `"require_comments":1`, `"require_comments":-1`, 1)
	if _, err := DecodeScenario(scenario(t, "live", "relay", negative, list)); err == nil ||
		!strings.Contains(err.Error(), "require_comments") {
		t.Fatalf("a negative comment requirement was accepted: %v", err)
	}
	fresh := `{"id":"create-workspace","control":{"kind":"workspace-create","workspace":"source",
		"repository":"{{repo.source}}","require_comments":1},"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true}}`
	if _, err := DecodeScenario(scenario(t, "live", "relay", fresh, list)); err == nil ||
		!strings.Contains(err.Error(), "has none yet") {
		t.Fatalf("a new workspace claimed comment evidence: %v", err)
	}
}

func scenario(t *testing.T, tier, profile string, steps ...string) []byte {
	t.Helper()
	return []byte(`{"schema":"manifest.bd.compat-scenario.v1","name":"s","tier":"` + tier +
		`","backend":{"profile":"` + profile + `"},"criteria":["c"],"steps":[` + strings.Join(steps, ",") + `]}`)
}

// A scenario may stop the coordinator and start it again, and nothing else: the
// window between them is the point, and neither action produces evidence of its
// own.
func TestCoordinatorLifecycleControlsTakeNoRepositoryAndNoEvidence(t *testing.T) {
	list := `{"id":"list","argv":["list"],"expected_exit":0,"stdout":{"empty":true},"stderr":{"empty":true},
		"coverage":[{"command":"list","asserts":["exit"]}]}`
	for _, kind := range []string{"coordinator-stop", "coordinator-start"} {
		ok := `{"id":"lifecycle","control":{"kind":"` + kind + `"},"expected_exit":0,
			"stdout":{"empty":true},"stderr":{"empty":true}}`
		if _, err := DecodeScenario(scenario(t, "live", "relay", ok, list)); err != nil {
			t.Fatalf("%s was rejected: %v", kind, err)
		}
		workspace := strings.Replace(ok, `"kind":"`+kind+`"`, `"kind":"`+kind+`","workspace":"source"`, 1)
		if _, err := DecodeScenario(scenario(t, "live", "relay", workspace, list)); err == nil ||
			!strings.Contains(err.Error(), "applies to the coordinator") {
			t.Fatalf("%s claimed a workspace: %v", kind, err)
		}
		repository := strings.Replace(ok, `"kind":"`+kind+`"`, `"kind":"`+kind+`","repository":"{{repo.source}}"`, 1)
		if _, err := DecodeScenario(scenario(t, "live", "relay", repository, list)); err == nil ||
			!strings.Contains(err.Error(), "takes no repository") {
			t.Fatalf("%s named a repository: %v", kind, err)
		}
		evidence := strings.Replace(ok, `"kind":"`+kind+`"`, `"kind":"`+kind+`","require_tasks":1`, 1)
		if _, err := DecodeScenario(scenario(t, "live", "relay", evidence, list)); err == nil ||
			!strings.Contains(err.Error(), "produces no projection evidence") {
			t.Fatalf("%s claimed projection evidence: %v", kind, err)
		}
	}
}
