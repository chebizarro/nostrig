package nostr

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type distributionFixture struct {
	owner      *PrivateKeySigner
	ownerKey   gonostr.SecretKey
	memberA    *PrivateKeySigner
	memberB    *PrivateKeySigner
	memberAPub string
	memberBPub string
	repository string
	policy     string
	policyID   string
	team       string
	at         time.Time
}

func newDistributionFixture(t *testing.T) distributionFixture {
	t.Helper()
	var ownerSecret, aSecret, bSecret gonostr.SecretKey
	ownerSecret[31], aSecret[31], bSecret[31] = 11, 12, 13
	owner, err := NewPrivateKeySigner(ownerSecret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	memberA, err := NewPrivateKeySigner(aSecret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	memberB, err := NewPrivateKeySigner(bSecret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	f := distributionFixture{
		owner: owner, ownerKey: ownerSecret, memberA: memberA, memberB: memberB,
		memberAPub: aSecret.Public().Hex(), memberBPub: bSecret.Public().Hex(),
		policyID: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	ownerPub := ownerSecret.Public().Hex()
	f.repository = "30617:" + ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + ownerPub + ":" + policyD
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, ownerPub, f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, ownerPub, organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f distributionFixture) rotation(t *testing.T, recipients []string) *gonostr.Event {
	t.Helper()
	sorted := append([]string(nil), recipients...)
	sort.Strings(sorted)
	event, err := BuildSecurityOperationEvent(SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyID, Team: f.team,
		Payload: protocol.TeamKeyRotationV1{
			Schema: protocol.SchemaTeamKeyRotationV1, Team: f.team, Epoch: 1,
			Reason:          protocol.RotationMembershipChange,
			RecipientDigest: protocol.TeamKeyRecipientDigest(1, sorted),
			RecipientCount:  uint32(len(sorted)),
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(f.ownerKey); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestDistributionMatchesTheRotationCommitment(t *testing.T) {
	ctx := context.Background()
	f := newDistributionFixture(t)
	distributor, err := NewTeamKeyDistributor(f.owner)
	if err != nil {
		t.Fatal(err)
	}
	epochKey, err := GenerateTeamEpochKey()
	if err != nil {
		t.Fatal(err)
	}
	rotation := f.rotation(t, []string{f.memberAPub, f.memberBPub})

	result, err := distributor.Distribute(ctx, TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: []string{f.memberBPub, f.memberAPub}, Key: epochKey,
		At: f.at, NotAfter: f.at.Add(DefaultTeamKeyDistributionNotAfter),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Deliveries) != 2 || result.Commitment == "" {
		t.Fatalf("result = %#v", result)
	}

	// A recipient set the rotation did not commit to is refused, so a
	// distribution cannot address a key the signed rotation never accounted for.
	if _, err := distributor.Distribute(ctx, TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: []string{f.memberAPub}, Key: epochKey, At: f.at,
	}); err == nil {
		t.Fatal("a distribution addressed a set the rotation did not commit to")
	}

	// Only the rotation's own signer may distribute its epoch key.
	foreign, err := NewTeamKeyDistributor(f.memberA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foreign.Distribute(ctx, TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: []string{f.memberAPub, f.memberBPub}, Key: epochKey, At: f.at,
	}); err == nil {
		t.Fatal("a non-signer distributed another party's rotation")
	}
}

func TestEpochDeliveryReachesOnlyItsRecipient(t *testing.T) {
	ctx := context.Background()
	f := newDistributionFixture(t)
	distributor, err := NewTeamKeyDistributor(f.owner)
	if err != nil {
		t.Fatal(err)
	}
	epochKey, err := GenerateTeamEpochKey()
	if err != nil {
		t.Fatal(err)
	}
	rotation := f.rotation(t, []string{f.memberAPub})
	result, err := distributor.Distribute(ctx, TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: []string{f.memberAPub}, Key: epochKey,
		At: f.at, NotAfter: f.at.Add(DefaultTeamKeyDistributionNotAfter),
	})
	if err != nil {
		t.Fatal(err)
	}
	delivery := result.Deliveries[0]

	receiverA, err := NewTeamKeyReceiver(f.memberA)
	if err != nil {
		t.Fatal(err)
	}
	received, err := receiverA.Receive(ctx, delivery.GiftWrap, f.at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if received.Key.Bytes() != epochKey.Bytes() || received.Epoch != 1 {
		t.Fatalf("received = %#v", received)
	}

	// A replay of the same envelope is reported as a duplicate and yields no
	// second key, so a retry cannot be mistaken for a second delivery.
	replay, err := receiverA.Receive(ctx, delivery.GiftWrap, f.at.Add(time.Minute))
	if err != nil || !replay.Duplicate {
		t.Fatalf("replay = %#v err=%v", replay, err)
	}
	if replay.Key.Bytes() == epochKey.Bytes() {
		t.Fatal("a duplicate delivery returned key material")
	}

	// Someone else's envelope opens for nobody else.
	receiverB, err := NewTeamKeyReceiver(f.memberB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := receiverB.Receive(ctx, delivery.GiftWrap, f.at.Add(time.Minute)); err == nil {
		t.Fatal("a non-recipient opened an epoch delivery")
	}

	// An expired delivery is refused even by its rightful recipient.
	fresh, err := NewTeamKeyReceiver(f.memberA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Receive(ctx, delivery.GiftWrap, f.at.Add(25*time.Hour)); err == nil {
		t.Fatal("an expired epoch delivery was accepted")
	}
}

// TestEpochKeyNeverSerializes proves the key type cannot be logged or encoded
// by accident: the only way to see the material is to ask for the bytes.
func TestEpochKeyNeverSerializes(t *testing.T) {
	var material [32]byte
	for index := range material {
		material[index] = 0xAB
	}
	epochKey := NewTeamEpochKey(material)
	body, err := json.Marshal(struct {
		Key TeamEpochKey `json:"key"`
	}{epochKey})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "abab") || strings.Contains(string(body), "171") {
		t.Fatalf("epoch key serialized its material: %s", body)
	}
	if formatted := fmtString(epochKey); strings.Contains(formatted, "171") {
		t.Fatalf("epoch key formatted its material: %s", formatted)
	}
	if epochKey.Bytes() != material {
		t.Fatal("Bytes did not return the material")
	}
}

func fmtString(value any) string {
	body, _ := json.Marshal(map[string]any{"v": value})
	return string(body)
}

// TestDistributionEnvelopesCarryNoPlaintextKey proves neither the inner rumor
// nor the gift wrap contains the epoch key in the clear.
func TestDistributionEnvelopesCarryNoPlaintextKey(t *testing.T) {
	ctx := context.Background()
	f := newDistributionFixture(t)
	distributor, err := NewTeamKeyDistributor(f.owner)
	if err != nil {
		t.Fatal(err)
	}
	epochKey, err := GenerateTeamEpochKey()
	if err != nil {
		t.Fatal(err)
	}
	rotation := f.rotation(t, []string{f.memberAPub})
	result, err := distributor.Distribute(ctx, TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: []string{f.memberAPub}, Key: epochKey, At: f.at,
	})
	if err != nil {
		t.Fatal(err)
	}
	material := epochKey.Bytes()
	hexKey := gonostr.SecretKey(material).Hex()
	for _, event := range []*gonostr.Event{result.Deliveries[0].Rumor, result.Deliveries[0].GiftWrap} {
		body, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), hexKey) {
			t.Fatalf("event carries the epoch key in the clear: %s", body)
		}
	}
}
