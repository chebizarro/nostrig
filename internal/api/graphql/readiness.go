package graphql

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Readiness schemas. They are named so an operator's tooling can tell a
// liveness answer from a readiness one without inspecting its shape.
const (
	LivenessSchema  = "manifest.api-live.v1"
	ReadinessSchema = "manifest.api-ready.v1"
)

// ReadinessReport is the operational answer to "may this instance take
// traffic".
//
// Readiness reflects evidence, never configuration. A service configured for
// signed grants whose team-policy projection is incomplete is not ready: it
// would answer every request with an unresolved authorization, and reporting
// itself ready would put it in a load balancer that has nothing else to send
// traffic to.
type ReadinessReport struct {
	Schema       string             `json:"schema"`
	OK           bool               `json:"ok"`
	Reasons      []string           `json:"reasons,omitempty"`
	Repositories []RepositoryHealth `json:"repositories,omitempty"`
}

// RepositoryHealth is one served repository's readiness. It carries counts and
// states only: never a grant payload, a delegated key, or a secret.
type RepositoryHealth struct {
	Repository       string `json:"repository"`
	ActiveGeneration string `json:"active_generation,omitempty"`
	Indexed          bool   `json:"indexed"`
	AuthorityReady   bool   `json:"authority_ready"`
	Reason           string `json:"reason,omitempty"`
}

// Readiness evaluates every served repository.
func (s *Service) Readiness(ctx context.Context) ReadinessReport {
	report := ReadinessReport{Schema: ReadinessSchema, OK: true, Repositories: []RepositoryHealth{}}
	if s == nil || s.Server == nil || s.Store == nil {
		report.OK = false
		report.Reasons = append(report.Reasons, "service_unassembled")
		return report
	}
	authority := map[string]taskfabric.RepositoryEvidenceReadiness{}
	posture := s.Handler.AuthorizationReadiness(ctx)
	for _, entry := range posture.Repositories {
		authority[entry.Repository] = entry
	}
	if !posture.Ready {
		report.OK = false
		report.Reasons = append(report.Reasons, "authorization_evidence_incomplete")
	}
	guard := ReadConsistencyGuard{Store: s.Store}
	for _, repository := range s.Config.Repositories {
		health := RepositoryHealth{Repository: repository}
		if snapshot, err := guard.Begin(ctx, repository); err == nil {
			health.Indexed, health.ActiveGeneration = true, snapshot.GenerationID
		} else {
			report.OK = false
			health.Reason = "no_active_generation"
			report.Reasons = append(report.Reasons, "repository_unindexed")
		}
		entry, known := authority[repository]
		health.AuthorityReady = known && entry.Configured && entry.Complete
		if known && entry.Reason != "" && health.Reason == "" {
			health.Reason = string(entry.Reason)
		}
		report.Repositories = append(report.Repositories, health)
	}
	sort.Strings(report.Reasons)
	report.Reasons = dedupeStrings(report.Reasons)
	return report
}

// OperationalHandler serves liveness and readiness only.
//
// It deliberately exposes nothing else. A diagnostics surface on the
// operational port would be an unauthenticated window into which repositories a
// deployment serves and how complete their evidence is.
func (s *Service) OperationalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(writer http.ResponseWriter, request *http.Request) {
		writeOperationalJSON(writer, http.StatusOK, ReadinessReport{Schema: LivenessSchema, OK: true})
	})
	mux.HandleFunc("GET /healthz", func(writer http.ResponseWriter, request *http.Request) {
		writeOperationalJSON(writer, http.StatusOK, ReadinessReport{Schema: LivenessSchema, OK: true})
	})
	mux.HandleFunc("GET /readyz", func(writer http.ResponseWriter, request *http.Request) {
		ctx, cancel := context.WithTimeout(request.Context(), 5*time.Second)
		defer cancel()
		report := s.Readiness(ctx)
		status := http.StatusOK
		if !report.OK {
			status = http.StatusServiceUnavailable
		}
		writeOperationalJSON(writer, status, report)
	})
	return mux
}

func writeOperationalJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func dedupeStrings(input []string) []string {
	out := make([]string, 0, len(input))
	seen := map[string]struct{}{}
	for _, value := range input {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
