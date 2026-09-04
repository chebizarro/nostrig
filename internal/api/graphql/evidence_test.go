package graphql

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// A result that spans two generations is not a slightly stale result: it is two
// answers spliced together. The guard discards it rather than qualifying it.
func TestGenerationChangeDuringAReadDiscardsTheResult(t *testing.T) {
	f := newFixture(t, false)
	guard := ReadConsistencyGuard{Store: f.store}
	ctx := context.Background()
	snapshot, err := guard.Begin(ctx, f.repository)
	if err != nil {
		t.Fatal(err)
	}
	f.activateGeneration("generation-b")
	_, err = guard.Finish(ctx, snapshot, ResultEvidence{GenerationID: snapshot.GenerationID})
	assertAPICode(t, err, CodeStaleIndexSnapshot)

	// A landed service that names a generation other than the observed one is
	// refused for the same reason, without a second store read.
	fresh, err := guard.Begin(ctx, f.repository)
	if err != nil {
		t.Fatal(err)
	}
	_, err = guard.Finish(ctx, fresh, ResultEvidence{GenerationID: "generation-a"})
	assertAPICode(t, err, CodeStaleIndexSnapshot)
}

// The same rule holds end to end: a query that begins against one generation
// and finishes against another returns no data.
func TestQueryRefusesWhenTheGenerationMovesUnderIt(t *testing.T) {
	f := newFixture(t, false)
	swapping := &swapReads{fixture: f, inner: f.server.deps.Reads, generation: "generation-c"}
	server, err := NewServer(Dependencies{
		Store: f.store, Reads: swapping, Authorizer: f.server.deps.Authorizer, Now: f.server.deps.Now,
	}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	f.server = server
	codes := f.execErrors(t, fmt.Sprintf(`{ tasks(repository:%q) { tasks { id } } }`, f.repository), nil)
	if len(codes) != 1 || codes[0] != CodeStaleIndexSnapshot {
		t.Fatalf("a query that spanned a generation change returned %v", codes)
	}
}

// A generation with no record cannot prove which durable input set it was built
// from. Reporting the data with a blank digest would be a provenance claim this
// service cannot make.
func TestMissingGenerationRecordIsAnIntegrityRefusal(t *testing.T) {
	f := newFixture(t, false)
	snapshot := IndexSnapshotV1{
		Repository: f.repository, GenerationID: f.generation,
		Coverage: indexstore.CompletenessComplete, RecordFound: false,
	}
	evidence, err := renderEvidence(snapshot, ResultEvidence{})
	assertAPICode(t, err, CodeIntegrityViolation)
	if evidence.Authoritative {
		t.Fatal("evidence with no generation record must never be authoritative")
	}
}

// Completeness merges toward the weaker qualification: a service that reports a
// bounded answer must not be rendered beside repository coverage claiming the
// read was settled.
func TestCompletenessMergesTowardTheWeakerQualification(t *testing.T) {
	snapshot := IndexSnapshotV1{
		Repository: "repo", GenerationID: "g", RecordFound: true,
		Coverage: indexstore.CompletenessComplete,
		Record:   indexstore.GenerationRecord{InputSetDigest: "digest", Status: indexstore.GenerationActive},
	}
	evidence, err := renderEvidence(snapshot, ResultEvidence{
		Completeness: indexstore.CompletenessBoundedIncomplete, AuthoritativeKnown: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if evidence.Completeness != string(indexstore.CompletenessBoundedIncomplete) || evidence.Authoritative {
		t.Fatalf("merged evidence = %+v", evidence)
	}
	settled, err := renderEvidence(snapshot, ResultEvidence{
		Completeness: indexstore.CompletenessComplete, Authoritative: true, AuthoritativeKnown: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !settled.Authoritative || settled.IndexRevision != settled.GenerationID {
		t.Fatalf("settled evidence = %+v", settled)
	}
}

// A repository with no active generation is unavailable rather than empty.
func TestRepositoryWithoutAnActiveGenerationIsUnavailable(t *testing.T) {
	f := newFixture(t, false)
	_, err := ReadConsistencyGuard{Store: f.store}.Begin(context.Background(), "30617:"+fixtureOwner+":other")
	assertAPICode(t, err, CodeUnavailable)
}

// swapReads activates a new generation immediately after the landed service has
// answered. It is the narrowest reproduction of a rebuild landing between a
// resolver's first and second observation of the active generation.
type swapReads struct {
	fixture    *fixture
	inner      ProjectedReads
	generation string
	swapped    bool
}

func (s *swapReads) Execute(ctx context.Context, request taskfabric.ProjectedReadRequest) (any, error) {
	result, err := s.inner.Execute(ctx, request)
	if !s.swapped {
		s.swapped = true
		s.fixture.activateGeneration(s.generation)
	}
	return result, err
}

func (f *fixture) activateGeneration(id string) {
	f.t.Helper()
	ctx := context.Background()
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: f.repository, GenerationID: id, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(id)),
			StartedAt: time.Unix(fixtureAt, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, f.repository, id, f.generation)
	}); err != nil {
		f.t.Fatal(err)
	}
	f.generation = id
}

func assertAPICode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a %s refusal", want)
	}
	classified := classify(err)
	if classified.Code != want {
		t.Fatalf("code = %q, want %q (%v)", classified.Code, want, err)
	}
}
