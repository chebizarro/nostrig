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
	"strings"
	"sync"
	"testing"
	"time"

	da "github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/forgewriter"
	"github.com/chebizarro/nostrig/internal/gitea"
)

type loopFixture struct {
	mu                        sync.Mutex
	server                    *httptest.Server
	token                     string
	sha                       string
	updated                   time.Time
	comments                  []string
	statuses                  []map[string]any
	commentPosts, statusPosts int
}

func newLoopFixture(t *testing.T) *loopFixture {
	f := &loopFixture{token: "forge-secret", sha: strings.Repeat("7", 40), updated: time.Unix(10, 0).UTC()}
	f.server = httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(f.server.Close)
	return f
}
func (f *loopFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "token "+f.token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/pulls"):
		_ = json.NewEncoder(w).Encode([]map[string]any{{"number": int64(9), "title": "land", "body": "Fixes MANIFEST-9", "merged": true, "merge_commit_sha": f.sha, "updated_at": f.updated, "merged_at": time.Unix(10, 0).UTC(), "base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "feature"}}})
	case strings.HasSuffix(r.URL.Path, "/commits"):
		_ = json.NewEncoder(w).Encode([]map[string]any{{"sha": f.sha, "message": "land", "created": time.Unix(10, 0).UTC()}})
	case strings.Contains(r.URL.Path, "/issues/9/comments"):
		if r.Method == http.MethodGet {
			records := make([]map[string]any, 0, len(f.comments))
			for i, body := range f.comments {
				records = append(records, map[string]any{"id": i + 1, "body": body, "updated_at": "2026-01-01T00:00:00Z"})
			}
			_ = json.NewEncoder(w).Encode(records)
			return
		}
		var value struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&value)
		f.comments = append(f.comments, value.Body)
		f.commentPosts++
		_ = json.NewEncoder(w).Encode(map[string]any{"id": len(f.comments), "body": value.Body, "updated_at": "2026-01-01T00:00:00Z"})
	case strings.Contains(r.URL.Path, "/statuses/"):
		if r.Method == http.MethodGet {
			base := []map[string]any{{"id": 1, "state": "success", "context": "build", "description": "passed", "updated_at": time.Unix(11, 0).UTC()}}
			_ = json.NewEncoder(w).Encode(append(base, f.statuses...))
			return
		}
		var value map[string]string
		_ = json.NewDecoder(r.Body).Decode(&value)
		record := map[string]any{"id": len(f.statuses) + 10, "state": value["state"], "context": value["context"], "description": value["description"], "updated_at": "2026-01-01T00:00:00Z"}
		f.statuses = append(f.statuses, record)
		f.statusPosts++
		_ = json.NewEncoder(w).Encode(record)
	default:
		http.NotFound(w, r)
	}
}
func (f *loopFixture) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commentPosts, f.statusPosts
}
func (f *loopFixture) reviseThread() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = f.updated.Add(time.Second)
}

type loopPlanner struct{ calls int }

func (*loopPlanner) PlannerID() string    { return "loop-check" }
func (*loopPlanner) RuleRevision() string { return "v1" }
func (*loopPlanner) ObservationDigest(observation da.Observation) (string, bool, error) {
	return observation.Reference.Revision, true, nil
}
func (p *loopPlanner) PlanDecisions(context.Context, da.Observation) ([]da.ActionDecision, error) {
	p.calls++
	return nil, nil
}

func TestForgeWriteEchoDoesNotCreateUpdateLoop(t *testing.T) {
	ctx := context.Background()
	fixture := newLoopFixture(t)
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte(fixture.token), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := gitea.NewClient(fixture.server.URL, fixture.token, fixture.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	writer, err := forgewriter.New("gitea", fixture.server.URL, fixture.token, "owner", "repo", fixture.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	repo := "30617:" + acceptancePrincipal + ":repo"
	binding := da.RepositoryBinding{Name: "primary", ForgeOrigin: fixture.server.URL, ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: repo, CloneURLs: []string{fixture.server.URL + "/owner/repo.git"}, TokenFile: tokenFile, WriteEnabled: true, DefaultBranch: "main", PollingInterval: "1h"}
	source := &da.GiteaSource{Name: "gitea-source", Binding: binding, Client: client}
	storePath := filepath.Join(dir, "automation.sqlite")
	store, err := da.OpenSQLite(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	planner := &loopPlanner{}
	watcher := &da.Watcher{Sources: []da.BoundObservationSource{{Name: "gitea-source", Source: source}}, Store: store, Planners: []da.DigestDecisionPlanner{planner}, ForgeWriters: []da.BoundForgeWriter{{Provider: "gitea", RepositoryBinding: "primary", Writer: writer}}}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	observations, err := store.AllObservations(ctx)
	if err != nil || len(observations) != 1 {
		t.Fatalf("observations=%d err=%v", len(observations), err)
	}
	action := da.PlannedAction{ActionKey: "magic:" + strings.Repeat("8", 64), Source: observations[0].Reference, CLIOperation: "task-close", Method: "task/close", Repository: repo, Params: map[string]any{"task_id": "task-9"}, GrantReference: "grant"}
	resultID := strings.Repeat("9", 64)
	evidence := da.RepositoryEvidence{Complete: true, Repository: repo, Coordinator: acceptancePrincipal, GrantReference: "grant", GrantState: "ACTIVE", GrantPrincipal: acceptancePrincipal, GrantMethods: []string{"task/close"}, GrantRepositories: []string{repo}}
	runtime := da.Runtime{Config: da.AutomationConfig{ManifestRepository: repo, Relays: []string{"wss://relay.example"}, Coordinator: acceptancePrincipal, LocalIndexPath: "index.sqlite", OperationalDBPath: storePath, AutomationPrincipal: acceptancePrincipal, GrantReference: "grant", SourceBindings: []da.SourceBinding{{Name: "gitea-source", Source: "gitea", Reference: "primary"}}, RepositoryBindings: []da.RepositoryBinding{binding}, Rules: []da.RuleConfig{{Name: "magic", SourceBinding: "gitea-source", CLIOperation: "task-close", Method: "task/close"}}}, Store: store, Snapshots: &acceptanceSnapshot{evidence: evidence, matching: true}, Submitter: &acceptanceSubmitter{resultID: resultID}}
	record, err := runtime.Execute(ctx, action)
	if err != nil || record.State != da.ActionMaterialized {
		t.Fatalf("record=%#v err=%v", record, err)
	}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if comments, statuses := fixture.counts(); comments != 1 || statuses != 1 {
		t.Fatalf("posts comments=%d statuses=%d", comments, statuses)
	}
	if planner.calls != 1 {
		t.Fatalf("planner calls before echo=%d", planner.calls)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = da.OpenSQLite(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	restartPlanner := &loopPlanner{}
	restart := &da.Watcher{Sources: watcher.Sources, Store: store, Planners: []da.DigestDecisionPlanner{restartPlanner}, ForgeWriters: watcher.ForgeWriters}
	if err := restart.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if restartPlanner.calls != 0 {
		t.Fatalf("own echo replanned after restart: %d", restartPlanner.calls)
	}
	if comments, statuses := fixture.counts(); comments != 1 || statuses != 1 {
		t.Fatalf("restart duplicated writes %d/%d", comments, statuses)
	}
	fixture.reviseThread()
	if err := restart.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if restartPlanner.calls != 1 {
		t.Fatalf("unrelated thread revision calls=%d", restartPlanner.calls)
	}
	if comments, statuses := fixture.counts(); comments != 1 || statuses != 1 {
		t.Fatalf("thread revision duplicated writes %d/%d", comments, statuses)
	}
	webhookSecret := "webhook-secret"
	webhookFile := filepath.Join(dir, "webhook-secret")
	if err := os.WriteFile(webhookFile, []byte(webhookSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	receiver, err := da.NewWebhookReceiver(ctx, da.WebhookConfig{MinInterval: "1s", Bindings: []da.WebhookBinding{{Provider: "gitea", RepositoryBinding: "primary", SecretFile: webhookFile}}}, []da.SourceBinding{{Name: "gitea-source", Source: "gitea", Reference: "primary"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"echo":"ignored"}`)
	for range 2 {
		request := httptest.NewRequest(http.MethodPost, "/webhooks/gitea/primary", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Gitea-Event", "status")
		mac := hmac.New(sha256.New, []byte(webhookSecret))
		_, _ = mac.Write(body)
		request.Header.Set("X-Gitea-Signature", hex.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		receiver.ServeHTTP(response, request)
		if response.Code != http.StatusAccepted {
			t.Fatalf("webhook status=%d", response.Code)
		}
	}
	trigger := <-receiver.Wake()
	if err := restart.RunSource(ctx, trigger.SourceName); err != nil {
		t.Fatal(err)
	}
	receiver.Complete(trigger)
	select {
	case extra := <-receiver.Wake():
		t.Fatalf("duplicate webhook wake=%#v", extra)
	default:
	}
	if restartPlanner.calls != 1 {
		t.Fatalf("duplicate echo replanned=%d", restartPlanner.calls)
	}
	if comments, statuses := fixture.counts(); comments != 1 || statuses != 1 {
		t.Fatalf("webhook duplicated writes %d/%d", comments, statuses)
	}
	writes, err := store.ForgeWrites(ctx)
	if err != nil || len(writes) != 2 {
		t.Fatalf("journal writes=%d err=%v", len(writes), err)
	}
	for _, write := range writes {
		if write.State != da.ForgeWriteApplied || write.MaterializedEventID != resultID {
			t.Fatalf("write=%#v", write)
		}
	}
}
