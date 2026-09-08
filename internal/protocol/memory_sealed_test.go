package protocol_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The rules that make a sealed memory meaningfully sealed rather than
// nominally sealed.
//
// Each subtest is a way the sentence "a removed member cannot read this" could
// have been false while the record still validated. The positive case comes
// first, because a suite where nothing is ever accepted proves only that the
// validator says no.
func TestSealedMemoryRules(t *testing.T) {
	owner := gonostr.Generate()
	repository, policy := memoryCoordinates(t, owner.Public().Hex())
	team := sealedTestTeam(t, owner.Public().Hex(), repository)
	key := manifestnostr.NewTeamEpochKey([32]byte{1, 2, 3, 4, 5, 6, 7, 8})

	base := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: "northgate", Scope: protocol.MemoryScopeTeam, ScopeRef: team,
		Owner: owner.Public().Hex(), Sensitivity: protocol.MemorySensitivityPrivate,
	}
	base.MemoryID = mustMemoryID(t, repository, base)
	sealed, err := manifestnostr.SealMemoryContent(key, manifestnostr.MemoryContentBinding{
		Repository: repository, MemoryID: base.MemoryID, Team: team, Epoch: 2,
	}, "Acquire Northgate", "before the announcement", []string{"m-and-a"})
	if err != nil {
		t.Fatal(err)
	}
	base.Sealed = &sealed

	t.Run("a sealed memory is accepted and carries no plaintext content", func(t *testing.T) {
		event := buildSealedMemory(t, repository, policy, base, 20)
		for _, needle := range []string{"Acquire Northgate", "before the announcement", "m-and-a"} {
			if strings.Contains(event.Content, needle) {
				t.Fatalf("sealed memory content leaked %q on the wire: %s", needle, event.Content)
			}
		}
		// Positive control: the event really does carry the ciphertext, so the
		// absence above is confidentiality rather than an empty event.
		if !strings.Contains(event.Content, sealed.Ciphertext) {
			t.Fatalf("the sealed record is not on the wire at all: %s", event.Content)
		}
	})

	t.Run("the epoch key opens it and yields the original content", func(t *testing.T) {
		content, err := manifestnostr.OpenMemoryContent(key, &sealed, manifestnostr.MemoryContentBinding{
			Repository: repository, MemoryID: base.MemoryID, Team: team, Epoch: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if content.Title != "Acquire Northgate" || content.Body != "before the announcement" ||
			len(content.Tags) != 1 || content.Tags[0] != "m-and-a" {
			t.Fatalf("opened content = %#v", content)
		}
	})

	rejections := []struct {
		name   string
		mutate func(*protocol.MemoryAppendPayload)
	}{
		{"plaintext title beside the ciphertext", func(p *protocol.MemoryAppendPayload) { p.Title = "Acquire Northgate" }},
		{"plaintext body beside the ciphertext", func(p *protocol.MemoryAppendPayload) { p.Body = "before the announcement" }},
		{"plaintext tags beside the ciphertext", func(p *protocol.MemoryAppendPayload) { p.Tags = []string{"m-and-a"} }},
		{"no sealed record at all", func(p *protocol.MemoryAppendPayload) { p.Sealed = nil }},
		// Rejected by two independent rules -- the explicit team-scope rule and
		// the scope_ref/sealing-team rule -- so this asserts the outcome, not
		// either rule. Removing the explicit rule alone still rejects it; that
		// is recorded beside the rule itself rather than implied here.
		{"a personal-scope memory cannot be sealed", func(p *protocol.MemoryAppendPayload) {
			p.Scope, p.ScopeRef = protocol.MemoryScopePersonal, ""
		}},
		{"sealed under a team the memory does not belong to", func(p *protocol.MemoryAppendPayload) {
			other := *p.Sealed
			other.Team = sealedTestTeam(t, p.Owner, "30617:"+p.Owner+":other-repo")
			p.Sealed = &other
		}},
		{"an auto key is a public digest of the plaintext", func(p *protocol.MemoryAppendPayload) {
			p.Key = "auto-" + strings.Repeat("a", 64)
		}},
		{"plaintext where ciphertext was promised", func(p *protocol.MemoryAppendPayload) {
			plain := *p.Sealed
			plain.Ciphertext = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("Acquire Northgate", 16)))
			p.Sealed = &plain
		}},
		{"epoch zero names no rotation", func(p *protocol.MemoryAppendPayload) {
			zero := *p.Sealed
			zero.Epoch = 0
			p.Sealed = &zero
		}},
		{"the wrong sealed schema", func(p *protocol.MemoryAppendPayload) {
			wrong := *p.Sealed
			wrong.Schema = "manifest.something-else.v1"
			p.Sealed = &wrong
		}},
	}
	for index, rejection := range rejections {
		t.Run(rejection.name, func(t *testing.T) {
			payload := base
			rejection.mutate(&payload)
			payload.MemoryID = mustMemoryID(t, repository, payload)
			raw, marshalErr := json.Marshal(payload)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			operation := memoryOperation(repository, policy, nil, raw)
			at := time.Unix(int64(100+index), 0)
			if _, err := manifestnostr.BuildManifestOperationEvent(operation, at); err == nil {
				t.Fatalf("a sealed memory with %s was accepted", rejection.name)
			}
		})
	}

	t.Run("a plaintext sensitivity may not carry sealed content", func(t *testing.T) {
		payload := base
		payload.Sensitivity = protocol.MemorySensitivityInternal
		payload.Title = "Acquire Northgate"
		payload.MemoryID = mustMemoryID(t, repository, payload)
		raw, _ := json.Marshal(payload)
		if _, err := manifestnostr.BuildManifestOperationEvent(memoryOperation(repository, policy, nil, raw), time.Unix(200, 0)); err == nil {
			t.Fatal("an internal memory carrying sealed content was accepted")
		}
	})

	t.Run("a forget tombstone may not carry sealed content", func(t *testing.T) {
		payload := protocol.MemoryAppendPayload{
			Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionForget,
			MemoryID: base.MemoryID, Key: base.Key, Scope: protocol.MemoryScopeTeam,
			ScopeRef: team, Owner: base.Owner, Sealed: &sealed,
		}
		raw, _ := json.Marshal(payload)
		if _, err := manifestnostr.BuildManifestOperationEvent(memoryOperation(repository, policy, nil, raw), time.Unix(201, 0)); err == nil {
			t.Fatal("a tombstone carrying sealed content was accepted")
		}
	})
}

// A member of the epoch cannot re-attribute another member's ciphertext.
//
// This is the gap NIP-44 v2 leaves: it has no associated data, and every record
// in one team and epoch is sealed under one key, so the cipher alone cannot tell
// which record a ciphertext belongs to. The binding lives inside the plaintext
// for exactly this test to catch.
func TestSealedMemoryRefusesASplicedCiphertext(t *testing.T) {
	owner := gonostr.Generate()
	repository, _ := memoryCoordinates(t, owner.Public().Hex())
	team := sealedTestTeam(t, owner.Public().Hex(), repository)
	key := manifestnostr.NewTeamEpochKey([32]byte{9, 9, 9})

	victim := manifestnostr.MemoryContentBinding{
		Repository: repository, MemoryID: "mem-" + strings.Repeat("a", 64), Team: team, Epoch: 3,
	}
	sealed, err := manifestnostr.SealMemoryContent(key, victim, "board minutes", "the number is 400", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The baseline: it opens for the record it was sealed for.
	if _, err := manifestnostr.OpenMemoryContent(key, &sealed, victim); err != nil {
		t.Fatalf("the victim could not open its own content: %v", err)
	}

	attacker := victim
	attacker.MemoryID = "mem-" + strings.Repeat("b", 64)
	if _, err := manifestnostr.OpenMemoryContent(key, &sealed, attacker); err == nil {
		t.Fatal("ciphertext spliced into another memory was opened")
	}

	wrongEpoch := victim
	wrongEpoch.Epoch = 4
	if _, err := manifestnostr.OpenMemoryContent(key, &sealed, wrongEpoch); err == nil {
		t.Fatal("ciphertext was opened under an epoch it was not sealed for")
	}
}

// Every failure mode returns the same error, so no caller can classify a
// ciphertext it cannot read.
func TestOpenSealedContentIsNotADecryptionOracle(t *testing.T) {
	owner := gonostr.Generate()
	repository, _ := memoryCoordinates(t, owner.Public().Hex())
	team := sealedTestTeam(t, owner.Public().Hex(), repository)
	binding := manifestnostr.MemoryContentBinding{
		Repository: repository, MemoryID: "mem-" + strings.Repeat("c", 64), Team: team, Epoch: 5,
	}
	key := manifestnostr.NewTeamEpochKey([32]byte{4})
	sealed, err := manifestnostr.SealMemoryContent(key, binding, "title", "body", nil)
	if err != nil {
		t.Fatal(err)
	}

	other := manifestnostr.NewTeamEpochKey([32]byte{5})
	tampered := sealed
	tampered.Ciphertext = flipLastCiphertextByte(t, sealed.Ciphertext)
	malformed := sealed
	malformed.Ciphertext = "not base64 at all !!"
	spliced := binding
	spliced.MemoryID = "mem-" + strings.Repeat("d", 64)

	failures := []struct {
		name string
		run  func() error
	}{
		{"wrong key", func() error { _, err := manifestnostr.OpenMemoryContent(other, &sealed, binding); return err }},
		{"tampered ciphertext", func() error { _, err := manifestnostr.OpenMemoryContent(key, &tampered, binding); return err }},
		{"malformed frame", func() error { _, err := manifestnostr.OpenMemoryContent(key, &malformed, binding); return err }},
		{"spliced binding", func() error { _, err := manifestnostr.OpenMemoryContent(key, &sealed, spliced); return err }},
		{"absent record", func() error { _, err := manifestnostr.OpenMemoryContent(key, nil, binding); return err }},
	}
	for _, failure := range failures {
		err := failure.run()
		if err == nil {
			t.Fatalf("%s opened", failure.name)
		}
		if err.Error() != manifestnostr.ErrSealedContent.Error() {
			t.Fatalf("%s returned a distinguishable error %q; every failure must be indistinguishable "+
				"or the opener is a classification oracle for ciphertext the caller cannot read", failure.name, err)
		}
	}
}

func buildSealedMemory(t *testing.T, repository, policy string, payload protocol.MemoryAppendPayload, at int64) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildManifestOperationEvent(memoryOperation(repository, policy, nil, raw), time.Unix(at, 0))
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func sealedTestTeam(t *testing.T, owner, repository string) string {
	t.Helper()
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return team
}

func flipLastCiphertextByte(t *testing.T, ciphertext string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0xff
	return base64.StdEncoding.EncodeToString(raw)
}

// A sealed snapshot commits to its own ciphertext.
//
// The state digest is what a rebuilt projection is checked against, so if it
// did not cover the sealed record then an index could serve a memory whose
// ciphertext had been swapped for another and every digest check would still
// pass. The swap would fail to open -- the binding sees to that -- but it would
// fail as corruption at read time rather than as tampering at write time, and
// the two are not the same thing to an operator.
func TestSealedMemorySnapshotDigestCoversTheCiphertext(t *testing.T) {
	owner := gonostr.Generate()
	repository, policy := memoryCoordinates(t, owner.Public().Hex())
	team := sealedTestTeam(t, owner.Public().Hex(), repository)
	key := manifestnostr.NewTeamEpochKey([32]byte{7})

	payload := protocol.MemoryAppendPayload{
		Key: "board/minutes", Scope: protocol.MemoryScopeTeam, ScopeRef: team, Owner: owner.Public().Hex(),
	}
	memoryID := mustMemoryID(t, repository, payload)
	binding := manifestnostr.MemoryContentBinding{Repository: repository, MemoryID: memoryID, Team: team, Epoch: 6}
	sealed, err := manifestnostr.SealMemoryContent(key, binding, "minutes", "the number is 400", nil)
	if err != nil {
		t.Fatal(err)
	}
	frontier := []string{strings.Repeat("3", 64)}
	snapshot := protocol.MemorySnapshotV1{
		Schema: protocol.SchemaMemorySnapshotV1, Repository: repository, Policy: policy,
		PolicyEventID: strings.Repeat("2", 64), MemoryID: memoryID, Key: "board/minutes",
		Scope: protocol.MemoryScopeTeam, ScopeRef: team, Owner: owner.Public().Hex(),
		Sensitivity: protocol.MemorySensitivityPrivate, Sealed: &sealed,
		CreatedAt: 10, UpdatedAt: 20, WinnerEventID: frontier[0], Frontier: frontier,
		FrontierDigest: protocol.FrontierDigest(frontier), Completeness: protocol.MemoryCompletenessComplete,
	}
	snapshot.StateDigest, err = protocol.MemorySnapshotStateDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	entity, err := protocol.BuildMemorySnapshotEntity(snapshot)
	if err != nil {
		t.Fatalf("a sealed snapshot was rejected: %v", err)
	}
	decoded, err := protocol.DecodeMemorySnapshot(entity)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Title != "" || decoded.Body != "" || decoded.Sealed == nil {
		t.Fatalf("decoded sealed snapshot = %#v", decoded)
	}

	other, err := manifestnostr.SealMemoryContent(key, binding, "minutes", "the number is 4", nil)
	if err != nil {
		t.Fatal(err)
	}
	swapped := snapshot
	swapped.Sealed = &other
	if err := func() error { _, err := protocol.BuildMemorySnapshotEntity(swapped); return err }(); err == nil {
		t.Fatal("a snapshot whose ciphertext was swapped kept its state digest")
	}

	// A plaintext snapshot may not carry a sealed record either, or a writer
	// could publish both and let each reader choose which one it believed.
	both := snapshot
	both.Sensitivity = protocol.MemorySensitivityInternal
	both.Title = "minutes"
	both.StateDigest, _ = protocol.MemorySnapshotStateDigest(both)
	if _, err := protocol.BuildMemorySnapshotEntity(both); err == nil {
		t.Fatal("a plaintext snapshot carrying sealed content was accepted")
	}
}
