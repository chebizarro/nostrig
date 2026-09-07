// Package opshardening is the Phase 3 operational-hardening acceptance walk.
//
// It exists to prove one criterion end to end:
//
//	"Hosted service loss does not prevent reconstruction from team-selected
//	 relays and backups."
//
// and to prove that the four mechanisms the workstream added actually hold
// together, rather than each holding in its own unit test. The five journeys
// are reconstruction after total loss, relay failover under partial
// availability, abuse-budget refusal, corruption detection and recovery, and
// multi-tenant isolation.
//
// # What is real here
//
// Every event is genuinely signed and every signature is genuinely verified:
// the walk publishes real kind-1900 operations and a real owner-signed
// repository policy, and the indexer re-verifies NIP-01 identity and signature
// on every ingest, including on replay from a backup archive. The relays are
// real in-process WebSocket servers, so a killed relay is a killed socket
// rather than a stubbed error. The archive is the real streaming format with its
// real chunk chain. The abuse budget is a real signed entity resolved from a
// real index projection. The corruption is written with raw SQL, because the
// store repairs anything offered through its own writers.
//
// # What is deliberately not real, and what that costs
//
//   - There is no coordinator PROCESS. "Kill the coordinator" is modelled by
//     discarding the in-process indexer and store handles and reopening from
//     disk, which is what a restart actually does to this subsystem. What that
//     costs: this walk does not prove the coordinator's HTTP surface restarts
//     cleanly, which test/acceptance/team already covers.
//   - Authorization for the ordinary task operations is admitted by a permissive
//     indexer authorizer, except in the journey that specifically tests
//     owner-only budget authority. Who may sign what is proven adversarially in
//     internal/coordination; admitting it here keeps "who signed it" separate
//     from the questions these journeys are about.
//   - Journey 1 wipes index DIRECTORIES rather than physical disks. The
//     difference is not material to the criterion: the reconstruction reads
//     nothing but the archive and a fresh relay.
package opshardening

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	protocolVersion     = "3"
	materializerVersion = "ops-hardening-acceptance"
)

// world is one repository's signed corpus plus the identities that produced it.
type world struct {
	owner            gonostr.SecretKey
	ownerHex         string
	repository       string
	policy           *gonostr.Event
	policyCoordinate string
	operations       []*gonostr.Event
}

// newWorld builds a repository with a real owner-signed policy.
func newWorld(t *testing.T, name string) *world {
	t.Helper()
	owner := gonostr.Generate()
	w := &world{owner: owner, ownerHex: owner.Public().Hex()}
	w.repository = manifestnostr.RepoAddress(w.ownerHex, name)

	d, err := protocol.EntityDValue(protocol.EntityPolicy, w.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: []string{w.ownerHex},
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	}
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: w.repository, ID: "current", Data: data,
	})
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: gonostr.Timestamp(5), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, d},
			{protocol.TagAddress, w.repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	if err := event.Sign(owner); err != nil {
		t.Fatal(err)
	}
	w.policy = event
	w.policyCoordinate = fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, w.ownerHex, d)
	return w
}

// publishBatch signs a nontrivial batch of operations across several tasks.
func (w *world) publishBatch(t *testing.T, tasks int) {
	t.Helper()
	createdAt := int64(10)
	for index := 0; index < tasks; index++ {
		taskID := fmt.Sprintf("task-%02d", index)
		title := w.operation(t, createdAt, taskID, protocol.OpFieldSet, "title", fmt.Sprintf("Task %02d", index))
		createdAt++
		lifecycle := w.operation(t, createdAt, taskID, protocol.OpLifecycleTransition, "",
			materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted},
			title.ID.Hex())
		createdAt++
		description := w.operation(t, createdAt, taskID, protocol.OpFieldSet, "description",
			fmt.Sprintf("Description for %02d", index), lifecycle.ID.Hex())
		createdAt++
		w.operations = append(w.operations, title, lifecycle, description)
	}
}

func (w *world) operation(t *testing.T, createdAt int64, taskID string, op protocol.OperationName, field string, value any, parents ...string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op,
		Repository: w.repository, TaskID: taskID, Policy: w.policyCoordinate,
		PolicyEventID: w.policy.ID.Hex(), Parents: append([]string(nil), parents...),
		Field: field, Value: raw,
	}
	sort.Strings(operation.Parents)
	event, err := manifestnostr.BuildManifestOperationEvent(operation, time.Unix(createdAt, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(w.owner); err != nil {
		t.Fatal(err)
	}
	return event
}

// signedEntity signs an already-built collaboration entity event as the owner.
func (w *world) signedEntity(t *testing.T, event *gonostr.Event) *gonostr.Event {
	t.Helper()
	if err := event.Sign(w.owner); err != nil {
		t.Fatal(err)
	}
	return event
}

// policyFetcher serves the owner-signed policy without a network. The loader
// still verifies everything it is handed.
type policyFetcher struct{ events []*gonostr.Event }

func (f *policyFetcher) Fetch(context.Context, []string, gonostr.Filter) ([]*gonostr.Event, error) {
	return append([]*gonostr.Event(nil), f.events...), nil
}

// workspace is one machine's local index directory plus the engine over it.
type workspace struct {
	directory string
	path      string
	store     *indexsqlite.Store
	engine    *indexer.Indexer
}

// openWorkspace opens (or creates) an index and builds an engine whose policy
// comes from the supplied fetcher, so authorization is the real one.
func openWorkspace(t *testing.T, directory string, fetcher coordination.PolicyEventFetcher, relays []string, options indexer.Options) *workspace {
	t.Helper()
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "index.db")
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatalf("open index at %s: %v", path, err)
	}
	if options.Materializer.ProtocolVersion == "" {
		options.Materializer = materializer.Config{
			ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
		}
	}
	authorizer := localindex.NewIndexedPolicyAuthorizerWithFetcher(fetcher, relays, store)
	engine, err := indexer.New(store, authorizer, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	return &workspace{directory: directory, path: path, store: store, engine: engine}
}

// close releases the handles. Journey 1 calls it to model a process exit.
func (w *workspace) close() {
	if w.store != nil {
		_ = w.store.Close()
	}
}

// ingestAll delivers a batch of signed events, attributing each to a relay.
func (w *workspace) ingestAll(t *testing.T, events []*gonostr.Event, relay string) {
	t.Helper()
	for _, event := range events {
		if _, err := w.engine.Ingest(context.Background(), envelopeFor(t, event, relay)); err != nil {
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
	}
}

func envelopeFor(t *testing.T, event *gonostr.Event, relay string) indexer.SourceEnvelope {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	stream := indexstore.RelayStreamOperations
	if int(event.Kind) == protocol.KindCollaborationEntity {
		stream = indexstore.RelayStreamEntities
	}
	return indexer.SourceEnvelope{
		Relay: relay, Event: event, Raw: raw, Encoding: indexstore.RawEncodingExactRelayWire,
		Stream: stream, FilterDigest: indexstore.DigestBytes([]byte(stream)),
		ScanGeneration: "scan-acceptance", ReceivedAt: time.Unix(1_800_000_000, 0).UTC(),
	}
}

// recordCoverage writes the per-relay coverage evidence a real scan would have
// left, so an archive taken from this workspace carries honest relay provenance.
func (w *workspace) recordCoverage(t *testing.T, repository string, relays []string, state indexstore.Completeness, reason indexstore.ReasonCode) {
	t.Helper()
	observed := time.Unix(1_800_000_100, 0).UTC()
	if err := w.store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		for _, relay := range relays {
			for _, stream := range []indexstore.RelayStream{indexstore.RelayStreamOperations, indexstore.RelayStreamEntities} {
				key := indexstore.CursorKey{
					Repository: repository, Relay: relay, Stream: stream,
					FilterDigest: indexstore.DigestBytes([]byte(stream)),
				}
				cursor := indexstore.RelayCursor{
					Key: key, BoundarySecond: 100, ScanGeneration: "scan-acceptance",
					UpperBound: 1_000, LastSuccessAt: observed,
				}
				if err := tx.PutCursor(context.Background(), cursor); err != nil {
					return err
				}
				if err := tx.PutCoverage(context.Background(), indexstore.Coverage{
					Key: key, NetworkState: state, SemanticState: state, Reason: reason,
					ScanGeneration: "scan-acceptance", UpperBound: 1_000, Cursor: cursor, ObservedAt: observed,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (w *workspace) rebuild(t *testing.T, repository string) indexer.RebuildResult {
	t.Helper()
	result, err := w.engine.RebuildRepository(context.Background(), repository, indexer.RebuildOptions{
		Mode: indexstore.RebuildAuto,
	})
	if err != nil || !result.Activated {
		t.Fatalf("rebuild %s: activated=%v err=%v", repository, result.Activated, err)
	}
	return result
}

// fingerprint is the byte-identity of one repository's projections, with
// generation-scoped metadata removed. It is the artifact every "byte-identical"
// assertion in this walk compares.
func (w *workspace) fingerprint(t *testing.T, repository string) backup.ProjectionFingerprint {
	t.Helper()
	print, err := backup.Fingerprint(context.Background(), w.store, repository)
	if err != nil {
		t.Fatalf("fingerprint %s: %v", repository, err)
	}
	if !print.Present {
		t.Fatalf("repository %s has no active projection to fingerprint", repository)
	}
	return print
}

func (w *workspace) activeGeneration(t *testing.T, repository string) string {
	t.Helper()
	var generation string
	if err := w.store.View(context.Background(), func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		generation, found, err = tx.ActiveGeneration(context.Background(), repository)
		if err == nil && !found {
			t.Fatalf("no active generation for %s", repository)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return generation
}

func (w *workspace) taskCount(t *testing.T, repository string) int {
	t.Helper()
	var count int
	if err := w.store.View(context.Background(), func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(context.Background(), repository)
		if err != nil || !found {
			return err
		}
		snapshot, err := tx.RepositoryProjectionSnapshot(context.Background(), repository, generation)
		if err != nil {
			return err
		}
		count = len(snapshot.Tasks)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

// wipe removes a workspace directory entirely and proves it is gone.
func wipe(t *testing.T, directory string) {
	t.Helper()
	if err := os.RemoveAll(directory); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("directory %s survived the wipe: %v", directory, err)
	}
}

// dereference converts signed event pointers into the values a relay serves.
func dereference(events []*gonostr.Event) []gonostr.Event {
	out := make([]gonostr.Event, 0, len(events))
	for _, event := range events {
		out = append(out, *event)
	}
	return out
}

// journey logs a heading so a passing run states what it proved rather than
// only that it passed.
func journey(t *testing.T, number int, criterion string) {
	t.Helper()
	t.Logf("journey %d: %s", number, criterion)
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func createFile(t *testing.T, path string) (*os.File, error) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.Create(path)
}

func osStat(path string) (os.FileInfo, error) { return os.Stat(path) }

func materializerConfig() materializer.Config {
	return materializer.Config{ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion}
}

func containsAll(haystack string, needles ...string) bool {
	for _, needle := range needles {
		if !strings.Contains(haystack, needle) {
			return false
		}
	}
	return true
}
