package convergence

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/analytics"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The dashboard widget corpora added by nostrig-3uc get the same
// reproducibility leg the series corpus has, and for the same reason: the
// browser has only these bytes. If a vector quietly depended on state the
// generator held and the corpus does not carry, the Go side would keep
// passing while the browser was certified against an expectation it could
// never reach.
//
// These two corpora carry MORE than the series corpus does — kind-30910
// project and cycle revisions, and signed project-health appends — so the
// self-containment claim is correspondingly larger and worth asserting.

type widgetCorpusFile struct {
	Schema        string          `json:"schema"`
	Repository    string          `json:"repository"`
	Events        []gonostr.Event `json:"events"`
	BurnupVectors []struct {
		Name    string `json:"name"`
		About   string `json:"about"`
		Request struct {
			Cycle  string `json:"cycle"`
			Bucket string `json:"bucket"`
		} `json:"request"`
		Burnup analytics.BurnupFacts `json:"burnup"`
	} `json:"burnup_vectors"`
	TrendVectors []struct {
		Name    string `json:"name"`
		About   string `json:"about"`
		Request struct {
			Root       string `json:"root"`
			Bucket     string `json:"bucket"`
			WindowFrom int64  `json:"window_from"`
			WindowTo   int64  `json:"window_to"`
		} `json:"request"`
		Trend analytics.ProjectTrend `json:"trend"`
	} `json:"trend_vectors"`
}

func loadWidgetCorpus(t *testing.T, name string) widgetCorpusFile {
	t.Helper()
	path := filepath.Join(repositoryRoot(t), "internal", "analytics", "testdata", "web", "v1", name)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the published %s corpus: %v", name, err)
	}
	var corpus widgetCorpusFile
	if err := json.Unmarshal(body, &corpus); err != nil {
		t.Fatalf("decode the published %s corpus: %v", name, err)
	}
	if len(corpus.Events) == 0 {
		t.Fatalf("the published %s corpus carries no events", name)
	}
	return corpus
}

// widgetAuthorizer admits the widget corpora. It is separate from
// corpusAuthorizer because these corpora carry things the series corpus does
// not: kind-30910 project and cycle entities, project-health appends, and a
// protected reopen. Widening the shared authorizer would have quietly changed
// what the series leg proves.
type widgetAuthorizer struct{}

func widgetAllow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome: materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{
				materializer.CapabilityMutation, materializer.CapabilityProtectedTransition,
			},
		},
		PolicyRevision: "cross-language-convergence",
	}, nil
}

func (widgetAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return widgetAllow()
}

func (widgetAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return widgetAllow()
}

func (widgetAuthorizer) DecideProject(context.Context, indexer.AuthorizedEvent, protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	return widgetAllow()
}

func (widgetAuthorizer) DecideCycle(context.Context, indexer.AuthorizedEvent, protocol.CycleV1) (indexer.AuthorizationResult, error) {
	return widgetAllow()
}

func (widgetAuthorizer) DecideProjectHealth(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	return widgetAllow()
}

// replayWidgetCorpus puts the corpus's own bytes through the real indexer into
// a real SQLite store, with nothing from the generator's fixture in scope.
func replayWidgetCorpus(t *testing.T, ctx context.Context, corpus widgetCorpusFile) indexstore.Store {
	t.Helper()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "widgets.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, widgetAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "widgets"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for position := range corpus.Events {
		event := corpus.Events[position]
		raw, err := json.Marshal(&event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := index.Ingest(ctx, indexer.SourceEnvelope{Event: &event, Raw: raw})
		if err != nil {
			t.Fatalf("ingest corpus event %d (%s): %v", position, event.ID.Hex(), err)
		}
		switch result.Status {
		case indexer.IngestApplied, indexer.IngestCheckpointRetained, indexer.IngestDuplicate:
		default:
			// A corpus event the index will not apply is a corpus the browser
			// cannot use either, so this is a failure rather than a skip.
			t.Fatalf("corpus event %d (%s) ingested as %q: %s",
				position, event.ID.Hex(), result.Status, result.Reason)
		}
	}
	recordCompleteCoverage(t, ctx, store, corpus.Repository)
	return store
}

// TestBurnupVectorsAreReproducibleFromTheCorpusOwnEvents re-derives every
// published burnup from the corpus's own signed events through a real SQLite
// index, with nothing from the generator's fixture in scope.
func TestBurnupVectorsAreReproducibleFromTheCorpusOwnEvents(t *testing.T) {
	ctx := context.Background()
	corpus := loadWidgetCorpus(t, "analytics-burnup.json")
	if len(corpus.BurnupVectors) == 0 {
		t.Fatal("the published burnup corpus carries no vectors")
	}
	store := replayWidgetCorpus(t, ctx, corpus)

	for _, vector := range corpus.BurnupVectors {
		t.Run(vector.Name, func(t *testing.T) {
			derived, err := analytics.DeriveBurnup(ctx, store, analytics.BurnupRequest{
				Repository: corpus.Repository,
				Cycle:      vector.Request.Cycle,
				Bucket:     analytics.BucketV1(vector.Request.Bucket),
			})
			if err != nil {
				t.Fatalf("derive %s: %v", vector.Name, err)
			}
			if derived.FactsDigest != vector.Burnup.FactsDigest {
				t.Fatalf("facts digest diverged from the published vector:\n derived=%s\npublished=%s",
					derived.FactsDigest, vector.Burnup.FactsDigest)
			}
			if derived.EvidenceFrontierDigest != vector.Burnup.EvidenceFrontierDigest {
				t.Fatalf("evidence frontier diverged: derived=%s published=%s",
					derived.EvidenceFrontierDigest, vector.Burnup.EvidenceFrontierDigest)
			}
			derived.EvidenceGeneration = ""
			got, want := mustEncode(t, derived), mustEncode(t, vector.Burnup)
			if got != want {
				t.Fatalf("burnup bytes diverged from the published vector\n derived=%s\npublished=%s", got, want)
			}
			// The window is the cycle's own signed dates in its own signed
			// zone. A corpus that did not carry the cycle revision could not
			// reproduce it, and the browser resolves the same zone itself.
			if derived.TimeZone == "" || derived.TimeZone == "UTC" {
				t.Fatalf("the corpus must exercise a non-UTC zone to certify the browser's resolution, got %q", derived.TimeZone)
			}
		})
	}
}

// TestProjectTrendVectorsAreReproducibleFromTheCorpusOwnEvents does the same
// for the project and initiative trends, which additionally depend on the
// corpus carrying the retained project REVISION history rather than only the
// revision in force now.
func TestProjectTrendVectorsAreReproducibleFromTheCorpusOwnEvents(t *testing.T) {
	ctx := context.Background()
	corpus := loadWidgetCorpus(t, "analytics-project-trend.json")
	if len(corpus.TrendVectors) == 0 {
		t.Fatal("the published project-trend corpus carries no vectors")
	}
	store := replayWidgetCorpus(t, ctx, corpus)

	for _, vector := range corpus.TrendVectors {
		t.Run(vector.Name, func(t *testing.T) {
			derived, err := analytics.DeriveProjectTrend(ctx, store, analytics.ProjectTrendRequest{
				Repository: corpus.Repository,
				Root:       vector.Request.Root,
				Bucket:     analytics.BucketV1(vector.Request.Bucket),
				WindowFrom: vector.Request.WindowFrom,
				WindowTo:   vector.Request.WindowTo,
			})
			if err != nil {
				t.Fatalf("derive %s: %v", vector.Name, err)
			}
			if derived.FactsDigest != vector.Trend.FactsDigest {
				t.Fatalf("facts digest diverged from the published vector:\n derived=%s\npublished=%s",
					derived.FactsDigest, vector.Trend.FactsDigest)
			}
			if derived.EvidenceFrontierDigest != vector.Trend.EvidenceFrontierDigest {
				t.Fatalf("evidence frontier diverged: derived=%s published=%s",
					derived.EvidenceFrontierDigest, vector.Trend.EvidenceFrontierDigest)
			}
			derived.EvidenceGeneration = ""
			got, want := mustEncode(t, derived), mustEncode(t, vector.Trend)
			if got != want {
				t.Fatalf("trend bytes diverged from the published vector\n derived=%s\npublished=%s", got, want)
			}
		})
	}
}

// TestTheWidgetCorporaCarryTheRevisionHistoryTheirTrendsSampled is the claim
// the project-trend port rests on and the one a naive corpus would silently
// break: a trend reduces the roadmap graph as it stood at each sampled
// instant, so the corpus has to carry more than one revision of at least one
// project. With only current revisions, every sample would reduce today's
// definition applied backwards and the port could pass while being wrong.
func TestTheWidgetCorporaCarryTheRevisionHistoryTheirTrendsSampled(t *testing.T) {
	corpus := loadWidgetCorpus(t, "analytics-project-trend.json")
	revisions := map[string]int{}
	health := 0
	for _, event := range corpus.Events {
		switch event.Kind {
		case 30910:
			for _, tag := range event.Tags {
				if len(tag) > 1 && tag[0] == "d" {
					revisions[tag[1]]++
				}
			}
		case 1900:
			for _, tag := range event.Tags {
				if len(tag) > 1 && tag[0] == "o" && tag[1] == "project-health/append" {
					health++
				}
			}
		}
	}
	superseded := 0
	for _, count := range revisions {
		if count > 1 {
			superseded++
		}
	}
	if superseded == 0 {
		t.Fatal("no entity in the corpus has more than one retained revision; the trend's revision-at-instant rule is not exercised")
	}
	if health == 0 {
		t.Fatal("the corpus carries no project-health appends; the trend's discrete health readings are not exercised")
	}
}

func mustEncode(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
