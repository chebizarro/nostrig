package beads

import (
	"strings"
	"testing"
)

func normalize(t *testing.T, payload string, rule Normalization, ctx NormalizeContext) (string, error) {
	t.Helper()
	out, err := Normalize([]byte(payload), rule.Stream, []Normalization{rule}, ctx)
	return string(out), err
}

// The workspace path is the one value every scenario legitimately cannot pin.
func TestWorkspacePathIsReplacedExactly(t *testing.T) {
	payload := "index\t/tmp/ws-42/index.db\nrepo\t/tmp/ws-42\n"
	got, err := normalize(t, payload,
		Normalization{Stream: StreamStdout, Kind: NormalizeWorkspacePath, Replacement: "<workspace>"},
		NormalizeContext{WorkspaceRoot: "/tmp/ws-42"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "index\t<workspace>/index.db\nrepo\t<workspace>\n" {
		t.Errorf("normalized = %q", got)
	}
}

// A rule that matches nothing is stale, or the output stopped naming its
// workspace. Either way it must not pass silently.
func TestWorkspacePathRuleThatMatchesNothingFails(t *testing.T) {
	_, err := normalize(t, "no paths here\n",
		Normalization{Stream: StreamStdout, Kind: NormalizeWorkspacePath, Replacement: "<workspace>"},
		NormalizeContext{WorkspaceRoot: "/tmp/ws-42"})
	if err == nil {
		t.Fatal("a workspace rule that matches nothing must fail")
	}
}

func TestJSONPointerReplacesOnlyTheDeclaredField(t *testing.T) {
	payload := `{"schema":"manifest.bd.command.v1","data":{"evidence":{"generation_id":"gen-77","authoritative":true}}}` + "\n"
	got, err := normalize(t, payload,
		Normalization{Stream: StreamStdout, Kind: NormalizeJSONPointer,
			Selector: "/data/evidence/generation_id", Replacement: "<generation>"},
		NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"generation_id":"<generation>"`) {
		t.Errorf("normalized = %q", got)
	}
	// Everything else survives, including the values around the replacement.
	if !strings.Contains(got, `"authoritative":true`) {
		t.Errorf("normalization must not disturb neighbouring fields: %q", got)
	}
	if !strings.HasSuffix(got, "\n") {
		t.Errorf("the stream's trailing newline must survive: %q", got)
	}
}

// A pointer that addresses nothing means the field was renamed or removed,
// which is exactly the regression a golden exists to catch.
func TestJSONPointerToAMissingFieldFails(t *testing.T) {
	_, err := normalize(t, `{"data":{}}`,
		Normalization{Stream: StreamStdout, Kind: NormalizeJSONPointer,
			Selector: "/data/evidence/generation_id", Replacement: "<generation>"},
		NormalizeContext{})
	if err == nil {
		t.Fatal("a pointer to a missing field must fail")
	}
}

// The typed kinds check the value they erase, so a field that changed shape is
// not quietly replaced by a fixed token.
func TestTypedFieldKindsValidateTheValueTheyErase(t *testing.T) {
	cases := []struct {
		name    string
		kind    NormalizationKind
		payload string
		wantErr bool
	}{
		{"timestamp accepted", NormalizeRFC3339Field, `{"observed_at":"2026-01-01T00:00:00Z"}`, false},
		{"non timestamp rejected", NormalizeRFC3339Field, `{"observed_at":"yesterday"}`, true},
		{"number rejected", NormalizeRFC3339Field, `{"observed_at":17}`, true},
		{"event id accepted", NormalizeEventIDField, `{"observed_at":"a3f8c19d55"}`, false},
		{"uppercase id rejected", NormalizeEventIDField, `{"observed_at":"A3F8C19D55"}`, true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalize(t, test.payload,
				Normalization{Stream: StreamStdout, Kind: test.kind,
					Selector: "/observed_at", Replacement: "<fixed>"},
				NormalizeContext{})
			if test.wantErr {
				if err == nil {
					t.Fatalf("expected a failure, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, `"observed_at":"<fixed>"`) {
				t.Errorf("normalized = %q", got)
			}
		})
	}
}

// Records legitimately differ by type, so a record without the field is
// skipped; a field no record carries is still a stale rule.
func TestJSONLPointerAppliesPerRecordAndRequiresAtLeastOneMatch(t *testing.T) {
	payload := `{"_type":"issue","id":"a","updated_at":"2026-01-01T00:00:00Z"}` + "\n" +
		`{"_type":"manifest.label","issue_id":"a","label":"blue"}` + "\n"
	got, err := normalize(t, payload,
		Normalization{Stream: StreamStdout, Kind: NormalizeJSONLPointer,
			Selector: "/updated_at", Replacement: "<time>"},
		NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("record count = %d, want 2", len(lines))
	}
	if !strings.Contains(lines[0], `"updated_at":"<time>"`) {
		t.Errorf("first record = %q", lines[0])
	}
	if !strings.Contains(lines[1], `"label":"blue"`) {
		t.Errorf("a record without the field must survive unchanged: %q", lines[1])
	}

	if _, err := normalize(t, payload,
		Normalization{Stream: StreamStdout, Kind: NormalizeJSONLPointer,
			Selector: "/never_present", Replacement: "<time>"},
		NormalizeContext{}); err == nil {
		t.Fatal("a rule no record matches must fail")
	}
}

// Record order carries meaning in an ordinary golden, so normalization must
// not reorder a JSONL stream.
func TestJSONLNormalizationPreservesRecordOrder(t *testing.T) {
	payload := `{"_type":"issue","id":"zulu","updated_at":"2026-01-01T00:00:00Z"}` + "\n" +
		`{"_type":"issue","id":"alpha","updated_at":"2026-01-02T00:00:00Z"}` + "\n"
	got, err := normalize(t, payload,
		Normalization{Stream: StreamStdout, Kind: NormalizeJSONLPointer,
			Selector: "/updated_at", Replacement: "<time>"},
		NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if !strings.Contains(lines[0], `"zulu"`) || !strings.Contains(lines[1], `"alpha"`) {
		t.Errorf("normalization reordered the stream: %q", got)
	}
}

// A rule declared for one stream must not touch the other.
func TestNormalizationAppliesOnlyToItsDeclaredStream(t *testing.T) {
	rules := []Normalization{
		{Stream: StreamStderr, Kind: NormalizeWorkspacePath, Replacement: "<workspace>"},
	}
	got, err := Normalize([]byte("/tmp/ws-42/index.db"), StreamStdout, rules, NormalizeContext{WorkspaceRoot: "/tmp/ws-42"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "/tmp/ws-42/index.db" {
		t.Errorf("stdout = %q, want it untouched by a stderr rule", got)
	}
}

func TestPointerEscapesAreDecoded(t *testing.T) {
	got, err := normalize(t, `{"a/b":{"c~d":"volatile"}}`,
		Normalization{Stream: StreamStdout, Kind: NormalizeJSONPointer,
			Selector: "/a~1b/c~0d", Replacement: "<fixed>"},
		NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"c~d":"<fixed>"`) {
		t.Errorf("normalized = %q", got)
	}
}

// An unrecognized kind cannot be executed even if a manifest smuggled it past
// decoding, because the switch is closed.
func TestUnknownNormalizationKindIsRefused(t *testing.T) {
	_, err := Normalize([]byte(`{"a":1}`), StreamStdout,
		[]Normalization{{Stream: StreamStdout, Kind: "regexp", Selector: "/a", Replacement: "x"}},
		NormalizeContext{})
	if err == nil {
		t.Fatal("an unrecognized normalization kind must be refused")
	}
}

// Canonical re-encoding must not corrupt numbers that JSON decoding would
// otherwise turn into floats.
func TestCanonicalReencodingPreservesNumericLiterals(t *testing.T) {
	got, err := normalize(t, `{"count":12345678901234567890,"ratio":1.50,"id":"x"}`,
		Normalization{Stream: StreamStdout, Kind: NormalizeJSONPointer,
			Selector: "/id", Replacement: "<fixed>"},
		NormalizeContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"count":12345678901234567890`) || !strings.Contains(got, `"ratio":1.50`) {
		t.Errorf("numbers were rewritten: %q", got)
	}
}
