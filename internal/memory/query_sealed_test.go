package memory

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/epochcustody"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type testSelfSealer struct{ secret gonostr.SecretKey }

func (s *testSelfSealer) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	return s.secret.Public(), nil
}

func (s *testSelfSealer) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	signer, err := nip34.NewPrivateKeySigner(s.secret.Hex())
	if err != nil {
		return "", err
	}
	return signer.Encrypt(ctx, plaintext, recipient)
}

func (s *testSelfSealer) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	signer, err := nip34.NewPrivateKeySigner(s.secret.Hex())
	if err != nil {
		return "", err
	}
	return signer.Decrypt(ctx, ciphertext, sender)
}

func sealedTestTeam(t *testing.T, owner string) string {
	t.Helper()
	org, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, "30617:"+owner+":d/repo", "acme")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, org, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return team
}

func newTestCustodian(t *testing.T, root string, secret gonostr.SecretKey) *epochcustody.Custodian {
	t.Helper()
	store, err := epochcustody.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	custodian, err := epochcustody.NewCustodian(store, &testSelfSealer{secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return custodian
}

func mustWriteCustodyFile(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, ".manifest")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, epochcustody.CustodyFileName)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.WriteFile(path, []byte(`{"schema":"manifest.epoch-custody.v1","records":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func sealedMemoryRecord(t *testing.T, team string, epoch uint64, keyName, title, body string, tags []string) indexstore.MemoryRecord {
	t.Helper()
	repo := "30617:0000000000000000000000000000000000000000000000000000000000000000:d/repo"
	memID := "mem-" + strings.Repeat("a", 64)
	epochKey := nip34.NewTeamEpochKey([32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32})
	sealed, err := nip34.SealMemoryContent(epochKey, nip34.MemoryContentBinding{
		Repository: repo, MemoryID: memID, Team: team, Epoch: epoch,
	}, title, body, tags)
	if err != nil {
		t.Fatal(err)
	}
	return indexstore.MemoryRecord{
		Key: indexstore.MemoryKey{Repository: repo, MemoryID: memID},
		Snapshot: protocol.MemorySnapshotV1{
			Key: keyName, Sensitivity: protocol.MemorySensitivityPrivate,
			Sealed:    &sealed,
			UpdatedAt: 1,
		},
		Completeness: indexstore.CompletenessComplete,
	}
}

func plaintextMemoryRecord(keyName, title, body string) indexstore.MemoryRecord {
	return indexstore.MemoryRecord{
		Key: indexstore.MemoryKey{
			Repository: "30617:0000000000000000000000000000000000000000000000000000000000000000:d/repo",
			MemoryID:   "mem-" + strings.Repeat("b", 64),
		},
		Snapshot: protocol.MemorySnapshotV1{
			Key: keyName, Title: title, Body: body,
			Sensitivity: protocol.MemorySensitivityInternal,
			UpdatedAt:   1,
		},
		Completeness: indexstore.CompletenessComplete,
	}
}

// ---------------------------------------------------------------------------
// openSealedForKeyHolder tests
// ---------------------------------------------------------------------------

func TestOpenSealedForKeyHolder_PlaintextRecord_ReturnsAsIs(t *testing.T) {
	record := plaintextMemoryRecord("plain", "title", "body")
	opened, include, err := openSealedForKeyHolder(context.Background(), nil, record)
	if err != nil {
		t.Fatal(err)
	}
	if !include {
		t.Fatal("plaintext record should be included")
	}
	if opened.Snapshot.Title != "title" || opened.Snapshot.Body != "body" {
		t.Fatalf("plaintext content changed: %+v", opened.Snapshot)
	}
}

func TestOpenSealedForKeyHolder_SealedNilCustodian_Omitted(t *testing.T) {
	secret := gonostr.Generate()
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	record := sealedMemoryRecord(t, team, 1, "northgate", "Acquire", "body", nil)
	_, include, _ := openSealedForKeyHolder(context.Background(), nil, record)
	if include {
		t.Fatal("sealed record with nil custodian should be omitted")
	}
}

func TestOpenSealedForKeyHolder_SealedKeyHolder_WrongKey_Omitted(t *testing.T) {
	secret := gonostr.Generate()
	root := t.TempDir()
	mustWriteCustodyFile(t, root)

	custodian := newTestCustodian(t, root, secret)
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	record := sealedMemoryRecord(t, team, 1, "northgate", "Acquire Northgate", "before announcement", []string{"m-and-a"})

	material := [32]byte{}
	copy(material[:], strings.Repeat("k", 32))
	if _, err := custodian.Adopt(context.Background(), nip34.ReceivedEpochKey{
		Team: team, Epoch: 1, Rotation: strings.Repeat("ab", 32),
		Recipient: strings.ToLower(secret.Public().Hex()),
		Key:       nip34.NewTeamEpochKey(material),
	}); err != nil {
		t.Fatal(err)
	}

	_, include, _ := openSealedForKeyHolder(context.Background(), custodian, record)
	if include {
		t.Fatal("sealed with a different epoch key than custody holds should fail to open")
	}
}

func TestOpenSealedForKeyHolder_SealedKeyHolderMatching_Decrypted(t *testing.T) {
	secret := gonostr.Generate()
	root := t.TempDir()
	mustWriteCustodyFile(t, root)

	custodian := newTestCustodian(t, root, secret)
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	epochMaterial := [32]byte{}
	copy(epochMaterial[:], strings.Repeat("k", 32))
	epochKey := nip34.NewTeamEpochKey(epochMaterial)
	if _, err := custodian.Adopt(context.Background(), nip34.ReceivedEpochKey{
		Team: team, Epoch: 1, Rotation: strings.Repeat("ab", 32),
		Recipient: strings.ToLower(secret.Public().Hex()),
		Key:       epochKey,
	}); err != nil {
		t.Fatal(err)
	}

	repo := "30617:0000000000000000000000000000000000000000000000000000000000000000:d/repo"
	memID := "mem-" + strings.Repeat("c", 64)
	sealed, err := nip34.SealMemoryContent(epochKey, nip34.MemoryContentBinding{
		Repository: repo, MemoryID: memID, Team: team, Epoch: 1,
	}, "Acquire Northgate", "before the announcement", []string{"m-and-a"})
	if err != nil {
		t.Fatal(err)
	}
	record := indexstore.MemoryRecord{
		Key: indexstore.MemoryKey{Repository: repo, MemoryID: memID},
		Snapshot: protocol.MemorySnapshotV1{
			Key: "northgate", Sensitivity: protocol.MemorySensitivityPrivate,
			Sealed:    &sealed,
			UpdatedAt: 1,
		},
		Completeness: indexstore.CompletenessComplete,
	}

	opened, include, err := openSealedForKeyHolder(context.Background(), custodian, record)
	if err != nil {
		t.Fatalf("key holder open failed: %v", err)
	}
	if !include {
		t.Fatal("key holder should include decrypted record")
	}
	if opened.Snapshot.Title != "Acquire Northgate" {
		t.Fatalf("decrypted title: %q", opened.Snapshot.Title)
	}
	if opened.Snapshot.Body != "before the announcement" {
		t.Fatalf("decrypted body: %q", opened.Snapshot.Body)
	}
	if len(opened.Snapshot.Tags) != 1 || opened.Snapshot.Tags[0] != "m-and-a" {
		t.Fatalf("decrypted tags: %v", opened.Snapshot.Tags)
	}
	if opened.Snapshot.Sealed != nil {
		t.Fatal("sealed block should be cleared after open")
	}
}

// ---------------------------------------------------------------------------
// PackPrime tests
// ---------------------------------------------------------------------------

func TestPackPrime_SealedWithNoCustodian_Omitted(t *testing.T) {
	secret := gonostr.Generate()
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	sealed := sealedMemoryRecord(t, team, 1, "sealed-key", "Sealed", "secret body", nil)
	plain := plaintextMemoryRecord("plain-key", "Plain", "clear body")

	result, err := PackPrime(context.Background(), []indexstore.MemoryRecord{sealed, plain},
		PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.OmittedSealed != 1 {
		t.Fatalf("expected 1 omitted sealed, got %d", result.OmittedSealed)
	}
	if len(result.Entries) != 1 || result.Entries[0].Key != "plain-key" {
		t.Fatalf("plain memory should be in pack; entries=%+v", result.Entries)
	}
}

func TestPackPrime_DoesNotMutateCallerRecords(t *testing.T) {
	secret := gonostr.Generate()
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	sealed := sealedMemoryRecord(t, team, 1, "sealed-key", "Sealed", "secret body", nil)
	plain := plaintextMemoryRecord("plain-key", "Plain", "clear body")
	records := []indexstore.MemoryRecord{sealed, plain}

	if _, err := PackPrime(context.Background(), records,
		PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), nil); err != nil {
		t.Fatal(err)
	}
	if records[0].Key != sealed.Key || records[1].Key != plain.Key {
		t.Fatalf("PackPrime mutated caller records: got [%s, %s], want [%s, %s]",
			records[0].Key.MemoryID, records[1].Key.MemoryID, sealed.Key.MemoryID, plain.Key.MemoryID)
	}
}

func TestPackPrime_SealedKeyHolder_OmittedBecauseWrongKey(t *testing.T) {
	secret := gonostr.Generate()
	root := t.TempDir()
	mustWriteCustodyFile(t, root)
	custodian := newTestCustodian(t, root, secret)
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))

	randomKey := [32]byte{}
	rand.Read(randomKey[:])
	otherKey := nip34.NewTeamEpochKey(randomKey)
	if _, err := custodian.Adopt(context.Background(), nip34.ReceivedEpochKey{
		Team: team, Epoch: 1, Rotation: strings.Repeat("cd", 32),
		Recipient: strings.ToLower(secret.Public().Hex()),
		Key:       otherKey,
	}); err != nil {
		t.Fatal(err)
	}

	secret2 := gonostr.Generate()
	team2 := sealedTestTeam(t, strings.ToLower(secret2.Public().Hex()))
	sealed := sealedMemoryRecord(t, team2, 1, "sealed-key", "Should not open", "body", nil)
	plain := plaintextMemoryRecord("plain-key", "Plain", "clear body")

	result, err := PackPrime(context.Background(), []indexstore.MemoryRecord{sealed, plain},
		PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), custodian)
	if err != nil {
		t.Fatal(err)
	}
	if result.OmittedSealed != 1 {
		t.Fatalf("expected 1 omitted sealed (wrong key), got %d", result.OmittedSealed)
	}
	if len(result.Entries) != 1 || result.Entries[0].Key != "plain-key" {
		t.Fatalf("plain should be in pack; entries=%+v", result.Entries)
	}
}

func TestPackPrime_SealedKeyHolderMatching_DecryptedInPack(t *testing.T) {
	secret := gonostr.Generate()
	root := t.TempDir()
	mustWriteCustodyFile(t, root)
	custodian := newTestCustodian(t, root, secret)
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))

	epochMaterial := [32]byte{}
	copy(epochMaterial[:], strings.Repeat("k", 32))
	epochKey := nip34.NewTeamEpochKey(epochMaterial)
	if _, err := custodian.Adopt(context.Background(), nip34.ReceivedEpochKey{
		Team: team, Epoch: 1, Rotation: strings.Repeat("ef", 32),
		Recipient: strings.ToLower(secret.Public().Hex()),
		Key:       epochKey,
	}); err != nil {
		t.Fatal(err)
	}

	repo := "30617:0000000000000000000000000000000000000000000000000000000000000000:d/repo"
	memID := "mem-" + strings.Repeat("d", 64)
	sealed, err := nip34.SealMemoryContent(epochKey, nip34.MemoryContentBinding{
		Repository: repo, MemoryID: memID, Team: team, Epoch: 1,
	}, "Secret Project", "details here", []string{"internal"})
	if err != nil {
		t.Fatal(err)
	}
	sealedRecord := indexstore.MemoryRecord{
		Key: indexstore.MemoryKey{Repository: repo, MemoryID: memID},
		Snapshot: protocol.MemorySnapshotV1{
			Key: "secret-project", Sensitivity: protocol.MemorySensitivityPrivate,
			Sealed:    &sealed,
			UpdatedAt: 1,
		},
		Completeness: indexstore.CompletenessComplete,
	}
	plainRecord := plaintextMemoryRecord("plain-key", "Plain", "clear body")

	result, err := PackPrime(context.Background(), []indexstore.MemoryRecord{plainRecord, sealedRecord},
		PrimeRequest{Repository: "repo", Query: "Secret", MaxBytes: 1000}, "gen", time.Unix(1, 0), custodian)
	if err != nil {
		t.Fatal(err)
	}
	if result.OmittedSealed != 0 {
		t.Fatalf("key holder should not omit sealed: %d", result.OmittedSealed)
	}
	hasDecrypted := false
	for _, entry := range result.Entries {
		if entry.Key == "secret-project" && entry.Title == "Secret Project" && entry.Body == "details here" {
			hasDecrypted = true
		}
	}
	if !hasDecrypted {
		t.Fatalf("decrypted sealed memory should be in pack; entries=%+v", result.Entries)
	}
}

func TestPackPrime_SealedOpenUsesCallerContext(t *testing.T) {
	custodian, sealed := sealedSearchHolder(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := PackPrime(ctx, []indexstore.MemoryRecord{sealed},
		PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), custodian)
	if err != nil {
		t.Fatal(err)
	}
	if result.OmittedSealed != 1 {
		t.Fatalf("canceled sealed open omitted %d records, want 1", result.OmittedSealed)
	}
	if len(result.Entries) != 0 {
		t.Fatalf("canceled sealed open packed entries: %+v", result.Entries)
	}
}

// ---------------------------------------------------------------------------
// Four-way consistency test — same fixture, all four paths
// ---------------------------------------------------------------------------

func TestFourWayConsistency_AllPathsSkipOrOpenSame(t *testing.T) {
	secret := gonostr.Generate()
	root := t.TempDir()
	mustWriteCustodyFile(t, root)
	custodian := newTestCustodian(t, root, secret)

	secret2 := gonostr.Generate()
	team := sealedTestTeam(t, strings.ToLower(secret2.Public().Hex()))
	sealed := sealedMemoryRecord(t, team, 1, "sealed-key", "Sealed Title", "sealed body", nil)
	plain := plaintextMemoryRecord("plain-key", "Plain Title", "clear body")

	// Path 1: PackPrime with nil custodian (non-holder)
	result1, err := PackPrime(context.Background(), []indexstore.MemoryRecord{sealed, plain},
		PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result1.OmittedSealed != 1 || len(result1.Entries) != 1 || result1.Entries[0].Key != "plain-key" {
		t.Fatalf("path 1 (PackPrime non-holder): omitted=%d entries=%d", result1.OmittedSealed, len(result1.Entries))
	}

	// Path 2: PackPrime with wrong-key custodian (non-holder via key mismatch)
	result2, err := PackPrime(context.Background(), []indexstore.MemoryRecord{sealed, plain},
		PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), custodian)
	if err != nil {
		t.Fatal(err)
	}
	if result2.OmittedSealed != 1 || len(result2.Entries) != 1 || result2.Entries[0].Key != "plain-key" {
		t.Fatalf("path 2 (PackPrime wrong key custodian): omitted=%d entries=%d", result2.OmittedSealed, len(result2.Entries))
	}

	// Path 3: openSealedForKeyHolder with nil custodian
	_, include3, _ := openSealedForKeyHolder(context.Background(), nil, sealed)
	if include3 {
		t.Fatal("path 3 (openSealed nil custodian) should not include")
	}

	// Path 4: openSealedForKeyHolder with custodian but wrong key
	_, include4, _ := openSealedForKeyHolder(context.Background(), custodian, sealed)
	if include4 {
		t.Fatal("path 4 (openSealed wrong key) should not include")
	}

	// Same fixture with plain record — all should include
	checkInclude := func(name string, include bool) {
		t.Helper()
		if !include {
			t.Fatalf("%s: plain record should be included", name)
		}
	}
	r, _ := PackPrime(context.Background(), []indexstore.MemoryRecord{plain}, PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), nil)
	checkInclude("path1 pack", len(r.Entries) == 1)
	r, _ = PackPrime(context.Background(), []indexstore.MemoryRecord{plain}, PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), custodian)
	checkInclude("path2 pack", len(r.Entries) == 1)
	_, inc, _ := openSealedForKeyHolder(context.Background(), nil, plain)
	checkInclude("path3 openSeal", inc)
	_, inc, _ = openSealedForKeyHolder(context.Background(), custodian, plain)
	checkInclude("path4 openSeal", inc)
}

// ---------------------------------------------------------------------------
// Empty scope: sealed record with nil custodian — same as non-holder
// ---------------------------------------------------------------------------

func TestEmptyScopeSealedIsSkippedLikeNonHolder(t *testing.T) {
	secret := gonostr.Generate()
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	sealed := sealedMemoryRecord(t, team, 1, "sealed-key", "Sealed", "body", nil)

	result, err := PackPrime(context.Background(), []indexstore.MemoryRecord{sealed},
		PrimeRequest{MaxBytes: 1000}, "gen", time.Unix(1, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.OmittedSealed != 1 {
		t.Fatalf("empty scope + sealed should omit: %d", result.OmittedSealed)
	}
	if len(result.Entries) != 0 {
		t.Fatal("no entries expected")
	}
}

// ---------------------------------------------------------------------------
// Non-holder preserves the rest of the pack
// ---------------------------------------------------------------------------

func TestNonHolderSingleSealedDoesNotBreakRest(t *testing.T) {
	secret := gonostr.Generate()
	team := sealedTestTeam(t, strings.ToLower(secret.Public().Hex()))
	sealed := sealedMemoryRecord(t, team, 1, "sealed-1", "S1", "body", nil)
	plain1 := plaintextMemoryRecord("alpha", "Alpha", "first")
	plain2 := plaintextMemoryRecord("beta", "Beta", "second")

	result, err := PackPrime(context.Background(), []indexstore.MemoryRecord{plain1, sealed, plain2},
		PrimeRequest{Repository: "repo", MaxBytes: 1000}, "gen", time.Unix(1, 0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.OmittedSealed != 1 {
		t.Fatalf("expected 1 omitted, got %d", result.OmittedSealed)
	}
	if len(result.Entries) != 2 {
		t.Fatalf("two plain records should be in pack, got %d", len(result.Entries))
	}
	keys := make(map[string]bool)
	for _, e := range result.Entries {
		keys[e.Key] = true
	}
	if !keys["alpha"] || !keys["beta"] {
		t.Fatalf("missing expected keys: %v", result.Entries)
	}
}
