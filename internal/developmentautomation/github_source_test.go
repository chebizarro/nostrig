package developmentautomation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/gitea"
	githubapi "github.com/chebizarro/nostrig/internal/github"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
	"github.com/chebizarro/nostrig/internal/integrationsdk/conformance"
)

func TestGitHubCheckRunStateMapping(t *testing.T) {
	tests := []struct {
		status, conclusion string
		state              CIState
		include            bool
	}{
		{"queued", "", CIQueued, true},
		{"in_progress", "", CIRunning, true},
		{"completed", "success", CISuccess, true},
		{"completed", "failure", CIFailure, true},
		{"completed", "timed_out", CIFailure, true},
		{"completed", "action_required", CIFailure, true},
		{"completed", "cancelled", CICancelled, true},
		{"completed", "neutral", "", false},
		{"completed", "skipped", "", false},
	}
	for _, test := range tests {
		t.Run(test.status+"-"+test.conclusion, func(t *testing.T) {
			state, include := normalizeGitHubCheckRun(test.status, test.conclusion)
			if state != test.state || include != test.include {
				t.Fatalf("state=%q include=%t", state, include)
			}
		})
	}
}

func TestGitHubSourceIntegrationSDKConformance(t *testing.T) {
	conformance.RunObservationSource(t, newGitHubConformanceDriver)
}

func TestGitHubSourceSuppressesManifestStatusEcho(t *testing.T) {
	driver := newGitHubConformanceDriver(t).(*githubConformanceDriver)
	defer driver.Close()
	baseline, err := driver.Source("generation-a").Poll(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	driver.SetScenario(githubOwnStatusEcho)
	echoed, err := driver.Source("generation-a").Poll(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline.Observations) != 1 || len(echoed.Observations) != 1 || baseline.Observations[0].Reference.Revision != echoed.Observations[0].Reference.Revision || string(baseline.Observations[0].Payload) != string(echoed.Observations[0].Payload) {
		t.Fatalf("own status changed observation")
	}
}

func TestGitHubDeletedPullRequestProducesNewTombstoneRevision(t *testing.T) {
	driver := newGitHubConformanceDriver(t).(*githubConformanceDriver)
	defer driver.Close()
	source := driver.Source("generation-a")
	first, err := source.Poll(context.Background(), "")
	if err != nil || len(first.Observations) != 1 {
		t.Fatalf("first observations=%d err=%v", len(first.Observations), err)
	}
	driver.SetScenario(githubPullDeleted)
	second, err := source.Poll(context.Background(), first.Cursor)
	if err != nil || len(second.Observations) != 1 {
		t.Fatalf("second observations=%d err=%v", len(second.Observations), err)
	}
	landing := decodeLanding(t, second.Observations[0])
	if landing.PullRequest == nil || !landing.PullRequest.Deleted || landing.PullRequest.Merged || second.Observations[0].Reference.Revision == first.Observations[0].Reference.Revision {
		t.Fatalf("deleted landing=%#v first_revision=%s second_revision=%s", landing.PullRequest, first.Observations[0].Reference.Revision, second.Observations[0].Reference.Revision)
	}
	merged, err := mergeObservations(first.Observations[0], second.Observations[0])
	if err != nil {
		t.Fatal(err)
	}
	if retained := decodeLanding(t, merged).PullRequest; retained == nil || !retained.Deleted {
		t.Fatalf("tombstone not retained by logical fold: %#v", retained)
	}
}

func TestGitHubTokenDoesNotReachOperationalDatabase(t *testing.T) {
	driver := newGitHubConformanceDriver(t).(*githubConformanceDriver)
	defer driver.Close()
	driver.SetScenario(conformance.SecretExposure)
	path := filepath.Join(t.TempDir(), "automation.sqlite")
	store, err := OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	watcher := Watcher{Sources: []BoundObservationSource{{Name: "github", Source: driver.Source("generation-a")}}, Store: store}
	if err := watcher.RunOnce(context.Background()); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(path + "*")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), conformanceSecret) {
			t.Fatalf("token reached operational database file %s", file)
		}
	}
}

const githubPullDeleted conformance.Scenario = "github_pull_deleted"
const githubOwnStatusEcho conformance.Scenario = "github_own_status_echo"

type githubConformanceDriver struct {
	mu         sync.Mutex
	scenario   conformance.Scenario
	contacts   []string
	server     *httptest.Server
	repository string
}

func newGitHubConformanceDriver(t *testing.T) conformance.Driver {
	t.Helper()
	d := &githubConformanceDriver{scenario: conformance.Baseline, repository: "30617:fixture:repo"}
	d.server = httptest.NewServer(http.HandlerFunc(d.serveHTTP))
	return d
}
func (d *githubConformanceDriver) Source(generation string) integrationsdk.ObservationSource {
	client, err := githubapi.NewClient(d.server.URL, conformanceSecret, d.server.Client())
	if err != nil {
		panic(err)
	}
	branch := "main"
	if generation != "generation-a" {
		branch = "changed-" + generation
	}
	return &GitHubSource{Name: "github", Binding: RepositoryBinding{Name: "primary", ForgeOrigin: d.server.URL, ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: d.repository, DefaultBranch: branch}, Client: client}
}
func (d *githubConformanceDriver) SetScenario(s conformance.Scenario) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scenario = s
}
func (d *githubConformanceDriver) ResetContacts() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.contacts = nil
}
func (d *githubConformanceDriver) ContactedOrigins() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.contacts...)
}
func (d *githubConformanceDriver) ConfiguredOrigins() []string { return []string{d.server.URL} }
func (d *githubConformanceDriver) Secret() string              { return conformanceSecret }
func (d *githubConformanceDriver) Close()                      { d.server.Close() }
func (d *githubConformanceDriver) serveHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.contacts = append(d.contacts, (&url.URL{Scheme: "http", Host: r.Host}).String())
	scenario := d.scenario
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", `"github-v1"`)
	if scenario == conformance.NotModified && r.Header.Get("If-None-Match") != "" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if scenario == conformance.PartialTraversal && strings.HasSuffix(r.URL.Path, "/commits") {
		_, _ = w.Write([]byte(`{"partial":`))
		return
	}
	secret := ""
	if scenario == conformance.SecretExposure {
		secret = conformanceSecret
	}
	duplicate := func(item string) string {
		if scenario == conformance.DuplicateReordered {
			return "[" + item + "," + item + "]"
		}
		return "[" + item + "]"
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/pulls"):
		if scenario == githubPullDeleted {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		item := fmt.Sprintf(`{"number":12,"title":"land%s","body":"Fixes MANIFEST-42 %s","state":"closed","base":{"ref":"main"},"head":{"ref":"feature"},"merged_at":"1970-01-01T00:00:10Z","updated_at":"1970-01-01T00:00:10Z","merge_commit_sha":"%s","html_url":"https://github.example/pr/12%s"}`, secret, secret, conformanceSHA, secret)
		_, _ = w.Write([]byte(duplicate(item)))
	case strings.HasSuffix(r.URL.Path, "/commits"):
		item := fmt.Sprintf(`{"sha":"%s","commit":{"message":"message%s","author":{"date":"1970-01-01T00:00:10Z"},"committer":{"date":"1970-01-01T00:00:10Z"}}}`, conformanceSHA, secret)
		_, _ = w.Write([]byte(duplicate(item)))
	case strings.HasSuffix(r.URL.Path, "/check-runs"):
		item := fmt.Sprintf(`{"id":1,"name":"test%s","head_sha":"%s","status":"completed","conclusion":"success","details_url":"https://ci.example/check%s","started_at":"1970-01-01T00:00:10Z","completed_at":"1970-01-01T00:00:11Z"}`, secret, conformanceSHA, secret)
		values := duplicate(item)
		_, _ = w.Write([]byte(`{"total_count":1,"check_runs":` + values + `}`))
	case strings.HasSuffix(r.URL.Path, "/statuses"):
		build := fmt.Sprintf(`{"id":2,"state":"success","context":"build%s","description":"passed%s","target_url":"https://ci.example/status%s","created_at":"1970-01-01T00:00:11Z","updated_at":"1970-01-01T00:00:11Z"}`, secret, secret, secret)
		deploy := fmt.Sprintf(`{"id":3,"state":"success","context":"deploy%s","description":"passed%s","target_url":"https://ci.example/deploy%s","created_at":"1970-01-01T00:00:12Z","updated_at":"1970-01-01T00:00:12Z"}`, secret, secret, secret)
		body := "[" + build + "," + deploy + "]"
		if scenario == githubOwnStatusEcho {
			manifest := fmt.Sprintf(`{"id":4,"state":"success","context":"manifest","description":"%s","target_url":"","created_at":"1970-01-01T00:00:13Z","updated_at":"1970-01-01T00:00:13Z"}`, integrationsdk.StatusDescription("action-key"))
			body = "[" + build + "," + deploy + "," + manifest + "]"
		}
		if scenario == conformance.DuplicateReordered {
			body = "[" + deploy + "," + build + "," + deploy + "," + build + "]"
		}
		_, _ = w.Write([]byte(body))
	default:
		http.NotFound(w, r)
	}
}

type githubParityGiteaReader struct{}

func (githubParityGiteaReader) ListMergedPullRequests(context.Context, gitea.RepositoryKey, gitea.PageOptions) (gitea.PullRequestPage, error) {
	at := time.Unix(10, 0).UTC()
	pr := gitea.PullRequest{Number: 12, Title: "land", Body: "Fixes MANIFEST-42", Merged: true, MergeCommitSHA: conformanceSHA, UpdatedAt: at, MergedAt: &at}
	pr.Base.Ref, pr.Head.Ref = "main", "feature"
	return gitea.PullRequestPage{PullRequests: []gitea.PullRequest{pr}}, nil
}
func (githubParityGiteaReader) ListDefaultBranchCommits(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitPage, error) {
	return gitea.CommitPage{Commits: []gitea.Commit{{SHA: conformanceSHA, CreatedAt: time.Unix(10, 0).UTC()}}}, nil
}
func (githubParityGiteaReader) ListCommitStatuses(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitStatusPage, error) {
	at := time.Unix(11, 0).UTC()
	return gitea.CommitStatusPage{Statuses: []gitea.CommitStatus{{ID: 1, State: "success", Context: "test", UpdatedAt: at}, {ID: 2, State: "success", Context: "build", UpdatedAt: at}}}, nil
}

func TestGitHubHTTPReplayHasGiteaPlannerParity(t *testing.T) {
	_, snapshot, _, rule := ciPlannerFixture(t)
	refs := []TaskReference{snapshot.Tasks[0].Reference}
	driver := newGitHubConformanceDriver(t).(*githubConformanceDriver)
	driver.repository = snapshot.Repository
	defer driver.Close()
	githubObservation := pollSingle(t, driver.Source("generation-a"))
	binding := RepositoryBinding{Name: "primary", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: snapshot.Repository, DefaultBranch: "main"}
	giteaSource := &GiteaSource{Name: "gitea", Binding: binding, Client: githubParityGiteaReader{}}
	giteaBatch, err := giteaSource.Poll(context.Background(), "")
	if err != nil || len(giteaBatch.Observations) != 1 {
		t.Fatalf("gitea observations=%d err=%v", len(giteaBatch.Observations), err)
	}
	giteaObservation := giteaBatch.Observations[0]
	magicConfig := MagicWordsConfig{Enabled: true}
	githubMagic, err := PlanMagicWordActions(context.Background(), githubObservation, refs, snapshot, magicConfig)
	if err != nil {
		t.Fatal(err)
	}
	giteaMagic, err := PlanMagicWordActions(context.Background(), giteaObservation, refs, snapshot, magicConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(githubMagic) != 1 || len(giteaMagic) != 1 || githubMagic[0].Suppression != giteaMagic[0].Suppression || githubMagic[0].CanonicalTaskID != giteaMagic[0].CanonicalTaskID || githubMagic[0].Action == nil || giteaMagic[0].Action == nil || githubMagic[0].Action.Method != giteaMagic[0].Action.Method || !reflect.DeepEqual(githubMagic[0].Action.Params, giteaMagic[0].Action.Params) {
		t.Fatalf("magic parity github=%#v gitea=%#v", githubMagic, giteaMagic)
	}
	githubLanding := decodeLanding(t, githubObservation)
	giteaLanding := decodeLanding(t, giteaObservation)
	githubAggregate := AggregateCI(CICommit{Repository: snapshot.Repository, SHA: conformanceSHA}, rule.RequiredContexts, githubLanding.CI)
	giteaAggregate := AggregateCI(CICommit{Repository: snapshot.Repository, SHA: conformanceSHA}, rule.RequiredContexts, giteaLanding.CI)
	if !githubAggregate.Complete || githubAggregate.Conclusion != giteaAggregate.Conclusion {
		t.Fatalf("aggregate parity github=%#v gitea=%#v", githubAggregate, giteaAggregate)
	}
	githubCI, err := PlanCITransition(context.Background(), githubObservation, githubAggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	giteaCI, err := PlanCITransition(context.Background(), giteaObservation, giteaAggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	if githubCI.Suppression != giteaCI.Suppression || githubCI.CanonicalTaskID != giteaCI.CanonicalTaskID || githubCI.Action == nil || giteaCI.Action == nil || githubCI.Action.Method != giteaCI.Action.Method || githubCI.Action.Params["task_id"] != giteaCI.Action.Params["task_id"] || githubCI.Action.Params["workflow_state_id"] != giteaCI.Action.Params["workflow_state_id"] {
		t.Fatalf("CI parity github=%#v gitea=%#v", githubCI, giteaCI)
	}
}

func pollSingle(t *testing.T, source integrationsdk.ObservationSource) Observation {
	t.Helper()
	batch, err := source.Poll(context.Background(), "")
	if err != nil || len(batch.Observations) != 1 {
		t.Fatalf("observations=%d err=%v", len(batch.Observations), err)
	}
	return batch.Observations[0]
}
func decodeLanding(t *testing.T, observation Observation) LandingObservation {
	t.Helper()
	var landing LandingObservation
	if err := json.Unmarshal(observation.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	sort.Slice(landing.CI, func(i, j int) bool { return landing.CI[i].Context < landing.CI[j].Context })
	return landing
}
