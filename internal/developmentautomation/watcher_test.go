package developmentautomation

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type watcherSource struct {
	observations []Observation
	next         string
	err          error
}

func (s *watcherSource) Observe(context.Context, string) ([]Observation, string, error) {
	return s.observations, s.next, s.err
}

type countingPlanner struct{ calls int }

func (p *countingPlanner) Plan(context.Context, Observation, RepositoryEvidence) ([]PlannedAction, error) {
	p.calls++
	return nil, nil
}

func landingObservation(t *testing.T, source, binding, sha string, at time.Time, pr *ForgePullRequest, nip *NIP34Landing) Observation {
	t.Helper()
	value := LandingObservation{RepositoryBinding: binding, CommitSHA: sha, DefaultBranch: "main", PullRequest: pr, NIP34: nip}
	revision, payload, err := observationRevision(value)
	if err != nil {
		t.Fatal(err)
	}
	return Observation{LogicalKey: LogicalCommitKey(binding, sha), Reference: SourceReference{Binding: binding, ExternalID: string(LogicalCommitKey(binding, sha)), Revision: revision, Digest: revision}, Origins: []ObservationOrigin{{Source: source, ExternalID: source + "-1", Revision: "r1"}}, ObservedAt: at, Payload: payload}
}

func TestWatcherAtomicTraversalCoalescesOriginsAndPlansOnceAcrossRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "automation.sqlite")
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(100, 0).UTC()
	sha := "0123456789abcdef0123456789abcdef01234567"
	g := landingObservation(t, "gitea", "primary", sha, at, &ForgePullRequest{Number: 7, UpdatedAt: at}, nil)
	n := landingObservation(t, "nip34", "primary", sha, at, nil, &NIP34Landing{RootEventID: "root", StatusEventID: "status"})
	forge := &watcherSource{observations: []Observation{g, g}, next: "forge-next"}
	relay := &watcherSource{err: errors.New("partial relay traversal")}
	planner := &countingPlanner{}
	watcher := Watcher{Sources: []BoundObservationSource{{Name: "forge", Source: forge}, {Name: "relay", Source: relay}}, Store: store, Planner: planner, Evidence: func(context.Context, Observation) (RepositoryEvidence, error) {
		return RepositoryEvidence{Complete: true}, nil
	}, Now: func() time.Time { return at }}
	if err := watcher.RunOnce(ctx); err == nil {
		t.Fatal("expected partial traversal failure")
	}
	if cursor, err := store.SourceCursor(ctx, "forge"); err != nil || cursor != "" {
		t.Fatalf("cursor advanced after partial failure: %q %v", cursor, err)
	}
	relay.err = nil
	relay.observations = []Observation{n}
	relay.next = "relay-next"
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("planner calls=%d", planner.calls)
	}
	if count, err := store.ObservationCount(ctx); err != nil || count != 1 {
		t.Fatalf("observations=%d err=%v", count, err)
	}
	if cursor, _ := store.SourceCursor(ctx, "forge"); cursor != "forge-next" {
		t.Fatalf("forge cursor=%q", cursor)
	}
	if cursor, _ := store.SourceCursor(ctx, "relay"); cursor != "relay-next" {
		t.Fatalf("relay cursor=%q", cursor)
	}
	store.Close()
	store, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	watcher.Store = store
	if err := watcher.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 1 {
		t.Fatalf("restart invoked planner again: %d", planner.calls)
	}
	var raw []byte
	if err := store.db.QueryRowContext(ctx, `SELECT observation_json FROM logical_observations`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got Observation
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var landing LandingObservation
	if err := json.Unmarshal(got.Payload, &landing); err != nil {
		t.Fatal(err)
	}
	if landing.PullRequest == nil || landing.NIP34 == nil {
		t.Fatalf("cross-source enrichment missing: %+v", landing)
	}
}

func TestObservationOriginCollisionRollsBackCursor(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	at := time.Unix(1, 0).UTC()
	first := landingObservation(t, "forge", "primary", "01234567", at, nil, nil)
	first.Origins = []ObservationOrigin{{Source: "forge", ExternalID: "pr-1", Revision: "r1"}}
	if err := store.CommitObservationBatch(ctx, map[string]string{"forge": "one"}, []Observation{first}, at); err != nil {
		t.Fatal(err)
	}
	second := landingObservation(t, "forge", "primary", "89abcdef", at, nil, nil)
	second.Origins = first.Origins
	if err := store.CommitObservationBatch(ctx, map[string]string{"forge": "two"}, []Observation{second}, at); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("err=%v", err)
	}
	cursor, err := store.SourceCursor(ctx, "forge")
	if err != nil || cursor != "one" {
		t.Fatalf("cursor=%q err=%v", cursor, err)
	}
}

func TestGiteaAndNIP34LandingLogicalKeyParity(t *testing.T) {
	sha := "ABCDEF0123456789"
	if LogicalCommitKey("primary", sha) != LogicalCommitKey("primary", "abcdef0123456789") {
		t.Fatal("commit key is not SHA-case canonical")
	}
	if LogicalMergeKey("primary", 12, sha) == LogicalCommitKey("primary", sha) {
		t.Fatal("provider-local merge key must be distinct")
	}
}
