package cliapp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// Unproven evidence must be an incomplete outcome unless the caller explicitly
// asked for qualified output. Silently rendering it would let an agent treat a
// partial index as the whole repository.
func TestQualifyEvidence(t *testing.T) {
	unproven := indexer.TaskReadEvidence{
		Authoritative: false, CoverageState: indexstore.CompletenessStale,
		Completeness: indexstore.CompletenessStale,
	}
	if err := QualifyEvidence(unproven, false); Classify(err) != ErrorIncomplete {
		t.Fatalf("Classify = %q, want incomplete", Classify(err))
	}
	if err := QualifyEvidence(unproven, true); err != nil {
		t.Fatalf("--allow-incomplete must permit qualified output, got %v", err)
	}
	if err := QualifyEvidence(indexer.TaskReadEvidence{Authoritative: true}, false); err != nil {
		t.Fatalf("authoritative evidence must pass, got %v", err)
	}
}

func TestQualifyGraph(t *testing.T) {
	incomplete := dependency.GraphSnapshot{Completeness: indexstore.CompletenessStale}
	if err := QualifyGraph(incomplete, false); Classify(err) != ErrorIncomplete {
		t.Fatalf("Classify = %q, want incomplete", Classify(err))
	}
	if err := QualifyGraph(incomplete, true); err != nil {
		t.Fatalf("--allow-incomplete must permit a qualified graph, got %v", err)
	}
	complete := dependency.GraphSnapshot{Completeness: indexstore.CompletenessComplete}
	if err := QualifyGraph(complete, false); err != nil {
		t.Fatalf("a complete graph must pass, got %v", err)
	}
}

func TestLoadDependencyPolicyFailures(t *testing.T) {
	repository := "30617:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + ":policy-tests"
	dir := t.TempDir()

	if _, err := LoadDependencyPolicy("", repository); Classify(err) != ErrorIncomplete {
		t.Errorf("absent policy: Classify = %q, want incomplete", Classify(err))
	}
	if _, err := LoadDependencyPolicy(filepath.Join(dir, "missing.json"), repository); Classify(err) != ErrorIncomplete {
		t.Errorf("unreadable policy: Classify = %q, want incomplete", Classify(err))
	}

	malformed := filepath.Join(dir, "malformed.json")
	if err := os.WriteFile(malformed, []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDependencyPolicy(malformed, repository); Classify(err) != ErrorIncomplete {
		t.Errorf("malformed policy: Classify = %q, want incomplete", Classify(err))
	}

	// A policy for another repository must never be applied to this one.
	other := filepath.Join(dir, "other.json")
	body := `{"schema":"manifest.dependency-policy.v1","repository":"30617:` +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" +
		`:other","relations":[{"relation":"blocks","acyclic":true,"affects_readiness":true,` +
		`"missing_target_behavior":"blocking","allowed_gate_modes":["none"]}],` +
		`"ready_status_categories":["backlog"],"canceled_target_satisfies":false,` +
		`"require_review_gate":false,"require_quality_gate":false,"require_claim_resolver":false}`
	if err := os.WriteFile(other, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadDependencyPolicy(other, repository)
	if Classify(err) != ErrorIncomplete {
		t.Errorf("mismatched repository: Classify = %q, want incomplete", Classify(err))
	}
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected an explicit repository mismatch, got %v", err)
	}
}

// A policy that cannot be loaded must install a failing graph source rather
// than leaving the adapters nil, so the failure surfaces as an explicit
// diagnostic instead of an unconfigured probe that looks healthy.
func TestAttachDependencyChecksReportsPolicyFailureAsADiagnostic(t *testing.T) {
	service := hygiene.Service{}
	AttachDependencyChecks(&service, nil, "repo", filepath.Join(t.TempDir(), "missing.json"))
	if service.GraphSource == nil {
		t.Fatal("a policy failure must install a failing graph source")
	}
	if _, err := service.GraphSource.Load(t.Context(), "repo"); err == nil {
		t.Fatal("the failing graph source must report the policy error")
	}
	if service.DependencyValidator == nil {
		t.Error("a validator must still be attached so graph checks report a finding")
	}
}

// An empty policy path leaves the adapters nil, which the hygiene service
// already reports as an explicit skip.
func TestAttachDependencyChecksSkipsWithoutAPolicy(t *testing.T) {
	service := hygiene.Service{}
	AttachDependencyChecks(&service, nil, "repo", "  ")
	if service.GraphSource != nil || service.DependencyValidator != nil || service.ReadinessEngine != nil {
		t.Fatal("no policy must leave the dependency adapters unset")
	}
}

// The three hygiene outcomes stay distinct: a broken probe must never look like
// a clean repository, and unproven evidence must never borrow the failure exit.
func TestHygieneVerdictKeepsOutcomesDistinct(t *testing.T) {
	failure := errors.New("3 findings")
	cases := []struct {
		status hygiene.ReportStatus
		want   ErrorKind
	}{
		{hygiene.ReportPass, ""},
		{hygiene.ReportFail, ErrorHygiene},
		{hygiene.ReportIncomplete, ErrorIncomplete},
		{hygiene.ReportError, ErrorInternal},
	}
	for _, testCase := range cases {
		if got := Classify(HygieneVerdict(testCase.status, false, failure)); got != testCase.want {
			t.Errorf("status %q: Classify = %q, want %q", testCase.status, got, testCase.want)
		}
	}
}

func TestPreRenderHygieneGateBlocksOnlyUnprovenEvidence(t *testing.T) {
	if err := PreRenderHygieneGate(hygiene.ReportIncomplete, false); Classify(err) != ErrorIncomplete {
		t.Errorf("unproven evidence must block rendering, got %v", err)
	}
	if err := PreRenderHygieneGate(hygiene.ReportIncomplete, true); err != nil {
		t.Errorf("--allow-incomplete must permit rendering, got %v", err)
	}
	if err := PreRenderHygieneGate(hygiene.ReportFail, false); err != nil {
		t.Errorf("an authoritative failure must still render its report, got %v", err)
	}
}
