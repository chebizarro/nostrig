// Command team-epoch-prototype is an executable proof of one narrow claim: a
// member removed from a private team cannot decrypt the next epoch key.
//
// It runs three local clients in one process — an owner/coordination authority
// and two members — with no relay and no network. It grants both members,
// rotates to epoch 1, removes member B, rotates to epoch 2, and distributes the
// new key only to the recipient set the reduced grant state produces. It then
// asserts that A decrypts epoch 2 and B cannot.
//
// It proves future epoch-key exclusion and nothing else. It does not prove that
// task, memory, attachment, or notification content is encrypted: that belongs
// to each consumer workstream. See docs/investigations/team-epoch-three-client-prototype.md.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	gonostr "fiatjaf.com/nostr"

	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type client struct {
	name   string
	secret gonostr.SecretKey
	pubkey string
	signer *nostrig.PrivateKeySigner
}

func newClient(name string) (*client, error) {
	secret := gonostr.Generate()
	signer, err := nostrig.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		return nil, err
	}
	return &client{name: name, secret: secret, pubkey: secret.Public().Hex(), signer: signer}, nil
}

type report struct {
	Team                   string   `json:"team"`
	Epoch1Recipients       []string `json:"epoch1_recipients"`
	Epoch1RecipientDigest  string   `json:"epoch1_recipient_digest"`
	Epoch2Recipients       []string `json:"epoch2_recipients"`
	Epoch2RecipientDigest  string   `json:"epoch2_recipient_digest"`
	Epoch2Commitment       string   `json:"epoch2_commitment"`
	RemovedMemberExcluded  bool     `json:"removed_member_excluded"`
	MemberADecryptedEpoch2 bool     `json:"member_a_decrypted_epoch2"`
	MemberBDecryptedEpoch2 bool     `json:"member_b_decrypted_epoch2"`
	MemberBReplayRefused   bool     `json:"member_b_replay_of_epoch1_refused"`
	ReductionDeterministic bool     `json:"reduction_deterministic_under_permutation"`
	Pass                   bool     `json:"pass"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "team-epoch-prototype: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	ctx := context.Background()
	at := time.Unix(1_700_000_000, 0).UTC()

	owner, err := newClient("owner")
	if err != nil {
		return err
	}
	memberA, err := newClient("member-a")
	if err != nil {
		return err
	}
	memberB, err := newClient("member-b")
	if err != nil {
		return err
	}

	repository := "30617:" + owner.pubkey + ":team-epoch-prototype"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		return err
	}
	policy := "30910:" + owner.pubkey + ":" + policyD
	policyEventID := gonostr.Generate().Public().Hex()
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner.pubkey, repository, "cascadia")
	if err != nil {
		return err
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner.pubkey, organization, "fleet")
	if err != nil {
		return err
	}

	var inputs []teampolicy.SecurityInput
	sign := func(event *gonostr.Event, signer *client) (*gonostr.Event, error) {
		if err := signer.signer.SignEvent(ctx, event); err != nil {
			return nil, err
		}
		if !casnostr.VerifyEvent((*casnostr.Event)(event)) {
			return nil, fmt.Errorf("prototype produced an unverifiable event")
		}
		return event, nil
	}
	record := func(event *gonostr.Event) error {
		operation, err := protocol.ValidateOperationEvent(event)
		if err != nil {
			return err
		}
		payload, err := protocol.DecodeSecurityOperation(*operation, int64(event.CreatedAt))
		if err != nil {
			return err
		}
		inputs = append(inputs, teampolicy.SecurityInput{
			EventID: event.ID.Hex(), Signer: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
			Parents: operation.Parents, Policy: operation.Policy, PolicyEventID: operation.PolicyEventID,
			Payload: payload,
		})
		return nil
	}
	request := func(payload protocol.SecurityOperationPayload, parents ...string) nostrig.SecurityOperationRequest {
		sorted := append([]string(nil), parents...)
		sort.Strings(sorted)
		return nostrig.SecurityOperationRequest{Policy: policy, PolicyEventID: policyEventID, Team: team, Parents: sorted, Payload: payload}
	}
	grantPayload := func(principal string) protocol.SecurityGrantOperationV1 {
		return protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: team, Principal: principal,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{repository},
		}
	}

	grantA, err := nostrig.BuildSecurityOperationEvent(request(grantPayload(memberA.pubkey)), at)
	if err != nil {
		return err
	}
	if _, err := sign(grantA, owner); err != nil {
		return err
	}
	if err := record(grantA); err != nil {
		return err
	}
	grantB, err := nostrig.BuildSecurityOperationEvent(request(grantPayload(memberB.pubkey)), at.Add(time.Second))
	if err != nil {
		return err
	}
	if _, err := sign(grantB, owner); err != nil {
		return err
	}
	if err := record(grantB); err != nil {
		return err
	}

	// Epoch 1 addresses both members.
	epoch1Recipients := teampolicy.RecipientsFromProjection(reduce(team, inputs), 1)
	rotation1, err := nostrig.BuildSecurityOperationEvent(request(protocol.TeamKeyRotationV1{
		Schema: protocol.SchemaTeamKeyRotationV1, Team: team, Epoch: 1,
		Reason: protocol.RotationMembershipChange, RecipientDigest: epoch1Recipients.Digest,
		RecipientCount: epoch1Recipients.Count,
	}, grantA.ID.Hex(), grantB.ID.Hex()), at.Add(2*time.Second))
	if err != nil {
		return err
	}
	if _, err := sign(rotation1, owner); err != nil {
		return err
	}
	if err := record(rotation1); err != nil {
		return err
	}
	epoch1Key, err := nostrig.GenerateTeamEpochKey()
	if err != nil {
		return err
	}
	distributor, err := nostrig.NewTeamKeyDistributor(owner.signer)
	if err != nil {
		return err
	}
	epoch1Delivery, err := distributor.Distribute(ctx, nostrig.TeamKeyDistributionRequest{
		Rotation: rotation1, Recipients: epoch1Recipients.Recipients, Key: epoch1Key,
		At: at.Add(2 * time.Second), NotAfter: at.Add(nostrig.DefaultTeamKeyDistributionNotAfter),
	})
	if err != nil {
		return err
	}

	// Member B is removed, so the next epoch's recipient set no longer holds it.
	revokeB, err := nostrig.BuildSecurityOperationEvent(request(protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: team, GrantID: grantB.ID.Hex(), Reason: "membership ended",
	}, grantB.ID.Hex(), rotation1.ID.Hex()), at.Add(3*time.Second))
	if err != nil {
		return err
	}
	if _, err := sign(revokeB, owner); err != nil {
		return err
	}
	if err := record(revokeB); err != nil {
		return err
	}

	afterRemoval := reduce(team, inputs)
	epoch2Recipients := teampolicy.RecipientsFromProjection(afterRemoval, teampolicy.NextEpoch(afterRemoval))
	rotation2, err := nostrig.BuildSecurityOperationEvent(request(protocol.TeamKeyRotationV1{
		Schema: protocol.SchemaTeamKeyRotationV1, Team: team, Epoch: 2,
		PreviousRotationEventID: rotation1.ID.Hex(), Reason: protocol.RotationMembershipChange,
		RecipientDigest: epoch2Recipients.Digest, RecipientCount: epoch2Recipients.Count,
	}, rotation1.ID.Hex(), revokeB.ID.Hex()), at.Add(4*time.Second))
	if err != nil {
		return err
	}
	if _, err := sign(rotation2, owner); err != nil {
		return err
	}
	if err := record(rotation2); err != nil {
		return err
	}
	epoch2Key, err := nostrig.GenerateTeamEpochKey()
	if err != nil {
		return err
	}
	epoch2Delivery, err := distributor.Distribute(ctx, nostrig.TeamKeyDistributionRequest{
		Rotation: rotation2, Recipients: epoch2Recipients.Recipients, Key: epoch2Key,
		At: at.Add(4 * time.Second), NotAfter: at.Add(2 * time.Hour),
	})
	if err != nil {
		return err
	}

	final := reduce(team, inputs)
	if !final.Complete || final.RotationRequired {
		return fmt.Errorf("prototype ended with incomplete team state: complete=%t rotation_required=%t reason=%s", final.Complete, final.RotationRequired, final.Reason)
	}

	// Both members attempt to receive the epoch-2 delivery.
	receiverA, err := nostrig.NewTeamKeyReceiver(memberA.signer)
	if err != nil {
		return err
	}
	receiverB, err := nostrig.NewTeamKeyReceiver(memberB.signer)
	if err != nil {
		return err
	}
	now := at.Add(5 * time.Second)
	memberADecrypted := false
	memberBDecrypted := false
	for _, delivery := range epoch2Delivery.Deliveries {
		if received, err := receiverA.Receive(ctx, delivery.GiftWrap, now); err == nil && !received.Duplicate {
			memberADecrypted = memberADecrypted || received.Key.Bytes() == epoch2Key.Bytes()
		}
		if received, err := receiverB.Receive(ctx, delivery.GiftWrap, now); err == nil && !received.Duplicate {
			memberBDecrypted = memberBDecrypted || received.Key.Bytes() == epoch2Key.Bytes()
		}
	}

	// A removed member re-presenting an epoch-1 envelope gains nothing: the
	// envelope it can still open carries the old key, never the new one.
	replayRefused := true
	for _, delivery := range epoch1Delivery.Deliveries {
		received, err := receiverB.Receive(ctx, delivery.GiftWrap, now)
		if err != nil {
			continue
		}
		if received.Key.Bytes() == epoch2Key.Bytes() {
			replayRefused = false
		}
	}

	deterministic := reductionIsDeterministic(team, inputs)
	result := report{
		Team: team, Epoch1Recipients: epoch1Recipients.Recipients, Epoch1RecipientDigest: epoch1Recipients.Digest,
		Epoch2Recipients: epoch2Recipients.Recipients, Epoch2RecipientDigest: epoch2Recipients.Digest,
		Epoch2Commitment: epoch2Delivery.Commitment, RemovedMemberExcluded: epoch2Recipients.Excludes(memberB.pubkey),
		MemberADecryptedEpoch2: memberADecrypted, MemberBDecryptedEpoch2: memberBDecrypted,
		MemberBReplayRefused: replayRefused, ReductionDeterministic: deterministic,
	}
	result.Pass = result.RemovedMemberExcluded && result.MemberADecryptedEpoch2 &&
		!result.MemberBDecryptedEpoch2 && result.MemberBReplayRefused && result.ReductionDeterministic

	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(encoded))
	if !result.Pass {
		return fmt.Errorf("epoch exclusion proof failed")
	}
	return nil
}

func reduce(team string, inputs []teampolicy.SecurityInput) teampolicy.Projection {
	return teampolicy.Reduce(team, inputs, teampolicy.ReducerConfig{})
}

// reductionIsDeterministic re-folds the same events in reversed and rotated
// order. A projection that changed with arrival order would mean two clients
// could disagree about who holds the next key.
func reductionIsDeterministic(team string, inputs []teampolicy.SecurityInput) bool {
	baseline := reduce(team, inputs)
	permutations := [][]teampolicy.SecurityInput{reversed(inputs)}
	for shift := 1; shift < len(inputs); shift++ {
		permutations = append(permutations, append(append([]teampolicy.SecurityInput(nil), inputs[shift:]...), inputs[:shift]...))
	}
	for _, permutation := range permutations {
		candidate := reduce(team, permutation)
		if fingerprint(candidate) != fingerprint(baseline) {
			return false
		}
	}
	return true
}

func reversed(inputs []teampolicy.SecurityInput) []teampolicy.SecurityInput {
	out := make([]teampolicy.SecurityInput, 0, len(inputs))
	for index := len(inputs) - 1; index >= 0; index-- {
		out = append(out, inputs[index])
	}
	return out
}

func fingerprint(projection teampolicy.Projection) string {
	body, _ := json.Marshal(projection)
	return string(body)
}
