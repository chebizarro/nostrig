package developmentautomation_test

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

	da "github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

type acceleratingSource struct {
	mu          sync.Mutex
	calls       int
	called      chan int
	observation integrationsdk.Observation
}

func (s *acceleratingSource) Poll(context.Context, integrationsdk.Cursor) (integrationsdk.ObservationBatch, error) {
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()
	if s.called != nil {
		s.called <- call
	}
	if call == 1 {
		return integrationsdk.ObservationBatch{Cursor: "first"}, nil
	}
	return integrationsdk.ObservationBatch{Cursor: "second", Observations: []integrationsdk.Observation{s.observation}}, nil
}

type revisionedObservationSignalPlanner struct{ seen chan struct{} }

func (*revisionedObservationSignalPlanner) RuleRevision() string { return "webhook-acceptance-v1" }
func (*revisionedObservationSignalPlanner) PlannerID() string     { return "webhook-acceptance" }
func (*revisionedObservationSignalPlanner) ObservationDigest(observation integrationsdk.Observation) (string, bool, error) {
	return observation.Reference.Revision, true, nil
}
func (p *revisionedObservationSignalPlanner) PlanDecisions(context.Context, integrationsdk.Observation) ([]da.ActionDecision, error) {
	select {
	case p.seen <- struct{}{}:
	default:
	}
	return nil, nil
}

func TestVerifiedWebhookAcceleratesOrdinaryPollWithoutPayloadAuthority(t *testing.T) {
	sha := strings.Repeat("a", 40)
	landing, err := json.Marshal(da.LandingObservation{RepositoryBinding: "primary", Repository: "30617:fixture:repo", Provider: "github", CommitSHA: sha, DefaultBranch: "main", DefaultBranchLanded: true})
	if err != nil {
		t.Fatal(err)
	}
	observation := integrationsdk.Observation{LogicalKey: da.LogicalCommitKey("primary", sha), Reference: integrationsdk.SourceReference{Binding: "primary", ExternalID: "commit:" + sha, Revision: "revision-1", Digest: "revision-1"}, ObservedAt: time.Unix(10, 0).UTC(), Payload: landing}
	newWatcher := func(t *testing.T, source *acceleratingSource) *da.Watcher {
		store, err := da.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "automation.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return &da.Watcher{Sources: []da.BoundObservationSource{{Name: "github-source", Source: source}}, Store: store}
	}
	scheduled := newWatcher(t, &acceleratingSource{observation: observation})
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

	secret := "acceptance-webhook-secret"
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs []string
	receiver, err := da.NewWebhookReceiver(context.Background(), da.WebhookConfig{MinInterval: "1s", Bindings: []da.WebhookBinding{{Provider: "github", RepositoryBinding: "primary", SecretFile: secretFile}}}, []da.SourceBinding{{Name: "github-source", Source: "github", Reference: "primary"}}, func(message string) { logs = append(logs, message) })
	if err != nil {
		t.Fatal(err)
	}
	source := &acceleratingSource{called: make(chan int, 2), observation: observation}
	accelerated := newWatcher(t, source)
	planned := make(chan struct{}, 1)
	accelerated.Planners = []da.DigestDecisionPlanner{&revisionedObservationSignalPlanner{seen: planned}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- accelerated.RunWithWebhookWake(ctx, time.Hour, receiver) }()
	if call := <-source.called; call != 1 {
		t.Fatalf("initial call=%d", call)
	}

	body := []byte(`{"forged_manifest_state":"ignored"}`)
	forged := githubWebhookRequest(body, "wrong-secret")
	response := httptest.NewRecorder()
	receiver.ServeHTTP(response, forged)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("forged status=%d", response.Code)
	}
	select {
	case call := <-source.called:
		t.Fatalf("forged delivery triggered poll %d", call)
	default:
	}

	response = httptest.NewRecorder()
	receiver.ServeHTTP(response, githubWebhookRequest(body, secret))
	if response.Code != http.StatusAccepted {
		t.Fatalf("valid status=%d", response.Code)
	}
	if call := <-source.called; call != 2 {
		t.Fatalf("accelerated call=%d", call)
	}
	<-planned
	cancel()
	<-done
	got, err := accelerated.Store.AllObservations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(want, got) {
		t.Fatalf("scheduled=%#v accelerated=%#v", want, got)
	}
	if strings.Contains(strings.Join(logs, ""), secret) {
		t.Fatalf("secret leaked in logs: %q", logs)
	}
}

func githubWebhookRequest(body []byte, secret string) *http.Request {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	request := httptest.NewRequest(http.MethodPost, "/webhooks/github/primary", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return request
}
