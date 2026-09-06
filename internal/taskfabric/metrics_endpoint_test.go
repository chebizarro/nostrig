package taskfabric

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/metrics"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The acceptance shape: a scrape of the loopback endpoint returns
// bounded-cardinality Prometheus text reflecting real activity.
func TestMetricsEndpointServesBoundedSeriesReflectingActivity(t *testing.T) {
	observer := newServiceObserver([]string{"wss://a.example"}, 1, 100)
	observer.operational.RecordRefresh("30617:owner:repo", "ok", 250*time.Millisecond)
	observer.operational.RecordRead("30617:owner:repo", "incomplete", 10*time.Millisecond)
	observer.operational.RecordBudgetCheck("30617:owner:repo", string(protocol.AbuseOpBackupCreate), "refused", 0)
	sink := observedAuditSink{next: discardAudit{}, observer: observer}
	if err := sink.Record(context.Background(), AuthzAuditRecord{
		RepoAddr: "30617:owner:repo", Decision: "deny", Reason: string(indexstore.ReasonAuthorizationDenied),
	}); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(observer.handler())
	defer server.Close()
	response, err := http.Get(server.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", response.StatusCode)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("content-type=%q, want Prometheus text exposition", contentType)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)

	for _, want := range []string{
		`nostrig_repository_refreshes_total{repository="30617:owner:repo",outcome="ok"} 1`,
		`nostrig_repository_reads_total{repository="30617:owner:repo",outcome="incomplete"} 1`,
		`nostrig_abuse_budget_checks_total{repository="30617:owner:repo",operation="backup-create",outcome="refused"} 1`,
		`nostrig_authorization_decisions_total{repository="30617:owner:repo",resolution="denied",reason="authorization_denied"} 1`,
		// The pre-existing fixed metrics must keep working: this endpoint is
		// already scraped, and breaking a shipped series is a broken dashboard.
		"nostrig_events_processed_total",
		"nostrig_denials_total 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("metrics output is missing %q:\n%s", want, text)
		}
	}
}

// A rogue reason arriving through the real audit path must not create a series.
func TestAuditReasonCannotExplodeSeriesThroughTheEndpoint(t *testing.T) {
	observer := newServiceObserver([]string{"wss://a.example"}, 1, 100)
	sink := observedAuditSink{next: discardAudit{}, observer: observer}
	for i := 0; i < 5_000; i++ {
		if err := sink.Record(context.Background(), AuthzAuditRecord{
			RepoAddr: "30617:owner:repo", Decision: "deny",
			Reason: strings.Repeat("x", 8) + string(rune('a'+i%26)) + string(rune('0'+i%10)) + "-" + strings.Repeat("y", i%7),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if series := observer.operational.Registry().Series(); series > 64 {
		t.Fatalf("series=%d after 5000 rogue reasons, want a bounded set", series)
	}
}

// The metric vocabularies must agree with the ones their owning packages
// define. They are duplicated as strings on purpose -- telemetry must not be
// imported by the authority path -- so a test is what keeps them honest.
func TestMetricVocabulariesAgreeWithTheirOwners(t *testing.T) {
	resolutions := map[string]bool{}
	for _, value := range metrics.AuthorizationResolutions() {
		resolutions[value] = true
	}
	for _, value := range []indexstore.AuthorizationResolution{
		indexstore.AuthorizationAllowed, indexstore.AuthorizationDenied, indexstore.AuthorizationUnresolved,
	} {
		if !resolutions[string(value)] {
			t.Errorf("indexstore resolution %q is not in the metric vocabulary", value)
		}
	}
	if len(resolutions) != 3 {
		t.Errorf("metric resolution vocabulary has %d members, want exactly the three indexstore defines", len(resolutions))
	}

	states := map[string]bool{}
	for _, value := range metrics.RelayStates() {
		states[value] = true
	}
	for _, value := range nip34.RelayStates() {
		if !states[string(value)] {
			t.Errorf("relay state %q is not in the metric vocabulary", value)
		}
	}
	if len(states) != len(nip34.RelayStates()) {
		t.Errorf("metric relay-state vocabulary has %d members, want %d", len(states), len(nip34.RelayStates()))
	}

	// The audit decision vocabulary must map onto the metric resolution axis.
	for decision, want := range map[string]string{"allow": "allowed", "deny": "denied", "": "unresolved"} {
		if got := auditResolution(decision); got != want {
			t.Errorf("auditResolution(%q) = %q, want %q", decision, got, want)
		}
		if !resolutions[auditResolution(decision)] {
			t.Errorf("auditResolution(%q) produced %q, which is outside the vocabulary", decision, auditResolution(decision))
		}
	}
}

// The observability endpoint stays on loopback unless an operator says
// otherwise, matching the webhook listener discipline.
func TestObservabilityListenerRefusesExternalBindWithoutAcknowledgement(t *testing.T) {
	cases := map[string]struct {
		address       string
		allowExternal bool
		wantRefusal   bool
	}{
		"loopback":              {"127.0.0.1:8080", false, false},
		"localhost":             {"localhost:8080", false, false},
		"ipv6 loopback":         {"[::1]:8080", false, false},
		"all interfaces":        {":8080", false, true},
		"all interfaces okayed": {":8080", true, false},
		"external":              {"10.0.0.5:8080", false, true},
		"external okayed":       {"10.0.0.5:8080", true, false},
		"disabled":              {"", false, false},
		"malformed":             {"not-an-address", false, true},
	}
	for name, testCase := range cases {
		err := ValidateObservabilityListen(testCase.address, testCase.allowExternal)
		if testCase.wantRefusal && err == nil {
			t.Errorf("%s: %q was accepted, want a refusal", name, testCase.address)
		}
		if !testCase.wantRefusal && err != nil {
			t.Errorf("%s: %q was refused: %v", name, testCase.address, err)
		}
	}
}
