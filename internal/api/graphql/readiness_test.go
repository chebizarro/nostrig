package graphql

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func newTestService(t *testing.T, repositories []string) *Service {
	t.Helper()
	f := newFixture(t, false)
	return &Service{
		Config:  ServiceConfig{Repositories: repositories},
		Server:  f.server,
		Handler: f.handler,
		Store:   f.store,
	}
}

// Readiness reflects evidence, never configuration. A service configured for
// signed grants whose team-policy projection is incomplete would answer every
// request with an unresolved authorization, and reporting itself ready would
// put it in a load balancer that has nothing else to send traffic to.
func TestReadinessReflectsEvidenceRatherThanConfiguration(t *testing.T) {
	f := newFixture(t, false)
	service := &Service{
		Config: ServiceConfig{Repositories: []string{f.repository}},
		Server: f.server, Handler: f.handler, Store: f.store,
	}
	// The fixture handler runs in legacy mode with no signed resolver, so
	// authorization readiness is reported as ready for that mode while the
	// repository itself is indexed.
	report := service.Readiness(context.Background())
	if len(report.Repositories) != 1 {
		t.Fatalf("report covers %d repositories", len(report.Repositories))
	}
	entry := report.Repositories[0]
	if !entry.Indexed || entry.ActiveGeneration != f.generation {
		t.Fatalf("repository health = %+v", entry)
	}

	// A repository this service claims to serve but cannot read is not ready.
	unindexed := &Service{
		Config: ServiceConfig{Repositories: []string{"30617:" + fixtureOwner + ":absent"}},
		Server: f.server, Handler: f.handler, Store: f.store,
	}
	unready := unindexed.Readiness(context.Background())
	if unready.OK {
		t.Fatal("a service with an unreadable repository reported itself ready")
	}
	if len(unready.Reasons) == 0 {
		t.Fatal("an unready service gave no reason")
	}
}

// Incomplete signed-grant evidence is a readiness failure, not a degradation:
// the service does not revert to a weaker authority, it refuses.
func TestIncompleteAuthorizationEvidenceIsNotReady(t *testing.T) {
	f := newFixture(t, false)
	f.handler.AuthorizationMode = taskfabric.AuthorizationModeSignedGrants
	f.handler.SignedRepositories = []string{f.repository}
	service := &Service{
		Config: ServiceConfig{Repositories: []string{f.repository}},
		Server: f.server, Handler: f.handler, Store: f.store,
	}
	report := service.Readiness(context.Background())
	if report.OK {
		t.Fatal("a service with no signed-grant resolver reported itself ready")
	}
}

// The operational listener serves liveness and readiness only. A diagnostics
// surface here would be an unauthenticated window into which repositories a
// deployment serves and how complete their evidence is.
func TestOperationalHandlerServesOnlyHealthAndReadiness(t *testing.T) {
	service := newTestService(t, []string{"30617:" + fixtureOwner + ":absent"})
	handler := service.OperationalHandler()

	for _, path := range []string{"/livez", "/healthz"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, recorder.Code)
		}
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz for an unreadable repository returned %d, want 503", recorder.Code)
	}
	var report ReadinessReport
	if err := json.Unmarshal(recorder.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Schema != ReadinessSchema || report.OK {
		t.Fatalf("readiness report = %+v", report)
	}

	for _, path := range []string{"/graphql", "/metrics", "/diagnostics", "/status"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("the operational listener served %s with %d", path, recorder.Code)
		}
	}
}
