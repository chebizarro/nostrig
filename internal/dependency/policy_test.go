package dependency

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const testRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest/repo"

const validPolicyDocument = `{
  "schema": "manifest.dependency-policy.v1",
  "repository": "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest/repo",
  "relations": [
    {"relation":"blocked-by","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["all-child","any-child","none"]},
    {"relation":"blocks","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["all-child","any-child","none"]},
    {"relation":"caused-by","acyclic":false,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]},
    {"relation":"discovered-from","acyclic":false,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]},
    {"relation":"parent-child","acyclic":true,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["all-child","any-child","none"]},
    {"relation":"related","acyclic":false,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]},
    {"relation":"supersedes","acyclic":true,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]},
    {"relation":"tracks","acyclic":false,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]},
    {"relation":"until","acyclic":false,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["ci","cross-project","forge","human","none","timer"]},
    {"relation":"validates","acyclic":false,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["ci","cross-project","forge","human","none"]}
  ],
  "ready_status_categories": ["backlog","started","triage","unstarted"],
  "canceled_target_satisfies": false,
  "require_review_gate": false,
  "require_quality_gate": false,
  "require_claim_resolver": false
}`

func mustPolicy(t testing.TB) Policy {
	t.Helper()
	policy, err := DecodePolicy([]byte(validPolicyDocument))
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestDecodePolicyStrictAndRevisionStable(t *testing.T) {
	first := mustPolicy(t)
	var object map[string]any
	if err := json.Unmarshal([]byte(validPolicyDocument), &object); err != nil {
		t.Fatal(err)
	}
	reordered, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	second, err := DecodePolicy(reordered)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision == "" || first.Revision != second.Revision {
		t.Fatalf("policy revisions differ: %q vs %q", first.Revision, second.Revision)
	}
	rule, ok := first.Rule(RelationBlocks)
	if !ok {
		t.Fatal("blocks rule missing")
	}
	rule.AllowedGateModes[0] = GateTimer
	again, _ := first.Rule(RelationBlocks)
	if again.AllowedGateModes[0] == GateTimer {
		t.Fatal("Rule returned aliased gate modes")
	}
}

func TestDecodePolicyRejectsInvalidDocuments(t *testing.T) {
	var base map[string]any
	if err := json.Unmarshal([]byte(validPolicyDocument), &base); err != nil {
		t.Fatal(err)
	}
	mutate := func(fn func(map[string]any)) []byte {
		var document map[string]any
		body, _ := json.Marshal(base)
		_ = json.Unmarshal(body, &document)
		fn(document)
		encoded, _ := json.Marshal(document)
		return encoded
	}
	tests := []struct {
		name string
		body []byte
	}{
		{name: "unknown field", body: mutate(func(document map[string]any) { document["future"] = true })},
		{name: "unknown relation", body: mutate(func(document map[string]any) {
			document["relations"].([]any)[0].(map[string]any)["relation"] = "mystery"
		})},
		{name: "unknown gate", body: mutate(func(document map[string]any) {
			document["relations"].([]any)[0].(map[string]any)["allowed_gate_modes"] = []any{"mystery"}
		})},
		{name: "duplicate rule", body: mutate(func(document map[string]any) {
			relations := document["relations"].([]any)
			document["relations"] = append(relations, relations[len(relations)-1])
		})},
		{name: "unsorted statuses", body: mutate(func(document map[string]any) { document["ready_status_categories"] = []any{"unstarted", "backlog"} })},
		{name: "missing rules", body: mutate(func(document map[string]any) { delete(document, "relations") })},
		{name: "missing boolean", body: mutate(func(document map[string]any) { delete(document, "require_review_gate") })},
		{name: "null boolean", body: mutate(func(document map[string]any) { document["require_review_gate"] = nil })},
		{name: "missing rule boolean", body: mutate(func(document map[string]any) { delete(document["relations"].([]any)[0].(map[string]any), "acyclic") })},
		{name: "invalid repository", body: mutate(func(document map[string]any) { document["repository"] = "repo" })},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DecodePolicy(test.body); err == nil {
				t.Fatal("DecodePolicy unexpectedly succeeded")
			}
		})
	}
}

func TestNormalizeTarget(t *testing.T) {
	externalCoordinate := "30910:" + strings.Repeat("b", 64) + ":gate:current"
	tests := []struct {
		input     string
		canonical string
		kind      TargetKind
		wantErr   bool
	}{
		{input: "task-1", canonical: "task-1", kind: TargetLocalTask},
		{input: "task:task-1", canonical: "task-1", kind: TargetLocalTask},
		{input: "external:forge:build", canonical: "external:forge:build", kind: TargetExternalCapability},
		{input: externalCoordinate, canonical: externalCoordinate, kind: TargetExternalCoordinate},
		{input: "external:forge", wantErr: true},
		{input: "external:forge:build:extra", wantErr: true},
		{input: "external:forge project:build", wantErr: true},
		{input: "task:", wantErr: true},
		{input: " task-1", wantErr: true},
		{input: "scheme:opaque:value", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			target, err := NormalizeTarget(test.input)
			if test.wantErr {
				if err == nil {
					t.Fatalf("NormalizeTarget(%q) unexpectedly succeeded", test.input)
				}
				return
			}
			if err != nil || target.Canonical != test.canonical || target.Kind != test.kind {
				t.Fatalf("NormalizeTarget(%q) = %#v, %v", test.input, target, err)
			}
		})
	}
}

func TestExamplePolicyDecodes(t *testing.T) {
	body, err := os.ReadFile("../../config/manifest-dependency-policy.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePolicy(body); err != nil {
		t.Fatal(err)
	}
}

func TestCompatibilityPolicyV1IsExplicitAndValid(t *testing.T) {
	policy := CompatibilityPolicyV1(testRepository)
	if err := ValidatePolicy(policy); err != nil {
		t.Fatal(err)
	}
	if _, ok := policy.Rule(RelationTracks); ok {
		t.Fatal("compatibility policy must not authorize expanded relations")
	}
}
