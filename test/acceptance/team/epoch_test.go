package team

import (
	"context"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// Criterion (b): removed members cannot decrypt future private events.
//
// This suite elevates the three-client prototype (cmd/team-epoch-prototype,
// docs/investigations/team-epoch-three-client-prototype.md) to the acceptance
// tier, and it is careful about the difference between what it proves and what
// the criterion says.
//
// What is proved here, end to end through the real machinery: the recipient set
// for the next epoch is *derived from projected signed state* rather than
// chosen by whoever runs the rotation; a member whose grant was revoked by a
// signed event is absent from it; that member's own signer cannot open the next
// epoch's envelope; and re-presenting the envelope it legitimately held for the
// previous epoch yields nothing new.
//
// What is NOT proved, because it is not yet true: task, memory, attachment,
// notification, and search *content* is not encrypted under the epoch key. So
// "future private events" today means the epoch key itself and the two families
// that are actually sealed (notification delivery, key distribution). That is
// the reason the epic row for this criterion is PARTIAL, and privacy_test.go
// states the boundary as an executable fact rather than a caveat in prose.
func TestRemovedMemberIsExcludedFromTheNextEpoch(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishGrants()

	// Epoch 1: both members are entitled, and the recipient set is computed
	// from the projection rather than written down by the test.
	firstSet := f.recipientSetForNextEpoch()
	if len(firstSet.Recipients) != 2 || firstSet.Excludes(f.memberA) || firstSet.Excludes(f.memberB) {
		t.Fatalf("epoch 1 recipients = %#v, want both members", firstSet)
	}
	rotation1 := f.publishRotation(firstSet, "", f.at.Add(time.Minute), f.grants...)

	firstKey, firstDeliveries := f.distribute(rotation1, firstSet, f.at.Add(61*time.Second))
	if len(firstDeliveries) != 2 {
		t.Fatalf("epoch 1 produced %d deliveries", len(firstDeliveries))
	}
	// The baseline the criterion is measured against: while B is a member, B
	// really can open its envelope. A test where B never could would prove
	// nothing about removal.
	memberBWrap := wrapFor(t, firstDeliveries, f.memberB)
	receiverB := f.receiver(f.memberBKey)
	held, err := receiverB.Receive(context.Background(), memberBWrap, f.at.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("member B could not open the epoch it was entitled to: %v", err)
	}
	if held.Epoch != 1 || held.Key.Bytes() != firstKey.Bytes() {
		t.Fatalf("member B received %#v", held)
	}

	// B is removed by a signed revocation of the grant that admitted it.
	revoke := f.publishRevocation(f.grants[1], rotation1, f.at.Add(3*time.Minute))

	// Epoch 2: the recipient set is recomputed from the same projection, which
	// has now observed the revocation.
	secondSet := f.recipientSetForNextEpoch()
	if secondSet.Epoch != 2 {
		t.Fatalf("next epoch = %d, want 2", secondSet.Epoch)
	}
	if !secondSet.Excludes(f.memberB) {
		t.Fatalf("the removed member is still addressed by epoch 2: %#v", secondSet)
	}
	if len(secondSet.Recipients) != 1 || secondSet.Recipients[0] != f.memberA {
		t.Fatalf("epoch 2 recipients = %#v, want member A alone", secondSet)
	}
	rotation2 := f.publishRotation(secondSet, rotation1.ID.Hex(), f.at.Add(4*time.Minute), rotation1.ID.Hex(), revoke.ID.Hex())

	secondKey, secondDeliveries := f.distribute(rotation2, secondSet, f.at.Add(4*time.Minute+time.Second))
	if len(secondDeliveries) != 1 || secondDeliveries[0].Recipient != f.memberA {
		t.Fatalf("epoch 2 deliveries = %#v", secondDeliveries)
	}
	if secondKey.Bytes() == firstKey.Bytes() {
		t.Fatal("the rotation reused the previous epoch's key material")
	}

	// The removed member cannot open the epoch it was excluded from. Not
	// "should not": the attempt is made, and it fails.
	if _, err := receiverB.Receive(context.Background(), secondDeliveries[0].GiftWrap, f.at.Add(5*time.Minute)); err == nil {
		t.Fatal("the removed member opened the next epoch's envelope")
	}

	// And replaying the envelope it legitimately held gains it nothing: the
	// receiver reports a duplicate and returns no key material.
	replay, err := receiverB.Receive(context.Background(), memberBWrap, f.at.Add(6*time.Minute))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !replay.Duplicate {
		t.Fatal("a replayed envelope was accepted as a fresh delivery")
	}
	if replay.Key.Bytes() != ([32]byte{}) {
		t.Fatal("a replayed envelope returned key material")
	}

	// Member A, who stayed, opens epoch 2 normally. Exclusion is a property of
	// the removed member, not a rotation that failed for everyone.
	receiverA := f.receiver(f.memberAKey)
	opened, err := receiverA.Receive(context.Background(), secondDeliveries[0].GiftWrap, f.at.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("the remaining member could not open epoch 2: %v", err)
	}
	if opened.Epoch != 2 || opened.Key.Bytes() != secondKey.Bytes() {
		t.Fatalf("member A received %#v", opened)
	}

	// The exclusion survives re-derivation: a rebuilt generation recomputes the
	// same recipient set from the same retained events.
	f.rebuild()
	rebuilt := f.recipientSetForNextEpoch()
	// Epoch 2 has now been published, so the *next* epoch a rebuilt projection
	// offers is 3. What must not change is who is in it.
	if rebuilt.Epoch != 3 {
		t.Fatalf("rebuilt next epoch = %d, want 3", rebuilt.Epoch)
	}
	if !rebuilt.Excludes(f.memberB) || len(rebuilt.Recipients) != 1 || rebuilt.Recipients[0] != f.memberA {
		t.Fatalf("rebuilt recipient set = %#v, want member A alone", rebuilt)
	}
}

// recipientSetForNextEpoch reads the projected team-policy snapshot and derives
// the next epoch's authorized key set from it. This is the production
// derivation (teampolicy.RecipientsFromSnapshot) over the production
// projection, which is what makes the exclusion a property of signed state.
func (f *teamFixture) recipientSetForNextEpoch() teampolicy.RecipientSet {
	f.t.Helper()
	var snapshot indexstore.TeamPolicySnapshot
	var epoch uint64
	if err := f.store.View(f.ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(f.ctx, f.repository)
		if err != nil || !ok {
			f.t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		snapshot, err = tx.TeamPolicySnapshot(f.ctx, f.repository, generation, indexstore.PermissionEvidenceQuery{})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == f.team && record.Epoch > epoch {
			epoch = record.Epoch
		}
	}
	return teampolicy.RecipientsFromSnapshot(snapshot, f.team, epoch+1, f.at.Add(24*time.Hour).Unix())
}

// publishRotation signs and indexes one kind-1900 key rotation committing to a
// recipient set.
func (f *teamFixture) publishRotation(set teampolicy.RecipientSet, previous string, at time.Time, parents ...string) *gonostr.Event {
	f.t.Helper()
	sorted := append([]string(nil), parents...)
	sort.Strings(sorted)
	event, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: sorted,
		Payload: protocol.TeamKeyRotationV1{
			Schema: protocol.SchemaTeamKeyRotationV1, Team: f.team, Epoch: set.Epoch,
			PreviousRotationEventID: previous, Reason: protocol.RotationMembershipChange,
			RecipientDigest: set.Digest, RecipientCount: set.Count,
		},
	}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// publishRevocation signs and indexes one revocation of a grant.
func (f *teamFixture) publishRevocation(grantID string, rotation *gonostr.Event, at time.Time) *gonostr.Event {
	f.t.Helper()
	parents := []string{grantID, rotation.ID.Hex()}
	sort.Strings(parents)
	event, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: parents,
		Payload: protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantID,
			Reason: "membership ended",
		},
	}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// distribute generates one fresh epoch key and seals it for exactly the derived
// recipient set, through the production distributor.
func (f *teamFixture) distribute(rotation *gonostr.Event, set teampolicy.RecipientSet, at time.Time) (nip34.TeamEpochKey, []nip34.TeamKeyDelivery) {
	f.t.Helper()
	distributor, err := nip34.NewTeamKeyDistributor(&fixtureSigner{secret: f.ownerKey})
	if err != nil {
		f.t.Fatal(err)
	}
	key, err := nip34.GenerateTeamEpochKey()
	if err != nil {
		f.t.Fatal(err)
	}
	result, err := distributor.Distribute(context.Background(), nip34.TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: set.Recipients, Key: key,
		At: at, NotAfter: at.Add(nip34.DefaultTeamKeyDistributionNotAfter),
	})
	if err != nil {
		f.t.Fatalf("distribute epoch %d: %v", set.Epoch, err)
	}
	return key, result.Deliveries
}

func (f *teamFixture) receiver(key gonostr.SecretKey) *nip34.TeamKeyReceiver {
	f.t.Helper()
	receiver, err := nip34.NewTeamKeyReceiver(&fixtureSigner{secret: key})
	if err != nil {
		f.t.Fatal(err)
	}
	return receiver
}

func wrapFor(t *testing.T, deliveries []nip34.TeamKeyDelivery, recipient string) *gonostr.Event {
	t.Helper()
	for _, delivery := range deliveries {
		if delivery.Recipient == recipient {
			return delivery.GiftWrap
		}
	}
	t.Fatalf("no delivery addressed to %s", recipient)
	return nil
}

// fixtureSigner is a NIP-44 capable signer over one secret key.
type fixtureSigner struct{ secret gonostr.SecretKey }

func (s *fixtureSigner) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	return s.secret.Public(), nil
}

func (s *fixtureSigner) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	signer, err := nip34.NewPrivateKeySigner(s.secret.Hex())
	if err != nil {
		return "", err
	}
	return signer.Encrypt(ctx, plaintext, recipient)
}

func (s *fixtureSigner) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	signer, err := nip34.NewPrivateKeySigner(s.secret.Hex())
	if err != nil {
		return "", err
	}
	return signer.Decrypt(ctx, ciphertext, sender)
}

func (s *fixtureSigner) SignEvent(ctx context.Context, event *gonostr.Event) error {
	return event.Sign(s.secret)
}
