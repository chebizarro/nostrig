package taskfabric

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// A project entity is caller-signed, so the only thing the service may do with
// it is carry it. Both preparers were proven to carry the caller's exact bytes
// at the bundle boundary -- and then the bytes go somewhere: onto disk in the
// command journal, and into the outbox spool where a failed publication waits
// to be retried. Each of those is a serialization boundary, and a retry that
// re-derived an event instead of replaying it would publish a different event
// than the caller signed, under the same coordinate, with a signature that no
// longer matched.
//
// These follow TestGrantGroupSurvivesJournalRoundTrip, with the round trip made
// stronger: the journal is reopened from its own file rather than round-tripped
// through JSON in memory, which is what a restart actually does.

// projectDurableBundles prepares one of each project-family mutation, so the
// durable path is proven for every shape the family produces rather than for
// whichever one a test happened to pick.
func projectDurableBundles(t *testing.T) (*projectFixture, []*MutationBundle, []*gonostr.Event) {
	t.Helper()
	ctx := context.Background()
	f := newProjectMutationFixture(t)

	root := f.payload()
	rootEvent := f.signed(t, root, f.ownerKey, f.at)
	create, err := f.preparer.PrepareProjectCreate(ctx, f.request(rootEvent, ""))
	if err != nil {
		t.Fatal(err)
	}
	f.state.revision, f.state.found = f.project(rootEvent, root), true

	successor := root
	successor.Name = "Roadmap 2026"
	successor.PreviousEventID = rootEvent.ID.Hex()
	successorEvent := f.signed(t, successor, f.leadKey, f.at.Add(time.Minute))
	update, err := f.preparer.PrepareProjectUpdate(ctx, f.request(successorEvent, rootEvent.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	f.state.revision = f.project(successorEvent, successor)

	archivedAt := f.at.Add(2 * time.Minute).Unix()
	archive := successor
	archive.ArchivedAt = &archivedAt
	archive.PreviousEventID = successorEvent.ID.Hex()
	archiveEvent := f.signed(t, archive, f.ownerKey, f.at.Add(2*time.Minute))
	archived, err := f.preparer.PrepareProjectArchive(ctx, f.request(archiveEvent, successorEvent.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}

	// The health stream is the same family's other preparer, and its signed
	// artefact is an operation rather than an entity -- a different bundle slot
	// with the same requirement.
	f.state.revision, f.state.found = f.project(rootEvent, root), true
	healthEvent := f.signHealth(t, rootEvent.ID.Hex(), protocol.ProjectHealthAtRisk, f.at.Add(3*time.Minute))
	health, err := f.healthPreparer(&stubHealthState{}).PrepareProjectHealthAppend(ctx,
		f.healthRequest(healthEvent, "", f.at.Add(3*time.Minute)))
	if err != nil {
		t.Fatal(err)
	}

	return f, []*MutationBundle{create, update, archived, health},
		[]*gonostr.Event{rootEvent, successorEvent, archiveEvent, healthEvent}
}

// signedEventsOf indexes every signed event a bundle carries, in whichever slot
// it occupies.
func signedEventsOf(bundle *MutationBundle) map[string]gonostr.Event {
	out := map[string]gonostr.Event{}
	for _, operation := range bundle.Operations {
		out[operation.Event.ID.Hex()] = operation.Event
	}
	if bundle.EntityEvent != nil {
		out[bundle.EntityEvent.ID.Hex()] = *bundle.EntityEvent
	}
	if bundle.CheckpointEvent != nil {
		out[bundle.CheckpointEvent.ID.Hex()] = *bundle.CheckpointEvent
	}
	for _, auxiliary := range bundle.AuxiliaryEvents {
		out[auxiliary.Event.ID.Hex()] = auxiliary.Event
	}
	return out
}

// assertSameSignedEvent proves two copies of one event are the same event, not
// merely two events that agree on their identifier.
func assertSameSignedEvent(t *testing.T, label string, want, got gonostr.Event) {
	t.Helper()
	if got.ID != want.ID {
		t.Fatalf("%s: id %s became %s", label, want.ID.Hex(), got.ID.Hex())
	}
	if got.Sig != want.Sig {
		t.Fatalf("%s: signature changed for %s", label, want.ID.Hex())
	}
	if got.PubKey != want.PubKey || got.CreatedAt != want.CreatedAt || got.Kind != want.Kind {
		t.Fatalf("%s: envelope changed for %s", label, want.ID.Hex())
	}
	if got.Content != want.Content {
		t.Fatalf("%s: content changed for %s", label, want.ID.Hex())
	}
	if len(got.Tags) != len(want.Tags) {
		t.Fatalf("%s: tag count changed for %s", label, want.ID.Hex())
	}
	for index := range want.Tags {
		if strings.Join(got.Tags[index], "\x1f") != strings.Join(want.Tags[index], "\x1f") {
			t.Fatalf("%s: tag %d changed for %s", label, index, want.ID.Hex())
		}
	}
	// The identifier is a digest of the rest, so a copy that still verifies is
	// a copy nothing was rewritten in.
	if !got.CheckID() {
		t.Fatalf("%s: %s no longer hashes to its own id", label, want.ID.Hex())
	}
	if !got.VerifySignature() {
		t.Fatalf("%s: %s no longer verifies", label, want.ID.Hex())
	}
}

// A restart is the real test of a journal: the process that wrote the group is
// gone, and what is published afterwards is whatever the file says.
func TestProjectBundlesSurviveAJournalRestartByteIdentical(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	_, bundles, signed := projectDurableBundles(t)
	path := filepath.Join(t.TempDir(), "commands.json")

	journal := openTestJournal(t, path, 24*time.Hour)
	command := buildJournalCommand(t, "project/update", map[string]any{"coordinate": bundles[0].ResourceID}, now, 90)
	record, created, err := journal.Begin(command, command, false, now)
	if err != nil || !created {
		t.Fatalf("begin: created=%v err=%v", created, err)
	}
	if _, err := journal.SaveBundleGroup(record.EventID, bundles, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	// The process is gone; only the file remains.
	reopened, err := OpenCommandJournal(path, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := reopened.Pending()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%d err=%v", len(pending), err)
	}
	restored := pending[0]
	if len(restored.MutationBundles) != len(bundles) {
		t.Fatalf("restored %d bundles, want %d", len(restored.MutationBundles), len(bundles))
	}
	recovered := map[string]gonostr.Event{}
	for _, bundle := range restored.MutationBundles {
		for id, event := range signedEventsOf(bundle) {
			recovered[id] = event
		}
	}
	for _, original := range signed {
		got, ok := recovered[original.ID.Hex()]
		if !ok {
			t.Fatalf("event %s vanished across the restart", original.ID.Hex())
		}
		assertSameSignedEvent(t, "journal restart", *original, got)
	}

	// Resuming after the restart is a retry, and a retry replays the journaled
	// group rather than deciding again: the same bundles are accepted, and a
	// bundle whose bytes changed is refused rather than published beside them.
	if _, err := reopened.SaveBundleGroup(record.EventID, restored.MutationBundles, now.Add(2*time.Second)); err != nil {
		t.Fatalf("replaying the journaled group was refused: %v", err)
	}
	tampered := make([]*MutationBundle, len(restored.MutationBundles))
	copy(tampered, restored.MutationBundles)
	forged := *tampered[0]
	entity := *forged.EntityEvent
	entity.Content = entity.Content + " "
	forged.EntityEvent = &entity
	tampered[0] = &forged
	if _, err := reopened.SaveBundleGroup(record.EventID, tampered, now.Add(3*time.Second)); err == nil {
		t.Fatal("a group whose signed bytes changed was accepted as the same retry")
	}
}

// The outbox is where a failed publication waits. What it hands back on the
// retry has to be the event the caller signed, not one rebuilt from a
// description of it.
func TestProjectEntitySurvivesAnOutboxRetryByteIdentical(t *testing.T) {
	ctx := context.Background()
	_, _, signed := projectDurableBundles(t)
	path := filepath.Join(t.TempDir(), "outbox.json")

	// The relay is deliberately unreachable: a publication that cannot be
	// acknowledged is exactly the state a retry exists for, and reaching a real
	// relay is not what this proves.
	publisher := unreachablePublisher(t, path)
	if _, err := publisher.PublishSigned(ctx, signed...); err == nil {
		t.Fatal("an unreachable relay acknowledged a publication")
	}
	publisher.Close()

	// The spool is reopened from its own file, which is what a retry after a
	// restart reads.
	store, err := nostrig.OpenOutbox(path)
	if err != nil {
		t.Fatal(err)
	}
	assertSpooledSignedEvents(t, store, "outbox spool", signed)

	dead, err := store.DeadLetters()
	if err != nil || len(dead) != len(signed) {
		t.Fatalf("dead letters = %d err=%v, want the failed publications retained", len(dead), err)
	}
	retried, err := store.Retry()
	if err != nil || retried != len(signed) {
		t.Fatalf("retried = %d err=%v", retried, err)
	}
	// A retry publishes what is spooled. If that were re-derived rather than
	// replayed, the caller's coordinate would receive an event the caller never
	// signed -- with a signature that no longer matched its own contents.
	assertSpooledSignedEvents(t, store, "outbox retry", signed)
	for _, entry := range mustListOutbox(t, store) {
		if entry.State != nostrig.OutboxPending {
			t.Fatalf("entry %s is %s after a retry, want pending", entry.ID, entry.State)
		}
	}
}

// A project entity is addressable, so two revisions of one project share a
// coordinate and differ only in their signed bytes. A spool that keyed anything
// by coordinate rather than by event would collapse them, and the second
// revision would be published as the first.
func TestProjectRevisionsStayDistinctInTheSpool(t *testing.T) {
	ctx := context.Background()
	_, _, signed := projectDurableBundles(t)
	path := filepath.Join(t.TempDir(), "outbox.json")
	publisher := unreachablePublisher(t, path)
	defer publisher.Close()
	if _, err := publisher.PublishSigned(ctx, signed...); err == nil {
		t.Fatal("an unreachable relay acknowledged a publication")
	}
	store, err := nostrig.OpenOutbox(path)
	if err != nil {
		t.Fatal(err)
	}
	coordinates := map[string]int{}
	for _, entry := range mustListOutbox(t, store) {
		if entry.Event.Kind != gonostr.Kind(protocol.KindCollaborationEntity) {
			continue
		}
		for _, tag := range entry.Event.Tags {
			if len(tag) >= 2 && tag[0] == protocol.TagD {
				coordinates[tag[1]]++
			}
		}
	}
	if len(coordinates) != 1 {
		t.Fatalf("the three project revisions spread across %d d-tags", len(coordinates))
	}
	for coordinate, count := range coordinates {
		if count != 3 {
			t.Fatalf("coordinate %s retained %d of 3 revisions", coordinate, count)
		}
	}
}

// The staged bundle path refuses both shapes the project family produces: a
// project revision is an entity with no operation, and a health update is an
// operation with no entity, while the publisher requires an entity to depend on
// an operation and an operation to be accompanied by one.
//
// This is asserted rather than worked around because it is a real disagreement
// between what the preparers build and what the publisher accepts, and nothing
// exercised the two together before. It is recorded as the current boundary so
// that whoever reconciles them is told by a failing test that this expectation
// -- and the plain-publication path the family uses meanwhile -- needs
// revisiting.
func TestProjectBundlesAreNotYetPublishableAsStagedBundles(t *testing.T) {
	ctx := context.Background()
	_, bundles, _ := projectDurableBundles(t)
	publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
	defer publisher.Close()
	for _, bundle := range bundles {
		_, err := publisher.EnqueueSignedBundle(ctx, signedPublicationBundle(bundle))
		if err == nil {
			t.Fatalf("bundle %s (%s) is now publishable as a staged bundle; the durable-path tests "+
				"should move onto it and this boundary should be removed", bundle.BundleID, bundle.ResourceKind)
		}
		if !strings.Contains(err.Error(), "publication stage") && !strings.Contains(err.Error(), "publication bundle") {
			t.Fatalf("bundle %s refused for an unexpected reason: %v", bundle.BundleID, err)
		}
	}
}

func unreachablePublisher(t *testing.T, path string) *nostrig.ReliablePublisher {
	t.Helper()
	publisher, err := nostrig.NewReliablePublisher(nostrig.ReliablePublisherOptions{
		RequiredRelays: []string{"ws://127.0.0.1:1"}, OutboxPath: path,
		PublishTimeout: 50 * time.Millisecond, BaseBackoff: time.Millisecond,
		MaxBackoff: 2 * time.Millisecond, MaxAttempts: 1,
		CircuitFailureLimit: 1, CircuitCooldown: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return publisher
}

func mustListOutbox(t *testing.T, store *nostrig.OutboxStore) []*nostrig.OutboxEntry {
	t.Helper()
	entries, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func assertSpooledSignedEvents(t *testing.T, store *nostrig.OutboxStore, label string, signed []*gonostr.Event) {
	t.Helper()
	spooled := mustListOutbox(t, store)
	if len(spooled) == 0 {
		t.Fatalf("%s: a failed publication left nothing to retry", label)
	}
	byID := map[string]gonostr.Event{}
	for _, entry := range spooled {
		byID[entry.Event.ID.Hex()] = entry.Event
	}
	for _, original := range signed {
		got, ok := byID[original.ID.Hex()]
		if !ok {
			t.Fatalf("%s: event %s is absent", label, original.ID.Hex())
		}
		assertSameSignedEvent(t, label, *original, got)
	}
}
