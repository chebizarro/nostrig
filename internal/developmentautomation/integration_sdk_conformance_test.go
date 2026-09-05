package developmentautomation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/gitea"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
	"github.com/chebizarro/nostrig/internal/integrationsdk/conformance"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

func TestGiteaSourceIntegrationSDKConformance(t *testing.T) {
	conformance.RunObservationSource(t, newGiteaConformanceDriver)
}

func TestNIP34SourceIntegrationSDKConformance(t *testing.T) {
	conformance.RunObservationSource(t, newNIP34ConformanceDriver)
}

const conformanceSecret = "fixture-token-must-not-escape"
const conformanceSHA = "0123456789abcdef0123456789abcdef01234567"

type giteaConformanceDriver struct {
	mu       sync.Mutex
	scenario conformance.Scenario
	contacts []string
	server   *httptest.Server
}

func newGiteaConformanceDriver(t *testing.T) conformance.Driver {
	t.Helper()
	d := &giteaConformanceDriver{scenario: conformance.Baseline}
	d.server = httptest.NewServer(http.HandlerFunc(d.serveHTTP))
	return d
}

func (d *giteaConformanceDriver) Source(generation string) integrationsdk.ObservationSource {
	client, err := gitea.NewClient(d.server.URL, conformanceSecret, d.server.Client())
	if err != nil {
		panic(err)
	}
	branch := "main"
	if generation != "generation-a" {
		branch = "changed-" + generation
	}
	return &GiteaSource{Name: "forge", Binding: RepositoryBinding{Name: "primary", ForgeOrigin: d.server.URL, ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: "30617:fixture:repo", DefaultBranch: branch}, Client: client}
}
func (d *giteaConformanceDriver) SetScenario(s conformance.Scenario) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scenario = s
}
func (d *giteaConformanceDriver) ResetContacts() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.contacts = nil
}
func (d *giteaConformanceDriver) ContactedOrigins() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.contacts...)
}
func (d *giteaConformanceDriver) ConfiguredOrigins() []string { return []string{d.server.URL} }
func (d *giteaConformanceDriver) Secret() string              { return conformanceSecret }
func (d *giteaConformanceDriver) Close()                      { d.server.Close() }

func (d *giteaConformanceDriver) serveHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.contacts = append(d.contacts, (&url.URL{Scheme: "http", Host: r.Host}).String())
	scenario := d.scenario
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", `"fixture-v1"`)
	if scenario == conformance.NotModified && r.Header.Get("If-None-Match") != "" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if scenario == conformance.PartialTraversal && strings.Contains(r.URL.Path, "/commits") && !strings.Contains(r.URL.Path, "/statuses/") {
		_, _ = w.Write([]byte(`{"partial":`))
		return
	}
	secret := ""
	if scenario == conformance.SecretExposure {
		secret = conformanceSecret
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/pulls"):
		body := fmt.Sprintf(`[{"number":12,"title":"land%s","body":"body%s","base":{"ref":"main"},"head":{"ref":"feature"},"state":"closed","merged":true,"merged_at":"1970-01-01T00:00:10Z","updated_at":"1970-01-01T00:00:10Z","merge_commit_sha":"%s","html_url":"https://code.example/pr/12%s"}]`, secret, secret, conformanceSHA, secret)
		if scenario == conformance.DuplicateReordered {
			body = "[" + strings.TrimSuffix(strings.TrimPrefix(body, "["), "]") + "," + strings.TrimSuffix(strings.TrimPrefix(body, "["), "]") + "]"
		}
		_, _ = w.Write([]byte(body))
	case strings.HasSuffix(r.URL.Path, "/commits"):
		body := fmt.Sprintf(`[{"sha":"%s","created_at":"1970-01-01T00:00:10Z","commit":{"message":"message%s","author":{"date":"1970-01-01T00:00:10Z"},"committer":{"date":"1970-01-01T00:00:10Z"}}}]`, conformanceSHA, secret)
		if scenario == conformance.DuplicateReordered {
			body = "[" + strings.TrimSuffix(strings.TrimPrefix(body, "["), "]") + "," + strings.TrimSuffix(strings.TrimPrefix(body, "["), "]") + "]"
		}
		_, _ = w.Write([]byte(body))
	case strings.Contains(r.URL.Path, "/statuses/"):
		body := fmt.Sprintf(`[{"id":1,"status":"success","context":"test","description":"passed%s","target_url":"https://ci.example/run%s","created_at":"1970-01-01T00:00:11Z","updated_at":"1970-01-01T00:00:11Z"}]`, secret, secret)
		if scenario == conformance.DuplicateReordered {
			body = "[" + strings.TrimSuffix(strings.TrimPrefix(body, "["), "]") + "," + strings.TrimSuffix(strings.TrimPrefix(body, "["), "]") + "]"
		}
		_, _ = w.Write([]byte(body))
	default:
		http.NotFound(w, r)
	}
}

type nip34ConformanceDriver struct {
	scenario conformance.Scenario
	contacts []string
	owner    gonostr.SecretKey
	first    []*gonostr.Event
	second   []*gonostr.Event
	coord    string
}

func newNIP34ConformanceDriver(t *testing.T) conformance.Driver {
	owner := gonostr.Generate()
	contributor := gonostr.Generate()
	coord := "30617:" + gonostr.GetPublicKey(owner).Hex() + ":repo"
	announcement := signedNIP34Event(t, owner, nip34.KindRepositoryAnnouncement, 1, gonostr.Tags{{"d", "repo"}, {"clone", "https://code.example/owner/repo.git"}})
	state := signedNIP34Event(t, owner, nip34.KindRepositoryState, 2, gonostr.Tags{{"d", "repo"}, {"HEAD", "ref: refs/heads/main"}, {"refs/heads/main", conformanceSHA}})
	pr := signedNIP34Event(t, contributor, nip34.KindPullRequest, 3, gonostr.Tags{{"a", coord}, {"c", conformanceSHA}})
	status := signedNIP34Event(t, owner, nip34.KindStatusApplied, 4, gonostr.Tags{{"e", pr.ID.Hex(), "", "root"}})
	return &nip34ConformanceDriver{scenario: conformance.Baseline, owner: owner, coord: coord, first: []*gonostr.Event{announcement, state, pr}, second: []*gonostr.Event{status}}
}

func (d *nip34ConformanceDriver) Source(generation string) integrationsdk.ObservationSource {
	return &NIP34Source{Name: "relay-" + generation, Binding: RepositoryBinding{Name: "primary", NIP34Coordinate: d.coord, CloneURLs: []string{"https://code.example/owner/repo.git"}, DefaultBranch: "main"}, Relays: []string{"wss://relay.example"}, Client: d}
}
func (d *nip34ConformanceDriver) SetScenario(s conformance.Scenario) { d.scenario = s }
func (d *nip34ConformanceDriver) ResetContacts()                     { d.contacts = nil }
func (d *nip34ConformanceDriver) ContactedOrigins() []string {
	return append([]string(nil), d.contacts...)
}
func (d *nip34ConformanceDriver) ConfiguredOrigins() []string { return []string{"wss://relay.example"} }
func (d *nip34ConformanceDriver) Secret() string              { return "" }
func (d *nip34ConformanceDriver) Close()                      {}
func (d *nip34ConformanceDriver) FetchManyPaginated(_ context.Context, relays []string, filters []gonostr.Filter, _ nip34.PaginationOptions) ([]*gonostr.Event, error) {
	d.contacts = append(d.contacts, relays...)
	statusFetch := len(filters) == 1
	if d.scenario == conformance.PartialTraversal && statusFetch {
		return nil, errors.New("partial relay traversal")
	}
	values := d.first
	if statusFetch {
		values = d.second
	}
	values = append([]*gonostr.Event(nil), values...)
	if d.scenario == conformance.DuplicateReordered {
		sort.Slice(values, func(i, j int) bool { return values[i].ID.Hex() > values[j].ID.Hex() })
		values = append(values, values...)
	}
	return values, nil
}
