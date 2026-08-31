package hygiene

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const fakeRepository = "30617:owner:manifest/hygiene"

// fakeStore is a deterministic in-memory ReadTx source. It exists so service
// rules can be exercised at every timestamp and status boundary without
// building a full relay ingest fixture; SQL behaviour is proven separately by
// the indexstore conformance suite.
type fakeStore struct {
	generationID string
	status       indexstore.GenerationStatus
	missing      bool
	tasks        []indexstore.TaskRecord
	activity     []indexstore.TaskActivityRecord
	coverage     []indexstore.Coverage
	gaps         []indexstore.CoverageGap
	activityErr  error
	// views counts read transactions so callers that must share exactly one
	// snapshot can prove it.
	views int
}

func (s *fakeStore) SchemaVersion(context.Context) (int, error) { return 7, nil }
func (s *fakeStore) Close() error                               { return nil }
func (s *fakeStore) Write(context.Context, func(indexstore.WriteTx) error) error {
	return errors.New("hygiene must never write")
}
func (s *fakeStore) View(ctx context.Context, fn func(indexstore.ReadTx) error) error {
	s.views++
	return fn(&fakeReadTx{store: s})
}

type fakeReadTx struct {
	indexstore.ReadTx
	store *fakeStore
}

func (r *fakeReadTx) ActiveGeneration(context.Context, string) (string, bool, error) {
	if r.store.missing {
		return "", false, nil
	}
	return r.store.generationID, true, nil
}

func (r *fakeReadTx) Generation(_ context.Context, repository, generationID string) (indexstore.GenerationRecord, bool, error) {
	status := r.store.status
	if status == "" {
		status = indexstore.GenerationActive
	}
	return indexstore.GenerationRecord{Repository: repository, GenerationID: generationID, Status: status,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(generationID))}, true, nil
}

func (r *fakeReadTx) RepositoryProjectionSnapshot(_ context.Context, repository, generationID string) (indexstore.RepositoryProjectionSnapshot, error) {
	return indexstore.RepositoryProjectionSnapshot{Repository: repository, GenerationID: generationID,
		Tasks: r.store.tasks, Memories: []indexstore.MemoryRecord{}, Dependencies: []indexstore.DependencyRecord{}}, nil
}

func (r *fakeReadTx) ListTaskActivity(_ context.Context, _, _ string, limit int) ([]indexstore.TaskActivityRecord, error) {
	if r.store.activityErr != nil {
		return nil, r.store.activityErr
	}
	if len(r.store.activity) > limit {
		return nil, indexstore.ErrHygieneScanLimit
	}
	return r.store.activity, nil
}

func (r *fakeReadTx) Coverage(context.Context, string) ([]indexstore.Coverage, error) {
	return r.store.coverage, nil
}

func (r *fakeReadTx) OpenGaps(context.Context, string) ([]indexstore.CoverageGap, error) {
	return r.store.gaps, nil
}

// completeCoverage is the only fixture that yields authoritative evidence.
func completeCoverage() []indexstore.Coverage {
	key := indexstore.CursorKey{Relay: "wss://relay.example", Repository: fakeRepository,
		Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("filter"))}
	return []indexstore.Coverage{{Key: key, NetworkState: indexstore.CompletenessComplete,
		SemanticState: indexstore.CompletenessComplete, ScanGeneration: "scan-1",
		Cursor:     indexstore.RelayCursor{Key: key, ScanGeneration: "scan-1", LastSuccessAt: time.Unix(1, 0).UTC()},
		ObservedAt: time.Unix(1, 0).UTC()}}
}

// fixtureTask couples a canonical task state with its accepted-operation fact.
type fixtureTask struct {
	State       protocol.TaskStateV3
	OperationAt *int64
}

func newFakeStore(t *testing.T, fixtures ...fixtureTask) *fakeStore {
	t.Helper()
	store := &fakeStore{generationID: "generation-1", coverage: completeCoverage(),
		tasks: []indexstore.TaskRecord{}, activity: []indexstore.TaskActivityRecord{}, gaps: []indexstore.CoverageGap{}}
	// The real store returns both slices ordered by task ID; the fake must not
	// let a test accidentally depend on declaration order.
	sort.SliceStable(fixtures, func(i, j int) bool { return fixtures[i].State.ID < fixtures[j].State.ID })
	for _, fixture := range fixtures {
		state := fixture.State
		state.Repository = fakeRepository
		checkpoint := protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: fakeRepository,
			ProtocolVersion: "3", MaterializerVersion: "hygiene-test", Task: state}
		body, err := json.Marshal(checkpoint)
		if err != nil {
			t.Fatal(err)
		}
		record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
			Key: indexstore.TaskKey{Repository: fakeRepository, TaskID: state.ID}, ProjectionGeneration: store.generationID,
			CheckpointJSON: body, MaterializerCompleteness: indexstore.CompletenessComplete,
			ProtocolVersion: "3", MaterializerVersion: "hygiene-test"})
		if err != nil {
			t.Fatal(err)
		}
		store.tasks = append(store.tasks, record)
		store.activity = append(store.activity, indexstore.TaskActivityRecord{
			TaskKey: record.Key, ProjectionRevision: record.ProjectionRevision,
			LatestAppliedOperationAt: fixture.OperationAt})
	}
	return store
}

func seconds(value int64) *int64 { return &value }
