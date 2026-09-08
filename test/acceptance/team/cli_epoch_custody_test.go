package team

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/epochcustody"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// Epoch-key custody in the CLI (nostrig-d7ar), continued from nostrig-4tlr.
//
// 4tlr landed the seal and the protocol rules and then found that no CLI could
// use them: `--sensitivity private` was refused because the command had no key.
// The reason was structural rather than incidental. TeamKeyDistributor had two
// production callers -- `grant rotate-key` and the identity daemon -- and
// TeamKeyReceiver had none, so an epoch key could be distributed to a member
// and received by nothing but a test. The lock had a key and the key had no
// keyhole.
//
// This suite asserts the round trip a member actually performs: sync the
// deliveries a relay holds, take the key into durable custody, seal a memory
// with it, and read the memory back. And it asserts the other half, which is
// the one that matters: a workspace that was never a member runs the same
// commands, against the same relay, and gets nothing.
//
// Everything here goes through the production code paths -- epochcustody.Observe
// for the sync and cliapp.SealMemoryPayload for the write -- rather than
// through equivalents the test builds, because two implementations that agree
// because a test says they agree is exactly the arrangement that stops being
// true quietly.

// fixtureRelay serves gift wraps, in one of two modes.
//
// With honorFilter false it hands back everything regardless of who it is
// addressed to. That is the hostile case and it is the interesting one: a relay
// is not obliged to filter honestly, and the question worth answering is
// whether a non-member who fetches every envelope can do anything with them.
// Custody must not be relying on the relay to enforce membership.
//
// With honorFilter true it behaves like a relay that respects the REQ, which is
// what makes the filter itself load-bearing: if Observe asked for the wrong
// kind, or tagged the request with the wrong pubkey, or omitted the recipient
// tag, a truthful relay returns nothing and the member adopts nothing.
type fixtureRelay struct {
	wraps       []*gonostr.Event
	honorFilter bool
}

func (r *fixtureRelay) Fetch(ctx context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
	out := make([]*gonostr.Event, 0, len(r.wraps))
	for _, wrap := range r.wraps {
		if len(filter.Kinds) > 0 {
			match := false
			for _, kind := range filter.Kinds {
				if wrap.Kind == kind {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		if r.honorFilter && !wrapMatchesTags(wrap, filter) {
			continue
		}
		out = append(out, wrap)
	}
	return out, nil
}

// wrapMatchesTags applies the tag half of a filter the way a relay does: every
// named tag must have at least one accepted value present on the event.
func wrapMatchesTags(wrap *gonostr.Event, filter gonostr.Filter) bool {
	for name, wanted := range filter.Tags {
		found := false
		for _, tag := range wrap.Tags {
			if len(tag) < 2 || tag[0] != name {
				continue
			}
			for _, value := range wanted {
				if strings.EqualFold(tag[1], value) {
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// teamEpochs is the sealing path's view of signed state: the production
// IndexedTeamEpochs over the fixture's real projection, so the epoch a seal is
// checked against is the one the indexer actually reduced from the published
// rotations rather than a number the test carries in a variable.
func (f *teamFixture) teamEpochs() cliapp.TeamEpochSource {
	return cliapp.IndexedTeamEpochs{
		Service: teampolicy.ReadService{Store: f.store, Repository: f.repository},
	}
}

// custodyWorkspace is one member's machine: a state directory and a signer.
type custodyWorkspace struct {
	root      string
	custodian *epochcustody.Custodian
}

func newCustodyWorkspace(t *testing.T, secret gonostr.SecretKey) custodyWorkspace {
	t.Helper()
	root := t.TempDir()
	store, err := epochcustody.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	custodian, err := epochcustody.NewCustodian(store, &fixtureSigner{secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return custodyWorkspace{root: root, custodian: custodian}
}

// reopen builds a fresh store and custodian over the same directory, as the
// next `manifest` invocation would.
func (w custodyWorkspace) reopen(t *testing.T, secret gonostr.SecretKey) custodyWorkspace {
	t.Helper()
	store, err := epochcustody.Open(w.root)
	if err != nil {
		t.Fatal(err)
	}
	custodian, err := epochcustody.NewCustodian(store, &fixtureSigner{secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return custodyWorkspace{root: w.root, custodian: custodian}
}

func TestMemberCLISealsAMemoryWithItsObservedEpochKeyAndANonMemberCannot(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishGrants()

	const secret = "Northgate closes at four hundred million on Tuesday"
	const memoryKey = "incident/northgate"

	set := f.recipientSetForNextEpoch()
	rotation := f.publishRotation(set, "", f.at.Add(time.Minute), f.grants...)
	distributedKey, deliveries := f.distribute(rotation, set, f.at.Add(61*time.Second))

	relay := &fixtureRelay{}
	for _, delivery := range deliveries {
		relay.wraps = append(relay.wraps, delivery.GiftWrap)
	}
	syncAt := f.at.Add(2 * time.Minute)

	member := newCustodyWorkspace(t, f.memberAKey)
	outsider := newCustodyWorkspace(t, f.strangerKey)

	t.Run("a member syncs the delivery addressed to it and adopts exactly one key", func(t *testing.T) {
		result, err := epochcustody.Observe(context.Background(), relay, []string{"wss://relay.test"},
			member.custodian, syncAt)
		if err != nil {
			t.Fatalf("member sync: %v", err)
		}
		if result.Adopted != 1 {
			t.Fatalf("adopted = %d, want 1 (examined %d, ignored %d, unusable %d)",
				result.Adopted, result.Examined, result.Ignored, result.Unusable)
		}
		if result.Epochs[0].Team != f.team || result.Epochs[0].Epoch != set.Epoch {
			t.Fatalf("adopted %#v, want team %s epoch %d", result.Epochs[0], f.team, set.Epoch)
		}
		// The key custody reopened must be the key the owner distributed. If it
		// were not, everything below would still pass against itself and prove
		// nothing about interoperating with the rest of the team.
		held, epoch, err := member.custodian.ResolveLatest(context.Background(), f.team, set.Epoch)
		if err != nil {
			t.Fatalf("resolve held key: %v", err)
		}
		if epoch != set.Epoch || held.Bytes() != distributedKey.Bytes() {
			t.Fatal("the key held in custody is not the key the rotation distributed")
		}
	})

	t.Run("and syncs just as well against a relay that honours the request", func(t *testing.T) {
		// The same sync against a truthful relay. This is what makes the REQ
		// itself load-bearing: an Observe that asked for the wrong kind, or
		// tagged the request with the wrong key, or dropped the recipient tag
		// altogether, gets an empty answer here rather than being rescued by a
		// fixture that hands back everything.
		truthful := &fixtureRelay{wraps: relay.wraps, honorFilter: true}
		fresh := newCustodyWorkspace(t, f.memberAKey)
		result, err := epochcustody.Observe(context.Background(), truthful, []string{"wss://relay.test"},
			fresh.custodian, syncAt)
		if err != nil {
			t.Fatalf("member sync against a filtering relay: %v", err)
		}
		if result.Examined != 1 {
			t.Fatalf("a filtering relay returned %d wraps; the request did not address this member", result.Examined)
		}
		if result.Adopted != 1 {
			t.Fatalf("adopted = %d against a filtering relay", result.Adopted)
		}
	})

	t.Run("the non-member fetches the same envelopes and adopts nothing", func(t *testing.T) {
		// It is not asked to behave. It is handed every gift wrap the relay
		// has, including the ones addressed to members, and runs the same sync
		// the member just ran.
		result, err := epochcustody.Observe(context.Background(), relay, []string{"wss://relay.test"},
			outsider.custodian, syncAt)
		if err != nil {
			t.Fatalf("non-member sync errored instead of returning nothing: %v", err)
		}
		if result.Adopted != 0 {
			t.Fatalf("a non-member adopted %d keys", result.Adopted)
		}
		if result.Examined != len(relay.wraps) {
			t.Fatalf("examined = %d, want %d: the non-member must really have seen them",
				result.Examined, len(relay.wraps))
		}
	})

	// The payload both workspaces try to write. Identical in every field, so
	// the only thing that can differ between the two attempts is custody.
	basePayload := func() protocol.MemoryAppendPayload {
		payload := protocol.MemoryAppendPayload{
			Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
			Key: memoryKey, Scope: protocol.MemoryScopeTeam, ScopeRef: f.team,
			Owner: f.memberA, Title: "Northgate", Body: secret, Tags: []string{"diligence"},
			Sensitivity: protocol.MemorySensitivityPrivate,
		}
		memoryID, err := protocol.MemoryID(f.repository, payload)
		if err != nil {
			t.Fatal(err)
		}
		payload.MemoryID = memoryID
		return payload
	}

	var sealedPayload protocol.MemoryAppendPayload

	t.Run("the member seals the memory through the CLI write path", func(t *testing.T) {
		// A fresh custodian over the same directory: this is a later
		// invocation, not the one that synced. If custody were in-memory only,
		// this is the line that would fail.
		restarted := member.reopen(t, f.memberAKey)
		payload, epoch, err := cliapp.SealMemoryPayload(context.Background(), restarted.custodian,
			f.teamEpochs(), f.repository, basePayload())
		if err != nil {
			t.Fatalf("member could not seal: %v", err)
		}
		if epoch != set.Epoch {
			t.Fatalf("sealed under epoch %d, want %d", epoch, set.Epoch)
		}
		if payload.Title != "" || payload.Body != "" || len(payload.Tags) != 0 {
			t.Fatalf("sealing left plaintext behind: %q %q %v", payload.Title, payload.Body, payload.Tags)
		}
		if payload.Sealed == nil {
			t.Fatal("sealing produced no sealed record")
		}
		sealedPayload = payload
	})

	t.Run("the non-member running the same command is refused", func(t *testing.T) {
		if _, _, err := cliapp.SealMemoryPayload(context.Background(), outsider.custodian,
			f.teamEpochs(), f.repository, basePayload()); err == nil {
			t.Fatal("a non-member sealed a team memory")
		}
	})

	t.Run("the sealed payload is a valid operation and carries no plaintext", func(t *testing.T) {
		value, err := json.Marshal(sealedPayload)
		if err != nil {
			t.Fatal(err)
		}
		operation := protocol.Operation{
			Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
			Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent, Value: value,
		}
		event, err := nip34.BuildManifestOperationEvent(operation, f.at.Add(3*time.Minute))
		if err != nil {
			t.Fatalf("build sealed memory operation: %v", err)
		}
		signed := f.sign(event, f.memberAKey)
		// The keyless validator must accept it: a relay holds no epoch key and
		// still has to route the event.
		if _, err := protocol.ValidateOperationEvent(signed); err != nil {
			t.Fatalf("the keyless validator rejected the CLI's sealed memory: %v", err)
		}
		raw, err := json.Marshal(signed)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			t.Fatal("the secret is on the wire in the signed event")
		}
		if strings.Contains(string(raw), "Northgate diligence") {
			t.Fatal("the title is on the wire in the signed event")
		}
	})

	t.Run("and the sealed memory opens for a member holding the same epoch key", func(t *testing.T) {
		// Read back with the key the *owner* distributed, not the one the
		// member cached, so this proves interoperation rather than a workspace
		// agreeing with itself.
		content, err := nip34.OpenMemoryContent(distributedKey, sealedPayload.Sealed, nip34.MemoryContentBinding{
			Repository: f.repository, MemoryID: sealedPayload.MemoryID, Team: f.team, Epoch: set.Epoch,
		})
		if err != nil {
			t.Fatalf("open the CLI-sealed memory: %v", err)
		}
		if content.Body != secret || content.Title != "Northgate" {
			t.Fatalf("decrypted content = %q / %q", content.Title, content.Body)
		}
		if len(content.Tags) != 1 || content.Tags[0] != "diligence" {
			t.Fatalf("decrypted tags = %v", content.Tags)
		}
	})

	t.Run("the binding refuses the ciphertext re-attributed to another memory", func(t *testing.T) {
		// The splice 4tlr defended against, now performed against a record this
		// CLI produced rather than one the test hand-built.
		if _, err := nip34.OpenMemoryContent(distributedKey, sealedPayload.Sealed, nip34.MemoryContentBinding{
			Repository: f.repository, MemoryID: "mem-" + strings.Repeat("00", 32), Team: f.team, Epoch: set.Epoch,
		}); err == nil {
			t.Fatal("the sealed record opened under a different memory ID")
		}
	})
}

// Sealing must refuse the shapes that would make a sealed memory nominally
// rather than meaningfully sealed. Each of these is also a protocol rule; the
// point of checking them here is that the CLI refuses BEFORE it touches a key
// and before it signs, so the operator gets an error it can act on rather than
// a rejection from the coordinator.
func TestCLISealingRefusesTheShapesThatWouldLeak(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishGrants()

	set := f.recipientSetForNextEpoch()
	rotation := f.publishRotation(set, "", f.at.Add(time.Minute), f.grants...)
	_, deliveries := f.distribute(rotation, set, f.at.Add(61*time.Second))

	relay := &fixtureRelay{}
	for _, delivery := range deliveries {
		relay.wraps = append(relay.wraps, delivery.GiftWrap)
	}
	member := newCustodyWorkspace(t, f.memberAKey)
	if _, err := epochcustody.Observe(context.Background(), relay, []string{"wss://relay.test"},
		member.custodian, f.at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	valid := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: "incident/northgate", Scope: protocol.MemoryScopeTeam, ScopeRef: f.team,
		Owner: f.memberA, Body: "secret", Sensitivity: protocol.MemorySensitivityPrivate,
	}
	memoryID, err := protocol.MemoryID(f.repository, valid)
	if err != nil {
		t.Fatal(err)
	}
	valid.MemoryID = memoryID

	for _, testCase := range []struct {
		name    string
		mutate  func(protocol.MemoryAppendPayload) protocol.MemoryAppendPayload
		because string
	}{
		{
			name: "a personal scope has no epoch key to seal under",
			mutate: func(p protocol.MemoryAppendPayload) protocol.MemoryAppendPayload {
				p.Scope = protocol.MemoryScopePersonal
				p.ScopeRef = ""
				return p
			},
		},
		{
			// The case that makes the scope rule load-bearing rather than
			// redundant. With scope_ref empty, a non-team scope is already
			// refused for want of a team, so removing the scope check changes
			// nothing; a personal memory that names a real team coordinate is
			// the shape that would otherwise be sealed under a key the scope
			// has no claim on, and then rejected only after signing.
			name: "a personal scope pointing at a real team is still not a team memory",
			mutate: func(p protocol.MemoryAppendPayload) protocol.MemoryAppendPayload {
				p.Scope = protocol.MemoryScopePersonal
				return p
			},
		},
		{
			name: "a team scope with no team names no key",
			mutate: func(p protocol.MemoryAppendPayload) protocol.MemoryAppendPayload {
				p.ScopeRef = ""
				return p
			},
		},
		{
			name: "an auto key is a public digest of the plaintext it hides",
			mutate: func(p protocol.MemoryAppendPayload) protocol.MemoryAppendPayload {
				p.Key = "auto-" + strings.Repeat("ab", 32)
				return p
			},
		},
		{
			name: "a team this workspace holds no key for",
			mutate: func(p protocol.MemoryAppendPayload) protocol.MemoryAppendPayload {
				p.ScopeRef = "30910:" + strings.Repeat("cd", 32) + ":team/elsewhere"
				return p
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if _, _, err := cliapp.SealMemoryPayload(context.Background(), member.custodian,
				f.teamEpochs(), f.repository, testCase.mutate(valid)); err == nil {
				t.Fatal("sealing accepted a shape it must refuse")
			}
		})
	}

	// And the shape that must still work, so the table above is proved to be
	// rejecting for its stated reasons rather than rejecting everything.
	if _, _, err := cliapp.SealMemoryPayload(context.Background(), member.custodian, f.teamEpochs(),
		f.repository, valid); err != nil {
		t.Fatalf("the valid shape was refused: %v", err)
	}
}

// nostrig-ye0e: a workspace that has not synced since the last rotation must
// not seal under the epoch it still holds.
//
// The two numbers involved look interchangeable and are not. Custody knows the
// newest epoch this workspace HOLDS; the team-policy projection knows the
// newest epoch the team HAS. Between somebody else's rotation and this
// workspace's next `grant sync-keys` they differ by one, and sealing under the
// held one writes a record that opens for the people who were already there
// and for nobody who arrives afterwards -- because a rotation distributes only
// the new epoch's key, and only to the new recipient set.
//
// The harm is asserted here rather than described: the later joiner really is
// handed the epoch it is entitled to, really does try to open the memory, and
// really cannot. That is what makes the refusal worth the friction.
func TestSealingRefusesAnEpochTheTeamHasRotatedPast(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishGrants()

	const secret = "Northgate closes at four hundred million on Tuesday"

	// Epoch 1, distributed and synced. Member A is up to date.
	firstSet := f.recipientSetForNextEpoch()
	rotation1 := f.publishRotation(firstSet, "", f.at.Add(time.Minute), f.grants...)
	firstKey, firstDeliveries := f.distribute(rotation1, firstSet, f.at.Add(61*time.Second))

	relay := &fixtureRelay{}
	for _, delivery := range firstDeliveries {
		relay.wraps = append(relay.wraps, delivery.GiftWrap)
	}
	member := newCustodyWorkspace(t, f.memberAKey)
	if _, err := epochcustody.Observe(context.Background(), relay, []string{"wss://relay.test"},
		member.custodian, f.at.Add(2*time.Minute)); err != nil {
		t.Fatalf("member sync: %v", err)
	}

	payloadFor := func(key string) protocol.MemoryAppendPayload {
		payload := protocol.MemoryAppendPayload{
			Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
			Key: key, Scope: protocol.MemoryScopeTeam, ScopeRef: f.team,
			Owner: f.memberA, Title: "Northgate", Body: secret, Tags: []string{"diligence"},
			Sensitivity: protocol.MemorySensitivityPrivate,
		}
		memoryID, err := protocol.MemoryID(f.repository, payload)
		if err != nil {
			t.Fatal(err)
		}
		payload.MemoryID = memoryID
		return payload
	}

	// The baseline: while the projection and custody agree, sealing works and
	// seals under epoch 1. Without this the refusal below would prove only
	// that sealing is broken.
	sealedAtOne, epoch, err := cliapp.SealMemoryPayload(context.Background(), member.custodian,
		f.teamEpochs(), f.repository, payloadFor("incident/northgate"))
	if err != nil {
		t.Fatalf("sealing while current was refused: %v", err)
	}
	if epoch != firstSet.Epoch {
		t.Fatalf("sealed under epoch %d, want %d", epoch, firstSet.Epoch)
	}

	// The team rotates. The rotation is signed and indexed; the member's
	// workspace is not told and does not sync.
	secondSet := f.recipientSetForNextEpoch()
	if secondSet.Epoch != firstSet.Epoch+1 {
		t.Fatalf("second rotation epoch = %d, want %d", secondSet.Epoch, firstSet.Epoch+1)
	}
	rotation2 := f.publishRotation(secondSet, rotation1.ID.Hex(), f.at.Add(4*time.Minute), rotation1.ID.Hex())
	secondKey, secondDeliveries := f.distribute(rotation2, secondSet, f.at.Add(4*time.Minute+time.Second))
	if secondKey.Bytes() == firstKey.Bytes() {
		t.Fatal("the rotation reused the previous epoch's key material")
	}

	t.Run("the unsynced workspace is refused rather than sealing under the epoch it holds", func(t *testing.T) {
		_, _, err := cliapp.SealMemoryPayload(context.Background(), member.custodian,
			f.teamEpochs(), f.repository, payloadFor("incident/eastgate"))
		if err == nil {
			t.Fatal("a workspace one rotation behind sealed a team memory")
		}
		if !errors.Is(err, epochcustody.ErrStaleEpoch) {
			t.Fatalf("refusal = %v, want ErrStaleEpoch", err)
		}
		// The operator has to be told what to do about it, and the answer is
		// not "retry".
		if !strings.Contains(err.Error(), "manifest grant sync-keys") {
			t.Fatalf("the refusal does not name the remediation: %v", err)
		}
		var outcome *cliapp.OutcomeError
		if !errors.As(err, &outcome) || outcome.Code != "epoch_key_stale" {
			t.Fatalf("refusal is not classified as a stale epoch: %#v", outcome)
		}
	})

	t.Run("and the record it would have written is unopenable by a member holding only the current epoch", func(t *testing.T) {
		// This is the loss the refusal prevents, performed against the record
		// sealed under epoch 1 while it was still current. A workspace that
		// joined at epoch 2 holds epoch 2 and nothing else.
		if _, err := nip34.OpenMemoryContent(secondKey, sealedAtOne.Sealed, nip34.MemoryContentBinding{
			Repository: f.repository, MemoryID: sealedAtOne.MemoryID, Team: f.team, Epoch: secondSet.Epoch,
		}); err == nil {
			t.Fatal("a memory sealed under the previous epoch opened under the current one")
		}
	})

	t.Run("syncing the rotation makes the same command succeed, under the current epoch", func(t *testing.T) {
		for _, delivery := range secondDeliveries {
			relay.wraps = append(relay.wraps, delivery.GiftWrap)
		}
		synced := member.reopen(t, f.memberAKey)
		if _, err := epochcustody.Observe(context.Background(), relay, []string{"wss://relay.test"},
			synced.custodian, f.at.Add(5*time.Minute)); err != nil {
			t.Fatalf("member resync: %v", err)
		}
		payload, epoch, err := cliapp.SealMemoryPayload(context.Background(), synced.custodian,
			f.teamEpochs(), f.repository, payloadFor("incident/eastgate"))
		if err != nil {
			t.Fatalf("sealing after a resync was refused: %v", err)
		}
		if epoch != secondSet.Epoch {
			t.Fatalf("sealed under epoch %d after resync, want %d", epoch, secondSet.Epoch)
		}
		// And it opens for somebody holding only the current epoch, which is
		// the property the refusal was protecting.
		content, err := nip34.OpenMemoryContent(secondKey, payload.Sealed, nip34.MemoryContentBinding{
			Repository: f.repository, MemoryID: payload.MemoryID, Team: f.team, Epoch: secondSet.Epoch,
		})
		if err != nil {
			t.Fatalf("the resealed memory does not open under the current epoch: %v", err)
		}
		if content.Body != secret {
			t.Fatalf("decrypted body = %q", content.Body)
		}
	})
}
