package developmentautomation

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/gitea"
	gitlabapi "github.com/chebizarro/nostrig/internal/gitlab"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
	"github.com/chebizarro/nostrig/internal/integrationsdk/conformance"
)

func TestGitLabCIStateMapping(t *testing.T) {
	tests := []struct {
		value   string
		state   CIState
		include bool
	}{{"success", CISuccess, true}, {"failed", CIFailure, true}, {"canceled", CICancelled, true}, {"created", CIQueued, true}, {"waiting_for_resource", CIQueued, true}, {"preparing", CIQueued, true}, {"pending", CIQueued, true}, {"running", CIRunning, true}, {"scheduled", CIQueued, true}, {"skipped", "", false}, {"manual", "", false}}
	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			state, include := normalizeGitLabCI(test.value)
			if state != test.state || include != test.include {
				t.Fatalf("state=%q include=%t", state, include)
			}
		})
	}
}

func TestGitLabSourceIntegrationSDKConformance(t *testing.T) {
	conformance.RunObservationSource(t, newGitLabConformanceDriver)
}

const gitlabMRDeleted conformance.Scenario = "gitlab_mr_deleted"
const gitlabOwnStatusEcho conformance.Scenario = "gitlab_own_status_echo"

type gitlabConformanceDriver struct {
	mu         sync.Mutex
	scenario   conformance.Scenario
	contacts   []string
	server     *httptest.Server
	repository string
}

func newGitLabConformanceDriver(t *testing.T) conformance.Driver {
	t.Helper()
	d := &gitlabConformanceDriver{scenario: conformance.Baseline, repository: "30617:fixture:repo"}
	d.server = httptest.NewServer(http.HandlerFunc(d.serveHTTP))
	return d
}
func (d *gitlabConformanceDriver) Source(generation string) integrationsdk.ObservationSource {
	client, err := gitlabapi.NewClient(d.server.URL, conformanceSecret, d.server.Client())
	if err != nil {
		panic(err)
	}
	branch := "main"
	if generation != "generation-a" {
		branch = "changed-" + generation
	}
	return &GitLabSource{Name: "gitlab", Binding: RepositoryBinding{Name: "primary", ForgeOrigin: d.server.URL, ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: d.repository, DefaultBranch: branch}, Client: client}
}
func (d *gitlabConformanceDriver) SetScenario(s conformance.Scenario) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scenario = s
}
func (d *gitlabConformanceDriver) ResetContacts() { d.mu.Lock(); defer d.mu.Unlock(); d.contacts = nil }
func (d *gitlabConformanceDriver) ContactedOrigins() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.contacts...)
}
func (d *gitlabConformanceDriver) ConfiguredOrigins() []string { return []string{d.server.URL} }
func (d *gitlabConformanceDriver) Secret() string              { return conformanceSecret }
func (d *gitlabConformanceDriver) Close()                      { d.server.Close() }
func (d *gitlabConformanceDriver) serveHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.contacts = append(d.contacts, (&url.URL{Scheme: "http", Host: r.Host}).String())
	scenario := d.scenario
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", `"gitlab-v1"`)
	if scenario == conformance.NotModified && r.Header.Get("If-None-Match") != "" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if scenario == conformance.PartialTraversal && strings.HasSuffix(r.URL.Path, "/repository/commits") {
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
	case strings.HasSuffix(r.URL.Path, "/merge_requests"):
		if scenario == gitlabMRDeleted {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		item := fmt.Sprintf(`{"iid":12,"title":"land%s","description":"Fixes MANIFEST-42 %s","state":"merged","target_branch":"main","source_branch":"feature","merged_at":"1970-01-01T00:00:10Z","updated_at":"1970-01-01T00:00:10Z","merge_commit_sha":"%s","web_url":"https://gitlab.example/mr/12%s"}`, secret, secret, conformanceSHA, secret)
		_, _ = w.Write([]byte(duplicate(item)))
	case strings.HasSuffix(r.URL.Path, "/repository/commits"):
		item := fmt.Sprintf(`{"id":"%s","message":"message%s","authored_date":"1970-01-01T00:00:10Z","committed_date":"1970-01-01T00:00:10Z","created_at":"1970-01-01T00:00:10Z"}`, conformanceSHA, secret)
		_, _ = w.Write([]byte(duplicate(item)))
	case strings.HasSuffix(r.URL.Path, "/pipelines"):
		item := fmt.Sprintf(`{"id":31,"iid":4,"name":"test%s","status":"success","ref":"main","sha":"%s","web_url":"https://ci.example/pipeline%s","created_at":"1970-01-01T00:00:10Z","updated_at":"1970-01-01T00:00:11Z"}`, secret, conformanceSHA, secret)
		if scenario == gitlabOwnStatusEcho {
			manifest := fmt.Sprintf(`{"id":32,"iid":5,"name":"manifest","status":"success","ref":"main","sha":"%s","web_url":"","created_at":"1970-01-01T00:00:12Z","updated_at":"1970-01-01T00:00:12Z"}`, conformanceSHA)
			_, _ = w.Write([]byte("[" + item + "," + manifest + "]"))
			return
		}
		_, _ = w.Write([]byte(duplicate(item)))
	case strings.HasSuffix(r.URL.Path, "/pipelines/31/jobs"):
		build := fmt.Sprintf(`{"id":41,"name":"build%s","status":"success","ref":"main","web_url":"https://ci.example/build%s","created_at":"1970-01-01T00:00:10Z","finished_at":"1970-01-01T00:00:11Z","pipeline":{"id":31,"sha":"%s"}}`, secret, secret, conformanceSHA)
		deploy := fmt.Sprintf(`{"id":42,"name":"deploy%s","status":"success","ref":"main","web_url":"https://ci.example/deploy%s","created_at":"1970-01-01T00:00:10Z","finished_at":"1970-01-01T00:00:12Z","pipeline":{"id":31,"sha":"%s"}}`, secret, secret, conformanceSHA)
		body := "[" + build + "," + deploy + "]"
		if scenario == conformance.DuplicateReordered {
			body = "[" + deploy + "," + build + "," + deploy + "," + build + "]"
		}
		_, _ = w.Write([]byte(body))
	default:
		http.NotFound(w, r)
	}
}

func TestGitLabSourceSuppressesReservedManifestStatusEcho(t *testing.T) {
	driver := newGitLabConformanceDriver(t).(*gitlabConformanceDriver)
	defer driver.Close()
	baseline, err := driver.Source("generation-a").Poll(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	driver.SetScenario(gitlabOwnStatusEcho)
	echoed, err := driver.Source("generation-a").Poll(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline.Observations) != 1 || len(echoed.Observations) != 1 || baseline.Observations[0].Reference.Revision != echoed.Observations[0].Reference.Revision || string(baseline.Observations[0].Payload) != string(echoed.Observations[0].Payload) {
		t.Fatal("reserved manifest status changed GitLab observation")
	}
}

func TestGitLabDeletedMergeRequestProducesNewTombstoneRevision(t *testing.T) {
	driver := newGitLabConformanceDriver(t).(*gitlabConformanceDriver)
	defer driver.Close()
	source := driver.Source("generation-a")
	first, err := source.Poll(context.Background(), "")
	if err != nil || len(first.Observations) != 1 {
		t.Fatalf("first observations=%d err=%v", len(first.Observations), err)
	}
	driver.SetScenario(gitlabMRDeleted)
	second, err := source.Poll(context.Background(), first.Cursor)
	if err != nil || len(second.Observations) != 1 {
		t.Fatalf("second observations=%d err=%v", len(second.Observations), err)
	}
	landing := decodeLanding(t, second.Observations[0])
	if landing.PullRequest == nil || !landing.PullRequest.Deleted || landing.PullRequest.Merged || second.Observations[0].Reference.Revision == first.Observations[0].Reference.Revision {
		t.Fatalf("deleted landing=%#v", landing.PullRequest)
	}
}

func TestGitLabTokenDoesNotReachOperationalDatabase(t *testing.T) {
	driver := newGitLabConformanceDriver(t).(*gitlabConformanceDriver)
	defer driver.Close()
	driver.SetScenario(conformance.SecretExposure)
	path := filepath.Join(t.TempDir(), "automation.sqlite")
	store, err := OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	watcher := Watcher{Sources: []BoundObservationSource{{Name: "gitlab", Source: driver.Source("generation-a")}}, Store: store}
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

type gitlabParityGiteaReader struct{}

func (gitlabParityGiteaReader) ListMergedPullRequests(context.Context, gitea.RepositoryKey, gitea.PageOptions) (gitea.PullRequestPage, error) {
	at := time.Unix(10, 0).UTC()
	pr := gitea.PullRequest{Number: 12, Title: "land", Body: "Fixes MANIFEST-42", Merged: true, MergeCommitSHA: conformanceSHA, UpdatedAt: at, MergedAt: &at}
	pr.Base.Ref, pr.Head.Ref = "main", "feature"
	return gitea.PullRequestPage{PullRequests: []gitea.PullRequest{pr}}, nil
}
func (gitlabParityGiteaReader) ListDefaultBranchCommits(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitPage, error) {
	return gitea.CommitPage{Commits: []gitea.Commit{{SHA: conformanceSHA, CreatedAt: time.Unix(10, 0).UTC()}}}, nil
}
func (gitlabParityGiteaReader) ListCommitStatuses(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitStatusPage, error) {
	at := time.Unix(11, 0).UTC()
	return gitea.CommitStatusPage{Statuses: []gitea.CommitStatus{{ID: 1, State: "success", Context: "test", UpdatedAt: at}, {ID: 2, State: "success", Context: "build", UpdatedAt: at}}}, nil
}

func TestGitLabHTTPReplayHasGiteaPlannerParity(t *testing.T) {
	_, snapshot, _, rule := ciPlannerFixture(t)
	refs := []TaskReference{snapshot.Tasks[0].Reference}
	driver := newGitLabConformanceDriver(t).(*gitlabConformanceDriver)
	driver.repository = snapshot.Repository
	defer driver.Close()
	gitlabObservation := pollSingle(t, driver.Source("generation-a"))
	binding := RepositoryBinding{Name: "primary", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: snapshot.Repository, DefaultBranch: "main"}
	giteaSource := &GiteaSource{Name: "gitea", Binding: binding, Client: gitlabParityGiteaReader{}}
	giteaBatch, err := giteaSource.Poll(context.Background(), "")
	if err != nil || len(giteaBatch.Observations) != 1 {
		t.Fatalf("gitea observations=%d err=%v", len(giteaBatch.Observations), err)
	}
	giteaObservation := giteaBatch.Observations[0]
	magicConfig := MagicWordsConfig{Enabled: true}
	gitlabMagic, err := PlanMagicWordActions(context.Background(), gitlabObservation, refs, snapshot, magicConfig)
	if err != nil {
		t.Fatal(err)
	}
	giteaMagic, err := PlanMagicWordActions(context.Background(), giteaObservation, refs, snapshot, magicConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(gitlabMagic) != 1 || len(giteaMagic) != 1 || gitlabMagic[0].Suppression != giteaMagic[0].Suppression || gitlabMagic[0].CanonicalTaskID != giteaMagic[0].CanonicalTaskID || gitlabMagic[0].Action == nil || giteaMagic[0].Action == nil || gitlabMagic[0].Action.Method != giteaMagic[0].Action.Method || !reflect.DeepEqual(gitlabMagic[0].Action.Params, giteaMagic[0].Action.Params) {
		t.Fatalf("magic parity gitlab=%#v gitea=%#v", gitlabMagic, giteaMagic)
	}
	gitlabLanding := decodeLanding(t, gitlabObservation)
	giteaLanding := decodeLanding(t, giteaObservation)
	gitlabAggregate := AggregateCI(CICommit{Repository: snapshot.Repository, SHA: conformanceSHA}, rule.RequiredContexts, gitlabLanding.CI)
	giteaAggregate := AggregateCI(CICommit{Repository: snapshot.Repository, SHA: conformanceSHA}, rule.RequiredContexts, giteaLanding.CI)
	if !gitlabAggregate.Complete || gitlabAggregate.Conclusion != giteaAggregate.Conclusion {
		t.Fatalf("aggregate parity gitlab=%#v gitea=%#v", gitlabAggregate, giteaAggregate)
	}
	gitlabCI, err := PlanCITransition(context.Background(), gitlabObservation, gitlabAggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	giteaCI, err := PlanCITransition(context.Background(), giteaObservation, giteaAggregate, snapshot, rule)
	if err != nil {
		t.Fatal(err)
	}
	if gitlabCI.Suppression != giteaCI.Suppression || gitlabCI.CanonicalTaskID != giteaCI.CanonicalTaskID || gitlabCI.Action == nil || giteaCI.Action == nil || gitlabCI.Action.Method != giteaCI.Action.Method || gitlabCI.Action.Params["task_id"] != giteaCI.Action.Params["task_id"] || gitlabCI.Action.Params["workflow_state_id"] != giteaCI.Action.Params["workflow_state_id"] {
		t.Fatalf("CI parity gitlab=%#v gitea=%#v", gitlabCI, giteaCI)
	}
}
