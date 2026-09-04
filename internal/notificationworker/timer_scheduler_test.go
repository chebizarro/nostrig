package notificationworker

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	intakefold "github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubTimerFacts struct {
	sources []protocol.NotificationTimerSourceV1
	inputs  map[string]notification.EvaluationInput
	current bool
}

func (f stubTimerFacts) SnapshotSLATimers(context.Context, string, string, int) ([]protocol.NotificationTimerSourceV1, error) {
	return append([]protocol.NotificationTimerSourceV1(nil), f.sources...), nil
}

func (f stubTimerFacts) BuildSLATimerEvaluationInput(_ context.Context, request TimerFactRequest) (notification.EvaluationInput, bool, error) {
	input := f.inputs[request.Source.TimerID]
	input.EvaluatedAt = request.EvaluatedAt
	return input, f.current, nil
}

func timerWorkerFixture(t *testing.T) (protocol.NotificationTimerSourceV1, notification.EvaluationInput, notification.PolicyPin) {
	t.Helper()
	owner, submitter := hex64(0xaa), hex64(0xbb)
	repository := "30617:" + owner + ":manifest"
	intake, err := protocol.IntakeRequestCoordinate(submitter, repository, hex64(0x11))
	if err != nil {
		t.Fatal(err)
	}
	source, err := protocol.CanonicalNotificationTimerSourceV1(protocol.NotificationTimerSourceV1{
		Schema: protocol.SchemaNotificationTimerSourceV1, Repository: repository, Intake: intake,
		IntakeEventID: hex64(0xcc), IntakeCreatedAt: 100, ConfigurationEventID: hex64(0xdd),
		PolicyID: "standard", Deadline: protocol.NotificationTimerResponse, DeadlineAt: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := notification.PolicyPin{Coordinate: "30910:" + owner + ":" + policyD, EventID: hex64(0xee)}
	visible := notification.Visibility{Readable: true, Complete: true}
	input := notification.EvaluationInput{
		Repository: repository, Policy: policy, EvaluatedAt: 201,
		Source: notification.SourceEvent{
			Type:    protocol.NotificationSourceIntakeSLATimer,
			EventID: source.IntakeEventID, CreatedAt: source.IntakeCreatedAt,
			Signer: submitter, ActorRoot: submitter, Authorized: true,
			Timer: &notification.IntakeSLATimerFact{Source: source, SLA: intakefold.SLAStatus{
				Applies: true, PolicyID: "standard", RespondBy: 200, ResolveBy: 300, Settled: true,
			}},
		},
		Facts: notification.Facts{Complete: true, Recipients: []notification.RecipientFacts{{
			Principal: owner, SourceVisibility: visible, CurrentVisibility: visible, VisibilityRevision: hex64(0xff),
		}}},
	}
	return source, input, policy
}

func TestSQLiteTimerStoreIsDurableAndStrictlyAfterDeadline(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "timers.sqlite")
	store, err := OpenSQLiteTimerStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	source, _, _ := timerWorkerFixture(t)
	result, err := store.Reconcile(ctx, source.Repository, "gen-1", []protocol.NotificationTimerSourceV1{source}, 150)
	if err != nil || result.Scheduled != 1 {
		t.Fatalf("reconcile=%+v err=%v", result, err)
	}
	if jobs, err := store.ClaimDue(ctx, source.Repository, "worker-1", 200, time.Second, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("timer was due at the deadline: jobs=%v err=%v", jobs, err)
	}
	jobs, err := store.ClaimDue(ctx, source.Repository, "worker-1", 201, time.Second, 10)
	if err != nil || len(jobs) != 1 || jobs[0].Source.TimerID != source.TimerID {
		t.Fatalf("strictly due jobs=%+v err=%v", jobs, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSQLiteTimerStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if jobs, err := reopened.ClaimDue(ctx, source.Repository, "worker-2", 201, time.Second, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("live lease was not durable: jobs=%v err=%v", jobs, err)
	}
	jobs, err = reopened.ClaimDue(ctx, source.Repository, "worker-2", 202, time.Second, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expired lease was not reclaimable: jobs=%v err=%v", jobs, err)
	}
	if err := reopened.Release(ctx, source.TimerID, "worker-2", TimerJobDelivered, "", 202); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteTimerStoreClaimsDueTimerOnceAcrossWorkers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "timers.sqlite")
	first, err := OpenSQLiteTimerStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := OpenSQLiteTimerStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	source, _, _ := timerWorkerFixture(t)
	if _, err := first.Reconcile(ctx, source.Repository, "gen-1", []protocol.NotificationTimerSourceV1{source}, 150); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		jobs []TimerJob
		err  error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for index, store := range []*SQLiteTimerStore{first, second} {
		worker := "worker-" + string(rune('a'+index))
		go func() {
			<-start
			jobs, err := store.ClaimDue(ctx, source.Repository, worker, 201, time.Minute, 1)
			results <- outcome{jobs: jobs, err: err}
		}()
	}
	close(start)
	claimed := 0
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		claimed += len(result.jobs)
	}
	if claimed != 1 {
		t.Fatalf("concurrent workers claimed timer %d times", claimed)
	}
}

func TestWorkerRunDueTimersFreezesAndDeliversDeterministically(t *testing.T) {
	ctx := context.Background()
	source, input, policy := timerWorkerFixture(t)
	store, err := OpenSQLiteTimerStore(ctx, filepath.Join(t.TempDir(), "timers.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	feed := newStubFeed("gen-1")
	submitter := &recordingSubmitter{}
	worker := &Worker{
		Feed: feed, Submitter: submitter, Timers: store,
		TimerFacts: stubTimerFacts{sources: []protocol.NotificationTimerSourceV1{source}, inputs: map[string]notification.EvaluationInput{source.TimerID: input}, current: true},
	}

	before, err := worker.RunDueTimers(ctx, TimerRunRequest{
		Repository: source.Repository, WorkerIdentity: "worker-1", Policy: policy, Now: time.Unix(200, 0),
	})
	if err != nil || before.Claimed != 0 || len(submitter.submitted) != 0 {
		t.Fatalf("deadline run=%+v err=%v submitted=%d", before, err, len(submitter.submitted))
	}
	after, err := worker.RunDueTimers(ctx, TimerRunRequest{
		Repository: source.Repository, WorkerIdentity: "worker-1", Policy: policy, Now: time.Unix(201, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Breaches, []string{source.TimerID}) || after.Submitted != 1 || len(submitter.submitted) != 1 {
		t.Fatalf("due run=%+v submitted=%d", after, len(submitter.submitted))
	}
	candidate := submitter.submitted[0]
	if candidate.SourceEventID != source.IntakeEventID || candidate.SourceEventID == source.TimerID {
		t.Fatalf("worker used timer digest as event provenance: %+v", candidate)
	}
	if candidate.Rule != protocol.NotificationRuleIntakeSLAResponseBreach || !strings.HasPrefix(candidate.Evidence.Pins.EvaluatorRevision, "manifest.notification-rules.v2") {
		t.Fatalf("candidate=%+v", candidate)
	}

	repeat, err := worker.RunDueTimers(ctx, TimerRunRequest{
		Repository: source.Repository, WorkerIdentity: "worker-1", Policy: policy, Now: time.Unix(201, 0),
	})
	if err != nil || repeat.Claimed != 0 || len(submitter.submitted) != 1 {
		t.Fatalf("delivered timer ran twice: repeat=%+v err=%v submitted=%d", repeat, err, len(submitter.submitted))
	}
}

func TestWorkerRetriesTheFrozenCandidateSetAfterPublicationFailure(t *testing.T) {
	ctx := context.Background()
	source, input, policy := timerWorkerFixture(t)
	path := filepath.Join(t.TempDir(), "timers.sqlite")
	store, err := OpenSQLiteTimerStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	submitter := &recordingSubmitter{err: errors.New("relay unavailable")}
	facts := &stubTimerFacts{
		sources: []protocol.NotificationTimerSourceV1{source},
		inputs:  map[string]notification.EvaluationInput{source.TimerID: input}, current: true,
	}
	worker := &Worker{Feed: newStubFeed("gen-1"), Submitter: submitter, Timers: store, TimerFacts: facts}
	request := TimerRunRequest{Repository: source.Repository, WorkerIdentity: "worker-1", Policy: policy, Now: time.Unix(201, 0)}
	if _, err := worker.RunDueTimers(ctx, request); err == nil {
		t.Fatal("publication failure was reported as success")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenSQLiteTimerStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	worker.Timers = store
	// Change the live facts after restarting the sidecar. The retry must not
	// re-evaluate: the complete candidate set was durable before publication.
	facts.inputs = nil
	submitter.err = nil
	request.Now = time.Unix(202, 0)
	result, err := worker.RunDueTimers(ctx, request)
	if err != nil || result.Submitted != 1 || !reflect.DeepEqual(result.Breaches, []string{source.TimerID}) {
		t.Fatalf("frozen retry=%+v err=%v", result, err)
	}
}

func TestWorkerLeavesUnsettledSLATimerBlocked(t *testing.T) {
	ctx := context.Background()
	source, input, policy := timerWorkerFixture(t)
	input.Source.Timer.SLA.Settled = false
	store, err := OpenSQLiteTimerStore(ctx, filepath.Join(t.TempDir(), "timers.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	worker := &Worker{
		Feed: newStubFeed("gen-1"), Submitter: &recordingSubmitter{}, Timers: store,
		TimerFacts: stubTimerFacts{sources: []protocol.NotificationTimerSourceV1{source}, inputs: map[string]notification.EvaluationInput{source.TimerID: input}, current: true},
	}
	result, err := worker.RunDueTimers(ctx, TimerRunRequest{
		Repository: source.Repository, WorkerIdentity: "worker-1", Policy: policy, Now: time.Unix(201, 0),
	})
	if err != nil || result.Blocked != 1 || result.Submitted != 0 {
		t.Fatalf("unsettled run=%+v err=%v", result, err)
	}
}
