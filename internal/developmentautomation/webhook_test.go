package developmentautomation

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const webhookTestSecret = "webhook-owner-secret"

func webhookReceiverForTest(t *testing.T, provider string, maxBody int64, logger func(string)) *WebhookReceiver {
	t.Helper()
	path := filepath.Join(t.TempDir(), provider+"-secret")
	if err := os.WriteFile(path, []byte(webhookTestSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	receiver, err := NewWebhookReceiver(context.Background(), WebhookConfig{MinInterval: "1h", MaxBodyBytes: maxBody, Bindings: []WebhookBinding{{Provider: provider, RepositoryBinding: "primary", SecretFile: path}}}, []SourceBinding{{Name: provider + "-source", Source: provider, Reference: "primary"}}, logger)
	if err != nil {
		t.Fatal(err)
	}
	return receiver
}

func webhookRequest(provider string, body []byte, secret string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/webhooks/"+provider+"/primary", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	switch provider {
	case "gitea":
		request.Header.Set("X-Gitea-Event", "pull_request")
		request.Header.Set("X-Gitea-Signature", webhookHMAC(body, secret, false))
	case "github":
		request.Header.Set("X-GitHub-Event", "pull_request")
		request.Header.Set("X-Hub-Signature-256", webhookHMAC(body, secret, true))
	case "gitlab":
		request.Header.Set("X-Gitlab-Event", "Merge Request Hook")
		request.Header.Set("X-Gitlab-Token", secret)
	}
	return request
}

func webhookHMAC(body []byte, secret string, prefix bool) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	value := hex.EncodeToString(mac.Sum(nil))
	if prefix {
		return "sha256=" + value
	}
	return value
}

func TestWebhookSupportedEventMatrices(t *testing.T) {
	tests := []struct {
		provider string
		header   string
		events   []string
	}{
		{"gitea", "X-Gitea-Event", []string{"push", "pull_request", "status"}},
		{"github", "X-GitHub-Event", []string{"push", "pull_request", "status", "check_run"}},
		{"gitlab", "X-Gitlab-Event", []string{"Push Hook", "Merge Request Hook", "Pipeline Hook", "Job Hook"}},
	}
	for _, test := range tests {
		for _, event := range test.events {
			header := http.Header{}
			header.Set(test.header, event)
			if !supportedWebhookEvent(test.provider, header) {
				t.Fatalf("%s event %q rejected", test.provider, event)
			}
		}
		header := http.Header{}
		header.Set(test.header, "unsupported")
		if supportedWebhookEvent(test.provider, header) {
			t.Fatalf("%s unsupported event accepted", test.provider)
		}
	}
}

func TestWebhookSignatureMatricesAndReplay(t *testing.T) {
	for _, provider := range []string{"gitea", "github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			body := []byte(`{"ignored":"payload"}`)
			t.Run("valid and replay coalesced", func(t *testing.T) {
				receiver := webhookReceiverForTest(t, provider, 128, nil)
				for range 2 {
					response := httptest.NewRecorder()
					receiver.ServeHTTP(response, webhookRequest(provider, body, webhookTestSecret))
					if response.Code != http.StatusAccepted {
						t.Fatalf("status=%d", response.Code)
					}
				}
				select {
				case trigger := <-receiver.Wake():
					if trigger.Provider != provider || trigger.RepositoryBinding != "primary" || trigger.SourceName != provider+"-source" {
						t.Fatalf("trigger=%#v", trigger)
					}
				default:
					t.Fatal("valid delivery did not wake source")
				}
				select {
				case trigger := <-receiver.Wake():
					t.Fatalf("replay was not coalesced: %#v", trigger)
				default:
				}
			})
			for _, test := range []struct {
				name   string
				mutate func(*http.Request)
			}{{"missing", func(r *http.Request) { clearWebhookCredential(provider, r.Header) }}, {"invalid", func(r *http.Request) { setWebhookCredential(provider, r.Header, "invalid") }}, {"wrong secret", func(r *http.Request) {
				setWebhookCredential(provider, r.Header, credentialFor(provider, body, "wrong-secret"))
			}}} {
				t.Run(test.name, func(t *testing.T) {
					receiver := webhookReceiverForTest(t, provider, 128, nil)
					request := webhookRequest(provider, body, webhookTestSecret)
					test.mutate(request)
					response := httptest.NewRecorder()
					receiver.ServeHTTP(response, request)
					if response.Code != http.StatusUnauthorized {
						t.Fatalf("status=%d", response.Code)
					}
					assertNoWebhookWake(t, receiver)
				})
			}
			t.Run("oversize", func(t *testing.T) {
				receiver := webhookReceiverForTest(t, provider, 8, nil)
				response := httptest.NewRecorder()
				receiver.ServeHTTP(response, webhookRequest(provider, []byte(`{"more":true}`), webhookTestSecret))
				if response.Code != http.StatusRequestEntityTooLarge {
					t.Fatalf("status=%d", response.Code)
				}
				assertNoWebhookWake(t, receiver)
			})
		})
	}
}

func credentialFor(provider string, body []byte, secret string) string {
	if provider == "gitlab" {
		return secret
	}
	return webhookHMAC(body, secret, provider == "github")
}
func clearWebhookCredential(provider string, header http.Header) {
	setWebhookCredential(provider, header, "")
}
func setWebhookCredential(provider string, header http.Header, value string) {
	switch provider {
	case "gitea":
		header.Set("X-Gitea-Signature", value)
	case "github":
		header.Set("X-Hub-Signature-256", value)
	case "gitlab":
		header.Set("X-Gitlab-Token", value)
	}
}
func assertNoWebhookWake(t *testing.T, receiver *WebhookReceiver) {
	t.Helper()
	select {
	case trigger := <-receiver.Wake():
		t.Fatalf("unexpected wake: %#v", trigger)
	default:
	}
}

func TestWebhookVerificationConstantTimeComparisonSemantics(t *testing.T) {
	body := []byte("body")
	for _, provider := range []string{"gitea", "github", "gitlab"} {
		header := webhookRequest(provider, body, webhookTestSecret).Header
		if !verifyWebhook(provider, webhookTestSecret, header, body) {
			t.Fatalf("%s valid credential rejected", provider)
		}
		if verifyWebhook(provider, "different-length-secret", header, body) {
			t.Fatalf("%s wrong credential accepted", provider)
		}
	}
}

func TestWebhookTriggerQueueRateLimitsPerBinding(t *testing.T) {
	queue, err := NewWebhookTriggerQueue(context.Background(), 50*time.Millisecond, 1)
	if err != nil {
		t.Fatal(err)
	}
	trigger := WebhookTrigger{Provider: "github", RepositoryBinding: "primary", SourceName: "source"}
	queue.Enqueue(trigger)
	<-queue.Wake()
	queue.Complete(trigger)
	queue.Enqueue(trigger)
	select {
	case <-queue.Wake():
		t.Fatal("rate-limited trigger dispatched immediately")
	default:
	}
	select {
	case got := <-queue.Wake():
		if got != trigger {
			t.Fatalf("trigger=%#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("pending rate-limited trigger was not dispatched")
	}
}

func TestWebhookBurstCoalescingAndUnconfiguredDrop(t *testing.T) {
	receiver := webhookReceiverForTest(t, "github", 128, nil)
	for range 100 {
		response := httptest.NewRecorder()
		receiver.ServeHTTP(response, webhookRequest("github", []byte(`{}`), webhookTestSecret))
	}
	select {
	case <-receiver.Wake():
	default:
		t.Fatal("burst did not produce a wake")
	}
	assertNoWebhookWake(t, receiver)
	response := httptest.NewRecorder()
	request := webhookRequest("github", []byte(`{}`), webhookTestSecret)
	request.URL.Path = "/webhooks/github/unconfigured"
	receiver.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unconfigured status=%d", response.Code)
	}
	assertNoWebhookWake(t, receiver)
}

func TestWebhookHTTPBoundaryAndRedactedBoundedLogging(t *testing.T) {
	var logs []string
	receiver := webhookReceiverForTest(t, "github", 128, func(message string) { logs = append(logs, message) })
	request := httptest.NewRequest(http.MethodGet, "/webhooks/github/primary", nil)
	response := httptest.NewRecorder()
	receiver.ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status=%d", response.Code)
	}
	for range 3 {
		request = webhookRequest("github", []byte(`{"secret":"`+webhookTestSecret+`"}`), "wrong")
		response = httptest.NewRecorder()
		receiver.ServeHTTP(response, request)
	}
	if len(logs) != 1 || strings.Contains(strings.Join(logs, ""), webhookTestSecret) {
		t.Fatalf("logs=%q", logs)
	}
	request = webhookRequest("github", []byte(`{"broken":`), webhookTestSecret)
	response = httptest.NewRecorder()
	receiver.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("malformed status=%d", response.Code)
	}
	assertNoWebhookWake(t, receiver)
	request = webhookRequest("github", []byte(`{}`), webhookTestSecret)
	request.Header.Set("Content-Type", "text/plain")
	response = httptest.NewRecorder()
	receiver.ServeHTTP(response, request)
	if response.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("content type status=%d", response.Code)
	}
}

func TestWebhookListenExposurePolicy(t *testing.T) {
	for _, address := range []string{"127.0.0.1:8081", "[::1]:8081", "localhost:8081"} {
		if err := ValidateWebhookListen(address, false); err != nil {
			t.Fatalf("loopback %s rejected: %v", address, err)
		}
	}
	for _, address := range []string{"0.0.0.0:8081", ":8081", "192.168.1.2:8081", "webhook.example:8081"} {
		if err := ValidateWebhookListen(address, false); err == nil {
			t.Fatalf("external %s accepted without acknowledgement", address)
		}
		if err := ValidateWebhookListen(address, true); err != nil {
			t.Fatalf("explicit external %s rejected: %v", address, err)
		}
	}
}

func TestWebhookSecretFileMustBeOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewWebhookReceiver(context.Background(), WebhookConfig{Bindings: []WebhookBinding{{Provider: "github", RepositoryBinding: "primary", SecretFile: path}}}, []SourceBinding{{Name: "source", Source: "github", Reference: "primary"}}, nil)
	if err == nil || strings.Contains(err.Error(), "secret\n") {
		t.Fatalf("owner-only error=%v", err)
	}
}

type webhookObservationPlanner struct{ seen chan struct{} }

func (*webhookObservationPlanner) PlannerID() string    { return "webhook-test" }
func (*webhookObservationPlanner) RuleRevision() string { return "v1" }
func (*webhookObservationPlanner) ObservationDigest(observation Observation) (string, bool, error) {
	return observation.Reference.Revision, true, nil
}
func (p *webhookObservationPlanner) PlanDecisions(context.Context, Observation) ([]ActionDecision, error) {
	select {
	case p.seen <- struct{}{}:
	default:
	}
	return nil, nil
}

type webhookPollingSource struct {
	mu          sync.Mutex
	polls       int
	cursors     []ObservationCursor
	observation Observation
	called      chan int
}

func (s *webhookPollingSource) Poll(_ context.Context, cursor ObservationCursor) (ObservationBatch, error) {
	s.mu.Lock()
	s.polls++
	s.cursors = append(s.cursors, cursor)
	count := s.polls
	s.mu.Unlock()
	if s.called != nil {
		s.called <- count
	}
	if count == 1 {
		return ObservationBatch{Cursor: "first"}, nil
	}
	return ObservationBatch{Cursor: "second", Observations: []Observation{s.observation}}, nil
}

func TestWatcherRunSourceIsTargeted(t *testing.T) {
	store, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	first := &webhookPollingSource{}
	second := &webhookPollingSource{}
	watcher := &Watcher{Sources: []BoundObservationSource{{Name: "first", Source: first}, {Name: "second", Source: second}}, Store: store}
	if err := watcher.RunSource(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	first.mu.Lock()
	firstCalls := first.polls
	first.mu.Unlock()
	second.mu.Lock()
	secondCalls := second.polls
	second.mu.Unlock()
	if firstCalls != 0 || secondCalls != 1 {
		t.Fatalf("first calls=%d second calls=%d", firstCalls, secondCalls)
	}
	cursor, err := store.SourceCursor(context.Background(), "second")
	if err != nil || cursor != "first" {
		t.Fatalf("stored cursor=%q err=%v", cursor, err)
	}
}

func TestWebhookAcceleratesOrdinaryStoredCursorPoll(t *testing.T) {
	at := time.Unix(10, 0).UTC()
	observation := landingObservation(t, "github-source", "primary", strings.Repeat("a", 40), at, nil, nil)
	makeWatcher := func(t *testing.T, source *webhookPollingSource) *Watcher {
		store, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "automation.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return &Watcher{Sources: []BoundObservationSource{{Name: "github-source", Source: source}}, Store: store}
	}
	scheduledSource := &webhookPollingSource{observation: observation}
	scheduled := makeWatcher(t, scheduledSource)
	if err := scheduled.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := scheduled.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	want, err := scheduled.Store.AllObservations(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	acceleratedSource := &webhookPollingSource{observation: observation, called: make(chan int, 2)}
	accelerated := makeWatcher(t, acceleratedSource)
	planned := make(chan struct{}, 1)
	accelerated.Planners = []DigestDecisionPlanner{&webhookObservationPlanner{seen: planned}}
	receiver := webhookReceiverForTest(t, "github", 128, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- accelerated.RunWithWebhookWake(ctx, time.Hour, receiver) }()
	if call := <-acceleratedSource.called; call != 1 {
		t.Fatalf("initial poll=%d", call)
	}
	response := httptest.NewRecorder()
	receiver.ServeHTTP(response, webhookRequest("github", []byte(`{"ignored":true}`), webhookTestSecret))
	if response.Code != http.StatusAccepted {
		t.Fatalf("status=%d", response.Code)
	}
	if call := <-acceleratedSource.called; call != 2 {
		t.Fatalf("accelerated poll=%d", call)
	}
	<-planned
	acceleratedSource.mu.Lock()
	gotCursors := append([]ObservationCursor(nil), acceleratedSource.cursors...)
	acceleratedSource.mu.Unlock()
	if !reflect.DeepEqual(gotCursors, []ObservationCursor{"", "first"}) {
		t.Fatalf("poll cursors=%q", gotCursors)
	}
	cancel()
	<-done
	got, err := accelerated.Store.AllObservations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(want, got) {
		wantJSON, _ := json.Marshal(want)
		gotJSON, _ := json.Marshal(got)
		t.Fatalf("scheduled=%s accelerated=%s", wantJSON, gotJSON)
	}
}

func TestForgedWebhookDoesNotWakePollerOrLeak(t *testing.T) {
	var logs []string
	receiver := webhookReceiverForTest(t, "github", 128, func(message string) { logs = append(logs, message) })
	body := []byte(`{"token":"` + webhookTestSecret + `"}`)
	response := httptest.NewRecorder()
	receiver.ServeHTTP(response, webhookRequest("github", body, "wrong-secret"))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d", response.Code)
	}
	assertNoWebhookWake(t, receiver)
	if strings.Contains(strings.Join(logs, ""), webhookTestSecret) {
		t.Fatalf("logs=%q", logs)
	}
}
