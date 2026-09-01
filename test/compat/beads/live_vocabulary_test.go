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
		!strings.Contains(err.Error(), "no preceding step binds") {
		t.Fatalf("erasing an unbound task identifier was accepted: %v", err)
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

func scenario(t *testing.T, tier, profile string, steps ...string) []byte {
	t.Helper()
	return []byte(`{"schema":"manifest.bd.compat-scenario.v1","name":"s","tier":"` + tier +
		`","backend":{"profile":"` + profile + `"},"criteria":["c"],"steps":[` + strings.Join(steps, ",") + `]}`)
}
