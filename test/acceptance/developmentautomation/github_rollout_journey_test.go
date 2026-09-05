package developmentautomation_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	da "github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/forgewriter"
	githubapi "github.com/chebizarro/nostrig/internal/github"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type githubJourneyFixture struct {
	mu                        sync.Mutex
	server                    *httptest.Server
	token                     string
	sha                       string
	comments                  []string
	statuses                  []map[string]any
	commentPosts, statusPosts int
}

func newGitHubJourneyFixture(t *testing.T) *githubJourneyFixture {
	t.Helper()
	fixture := &githubJourneyFixture{token: "github-journey-token", sha: strings.Repeat("7", 40)}
	fixture.server = httptest.NewServer(http.HandlerFunc(fixture.serveHTTP))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *githubJourneyFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", `"github-journey"`)
	switch {
	case strings.HasSuffix(r.URL.Path, "/pulls"):
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"number": 9, "title": "land", "body": "Fixes MANIFEST-9", "state": "closed",
			"base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "feature"},
			"merged_at": "1970-01-01T00:00:10Z", "updated_at": "1970-01-01T00:00:10Z",
			"merge_commit_sha": f.sha, "html_url": "https://github.example/owner/repo/pull/9",
		}})
	case strings.HasSuffix(r.URL.Path, "/commits"):
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"sha": f.sha, "commit": map[string]any{"message": "land", "author": map[string]any{"date": "1970-01-01T00:00:10Z"}, "committer": map[string]any{"date": "1970-01-01T00:00:10Z"}},
		}})
	case strings.HasSuffix(r.URL.Path, "/check-runs"):
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]any{{
			"id": 1, "name": "test", "head_sha": f.sha, "status": "completed", "conclusion": "success",
			"started_at": "1970-01-01T00:00:10Z", "completed_at": "1970-01-01T00:00:11Z",
		}}})
	case strings.Contains(r.URL.Path, "/issues/9/comments"):
		if r.Method == http.MethodGet {
			records := make([]map[string]any, 0, len(f.comments))
			for index, body := range f.comments {
				records = append(records, map[string]any{"id": index + 1, "body": body, "updated_at": "2026-01-01T00:00:00Z"})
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
	case strings.HasSuffix(r.URL.Path, "/statuses") || strings.Contains(r.URL.Path, "/statuses/"):
		if r.Method == http.MethodGet {
			base := []map[string]any{{"id": 2, "state": "success", "context": "build", "description": "passed", "created_at": "1970-01-01T00:00:11Z", "updated_at": "1970-01-01T00:00:11Z"}}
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

func (f *githubJourneyFixture) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commentPosts, f.statusPosts
}

func TestGitHubWebhookMergeLifecycleAndEchoSuppressionJourney(t *testing.T) {
	ctx := context.Background()
	fixture := newGitHubJourneyFixture(t)
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "github-token")
	webhookFile := filepath.Join(dir, "github-webhook")
	if err := os.WriteFile(tokenFile, []byte(fixture.token), 0o600); err != nil {
		t.Fatal(err)
	}
	webhookSecret := "github-webhook-secret"
	if err := os.WriteFile(webhookFile, []byte(webhookSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := githubapi.NewClient(fixture.server.URL, fixture.token, fixture.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	writer, err := forgewriter.New("github", fixture.server.URL, fixture.token, "owner", "repo", fixture.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	repository := "30617:" + acceptancePrincipal + ":repo"
	binding := da.RepositoryBinding{Name: "primary", ForgeOrigin: fixture.server.URL, ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: repository, CloneURLs: []string{fixture.server.URL + "/owner/repo.git"}, TokenFile: tokenFile, WriteEnabled: true, DefaultBranch: "main", PollingInterval: "1h"}
	source := &da.GitHubSource{Name: "github-source", Binding: binding, Client: client}
	storePath := filepath.Join(dir, "automation.sqlite")
	store, err := da.OpenSQLite(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	planner := &loopPlanner{}
	watcher := &da.Watcher{Sources: []da.BoundObservationSource{{Name: "github-source", Source: source}}, Store: store, Planners: []da.DigestDecisionPlanner{planner}, ForgeWriters: []da.BoundForgeWriter{{Provider: "github", RepositoryBinding: "primary", Writer: writer}}}
	receiver, err := da.NewWebhookReceiver(ctx, da.WebhookConfig{MinInterval: "1s", Bindings: []da.WebhookBinding{{Provider: "github", RepositoryBinding: "primary", SecretFile: webhookFile}}}, []da.SourceBinding{{Name: "github-source", Source: "github", Reference: "primary"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"payload_is_not_authority":true}`)
	response := httptest.NewRecorder()
	receiver.ServeHTTP(response, githubWebhookRequest(body, webhookSecret))
	if response.Code != http.StatusAccepted {
		t.Fatalf("webhook status=%d", response.Code)
	}
	trigger := <-receiver.Wake()
	if err := watcher.RunSource(ctx, trigger.SourceName); err != nil {
		t.Fatal(err)
	}
	receiver.Complete(trigger)
	observations, err := store.AllObservations(ctx)
	if err != nil || len(observations) != 1 || planner.calls != 1 {
		t.Fatalf("observations=%d planner_calls=%d err=%v", len(observations), planner.calls, err)
	}
	observation := observations[0]
	workflowID := "30910:" + strings.Repeat("2", 64) + ":workflow"
	workflowEvent, checkpoint := strings.Repeat("3", 64), strings.Repeat("4", 64)
	workflow := protocol.WorkflowConfigurationV1{Repository: repository, States: []protocol.WorkflowStateDefinition{{ID: "doing", Name: "Doing", Category: protocol.StatusStarted}, {ID: "done", Name: "Done", Category: protocol.StatusCompleted}}, Transitions: []protocol.WorkflowTransition{{FromStateID: "doing", ToStateID: "done", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}}}}
	evidence := da.RepositoryEvidence{Complete: true, WorkflowRequired: true, Repository: repository, Coordinator: acceptancePrincipal, GrantReference: "grant-9", GrantState: "ACTIVE", GrantPrincipal: acceptancePrincipal, GrantMethods: []string{"task/close"}, GrantRepositories: []string{repository}, GrantRoles: []string{"maintainer"}, TaskCheckpoint: checkpoint, Workflow: workflowID, WorkflowEventID: workflowEvent, Generation: "g1"}
	snapshot := da.MagicWordSnapshot{Complete: true, Generation: "g1", Repository: repository, Evidence: evidence, ConfiguredCoordinator: acceptancePrincipal, ConfiguredPrincipal: acceptancePrincipal, ConfiguredGrantReference: "grant-9", Tasks: []da.TaskPlanningRecord{{Reference: da.TaskReference{CanonicalTaskID: "task-9", CertifiedAlias: "MANIFEST-9"}, State: protocol.TaskStateV3{ID: "task-9", Status: "Doing", StatusCategory: protocol.StatusStarted, WorkflowStateID: "doing"}, Checkpoint: checkpoint, Complete: true}}, Workflows: []da.WorkflowPlanningRecord{{Scope: repository, Coordinate: workflowID, EventID: workflowEvent, Configuration: workflow, Completeness: indexstore.CompletenessComplete}}}
	magic, err := da.PlanMagicWordActions(ctx, observation, []da.TaskReference{{CanonicalTaskID: "task-9", CertifiedAlias: "MANIFEST-9"}}, snapshot, da.MagicWordsConfig{Enabled: true})
	if err != nil || len(magic) != 1 || magic[0].Action == nil {
		t.Fatalf("magic=%#v err=%v", magic, err)
	}
	var landing da.LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	ciRule := da.CITransitionRule{RequiredContexts: []string{"build", "test"}, Conclusion: da.CIConclusionSuccess, TargetStateID: "done", RequireDefaultBranch: true, RequireMergedPR: true}
	aggregate := da.AggregateCI(da.CICommit{Repository: repository, SHA: landing.CommitSHA}, ciRule.RequiredContexts, landing.CI)
	ci, err := da.PlanCITransition(ctx, observation, aggregate, snapshot, ciRule)
	if err != nil || ci.Action == nil {
		t.Fatalf("ci=%#v aggregate=%#v err=%v", ci, aggregate, err)
	}
	projected := &acceptanceSnapshot{evidence: evidence, matching: true}
	submitter := &acceptanceSubmitter{resultID: strings.Repeat("5", 64)}
	config := da.AutomationConfig{ManifestRepository: repository, Relays: []string{"wss://relay.example"}, Coordinator: acceptancePrincipal, LocalIndexPath: "index.sqlite", OperationalDBPath: storePath, AutomationPrincipal: acceptancePrincipal, GrantReference: "grant-9", SourceBindings: []da.SourceBinding{{Name: "github-source", Source: "github", Reference: "primary"}}, RepositoryBindings: []da.RepositoryBinding{binding}, Rules: []da.RuleConfig{{Name: "magic", SourceBinding: "github-source", CLIOperation: "task-close", Method: "task/close"}}, MagicWords: da.MagicWordsConfig{Enabled: true}}
	runtime := da.Runtime{Config: config, Store: store, Snapshots: projected, Submitter: submitter}
	magicRecord, err := runtime.Execute(ctx, *magic[0].Action)
	if err != nil || magicRecord.State != da.ActionMaterialized {
		t.Fatalf("magic record=%#v err=%v", magicRecord, err)
	}
	submitter.resultID = strings.Repeat("6", 64)
	ciRecord, err := runtime.Execute(ctx, *ci.Action)
	if err != nil || ciRecord.State != da.ActionMaterialized {
		t.Fatalf("ci record=%#v err=%v", ciRecord, err)
	}
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if comments, statuses := fixture.counts(); comments != 1 || statuses != 2 {
		t.Fatalf("writes comments=%d statuses=%d", comments, statuses)
	}
	writes, err := store.ForgeWrites(ctx)
	if err != nil || len(writes) != 3 {
		t.Fatalf("journal writes=%d err=%v", len(writes), err)
	}
	for _, write := range writes {
		if write.State != da.ForgeWriteApplied || write.Receipt == nil || write.Receipt.ProviderID == "" {
			t.Fatalf("write=%#v", write)
		}
	}
	if err := watcher.RunSource(ctx, "github-source"); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("own status echoes replanned=%d", planner.calls)
	}
	if comments, statuses := fixture.counts(); comments != 1 || statuses != 2 {
		t.Fatalf("echo duplicated writes comments=%d statuses=%d", comments, statuses)
	}
}
