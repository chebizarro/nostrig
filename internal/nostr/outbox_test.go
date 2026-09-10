package nostr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
)

func TestEntityPublicationStageRequiresOperationAndExcludesTaskProjection(t *testing.T) {
	operation := gonostr.Event{ID: gonostr.ID{1}}
	entity := gonostr.Event{ID: gonostr.ID{2}}
	memoryBundle := []SignedPublication{
		{Stage: PublicationStageEntity, DependsOnStage: PublicationStageOperation, Event: entity},
		{Stage: PublicationStageOperation, Event: operation},
	}
	if err := validateAndSortPublications(memoryBundle); err != nil {
		t.Fatalf("valid memory publication bundle rejected: %v", err)
	}
	if memoryBundle[0].Stage != PublicationStageOperation || memoryBundle[1].Stage != PublicationStageEntity {
		t.Fatalf("memory stages not ordered: %#v", memoryBundle)
	}
	invalid := append(append([]SignedPublication(nil), memoryBundle...), SignedPublication{
		Stage: PublicationStageCheckpoint, DependsOnStage: PublicationStageOperation, Event: gonostr.Event{ID: gonostr.ID{3}},
	})
	if err := validateAndSortPublications(invalid); err == nil {
		t.Fatal("bundle containing both entity and checkpoint was accepted")
	}
}

type outboxTestSigner struct{}

func (outboxTestSigner) SignEvent(_ context.Context, event *gonostr.Event) error {
	// Avoid the dependency's unsafe optimized serializer in race/checkptr tests.
	digest := sha256.Sum256([]byte(strconv.Itoa(int(event.Kind)) + "|" + strconv.FormatInt(int64(event.CreatedAt), 10) + "|" + event.Content))
	event.ID = gonostr.ID(digest)
	return nil
}

type outboxTestTransport struct {
	mu       sync.Mutex
	failures map[string]error
	calls    map[string]int
}

type timeoutTransport struct{}

func (timeoutTransport) Publish(ctx context.Context, _ string, _ gonostr.Event) error {
	<-ctx.Done()
	return ctx.Err()
}

func (t *outboxTestTransport) Publish(_ context.Context, relayURL string, _ gonostr.Event) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.calls == nil {
		t.calls = make(map[string]int)
	}
	t.calls[relayURL]++
	return t.failures[relayURL]
}

func (t *outboxTestTransport) setFailure(relayURL string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.failures == nil {
		t.failures = make(map[string]error)
	}
	t.failures[relayURL] = err
}

func (t *outboxTestTransport) callCount(relayURL string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls[relayURL]
}

func newTestReliablePublisher(t *testing.T, path string, clock *time.Time, transport RelayTransport, required, mirrors []string, quorum int) *ReliablePublisher {
	t.Helper()
	publisher, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays:      required,
		MirrorRelays:        mirrors,
		AckQuorum:           quorum,
		OutboxPath:          path,
		PublishTimeout:      time.Second,
		BaseBackoff:         time.Second,
		MaxBackoff:          time.Minute,
		MaxAttempts:         3,
		CircuitFailureLimit: 10,
		transport:           transport,
		now:                 func() time.Time { return *clock },
		jitter:              func() float64 { return 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	return publisher
}

func TestReliablePublisherMirrorFailureDoesNotBlockQuorumAndRecoverySkipsAcknowledgedRelays(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	path := filepath.Join(t.TempDir(), "state", "outbox.json")
	transport := &outboxTestTransport{failures: map[string]error{"wss://mirror": errors.New("mirror unavailable")}}
	publisher := newTestReliablePublisher(t, path, &now, transport, []string{"wss://ledger-1", "wss://ledger-2"}, []string{"wss://mirror"}, 2)
	event := &gonostr.Event{Kind: 30900, CreatedAt: 100, Content: "state"}

	reports, err := publisher.PublishWithReport(context.Background(), outboxTestSigner{}, []*gonostr.Event{event})
	if err != nil {
		t.Fatalf("mirror failure blocked required quorum: %v", err)
	}
	if len(reports) != 1 || !reports[0].QuorumReached || !reports[0].Queued || reports[0].RequiredAcks != 2 {
		t.Fatalf("unexpected publication report: %#v", reports)
	}
	entries, err := publisher.store.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("failed mirror should remain queued: entries=%#v err=%v", entries, err)
	}
	snapshot, err := publisher.Snapshot()
	if err != nil || snapshot.QueueDepth != 1 || snapshot.PublishedTotal != 1 || snapshot.LastPublished.ID != event.ID.Hex() {
		t.Fatalf("unexpected publication snapshot: snapshot=%#v err=%v", snapshot, err)
	}

	transport.setFailure("wss://mirror", nil)
	now = now.Add(2 * time.Second)
	if _, err := publisher.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	entries, err = publisher.store.List()
	if err != nil || len(entries) != 0 {
		t.Fatalf("recovered mirror should drain outbox: entries=%#v err=%v", entries, err)
	}
	if got := transport.callCount("wss://ledger-1"); got != 1 {
		t.Fatalf("acknowledged ledger relay retried %d times", got)
	}
	if got := transport.callCount("wss://ledger-2"); got != 1 {
		t.Fatalf("acknowledged ledger relay retried %d times", got)
	}
	if got := transport.callCount("wss://mirror"); got != 2 {
		t.Fatalf("mirror attempts=%d, want 2", got)
	}
	snapshot, err = publisher.Snapshot()
	if err != nil || snapshot.QueueDepth != 0 || snapshot.RetryTotal != 1 {
		t.Fatalf("unexpected recovery snapshot: snapshot=%#v err=%v", snapshot, err)
	}
}

func TestReliablePublisherSubQuorumRemainsQueued(t *testing.T) {
	now := time.Unix(200, 0).UTC()
	path := filepath.Join(t.TempDir(), "outbox.json")
	transport := &outboxTestTransport{failures: map[string]error{"wss://ledger-2": errors.New("down")}}
	publisher := newTestReliablePublisher(t, path, &now, transport, []string{"wss://ledger-1", "wss://ledger-2"}, nil, 2)

	reports, err := publisher.PublishWithReport(context.Background(), outboxTestSigner{}, []*gonostr.Event{{Kind: 30900, CreatedAt: 200, Content: "state"}})
	var quorumErr *QuorumError
	if !errors.As(err, &quorumErr) {
		t.Fatalf("expected quorum error, got reports=%#v err=%v", reports, err)
	}
	if len(reports) != 1 || reports[0].QuorumReached || reports[0].RequiredAcks != 1 {
		t.Fatalf("unexpected sub-quorum report: %#v", reports)
	}
	entries, err := publisher.store.List()
	if err != nil || len(entries) != 1 || entries[0].QuorumReached {
		t.Fatalf("sub-quorum event was not durably queued: entries=%#v err=%v", entries, err)
	}
}

func TestReliablePublisherRestartDrainsOnlyMissingRelay(t *testing.T) {
	now := time.Unix(300, 0).UTC()
	path := filepath.Join(t.TempDir(), "outbox.json")
	firstTransport := &outboxTestTransport{failures: map[string]error{"wss://ledger-2": errors.New("down")}}
	first := newTestReliablePublisher(t, path, &now, firstTransport, []string{"wss://ledger-1", "wss://ledger-2"}, nil, 2)
	event, err := BuildTaskStateEvent(&beadspb.Issue{Id: "task-restart", Title: "survive relay failure", Status: beadspb.Status_STATUS_OPEN}, strings.Repeat("0", 63)+"1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.PublishWithReport(context.Background(), outboxTestSigner{}, []*gonostr.Event{event}); err == nil {
		t.Fatal("expected initial sub-quorum error")
	}
	eventID := event.ID.Hex()
	first.Close()

	now = now.Add(2 * time.Second)
	secondTransport := &outboxTestTransport{failures: map[string]error{}}
	second := newTestReliablePublisher(t, path, &now, secondTransport, []string{"wss://ledger-1", "wss://ledger-2"}, nil, 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- second.Run(ctx) }()
	deadline := time.Now().Add(time.Second)
	for secondTransport.callCount("wss://ledger-2") == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("outbox worker stopped with %v", err)
	}
	entries, err := second.store.List()
	if err != nil || len(entries) != 0 {
		t.Fatalf("restart did not drain outbox: entries=%#v err=%v", entries, err)
	}
	if got := secondTransport.callCount("wss://ledger-1"); got != 0 {
		t.Fatalf("restart retried already acknowledged relay %d times", got)
	}
	if got := secondTransport.callCount("wss://ledger-2"); got != 1 {
		t.Fatalf("restart missing-relay attempts=%d, want 1", got)
	}
	if event.ID.Hex() != eventID {
		t.Fatalf("logical event id changed across recovery: got %s want %s", event.ID.Hex(), eventID)
	}
}

func TestReliablePublisherTimeoutDeadLettersAndOperatorRetryResetsState(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "outbox.json")
	publisher, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays:      []string{"wss://slow"},
		AckQuorum:           1,
		OutboxPath:          path,
		PublishTimeout:      5 * time.Millisecond,
		BaseBackoff:         time.Second,
		MaxBackoff:          time.Second,
		MaxAttempts:         1,
		CircuitFailureLimit: 1,
		transport:           timeoutTransport{},
		now:                 func() time.Time { return now },
		jitter:              func() float64 { return 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	event := &gonostr.Event{Kind: 30900, CreatedAt: gonostr.Timestamp(now.Unix()), Content: "timeout"}
	reports, err := publisher.PublishWithReport(context.Background(), outboxTestSigner{}, []*gonostr.Event{event})
	if err == nil || len(reports) != 1 || !reports[0].DeadLetter || len(reports[0].Results) != 1 {
		t.Fatalf("timeout was not reported as dead letter: reports=%#v err=%v", reports, err)
	}
	if !strings.Contains(reports[0].Results[0].Error, "deadline exceeded") {
		t.Fatalf("timeout result missing deadline: %#v", reports[0].Results[0])
	}
	dead, err := publisher.store.DeadLetters()
	if err != nil || len(dead) != 1 {
		t.Fatalf("dead-letter list=%#v err=%v", dead, err)
	}
	snapshot, err := publisher.Snapshot()
	if err != nil || snapshot.DeadLetters != 1 || snapshot.DeadLetterTotal != 1 {
		t.Fatalf("unexpected dead-letter snapshot: snapshot=%#v err=%v", snapshot, err)
	}
	count, err := publisher.store.Retry(event.ID.Hex())
	if err != nil || count != 1 {
		t.Fatalf("retry count=%d err=%v", count, err)
	}
	entries, err := publisher.store.List()
	if err != nil || len(entries) != 1 || entries[0].State != OutboxPending || entries[0].Deliveries[0].Attempts != 0 || entries[0].Deliveries[0].DeadLetter {
		t.Fatalf("retry did not reset dead letter: entries=%#v err=%v", entries, err)
	}
}

func TestReliablePublisherRespectsMaxAttemptsAndDeadLettersAfterExhaustion(t *testing.T) {
	clock := time.Unix(100, 0).UTC()
	clockPtr := &clock
	path := filepath.Join(t.TempDir(), "outbox.json")
	advance := func(d time.Duration) { *clockPtr = clockPtr.Add(d) }
	publisher, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays:      []string{"wss://failing"},
		AckQuorum:           1,
		OutboxPath:          path,
		PublishTimeout:      5 * time.Millisecond,
		BaseBackoff:         time.Second,
		MaxBackoff:          time.Second,
		MaxAttempts:         3,
		CircuitFailureLimit: 999,
		transport:           timeoutTransport{},
		now:                 func() time.Time { return *clockPtr },
		jitter:              func() float64 { return 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	event := &gonostr.Event{Kind: 30900, CreatedAt: gonostr.Timestamp(clock.Unix()), Content: "persistent"}
	reports, err := publisher.PublishWithReport(context.Background(), outboxTestSigner{}, []*gonostr.Event{event})
	var quorumErr *QuorumError
	if !errors.As(err, &quorumErr) || reports[0].DeadLetter || reports[0].RequiredAcks != 0 {
		t.Fatalf("first attempt should not dead-letter: reports=%#v err=%v", reports, err)
	}
	snapshot, err := publisher.Snapshot()
	if err != nil || snapshot.DeadLetters != 0 {
		t.Fatalf("deathless snapshot=%#v err=%v", snapshot, err)
	}

	advance(2 * time.Second)
	if _, err := publisher.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapshot, err = publisher.Snapshot()
	if err != nil || snapshot.DeadLetters != 0 {
		t.Fatalf("second attempt snapshot=%#v err=%v", snapshot, err)
	}

	advance(2 * time.Second)
	if _, err := publisher.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	entries, err := publisher.store.List()
	if err != nil || len(entries) != 1 || entries[0].Deliveries[0].Attempts != 3 {
		t.Fatalf("expected 3 attempts: entries=%#v err=%v", entries, err)
	}
	snapshot, err = publisher.Snapshot()
	if err != nil || snapshot.DeadLetters != 1 || snapshot.DeadLetterTotal != 1 {
		t.Fatalf("dead-letter snapshot=%#v err=%v", snapshot, err)
	}
	dead, err := publisher.store.DeadLetters()
	if err != nil || len(dead) != 1 {
		t.Fatalf("dead-letter list=%#v err=%v", dead, err)
	}
}

type orderedBundleTransport struct {
	mu       sync.Mutex
	failures map[string]error
	calls    []string
}

func (t *orderedBundleTransport) Publish(_ context.Context, _ string, event gonostr.Event) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := event.ID.Hex()
	t.calls = append(t.calls, id)
	return t.failures[id]
}

func (t *orderedBundleTransport) setFailure(id string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.failures == nil {
		t.failures = map[string]error{}
	}
	t.failures[id] = err
}

func (t *orderedBundleTransport) eventCalls() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.calls...)
}

func testSignedBundle() SignedPublicationBundle {
	event := func(id int) gonostr.Event {
		return gonostr.Event{ID: numberedID(id), Kind: 30900, CreatedAt: 700, Content: strconv.Itoa(id)}
	}
	return SignedPublicationBundle{BundleID: "bundle-1", Events: []SignedPublication{
		{Stage: PublicationStageAuxiliary, Ordinal: 0, DependsOnStage: PublicationStageCompatibility, Event: event(704)},
		{Stage: PublicationStageCompatibility, Ordinal: 0, DependsOnStage: PublicationStageCheckpoint, Event: event(703)},
		{Stage: PublicationStageOperation, Ordinal: 1, Event: event(701)},
		{Stage: PublicationStageCheckpoint, Ordinal: 0, DependsOnStage: PublicationStageOperation, Event: event(702)},
		{Stage: PublicationStageOperation, Ordinal: 0, Event: event(700)},
	}}
}

func advanceBundleToCompletion(t *testing.T, publisher *ReliablePublisher, bundleID string) *BundleReport {
	t.Helper()
	for attempt := 0; attempt < 8; attempt++ {
		report, err := publisher.BundleStatus(bundleID)
		if err != nil {
			t.Fatal(err)
		}
		if report.RequiredStagesQuorum {
			return report
		}
		report, err = publisher.AdvanceBundle(context.Background(), bundleID)
		if err != nil {
			t.Fatal(err)
		}
		if report.RequiredStagesQuorum {
			return report
		}
	}
	t.Fatalf("bundle %s did not complete", bundleID)
	return nil
}

func TestOrderedBundleRestartResumesAtFirstMissingQuorum(t *testing.T) {
	now := time.Unix(700, 0).UTC()
	path := filepath.Join(t.TempDir(), "outbox.json")
	bundle := testSignedBundle()
	blockedID := numberedID(701).Hex()
	firstTransport := &orderedBundleTransport{failures: map[string]error{blockedID: errors.New("operation blocked")}}
	first := newTestReliablePublisher(t, path, &now, firstTransport, []string{"wss://ledger"}, nil, 1)
	report, err := first.EnqueueSignedBundle(context.Background(), bundle)
	if err != nil {
		t.Fatal(err)
	}
	if report.OperationsQuorum || report.CheckpointQuorum {
		t.Fatalf("later stage crossed failed operation: %#v", report)
	}
	if got, want := firstTransport.eventCalls(), []string{numberedID(700).Hex(), blockedID}; !slices.Equal(got, want) {
		t.Fatalf("initial order=%v want %v", got, want)
	}
	first.Close()

	now = now.Add(2 * time.Second)
	secondTransport := &orderedBundleTransport{failures: map[string]error{}}
	second := newTestReliablePublisher(t, path, &now, secondTransport, []string{"wss://ledger"}, nil, 1)
	report = advanceBundleToCompletion(t, second, bundle.BundleID)
	if got, want := secondTransport.eventCalls(), []string{blockedID, numberedID(702).Hex(), numberedID(703).Hex(), numberedID(704).Hex()}; !slices.Equal(got, want) {
		t.Fatalf("restart order=%v want %v", got, want)
	}
	if entries, err := second.store.List(); err != nil || len(entries) != 0 {
		t.Fatalf("fully delivered entries remained: entries=%v err=%v", entries, err)
	}
	status, err := second.BundleStatus(bundle.BundleID)
	if err != nil || !status.RequiredStagesQuorum || len(status.Slots) != 5 {
		t.Fatalf("retained receipt missing: status=%#v err=%v", status, err)
	}
	if err := second.ReleaseBundle(bundle.BundleID); err != nil {
		t.Fatal(err)
	}
	if err := second.ReleaseBundle(bundle.BundleID); err != nil {
		t.Fatalf("repeated bundle release was not idempotent: %v", err)
	}
	if _, err := second.BundleStatus(bundle.BundleID); err == nil {
		t.Fatal("released bundle receipt still exists")
	}
}

func TestOrderedBundleRestartAtEveryPublicationBoundary(t *testing.T) {
	orderedIDs := []string{numberedID(700).Hex(), numberedID(701).Hex(), numberedID(702).Hex(), numberedID(703).Hex(), numberedID(704).Hex()}
	for blockedAt, blockedID := range orderedIDs {
		t.Run(strconv.Itoa(blockedAt), func(t *testing.T) {
			now := time.Unix(750, 0).UTC()
			path := filepath.Join(t.TempDir(), "outbox.json")
			firstTransport := &orderedBundleTransport{failures: map[string]error{blockedID: errors.New("crash boundary")}}
			first := newTestReliablePublisher(t, path, &now, firstTransport, []string{"wss://ledger"}, nil, 1)
			if _, err := first.EnqueueSignedBundle(context.Background(), testSignedBundle()); err != nil {
				t.Fatal(err)
			}
			for len(firstTransport.eventCalls()) <= blockedAt {
				if _, err := first.AdvanceBundle(context.Background(), "bundle-1"); err != nil {
					t.Fatal(err)
				}
			}
			if got, want := firstTransport.eventCalls(), orderedIDs[:blockedAt+1]; !slices.Equal(got, want) {
				t.Fatalf("before restart=%v want %v", got, want)
			}
			first.Close()
			now = now.Add(2 * time.Second)
			secondTransport := &orderedBundleTransport{failures: map[string]error{}}
			second := newTestReliablePublisher(t, path, &now, secondTransport, []string{"wss://ledger"}, nil, 1)
			report := advanceBundleToCompletion(t, second, "bundle-1")
			if !report.RequiredStagesQuorum {
				t.Fatalf("restart status=%#v", report)
			}
			if got, want := secondTransport.eventCalls(), orderedIDs[blockedAt:]; !slices.Equal(got, want) {
				t.Fatalf("after restart=%v want %v", got, want)
			}
		})
	}
}

func TestOrderedBundleDeadLetterRetryPreservesStageOrder(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "outbox.json")
	blockedID := numberedID(700).Hex()
	transport := &orderedBundleTransport{failures: map[string]error{blockedID: errors.New("down")}}
	publisher, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays: []string{"wss://ledger"}, AckQuorum: 1, OutboxPath: path,
		PublishTimeout: time.Second, BaseBackoff: time.Second, MaxBackoff: time.Second, MaxAttempts: 1,
		CircuitFailureLimit: 10, transport: transport, now: func() time.Time { return now }, jitter: func() float64 { return 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	if _, err := publisher.EnqueueSignedBundle(context.Background(), testSignedBundle()); err != nil {
		t.Fatal(err)
	}
	dead, err := publisher.store.DeadLetters()
	if err != nil || len(dead) != 1 || dead[0].ID != blockedID {
		t.Fatalf("operation was not dead-lettered: dead=%#v err=%v", dead, err)
	}
	if got := transport.eventCalls(); !slices.Equal(got, []string{blockedID}) {
		t.Fatalf("later stage crossed dead letter: %v", got)
	}
	transport.setFailure(blockedID, nil)
	if count, err := publisher.store.Retry(blockedID); err != nil || count != 1 {
		t.Fatalf("retry: count=%d err=%v", count, err)
	}
	now = now.Add(2 * time.Second)
	report := advanceBundleToCompletion(t, publisher, "bundle-1")
	if !report.RequiredStagesQuorum {
		t.Fatalf("recovery: status=%#v", report)
	}
	if got, want := transport.eventCalls(), []string{blockedID, blockedID, numberedID(701).Hex(), numberedID(702).Hex(), numberedID(703).Hex(), numberedID(704).Hex()}; !slices.Equal(got, want) {
		t.Fatalf("retry order=%v want %v", got, want)
	}
}

func TestOrderedBundleDrainCannotUnlockMaterializerGatedStages(t *testing.T) {
	now := time.Unix(790, 0).UTC()
	transport := &orderedBundleTransport{}
	publisher := newTestReliablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"), &now, transport, []string{"wss://ledger"}, nil, 1)
	report, err := publisher.EnqueueSignedBundle(context.Background(), testSignedBundle())
	if err != nil || !report.OperationsQuorum {
		t.Fatalf("enqueue report=%#v err=%v", report, err)
	}
	for range 3 {
		if _, err := publisher.DrainOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	report, err = publisher.BundleStatus("bundle-1")
	if err != nil {
		t.Fatal(err)
	}
	if report.EnabledStage != PublicationStageOperation || report.CheckpointQuorum || report.CompatibilityQuorum || report.AuxiliaryQuorum {
		t.Fatalf("background drain crossed explicit phase gate: %#v", report)
	}
	if got, want := transport.eventCalls(), []string{numberedID(700).Hex(), numberedID(701).Hex()}; !slices.Equal(got, want) {
		t.Fatalf("background calls=%v want=%v", got, want)
	}
}

func TestOrderedAuxiliaryOnlyBundleIsDurableAndReleasable(t *testing.T) {
	now := time.Unix(795, 0).UTC()
	transport := &orderedBundleTransport{}
	publisher := newTestReliablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"), &now, transport, []string{"wss://ledger"}, nil, 1)
	event := gonostr.Event{ID: numberedID(799), Kind: 30001, CreatedAt: 795, Content: "queue"}
	report, err := publisher.EnqueueSignedBundle(context.Background(), SignedPublicationBundle{BundleID: "queue-bundle", Events: []SignedPublication{{Stage: PublicationStageAuxiliary, Event: event}}})
	if err != nil || !report.RequiredStagesQuorum || !report.AuxiliaryQuorum {
		t.Fatalf("auxiliary-only report=%#v err=%v", report, err)
	}
	if !report.OperationsQuorum || !report.CheckpointQuorum || !report.CompatibilityQuorum {
		t.Fatalf("absent stages gated auxiliary-only bundle: %#v", report)
	}
	if err := publisher.ReleaseBundle("queue-bundle"); err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.BundleStatus("queue-bundle"); err == nil {
		t.Fatal("released auxiliary-only receipt remained")
	}
}

func TestOrderedBundleRejectsGraphAndIdentityCollisions(t *testing.T) {
	now := time.Unix(800, 0).UTC()
	publisher := newTestReliablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"), &now, &orderedBundleTransport{}, []string{"wss://ledger"}, nil, 1)
	invalid := testSignedBundle()
	invalid.BundleID = "invalid"
	invalid.Events[0].DependsOnStage = PublicationStageCheckpoint
	if _, err := publisher.EnqueueSignedBundle(context.Background(), invalid); err == nil {
		t.Fatal("invalid dependency graph was accepted")
	}

	transport := &orderedBundleTransport{failures: map[string]error{numberedID(700).Hex(): errors.New("hold")}}
	publisher.transport = transport
	bundle := testSignedBundle()
	if _, err := publisher.EnqueueSignedBundle(context.Background(), bundle); err != nil {
		t.Fatal(err)
	}
	changedSlot := testSignedBundle()
	changedSlot.Events[4].Event.Content = "different signed bytes"
	if _, err := publisher.EnqueueSignedBundle(context.Background(), changedSlot); err == nil {
		t.Fatal("duplicate bundle slot with different bytes was accepted")
	}
	other := testSignedBundle()
	other.BundleID = "bundle-2"
	other.Events[4].Event.Content = "different signed bytes"
	if _, err := publisher.EnqueueSignedBundle(context.Background(), other); err == nil || !strings.Contains(err.Error(), "event ID") {
		t.Fatalf("event ID digest collision was accepted: %v", err)
	}
}

func TestOutboxV1MigratesEntriesWithoutLosingDeliveryState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outbox.json")
	now := time.Unix(900, 0).UTC()
	event := gonostr.Event{ID: numberedID(900), Kind: 30900, CreatedAt: 900}
	raw := fmt.Sprintf(`{"version":1,"entries":[{"id":%q,"event":%s,"quorum":2,"state":"pending","created_at":%q,"updated_at":%q,"deliveries":[{"url":"wss://one","required":true,"acknowledged":true,"attempts":2},{"url":"wss://two","required":true,"attempts":1}]}]}`,
		event.ID.Hex(), mustJSON(t, event), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenOutbox(path)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 1 || entries[0].BundleID != "" || entries[0].Deliveries[0].Attempts != 2 || !entries[0].Deliveries[0].Acknowledged || entries[0].EventDigest == "" {
		t.Fatalf("v1 migration lost state: entries=%#v err=%v", entries, err)
	}
	var disk map[string]any
	data, _ := os.ReadFile(path)
	if json.Unmarshal(data, &disk) != nil || disk["version"] != float64(2) {
		t.Fatalf("outbox version was not migrated: %s", data)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestReliablePublisherCircuitBreakerSkipsUnhealthyRelayUntilCooldown(t *testing.T) {
	now := time.Unix(400, 0).UTC()
	path := filepath.Join(t.TempDir(), "outbox.json")
	transport := &outboxTestTransport{failures: map[string]error{"wss://ledger": errors.New("down")}}
	publisher, err := NewReliablePublisher(ReliablePublisherOptions{
		RequiredRelays:      []string{"wss://ledger"},
		AckQuorum:           1,
		OutboxPath:          path,
		PublishTimeout:      time.Second,
		BaseBackoff:         time.Second,
		MaxBackoff:          time.Second,
		MaxAttempts:         3,
		CircuitFailureLimit: 1,
		CircuitCooldown:     30 * time.Second,
		transport:           transport,
		now:                 func() time.Time { return now },
		jitter:              func() float64 { return 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	if _, err := publisher.PublishWithReport(context.Background(), outboxTestSigner{}, []*gonostr.Event{{Kind: 30900, CreatedAt: 400}}); err == nil {
		t.Fatal("expected initial quorum failure")
	}
	snapshot, err := publisher.Snapshot()
	if err != nil || len(snapshot.Circuits) != 1 || !snapshot.Circuits[0].Open || !snapshot.Circuits[0].Required {
		t.Fatalf("unexpected circuit snapshot: snapshot=%#v err=%v", snapshot, err)
	}
	now = now.Add(2 * time.Second)
	reports, err := publisher.DrainOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if transport.callCount("wss://ledger") != 1 || len(reports) != 1 || !reports[0].Results[0].CircuitOpen {
		t.Fatalf("open circuit did not suppress relay attempt: calls=%d reports=%#v", transport.callCount("wss://ledger"), reports)
	}
	now = now.Add(30 * time.Second)
	if _, err := publisher.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if transport.callCount("wss://ledger") != 2 {
		t.Fatalf("relay was not retried after cooldown: calls=%d", transport.callCount("wss://ledger"))
	}
}
