package cliapp

import (
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/hygiene"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// AttachDependencyChecks wires the graph, validator, and readiness adapters a
// hygiene service needs, from one dependency policy path.
//
// A policy that cannot be read, decoded, or matched to the repository is not an
// error: it installs a failing graph source so the report contains an explicit
// diagnostic. Returning an error instead would let a misconfigured policy hide
// every other healthy check. An empty path leaves the adapters nil, which the
// hygiene service already reports as an explicit skip rather than a pass.
func AttachDependencyChecks(service *hygiene.Service, store indexstore.Store, repository, policyPath string) {
	if service == nil {
		return
	}
	policyPath = strings.TrimSpace(policyPath)
	if policyPath == "" {
		return
	}
	policy, err := LoadDependencyPolicy(policyPath, repository)
	if err != nil {
		service.GraphSource = FailedGraphSource{Err: err}
		service.DependencyValidator = &dependency.Validator{}
		return
	}
	provider := FixedPolicy{Policy: policy}
	source := dependency.NewIndexStoreSource(store, provider)
	service.GraphSource = source
	service.DependencyValidator = &dependency.Validator{Source: source, Policies: provider}
	// The readiness engine deliberately shares the same policy and source and is
	// only ever driven through EvaluateSnapshot, so it can never load a second
	// graph than the one the findings were proven against.
	service.ReadinessEngine = &dependency.Engine{Source: source, Policies: provider}
}

// HygieneRequest is the shared input for every read-only hygiene report.
type HygieneRequest struct {
	Repository       string
	DependencyPolicy string
	AllowIncomplete  bool
}

// NewHygieneService builds the service both binaries use for the store-backed
// reports (stale, lint, orphans, stats).
func (r *Runtime) NewHygieneService(store indexstore.Store, request HygieneRequest) hygiene.Service {
	service := hygiene.Service{Store: store}
	AttachDependencyChecks(&service, store, strings.TrimSpace(request.Repository), request.DependencyPolicy)
	return service
}

// NewHygieneServiceWithGit adds the git scanner required by orphan detection.
func (r *Runtime) NewHygieneServiceWithGit(store indexstore.Store, request HygieneRequest) hygiene.Service {
	service := r.NewHygieneService(store, request)
	service.GitScanner = hygiene.CommandGitScanner{}
	return service
}

// HygieneVerdict maps a report status onto the shared outcome vocabulary.
//
// The three outcomes stay distinct on purpose: incomplete evidence means the
// check could not be proven, an authoritative failure means it was proven and
// failed, and an execution error means the check itself broke. Collapsing them
// would make a broken probe look like a clean repository.
func HygieneVerdict(status hygiene.ReportStatus, allowIncomplete bool, failure error) error {
	incomplete := Incomplete("hygiene_evidence_incomplete",
		"rerun with --allow-incomplete for explicitly qualified output",
		fmt.Errorf("%w: hygiene evidence is not authoritative", indexstore.ErrHistoryIncomplete))
	switch status {
	case hygiene.ReportIncomplete:
		return incomplete
	case hygiene.ReportError:
		// An internal execution failure is not an authoritative verdict, so it
		// must not borrow the hygiene-failure outcome.
		return Outcome(ErrorInternal, "hygiene_execution_failed", "", failure)
	case hygiene.ReportFail:
		return Hygiene("hygiene_failed", failure)
	default:
		return nil
	}
}

// PreRenderHygieneGate reports whether unproven evidence must block rendering
// entirely. Without --allow-incomplete nothing is written to stdout at all.
func PreRenderHygieneGate(status hygiene.ReportStatus, allowIncomplete bool) error {
	if status == hygiene.ReportIncomplete && !allowIncomplete {
		return Incomplete("hygiene_evidence_incomplete",
			"rerun with --allow-incomplete for explicitly qualified output",
			fmt.Errorf("%w: hygiene evidence is not authoritative", indexstore.ErrHistoryIncomplete))
	}
	return nil
}
