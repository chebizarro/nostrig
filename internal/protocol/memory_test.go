package protocol_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestMemoryGoldenVectors(t *testing.T) {
	paths, err := filepath.Glob("testdata/memory/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("memory golden vector count = %d, want 2", len(paths))
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var event gonostr.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if _, err := protocol.DecodeEvent(&event); err != nil {
			t.Fatalf("%s rejected: %v", path, err)
		}
	}
}

func TestMemoryIdentityCanonicalExplicitKey(t *testing.T) {
	key := gonostr.Generate()
	repository, _ := memoryCoordinates(t, key.Public().Hex())
	payload := protocol.MemoryAppendPayload{
		Scope: protocol.MemoryScopePersonal, Owner: key.Public().Hex(), Key: " Project/Facts ",
	}
	first, err := protocol.MemoryID(repository, payload)
	if err != nil {
		t.Fatal(err)
	}
	payload.Key = "project/facts"
	second, err := protocol.MemoryID(repository, payload)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || !strings.HasPrefix(first, "mem-") || len(first) != 68 {
		t.Fatalf("memory IDs differ: %q %q", first, second)
	}
}

func TestMemoryOperationUsesOuterSignerAndStrictShapes(t *testing.T) {
	owner := gonostr.Generate()
	repository, policy := memoryCoordinates(t, owner.Public().Hex())
	payload := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: " Project/Facts ", Scope: protocol.MemoryScopePersonal, Owner: owner.Public().Hex(),
		Title: "Facts", Body: "Keep this", Tags: []string{"agent", "repo"},
		SourceTaskIDs: []string{"task-1"}, SourceEventIDs: []string{strings.Repeat("1", 64)},
		Sensitivity: protocol.MemorySensitivityInternal,
	}
	payload.MemoryID = mustMemoryID(t, repository, payload)
	event := signedMemoryOperation(t, owner, repository, policy, 10, nil, payload)
	operation, err := protocol.ValidateOperationEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	decoded, canonical, err := protocol.CanonicalMemoryAppendPayload(operation, event.PubKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Key != "project/facts" || !json.Valid(canonical) {
		t.Fatalf("payload was not canonicalized: %#v %s", decoded, canonical)
	}

	forged := payload
	forged.Owner = gonostr.Generate().Public().Hex()
	forged.MemoryID = mustMemoryID(t, repository, forged)
	forgedEvent := signedMemoryOperation(t, owner, repository, policy, 11, nil, forged)
	if _, err := protocol.ValidateOperationEvent(forgedEvent); err == nil {
		t.Fatal("forged personal owner was accepted")
	}

	unsupported := payload
	unsupported.Sensitivity = protocol.MemorySensitivityPrivate
	unsupported.MemoryID = mustMemoryID(t, repository, unsupported)
	raw, _ := json.Marshal(unsupported)
	if _, err := manifestnostr.BuildManifestOperationEvent(memoryOperation(repository, policy, nil, raw), time.Unix(12, 0)); err == nil {
		t.Fatal("private plaintext memory was accepted")
	}

	forget := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionForget,
		MemoryID: payload.MemoryID, Key: "project/facts", Scope: protocol.MemoryScopePersonal, Owner: owner.Public().Hex(),
		Body: "must not survive",
	}
	raw, _ = json.Marshal(forget)
	if _, err := manifestnostr.BuildManifestOperationEvent(memoryOperation(repository, policy, []string{event.ID.Hex()}, raw), time.Unix(13, 0)); err == nil {
		t.Fatal("forget content was accepted")
	}
}

func TestMemoryPayloadRejectsMalformedIdentityAndCollections(t *testing.T) {
	owner := gonostr.Generate()
	repository, policy := memoryCoordinates(t, owner.Public().Hex())
	base := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: "facts", Scope: protocol.MemoryScopePersonal, Owner: owner.Public().Hex(),
		Body: "body", Sensitivity: protocol.MemorySensitivityInternal,
	}
	base.MemoryID = mustMemoryID(t, repository, base)
	tests := []struct {
		name   string
		mutate func(*protocol.MemoryAppendPayload)
	}{
		{"wrong ID", func(payload *protocol.MemoryAppendPayload) { payload.MemoryID = "mem-" + strings.Repeat("0", 64) }},
		{"malformed owner", func(payload *protocol.MemoryAppendPayload) { payload.Owner = strings.Repeat("A", 64) }},
		{"agent missing ref", func(payload *protocol.MemoryAppendPayload) { payload.Scope = protocol.MemoryScopeAgent }},
		{"repository wrong ref", func(payload *protocol.MemoryAppendPayload) {
			payload.Scope = protocol.MemoryScopeRepository
			payload.ScopeRef = "wrong"
		}},
		{"unsorted tags", func(payload *protocol.MemoryAppendPayload) { payload.Tags = []string{"z", "a"} }},
		{"malformed source event", func(payload *protocol.MemoryAppendPayload) {
			payload.SourceEventIDs = []string{strings.Repeat("G", 64)}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := base
			test.mutate(&payload)
			raw, _ := json.Marshal(payload)
			if _, err := manifestnostr.BuildManifestOperationEvent(memoryOperation(repository, policy, nil, raw), time.Unix(15, 0)); err == nil {
				t.Fatal("malformed memory payload was accepted")
			}
		})
	}
}

func TestMemorySnapshotEntityIsTypedAndDigestChecked(t *testing.T) {
	owner := gonostr.Generate()
	repository, policy := memoryCoordinates(t, owner.Public().Hex())
	payload := protocol.MemoryAppendPayload{Key: "facts", Scope: protocol.MemoryScopePersonal, Owner: owner.Public().Hex()}
	memoryID := mustMemoryID(t, repository, payload)
	frontier := []string{strings.Repeat("3", 64)}
	snapshot := protocol.MemorySnapshotV1{
		Schema: protocol.SchemaMemorySnapshotV1, Repository: repository, Policy: policy,
		PolicyEventID: strings.Repeat("2", 64), MemoryID: memoryID, Key: "facts",
		Scope: protocol.MemoryScopePersonal, Owner: owner.Public().Hex(), Title: "Facts", Body: "Remember",
		Sensitivity: protocol.MemorySensitivityInternal, CreatedAt: 10, UpdatedAt: 20,
		WinnerEventID: frontier[0], Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier),
		Completeness: protocol.MemoryCompletenessComplete,
	}
	snapshot.StateDigest, _ = protocol.MemorySnapshotStateDigest(snapshot)
	entity, err := protocol.BuildMemorySnapshotEntity(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildManifestCollaborationEntityEvent(entity, time.Unix(20, 0))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := protocol.ValidateCollaborationEntityEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	got, err := protocol.DecodeMemorySnapshot(*decoded)
	if err != nil || got.StateDigest != snapshot.StateDigest {
		t.Fatalf("decoded snapshot=%#v err=%v", got, err)
	}

	got.Body = "tampered"
	entity.Data, _ = json.Marshal(got)
	if _, err := manifestnostr.BuildManifestCollaborationEntityEvent(entity, time.Unix(21, 0)); err == nil {
		t.Fatal("snapshot with stale state digest was accepted")
	}
}

func memoryCoordinates(t *testing.T, owner string) (string, string) {
	t.Helper()
	repository := "30617:" + owner + ":memory-tests"
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + owner + ":" + d
}

func mustMemoryID(t *testing.T, repository string, payload protocol.MemoryAppendPayload) string {
	t.Helper()
	memoryID, err := protocol.MemoryID(repository, payload)
	if err != nil {
		t.Fatal(err)
	}
	return memoryID
}

func memoryOperation(repository, policy string, parents []string, value json.RawMessage) protocol.Operation {
	return protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: repository, Policy: policy, PolicyEventID: strings.Repeat("2", 64),
		Parents: parents, Value: value,
	}
}

func signedMemoryOperation(t *testing.T, signer gonostr.SecretKey, repository, policy string, createdAt int64, parents []string, payload protocol.MemoryAppendPayload) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildManifestOperationEvent(memoryOperation(repository, policy, parents, raw), time.Unix(createdAt, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(signer); err != nil {
		t.Fatal(err)
	}
	return event
}
