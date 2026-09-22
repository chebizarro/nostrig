package epochcustody

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/statepath"
)

// testSigner is the NIP-44 capability custody needs, over a raw secret key.
type testSigner struct{ secret gonostr.SecretKey }

func (s *testSigner) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	return s.secret.Public(), nil
}

func (s *testSigner) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	signer, err := nip34.NewPrivateKeySigner(s.secret.Hex())
	if err != nil {
		return "", err
	}
	return signer.Encrypt(ctx, plaintext, recipient)
}

func (s *testSigner) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	signer, err := nip34.NewPrivateKeySigner(s.secret.Hex())
	if err != nil {
		return "", err
	}
	return signer.Decrypt(ctx, ciphertext, sender)
}

const testTeam = "30910:aa11bb22cc33dd44ee55ff6677889900aabbccddeeff00112233445566778899:team/acme"

func newTestCustodian(t *testing.T, root string, secret gonostr.SecretKey) *Custodian {
	t.Helper()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	custodian, err := NewCustodian(store, &testSigner{secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return custodian
}

func received(t *testing.T, secret gonostr.SecretKey, epoch uint64, material [32]byte) nip34.ReceivedEpochKey {
	t.Helper()
	return nip34.ReceivedEpochKey{
		Team: testTeam, Epoch: epoch, Rotation: strings.Repeat("ab", 32),
		Recipient: strings.ToLower(secret.Public().Hex()),
		Key:       nip34.NewTeamEpochKey(material),
	}
}

// A key adopted by one process must be usable by the next one. That is the
// whole point of custody: without it, `--sensitivity private` would work only
// inside the single invocation that happened to sync, and every later command
// would have to re-fetch a delivery that may already have expired.
func TestAdoptedEpochKeySurvivesAFreshProcess(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	material := [32]byte{}
	copy(material[:], strings.Repeat("k", 32))

	if _, err := newTestCustodian(t, root, secret).Adopt(context.Background(), received(t, secret, 7, material)); err != nil {
		t.Fatalf("adopt: %v", err)
	}

	// A brand new Store and Custodian, as a second `manifest` invocation would
	// build. Nothing is carried over in memory.
	restarted := newTestCustodian(t, root, secret)
	key, err := restarted.Resolve(context.Background(), testTeam, 7)
	if err != nil {
		t.Fatalf("resolve after restart: %v", err)
	}
	if key.Bytes() != material {
		t.Fatal("the key reopened after restart was not the key adopted")
	}
}

// The file on disk must be ciphertext. This is the assertion that makes the
// package's central claim testable rather than merely documented.
func TestCustodyFileHoldsNoRawKeyMaterial(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	material := [32]byte{}
	copy(material[:], strings.Repeat("s", 32))

	custodian := newTestCustodian(t, root, secret)
	if _, err := custodian.Adopt(context.Background(), received(t, secret, 3, material)); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(statepath.PreferredFile(root, CustodyFileName))
	if err != nil {
		t.Fatal(err)
	}
	// Neither the bytes nor the encoding the wire uses may appear.
	if strings.Contains(string(raw), base64.StdEncoding.EncodeToString(material[:])) {
		t.Fatal("the custody file contains the base64 epoch key")
	}
	for _, encoding := range []string{string(material[:]), base64.RawStdEncoding.EncodeToString(material[:]),
		base64.URLEncoding.EncodeToString(material[:])} {
		if strings.Contains(string(raw), encoding) {
			t.Fatal("the custody file contains the epoch key material")
		}
	}
	var document Document
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Records) != 1 {
		t.Fatalf("records = %d", len(document.Records))
	}
	// And what is there is a NIP-44 v2 payload, not something that merely is
	// not the key.
	payload, err := base64.StdEncoding.DecodeString(document.Records[0].KeyCiphertext)
	if err != nil || len(payload) < 99 || payload[0] != 2 {
		t.Fatalf("held material is not a NIP-44 v2 payload: %v %d", err, len(payload))
	}
}

// Custody is sealed to one signer. A different workspace signer -- which is
// what an attacker who copied the .manifest directory has -- reaches nothing.
func TestAnotherSignerCannotOpenHeldCustody(t *testing.T) {
	root := t.TempDir()
	holder := gonostr.Generate()
	stranger := gonostr.Generate()
	material := [32]byte{}
	copy(material[:], strings.Repeat("m", 32))

	if _, err := newTestCustodian(t, root, holder).Adopt(context.Background(), received(t, holder, 2, material)); err != nil {
		t.Fatal(err)
	}

	// The stranger's own lookup finds nothing, because custody is keyed by
	// holder: it is not entitled and cannot even name the record.
	other := newTestCustodian(t, root, stranger)
	if _, err := other.Resolve(context.Background(), testTeam, 2); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("a stranger's resolve = %v, want ErrNotHeld", err)
	}

	// And if it reaches past that by opening the holder's record directly --
	// the file is right there, the record names its holder -- the ciphertext
	// still does not yield.
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.Lookup(context.Background(), testTeam, 2, strings.ToLower(holder.Public().Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.open(context.Background(), record); !errors.Is(err, ErrUnsealable) {
		t.Fatalf("a stranger opened the holder's record: %v", err)
	}
}

// A delivery addressed to somebody else must not become custody. The receiver
// already refuses one; custody refuses it again because it is the last place
// the mistake could be caught, and a record whose holder is not this signer
// would look like entitlement and open for nobody.
func TestAdoptRefusesADeliveryAddressedElsewhere(t *testing.T) {
	root := t.TempDir()
	holder := gonostr.Generate()
	elsewhere := gonostr.Generate()
	material := [32]byte{}
	copy(material[:], strings.Repeat("x", 32))

	delivery := received(t, elsewhere, 4, material)
	if _, err := newTestCustodian(t, root, holder).Adopt(context.Background(), delivery); err == nil {
		t.Fatal("custody adopted a delivery addressed to another recipient")
	}
	if _, err := os.Stat(statepath.PreferredFile(root, CustodyFileName)); !os.IsNotExist(err) {
		t.Fatal("a refused adoption still wrote a custody file")
	}
}

// ResolveLatest is what the sealing path calls, so which epoch it picks is a
// correctness question and not a convenience.
func TestResolveLatestPicksTheNewestHeldEpoch(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	custodian := newTestCustodian(t, root, secret)

	older, newer := [32]byte{}, [32]byte{}
	copy(older[:], strings.Repeat("1", 32))
	copy(newer[:], strings.Repeat("2", 32))

	// Adopted out of order on purpose: custody must order by epoch, not by
	// arrival, or a re-sync that happens to return an old delivery last would
	// silently downgrade every subsequent seal.
	if _, err := custodian.Adopt(context.Background(), received(t, secret, 9, newer)); err != nil {
		t.Fatal(err)
	}
	if _, err := custodian.Adopt(context.Background(), received(t, secret, 4, older)); err != nil {
		t.Fatal(err)
	}
	key, epoch, err := custodian.ResolveLatest(context.Background(), testTeam, 9)
	if err != nil {
		t.Fatal(err)
	}
	if epoch != 9 || key.Bytes() != newer {
		t.Fatalf("latest epoch = %d, key matched = %v", epoch, key.Bytes() == newer)
	}
}

// nostrig-ye0e. The newest epoch a workspace HOLDS and the newest epoch the
// TEAM has are different numbers between a rotation and this workspace's next
// sync, and only the second one is safe to seal under.
//
// Sealing under the held one is not a recoverable mistake. A rotation
// distributes only the new epoch's key, and only to the new recipient set, so
// somebody who joins afterwards holds N+1 and nothing else. Content sealed
// under N is not merely hidden from them; it is unopenable by them forever,
// and the write reported success.
func TestResolveLatestRefusesAHeldEpochTheTeamHasSuperseded(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	custodian := newTestCustodian(t, root, secret)
	material := [32]byte{}
	copy(material[:], strings.Repeat("e", 32))

	if _, err := custodian.Adopt(context.Background(), received(t, secret, 4, material)); err != nil {
		t.Fatal(err)
	}

	// The team rotated to 5 and this workspace has not synced.
	_, _, err := custodian.ResolveLatest(context.Background(), testTeam, 5)
	if !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("resolve against a newer team epoch = %v, want ErrStaleEpoch", err)
	}
	if !strings.Contains(err.Error(), "manifest grant sync-keys") {
		t.Fatalf("the refusal does not name the remediation: %v", err)
	}
	// And it names both numbers, because "stale" without them tells an
	// operator nothing about how far behind it is.
	if !strings.Contains(err.Error(), "epoch 4") || !strings.Contains(err.Error(), "epoch 5") {
		t.Fatalf("the refusal does not name the held and current epochs: %v", err)
	}

	// The same hold is fine once the team's state agrees with it.
	key, epoch, err := custodian.ResolveLatest(context.Background(), testTeam, 4)
	if err != nil || epoch != 4 || key.Bytes() != material {
		t.Fatalf("resolve at the current epoch = %d %v", epoch, err)
	}

	// Holding NEWER than the projection is allowed: the local index has simply
	// not ingested the rotation whose key already arrived, and refusing here
	// would break the ordinary case of syncing before reindexing.
	if _, epoch, err = custodian.ResolveLatest(context.Background(), testTeam, 3); err != nil || epoch != 4 {
		t.Fatalf("resolve ahead of the projection = %d %v", epoch, err)
	}
}

// A caller that cannot name the team's epoch gets nothing. Defaulting the
// unknown case to "seal anyway" would reintroduce the whole bug through the
// one path that has no way to notice it.
func TestResolveLatestRefusesWhenTheTeamEpochIsUnknown(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	custodian := newTestCustodian(t, root, secret)
	material := [32]byte{}
	copy(material[:], strings.Repeat("u", 32))

	if _, err := custodian.Adopt(context.Background(), received(t, secret, 2, material)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := custodian.ResolveLatest(context.Background(), testTeam, 0); !errors.Is(err, ErrEpochUnverified) {
		t.Fatalf("resolve with an unknown team epoch = %v, want ErrEpochUnverified", err)
	}
}

// The staleness check must not become a way to learn what a non-member holds:
// a workspace that holds nothing still gets ErrNotHeld, the same answer as
// before, rather than a stale-epoch message that would confirm the team has
// rotated.
func TestResolveLatestStillReportsNotHeldBeforeCheckingStaleness(t *testing.T) {
	root := t.TempDir()
	custodian := newTestCustodian(t, root, gonostr.Generate())
	if _, _, err := custodian.ResolveLatest(context.Background(), testTeam, 12); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("resolve holding nothing = %v, want ErrNotHeld", err)
	}
}

// Re-adopting one epoch must replace rather than duplicate. A re-sync is
// ordinary, and two records for one epoch would make Lookup's answer depend on
// file order.
func TestReadoptingOneEpochReplacesTheHeldRecord(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	custodian := newTestCustodian(t, root, secret)
	material := [32]byte{}
	copy(material[:], strings.Repeat("r", 32))

	for i := 0; i < 3; i++ {
		if _, err := custodian.Adopt(context.Background(), received(t, secret, 5, material)); err != nil {
			t.Fatal(err)
		}
	}
	records, err := custodian.store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("records after three adoptions = %d, want 1", len(records))
	}
}

// The validator that refuses raw material is the backstop for the whole design,
// so it is tested against the exact shape it exists to catch rather than
// trusted because the writer is careful.
func TestCustodyRefusesADocumentHoldingRawKeyMaterial(t *testing.T) {
	root := t.TempDir()
	material := make([]byte, 32)
	document := Document{Schema: SchemaV1, Records: []Record{{
		Team: testTeam, Epoch: 1, Holder: strings.Repeat("aa", 32),
		KeyCiphertext: base64.StdEncoding.EncodeToString(material), ObservedAt: time.Now().Unix(),
	}}}
	if err := document.Validate(); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("validate raw-material document = %v, want ErrIntegrity", err)
	}

	path := statepath.PreferredFile(root, CustodyFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(context.Background()); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("listing a raw-material custody file = %v, want ErrIntegrity", err)
	}
}

// A symlinked custody file could redirect a write of sealed material outside
// the workspace, so it is refused rather than followed.
func TestCustodyRefusesASymlinkedFile(t *testing.T) {
	root := t.TempDir()
	path := statepath.PreferredFile(root, CustodyFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"schema":"`+SchemaV1+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Open(root); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("opening a symlinked custody file = %v, want ErrIntegrity", err)
	}
}

// Custody must never be constructible without a signer: a store with no sealer
// would have to write something, and the only thing it could write is the key.
func TestCustodyRequiresASigner(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewCustodian(store, nil); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("NewCustodian(nil sealer) = %v, want ErrIntegrity", err)
	}
}

// The advisory lock now routes through durable.FileLock, which honours context
// cancellation between polls. A caller that cancels while another descriptor
// holds the lock must return promptly with the context error rather than
// spinning until LockTimeout -- the divergence that left custody's copy using a
// bare time.Sleep while the mutation-queue twin already had the select fix.
func TestCustodyLockHonoursContextCancellation(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	store.LockTimeout = time.Minute

	if err := os.MkdirAll(filepath.Dir(store.LockPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(store.LockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("seed a competing lock holder: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	record := Record{
		Team: testTeam, Epoch: 1, Holder: strings.Repeat("aa", 32),
		KeyCiphertext: "sealed-not-raw-material", ObservedAt: time.Now().Unix(),
	}
	start := time.Now()
	err = store.Put(ctx, record)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Put under a held lock with a cancelled context = %v, want context.Canceled", err)
	}
	if waited := time.Since(start); waited > 10*time.Second {
		t.Fatalf("Put waited %v before observing cancellation; the lock loop is not context-aware", waited)
	}
}
