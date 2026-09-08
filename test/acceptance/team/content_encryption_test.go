package team

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Criterion (b), continued: what "future private events" means once a consumer
// has actually adopted the epoch key.
//
// epoch_test.go proves the key half -- a removed member is absent from the next
// recipient set and cannot open the next epoch's envelope. On its own that made
// the criterion mean the epoch key itself: a lock with nothing behind it.
//
// This suite puts something behind it. Memory content is sealed under the team
// epoch key (docs/designs/content-encryption-boundary.md), so the claim can be
// tested the way it is written: a member removed at epoch 2 is handed the
// epoch-2 memory event, keeps every key it ever legitimately held, and still
// cannot read the content. It is not asked to fail politely; the attempt is
// made with the material it has.
//
// The scope is stated rather than implied. MEMORY content is sealed. Task,
// attachment, and search content are not, and privacy_test.go continues to
// assert their plaintext so the day that changes is a test failure rather than
// a discovery.
func TestRemovedMemberCannotDecryptSealedMemoryContentOfTheNextEpoch(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishGrants()

	const epochOneSecret = "Northgate diligence is complete"
	const epochTwoSecret = "The board approved 400 million on Tuesday"

	// Epoch 1: both members are entitled, and both really can read.
	firstSet := f.recipientSetForNextEpoch()
	rotation1 := f.publishRotation(firstSet, "", f.at.Add(time.Minute), f.grants...)
	firstKey, firstDeliveries := f.distribute(rotation1, firstSet, f.at.Add(61*time.Second))

	memberAKey := f.openEpochKey(f.memberAKey, wrapFor(t, firstDeliveries, f.memberA), f.at.Add(2*time.Minute))
	memberBKey := f.openEpochKey(f.memberBKey, wrapFor(t, firstDeliveries, f.memberB), f.at.Add(2*time.Minute))

	firstMemory := f.publishSealedMemory("northgate/diligence", firstKey, 1, epochOneSecret, f.at.Add(3*time.Minute))

	// The baseline the criterion is measured against. A test where B could
	// never read a sealed memory would prove nothing about removal.
	if got := f.openSealedMemory(memberBKey, firstMemory, 1); got != epochOneSecret {
		t.Fatalf("member B could not read the epoch it was entitled to: %q", got)
	}
	if got := f.openSealedMemory(memberAKey, firstMemory, 1); got != epochOneSecret {
		t.Fatalf("member A could not read epoch 1: %q", got)
	}

	// B is removed by a signed revocation, and the epoch rotates.
	revoke := f.publishRevocation(f.grants[1], rotation1, f.at.Add(4*time.Minute))
	secondSet := f.recipientSetForNextEpoch()
	if !secondSet.Excludes(f.memberB) || secondSet.Epoch != 2 {
		t.Fatalf("epoch 2 recipient set = %#v", secondSet)
	}
	rotation2 := f.publishRotation(secondSet, rotation1.ID.Hex(), f.at.Add(5*time.Minute), rotation1.ID.Hex(), revoke.ID.Hex())
	secondKey, secondDeliveries := f.distribute(rotation2, secondSet, f.at.Add(5*time.Minute+time.Second))

	secondMemory := f.publishSealedMemory("northgate/board", secondKey, 2, epochTwoSecret, f.at.Add(6*time.Minute))

	t.Run("the removed member cannot reach the epoch 2 key at all", func(t *testing.T) {
		receiverB, err := nip34.NewTeamKeyReceiver(&fixtureSigner{secret: f.memberBKey})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := receiverB.Receive(context.Background(), secondDeliveries[0].GiftWrap, f.at.Add(7*time.Minute)); err == nil {
			t.Fatal("the removed member opened the next epoch's envelope")
		}
	})

	t.Run("and the key it kept does not open the next epoch's content", func(t *testing.T) {
		// B is not asked to behave. It tries the epoch-1 key it legitimately
		// holds against the epoch-2 record, which is the whole attack.
		sealed := sealedRecordOf(t, secondMemory)
		binding := nip34.MemoryContentBinding{
			Repository: f.repository, MemoryID: memoryIDOf(t, secondMemory), Team: f.team, Epoch: 2,
		}
		if _, err := nip34.OpenMemoryContent(memberBKey, sealed, binding); err == nil {
			t.Fatal("the removed member read epoch 2 content with the epoch 1 key")
		}
		// And it cannot help itself by claiming the record is epoch 1, which is
		// the epoch its key is actually for.
		relabelled := binding
		relabelled.Epoch = 1
		if _, err := nip34.OpenMemoryContent(memberBKey, sealed, relabelled); err == nil {
			t.Fatal("relabelling the record as epoch 1 opened it")
		}
	})

	t.Run("the member who stayed reads it normally", func(t *testing.T) {
		memberAEpochTwo := f.openEpochKey(f.memberAKey, secondDeliveries[0].GiftWrap, f.at.Add(7*time.Minute))
		if got := f.openSealedMemory(memberAEpochTwo, secondMemory, 2); got != epochTwoSecret {
			t.Fatalf("the remaining member could not read epoch 2: %q", got)
		}
	})

	t.Run("and re-deriving the repository reaches the same sealed record", func(t *testing.T) {
		// The one place a random nonce could have broken determinism. Sealed
		// content is copied verbatim by the reducer rather than re-encrypted,
		// so a rebuild must reproduce byte-identical ciphertext and therefore an
		// identical state digest. If it ever re-sealed, this is where it shows.
		before := f.memoryRecord(memoryIDOf(t, secondMemory))
		f.rebuild()
		after := f.memoryRecord(memoryIDOf(t, secondMemory))
		if after.Snapshot.Sealed == nil || *after.Snapshot.Sealed != *before.Snapshot.Sealed {
			t.Fatalf("a rebuild changed the sealed record: %#v -> %#v", before.Snapshot.Sealed, after.Snapshot.Sealed)
		}
		if after.Snapshot.StateDigest != before.Snapshot.StateDigest {
			t.Fatalf("a rebuild changed the memory state digest: %s -> %s", before.Snapshot.StateDigest, after.Snapshot.StateDigest)
		}
		// And the content still opens for the member who stayed, from the
		// rebuilt record rather than the event the test happened to keep.
		content, err := nip34.OpenMemoryContent(secondKey, after.Snapshot.Sealed, nip34.MemoryContentBinding{
			Repository: f.repository, MemoryID: after.Key.MemoryID, Team: f.team, Epoch: 2,
		})
		if err != nil || content.Body != epochTwoSecret {
			t.Fatalf("the rebuilt projection did not open: %v %q", err, content.Body)
		}
	})

	t.Run("neither secret is on the wire in any published event", func(t *testing.T) {
		// Exclusion would be worthless if the content were readable without any
		// key at all, so the whole publication history is scanned -- not just
		// the two memory events.
		for _, event := range f.published {
			raw, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{epochOneSecret, epochTwoSecret} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("event %s carried sealed memory content in the clear: %s", event.ID.Hex(), raw)
				}
			}
		}
	})

	t.Run("nor in the projection a relay-backed index builds from them", func(t *testing.T) {
		record := f.memoryRecord(memoryIDOf(t, secondMemory))
		if record.Snapshot.Title != "" || record.Snapshot.Body != "" || len(record.Snapshot.Tags) != 0 {
			t.Fatalf("the projection stored plaintext content: %#v", record.Snapshot)
		}
		if record.Snapshot.Sealed == nil || record.Snapshot.Sealed.Epoch != 2 {
			t.Fatalf("the projection lost the sealed record: %#v", record.Snapshot.Sealed)
		}
		// The search decision, made executable: a sealed memory contributes its
		// key and nothing else, so it is not findable by title or body. That is
		// the cost of choosing local-after-decryption search over an encrypted
		// shared index, and it is asserted rather than left to be discovered.
		if strings.Contains(record.NormalizedSearchText, strings.ToLower(epochTwoSecret)) {
			t.Fatalf("the search index leaked sealed content: %q", record.NormalizedSearchText)
		}
		if record.NormalizedSearchText != "northgate/board" {
			t.Fatalf("sealed search text = %q, want the memory key alone", record.NormalizedSearchText)
		}
	})
}

// openEpochKey opens one gift-wrapped epoch delivery as the named member and
// returns the key material it actually received.
func (f *teamFixture) openEpochKey(secret gonostr.SecretKey, wrap *gonostr.Event, at time.Time) nip34.TeamEpochKey {
	f.t.Helper()
	receiver, err := nip34.NewTeamKeyReceiver(&fixtureSigner{secret: secret})
	if err != nil {
		f.t.Fatal(err)
	}
	received, err := receiver.Receive(context.Background(), wrap, at)
	if err != nil {
		f.t.Fatalf("open epoch envelope: %v", err)
	}
	return received.Key
}

// publishSealedMemory signs and indexes one memory/append whose content is
// sealed under the given epoch key, through the production builder and the
// production indexer.
func (f *teamFixture) publishSealedMemory(key string, epochKey nip34.TeamEpochKey, epoch uint64, body string, at time.Time) *gonostr.Event {
	f.t.Helper()
	payload := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: key, Scope: protocol.MemoryScopeTeam, ScopeRef: f.team, Owner: f.ownerPub,
		Sensitivity: protocol.MemorySensitivityPrivate,
	}
	memoryID, err := protocol.MemoryID(f.repository, payload)
	if err != nil {
		f.t.Fatal(err)
	}
	payload.MemoryID = memoryID
	sealed, err := nip34.SealMemoryContent(epochKey, nip34.MemoryContentBinding{
		Repository: f.repository, MemoryID: memoryID, Team: f.team, Epoch: epoch,
	}, "", body, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	payload.Sealed = &sealed
	value, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent, Value: value,
	}
	event, err := nip34.BuildManifestOperationEvent(operation, at)
	if err != nil {
		f.t.Fatalf("build sealed memory: %v", err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// openSealedMemory decrypts one published memory event with the key a member
// holds, and returns the body it read.
func (f *teamFixture) openSealedMemory(epochKey nip34.TeamEpochKey, event *gonostr.Event, epoch uint64) string {
	f.t.Helper()
	content, err := nip34.OpenMemoryContent(epochKey, sealedRecordOf(f.t, event), nip34.MemoryContentBinding{
		Repository: f.repository, MemoryID: memoryIDOf(f.t, event), Team: f.team, Epoch: epoch,
	})
	if err != nil {
		f.t.Fatalf("open sealed memory: %v", err)
	}
	return content.Body
}

// memoryRecord reads the projected memory row the indexer built.
func (f *teamFixture) memoryRecord(memoryID string) indexstore.MemoryRecord {
	f.t.Helper()
	var record indexstore.MemoryRecord
	if err := f.store.View(f.ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(f.ctx, f.repository)
		if err != nil || !ok {
			f.t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		found, ok, err := tx.Memory(f.ctx, indexstore.MemoryKey{Repository: f.repository, MemoryID: memoryID}, generation)
		if err != nil {
			return err
		}
		if !ok {
			f.t.Fatalf("memory %s was not projected", memoryID)
		}
		record = found
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return record
}

func decodeMemoryPayload(t *testing.T, event *gonostr.Event) protocol.MemoryAppendPayload {
	t.Helper()
	var operation protocol.Operation
	if err := json.Unmarshal([]byte(event.Content), &operation); err != nil {
		t.Fatal(err)
	}
	var payload protocol.MemoryAppendPayload
	if err := json.Unmarshal(operation.Value, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func sealedRecordOf(t *testing.T, event *gonostr.Event) *protocol.SealedContentV1 {
	t.Helper()
	sealed := decodeMemoryPayload(t, event).Sealed
	if sealed == nil {
		t.Fatalf("event %s carries no sealed record", event.ID.Hex())
	}
	return sealed
}

func memoryIDOf(t *testing.T, event *gonostr.Event) string {
	t.Helper()
	return decodeMemoryPayload(t, event).MemoryID
}
