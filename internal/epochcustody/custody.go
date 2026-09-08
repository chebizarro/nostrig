// Package epochcustody holds the team epoch keys a workspace has legitimately
// been given, so a member's CLI can seal and open content without ever being
// handed raw key material by its operator.
//
// The problem it solves is narrow and was named by nostrig-4tlr: the sealing
// primitives landed, the distribution machinery landed, and nothing connected
// them. TeamKeyDistributor had two production callers; TeamKeyReceiver had
// none. A member could be sent an epoch key and had nowhere to put it, so
// `--sensitivity private` was correctly refused for want of a key rather than
// for want of a design.
//
// Three rules shape everything here:
//
//  1. The key is never at rest in the clear. What lands on disk is a NIP-44
//     payload the holder sealed *to itself*: the conversation key is
//     ECDH(own secret, own public), so the workspace signer -- and only the
//     workspace signer -- can reopen it. A stolen `.manifest/` directory is a
//     directory of ciphertext.
//  2. The key is never printed, logged, or rendered. TeamEpochKey already
//     refuses String, Format and JSON; this package holds that line by
//     returning records whose key field is ciphertext and by offering no
//     accessor that yields material to a formatter.
//  3. Custody is durable and process-safe. It reuses the mutation queue's
//     precedent exactly -- a JSON document under the workspace state directory,
//     replaced atomically, guarded by a polled advisory lock -- because a
//     second `manifest` process must not be able to interleave a read-modify-
//     write and lose an adopted epoch.
package epochcustody

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/durable"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/statepath"
)

const (
	// CustodyFileName and LockFileName live beside the workspace's other
	// durable client state, under the same .manifest directory the mutation
	// queue uses.
	CustodyFileName = "epoch-keys.json"
	LockFileName    = "epoch-keys.lock"

	// SchemaV1 versions the durable document.
	SchemaV1 = "manifest.epoch-custody.v1"

	defaultLockTimeout = 5 * time.Second
	lockPollInterval   = 5 * time.Millisecond
)

// Sentinel errors let the CLI exit table classify an outcome without matching
// message text.
var (
	// ErrNotHeld means this workspace holds no key for the requested team and
	// epoch. It is the ordinary answer for a non-member and for a member who
	// has not synced, and it is deliberately the same answer for both: custody
	// cannot distinguish "never entitled" from "never fetched", and pretending
	// otherwise would invent a membership oracle out of local state.
	ErrNotHeld = errors.New("no epoch key is held for this team and epoch")
	// ErrIntegrity covers corrupt, unsafe, or internally inconsistent custody.
	// It is never recoverable by retrying.
	ErrIntegrity = errors.New("epoch custody integrity failure")
	// ErrLocked means another live process holds the custody lock.
	ErrLocked = errors.New("epoch custody is locked by another process")
	// ErrUnsealable means the held record did not reopen under this signer.
	// The usual cause is a workspace whose signer has been changed: the
	// ciphertext was sealed to a public key this signer's secret cannot reach.
	ErrUnsealable = errors.New("held epoch key could not be reopened by this signer")
	// ErrStaleEpoch means the newest epoch this workspace holds is older than
	// the epoch the team's signed state has advanced to.
	//
	// Sealing under it would produce content that is unreadable to anyone who
	// joined after the rotation, because a rotation distributes only the new
	// epoch's key to the new recipient set. The later joiner holds N+1 and the
	// ciphertext is under N: not a permission failure it can appeal, but a
	// record nobody can ever open again.
	ErrStaleEpoch = errors.New("held epoch is stale, run `manifest grant sync-keys`")
	// ErrEpochUnverified means the caller could not name the epoch the team's
	// signed state commits to, so no held epoch can be shown to be current.
	// Sealing proceeds only against a known team epoch.
	ErrEpochUnverified = errors.New("the team's current epoch is unknown; reindex the repository before sealing")
)

// Record is one epoch key at rest.
//
// KeyCiphertext is the only field that carries the key, and it carries it as a
// NIP-44 payload sealed to Holder. Every other field is metadata that is
// already public: the rotation event announced the team, the epoch and the
// recipient set in the clear, so recording them locally discloses nothing that
// a relay did not already serve.
type Record struct {
	Team            string `json:"team"`
	Epoch           uint64 `json:"epoch"`
	RotationEventID string `json:"rotation_event_id"`
	// Holder is the public key the material is sealed to, which is the
	// workspace signer's own key. It is stored so a workspace whose signer
	// changed reports ErrUnsealable rather than a MAC failure.
	Holder string `json:"holder"`
	// KeyCiphertext is the self-sealed epoch key. Never the material.
	KeyCiphertext string `json:"key_ciphertext"`
	ObservedAt    int64  `json:"observed_at"`
}

// Document is the durable custody file.
type Document struct {
	Schema  string   `json:"schema"`
	Records []Record `json:"records"`
}

// NewDocument returns an empty custody document.
func NewDocument() Document { return Document{Schema: SchemaV1} }

// Validate refuses a document that could not have been written by this package.
func (d Document) Validate() error {
	if d.Schema != SchemaV1 {
		return fmt.Errorf("%w: custody schema must be %s", ErrIntegrity, SchemaV1)
	}
	seen := make(map[string]struct{}, len(d.Records))
	for _, record := range d.Records {
		if err := record.validate(); err != nil {
			return err
		}
		identity := recordIdentity(record.Team, record.Epoch, record.Holder)
		if _, duplicate := seen[identity]; duplicate {
			return fmt.Errorf("%w: duplicate custody record for %s epoch %d", ErrIntegrity, record.Team, record.Epoch)
		}
		seen[identity] = struct{}{}
	}
	return nil
}

func (r Record) validate() error {
	if strings.TrimSpace(r.Team) == "" {
		return fmt.Errorf("%w: custody record requires a team", ErrIntegrity)
	}
	if r.Epoch == 0 {
		return fmt.Errorf("%w: custody record epoch must be positive", ErrIntegrity)
	}
	if strings.TrimSpace(r.Holder) == "" {
		return fmt.Errorf("%w: custody record requires a holder", ErrIntegrity)
	}
	if strings.TrimSpace(r.KeyCiphertext) == "" {
		return fmt.Errorf("%w: custody record requires sealed key material", ErrIntegrity)
	}
	// A record whose "ciphertext" is a bare base64 32-byte key is exactly the
	// bug this package exists to make impossible, so it is rejected on the way
	// in and on the way out rather than trusted because we wrote it.
	if material, err := base64.StdEncoding.DecodeString(r.KeyCiphertext); err == nil && len(material) == 32 {
		return fmt.Errorf("%w: custody record holds raw key material", ErrIntegrity)
	}
	return nil
}

func recordIdentity(team string, epoch uint64, holder string) string {
	return strings.ToLower(strings.TrimSpace(team)) + "\x00" +
		fmt.Sprint(epoch) + "\x00" + strings.ToLower(strings.TrimSpace(holder))
}

// Store is the workspace-scoped durable custody file.
//
// Like the mutation queue it is owned entirely by the client workspace: no
// daemon and no coordinator ever reads it, and it is never published.
type Store struct {
	root        string
	custodyPath string
	lockPath    string
	file        durable.JSONFile[Document]

	// LockTimeout bounds how long a mutating call waits for the advisory lock
	// before reporting ErrLocked.
	LockTimeout time.Duration

	mu sync.Mutex
}

// Open resolves the custody paths for a workspace root and refuses unsafe
// state. Like the queue it never creates the file: inspecting a workspace that
// has never held a key must leave no trace.
func Open(workspaceRoot string) (*Store, error) {
	root := strings.TrimSpace(workspaceRoot)
	if root == "" {
		return nil, fmt.Errorf("%w: workspace root is required", ErrIntegrity)
	}
	custodyPath := statepath.PreferredFile(root, CustodyFileName)
	lockPath := filepath.Join(filepath.Dir(custodyPath), LockFileName)
	if err := checkRegularFile(custodyPath); err != nil {
		return nil, err
	}
	if err := checkRegularFile(lockPath); err != nil {
		return nil, err
	}
	return &Store{
		root:        root,
		custodyPath: custodyPath,
		lockPath:    lockPath,
		file: durable.JSONFile[Document]{
			Path: custodyPath,
			New:  NewDocument,
		},
		LockTimeout: defaultLockTimeout,
	}, nil
}

// CustodyPath is the durable document path.
func (s *Store) CustodyPath() string { return s.custodyPath }

// LockPath is the advisory lock path.
func (s *Store) LockPath() string { return s.lockPath }

// Put upserts one record, replacing any key already held for the same team,
// epoch, and holder.
//
// Replacement rather than refusal is correct: a rotation can be re-delivered,
// and two envelopes for one epoch carry the same key by construction. Refusing
// the second would make a re-sync fail for a workspace that is entirely
// healthy.
func (s *Store) Put(ctx context.Context, record Record) error {
	if err := record.validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	document, err := s.load()
	if err != nil {
		return err
	}
	identity := recordIdentity(record.Team, record.Epoch, record.Holder)
	replaced := false
	for index := range document.Records {
		existing := document.Records[index]
		if recordIdentity(existing.Team, existing.Epoch, existing.Holder) == identity {
			document.Records[index] = record
			replaced = true
			break
		}
	}
	if !replaced {
		document.Records = append(document.Records, record)
	}
	return s.persist(document)
}

// Lookup returns the record held for one team, epoch, and holder.
func (s *Store) Lookup(ctx context.Context, team string, epoch uint64, holder string) (Record, error) {
	records, err := s.List(ctx)
	if err != nil {
		return Record{}, err
	}
	identity := recordIdentity(team, epoch, holder)
	for _, record := range records {
		if recordIdentity(record.Team, record.Epoch, record.Holder) == identity {
			return record, nil
		}
	}
	return Record{}, ErrNotHeld
}

// LatestEpoch reports the highest epoch held for a team by one holder.
//
// It exists because sealing has to choose an epoch, and the newest key the
// workspace actually holds is the only epoch it can both seal under and be
// sure it can reopen. Whether that is also the team's *current* epoch is a
// question about signed state, which custody has no index to answer; the
// answer is supplied to ResolveLatest, which refuses a held epoch the team has
// already superseded.
func (s *Store) LatestEpoch(ctx context.Context, team, holder string) (Record, error) {
	records, err := s.List(ctx)
	if err != nil {
		return Record{}, err
	}
	best := Record{}
	found := false
	wantTeam := strings.ToLower(strings.TrimSpace(team))
	wantHolder := strings.ToLower(strings.TrimSpace(holder))
	for _, record := range records {
		if strings.ToLower(strings.TrimSpace(record.Team)) != wantTeam {
			continue
		}
		if strings.ToLower(strings.TrimSpace(record.Holder)) != wantHolder {
			continue
		}
		if !found || record.Epoch > best.Epoch {
			best, found = record, true
		}
	}
	if !found {
		return Record{}, ErrNotHeld
	}
	return best, nil
}

// List returns every held record, ordered by team then epoch.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	document, err := s.load()
	if err != nil {
		return nil, err
	}
	return append([]Record(nil), document.Records...), nil
}

func (s *Store) load() (Document, error) {
	if err := checkRegularFile(s.custodyPath); err != nil {
		return Document{}, err
	}
	document, err := s.file.Load()
	if err != nil {
		return Document{}, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if document.Schema == "" && len(document.Records) == 0 {
		document = NewDocument()
	}
	if err := document.Validate(); err != nil {
		return Document{}, err
	}
	sortRecords(document.Records)
	return document, nil
}

func (s *Store) persist(document Document) error {
	document.Schema = SchemaV1
	document.Records = append([]Record(nil), document.Records...)
	sortRecords(document.Records)
	if err := document.Validate(); err != nil {
		return err
	}
	if err := checkRegularFile(s.custodyPath); err != nil {
		return err
	}
	if err := s.file.Store(document); err != nil {
		return fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	return nil
}

func sortRecords(records []Record) {
	sort.Slice(records, func(i, j int) bool {
		if records[i].Team != records[j].Team {
			return records[i].Team < records[j].Team
		}
		if records[i].Epoch != records[j].Epoch {
			return records[i].Epoch < records[j].Epoch
		}
		return records[i].Holder < records[j].Holder
	})
}

// checkRegularFile refuses symlinks and non-regular files. A symlinked custody
// file could redirect a write of sealed key material outside the workspace, so
// it is an integrity failure rather than something to follow.
func checkRegularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("%w: inspect %s: %v", ErrIntegrity, path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink", ErrIntegrity, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrIntegrity, path)
	}
	return nil
}

// lock takes the persistent advisory lock for one local read-modify-write. It
// is polled rather than blocking so a stuck holder surfaces as a conflict
// instead of an unbounded hang.
func (s *Store) lock(ctx context.Context) (func(), error) {
	dir := filepath.Dir(s.lockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: create custody directory: %v", ErrIntegrity, err)
	}
	if err := checkRegularFile(s.lockPath); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: open custody lock: %v", ErrIntegrity, err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("%w: secure custody lock: %v", ErrIntegrity, err)
	}
	timeout := s.LockTimeout
	if timeout <= 0 {
		timeout = defaultLockTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, fmt.Errorf("%w: lock custody: %v", ErrIntegrity, err)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			_ = file.Close()
			return nil, ctxErr
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, ErrLocked
		}
		time.Sleep(lockPollInterval)
	}
}

// SelfSealer is the narrow capability custody needs from a signer: encrypt to
// and decrypt from a public key, and report its own.
//
// It is the intersection of NIP44Encryptor and NIP44Decryptor minus SignEvent,
// because custody signs nothing. Both landed signers satisfy it.
type SelfSealer interface {
	GetPublicKey(context.Context) (gonostr.PubKey, error)
	Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error)
	Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error)
}

// Custodian adopts observed epoch keys into a store and resolves them back out.
//
// It is the only type that ever holds material in memory, and it holds it for
// the duration of one call. Nothing it returns can be formatted into a log.
type Custodian struct {
	store  *Store
	sealer SelfSealer
	// Now supplies the observation timestamp.
	Now func() time.Time
}

// NewCustodian constructs a custodian over a store and the workspace signer.
func NewCustodian(store *Store, sealer SelfSealer) (*Custodian, error) {
	if store == nil {
		return nil, fmt.Errorf("%w: custody store is required", ErrIntegrity)
	}
	if sealer == nil {
		return nil, fmt.Errorf("%w: epoch custody requires a signer that supports NIP-44", ErrIntegrity)
	}
	return &Custodian{store: store, sealer: sealer}, nil
}

func (c *Custodian) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// Holder reports the public key this custodian seals to.
func (c *Custodian) Holder(ctx context.Context) (string, error) {
	self, err := c.sealer.GetPublicKey(ctx)
	if err != nil {
		return "", err
	}
	return strings.ToLower(self.Hex()), nil
}

// Adopt seals an observed epoch key to this workspace's own key and records it.
//
// The received key is sealed before it is written and is never persisted in any
// other form. Adopting a delivery addressed to someone else is refused here as
// well as in the receiver: custody is the last place the mistake could still be
// caught, and a record whose holder is not this signer would be unopenable
// noise that looks like entitlement.
func (c *Custodian) Adopt(ctx context.Context, received nip34.ReceivedEpochKey) (Record, error) {
	if received.Duplicate {
		return Record{}, fmt.Errorf("%w: a duplicate delivery carries no key to adopt", ErrIntegrity)
	}
	if received.Epoch == 0 || strings.TrimSpace(received.Team) == "" {
		return Record{}, fmt.Errorf("%w: an epoch delivery must name a team and a positive epoch", ErrIntegrity)
	}
	self, err := c.sealer.GetPublicKey(ctx)
	if err != nil {
		return Record{}, err
	}
	holder := strings.ToLower(self.Hex())
	// Mutation-verified as REDUNDANT ON THE Observe PATH and kept anyway.
	// Removing this check does not change any outcome reachable through
	// Observe, because TeamKeyReceiver.Receive already refuses a delivery whose
	// recipient is not the unwrapping key, so nothing addressed elsewhere ever
	// arrives here. It earns its place for the direct caller: Adopt is exported
	// and takes a ReceivedEpochKey by value, so a future caller that obtains
	// one by any route other than Receive would otherwise write a record this
	// signer can never reopen -- key material that looks like entitlement and
	// opens for nobody. TestAdoptRefusesADeliveryAddressedElsewhere covers that
	// caller directly rather than through a sync.
	if strings.ToLower(strings.TrimSpace(received.Recipient)) != holder {
		return Record{}, fmt.Errorf("%w: epoch delivery is addressed to another recipient", ErrIntegrity)
	}
	material := received.Key.Bytes()
	if material == ([32]byte{}) {
		return Record{}, fmt.Errorf("%w: epoch delivery carried no key material", ErrIntegrity)
	}
	// Sealed to self: the conversation key is ECDH(own secret, own public), so
	// only this signer reopens it. The plaintext is the same base64 encoding
	// the distributor used, which keeps one representation of a key across the
	// wire and the disk.
	ciphertext, err := c.sealer.Encrypt(ctx, base64.StdEncoding.EncodeToString(material[:]), self)
	if err != nil {
		return Record{}, fmt.Errorf("seal epoch key for custody: %w", err)
	}
	record := Record{
		Team: received.Team, Epoch: received.Epoch, RotationEventID: received.Rotation,
		Holder: holder, KeyCiphertext: ciphertext, ObservedAt: c.now().Unix(),
	}
	if err := c.store.Put(ctx, record); err != nil {
		return Record{}, err
	}
	return record, nil
}

// Resolve reopens the key held for one team and epoch.
//
// A workspace that holds nothing for the pair gets ErrNotHeld, which is the
// same answer a non-member gets, because it is the same fact: this workspace
// cannot seal for that epoch.
func (c *Custodian) Resolve(ctx context.Context, team string, epoch uint64) (nip34.TeamEpochKey, error) {
	holder, err := c.Holder(ctx)
	if err != nil {
		return nip34.TeamEpochKey{}, err
	}
	record, err := c.store.Lookup(ctx, team, epoch, holder)
	if err != nil {
		return nip34.TeamEpochKey{}, err
	}
	return c.open(ctx, record)
}

// ResolveLatest reopens the newest key held for a team, and refuses it if the
// team has moved on.
//
// currentEpoch is the epoch the team's signed state commits to, which the
// caller reads from the team-policy projection. It is a parameter rather than
// something custody looks up because custody has no index and must not grow
// one: what it can do is refuse to hand out a key the caller has just been
// told is superseded.
//
// Passing it is not optional and the zero value is not a way out. nostrig-ye0e
// named the failure: the newest epoch a workspace HOLDS and the newest epoch
// the TEAM has are different numbers after a rotation this workspace has not
// synced, and sealing under the held one produces a record that opens for the
// people who were already there and for nobody who joins later. That is a
// silent, permanent loss dressed as a successful write, so the unverified case
// -- currentEpoch 0, meaning the caller could not name the team's epoch --
// fails closed exactly like the stale case.
//
// A held epoch NEWER than the signed one is allowed. It means the local index
// has not yet ingested the rotation whose key this workspace already received,
// which is an ordering an honest sync produces, and the newest key the team
// distributed is still the right one to seal under.
func (c *Custodian) ResolveLatest(ctx context.Context, team string, currentEpoch uint64) (nip34.TeamEpochKey, uint64, error) {
	holder, err := c.Holder(ctx)
	if err != nil {
		return nip34.TeamEpochKey{}, 0, err
	}
	record, err := c.store.LatestEpoch(ctx, team, holder)
	if err != nil {
		return nip34.TeamEpochKey{}, 0, err
	}
	if currentEpoch == 0 {
		return nip34.TeamEpochKey{}, 0, fmt.Errorf(
			"this workspace holds epoch %d for %s and the team's signed state names no epoch: %w",
			record.Epoch, team, ErrEpochUnverified)
	}
	if record.Epoch < currentEpoch {
		return nip34.TeamEpochKey{}, 0, fmt.Errorf(
			"this workspace holds epoch %d for %s but the team's signed state has advanced to epoch %d: %w",
			record.Epoch, team, currentEpoch, ErrStaleEpoch)
	}
	key, err := c.open(ctx, record)
	if err != nil {
		return nip34.TeamEpochKey{}, 0, err
	}
	return key, record.Epoch, nil
}

func (c *Custodian) open(ctx context.Context, record Record) (nip34.TeamEpochKey, error) {
	holderKey, err := gonostr.PubKeyFromHex(record.Holder)
	if err != nil {
		return nip34.TeamEpochKey{}, fmt.Errorf("%w: custody holder is not a public key", ErrIntegrity)
	}
	plaintext, err := c.sealer.Decrypt(ctx, record.KeyCiphertext, holderKey)
	if err != nil {
		return nip34.TeamEpochKey{}, ErrUnsealable
	}
	material, err := base64.StdEncoding.DecodeString(plaintext)
	if err != nil || len(material) != 32 {
		return nip34.TeamEpochKey{}, fmt.Errorf("%w: held epoch key is not 32 bytes", ErrIntegrity)
	}
	var key [32]byte
	copy(key[:], material)
	return nip34.NewTeamEpochKey(key), nil
}
