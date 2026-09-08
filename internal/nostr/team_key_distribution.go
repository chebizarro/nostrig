package nostr

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip59"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// DefaultTeamKeyDistributionNotAfter is the delivery expiry set by callers that
// do not specify one explicitly. It is anchored to the protocol's own replay-
// window ceiling (MaxTeamKeyDistributionLifetimeSeconds, 24 h) and matches the
// delegated-key lifetime ceiling (MaxDelegatedKeyLifetimeSeconds, 24 h).
// Interactive CLIs are intermittent-connectivity custodians, not always-on
// daemons; one hour was too short for a machine that syncs at human cadence.
const DefaultTeamKeyDistributionNotAfter = 24 * time.Hour

// NIP44Encryptor is the narrow encryption capability both landed signers have.
// Depending on the whole signer here would drag key custody into a type whose
// only job is to address recipients.
type NIP44Encryptor interface {
	GetPublicKey(context.Context) (gonostr.PubKey, error)
	Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error)
	SignEvent(ctx context.Context, event *gonostr.Event) error
}

// NIP44Decryptor is the receiving half.
type NIP44Decryptor interface {
	GetPublicKey(context.Context) (gonostr.PubKey, error)
	Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error)
}

// TeamEpochKey is a transient 32-byte group key. It deliberately implements no
// String, Format, or JSON method, so it cannot be logged, journaled, or
// serialized by accident; only Bytes hands the material back to a caller that
// asked for it explicitly.
type TeamEpochKey struct {
	material [32]byte
}

// NewTeamEpochKey wraps freshly generated key material.
func NewTeamEpochKey(material [32]byte) TeamEpochKey { return TeamEpochKey{material: material} }

// GenerateTeamEpochKey draws a new epoch key from the system CSPRNG.
func GenerateTeamEpochKey() (TeamEpochKey, error) {
	secret := gonostr.Generate()
	return TeamEpochKey{material: secret}, nil
}

// Bytes returns a copy of the key material.
func (k TeamEpochKey) Bytes() [32]byte { return k.material }

func (k TeamEpochKey) encoded() string { return base64.StdEncoding.EncodeToString(k.material[:]) }

// TeamKeyDistributionRequest describes one epoch delivery.
type TeamKeyDistributionRequest struct {
	// Rotation is the already signed public kind-1900 security/key-rotate event.
	Rotation *gonostr.Event
	// Recipients is the resolved authorized key set for the epoch.
	Recipients []string
	Key        TeamEpochKey
	NotAfter   time.Time
	At         time.Time
}

// TeamKeyDelivery is one recipient's prepared envelope.
type TeamKeyDelivery struct {
	Recipient string
	// Rumor is the unsigned inner kind-1900 security/key-distribute event.
	Rumor *gonostr.Event
	// GiftWrap is the only event that may ever be published.
	GiftWrap *gonostr.Event
}

// TeamKeyDistributionResult couples the deliveries with their commitment.
type TeamKeyDistributionResult struct {
	Team       string
	Epoch      uint64
	Deliveries []TeamKeyDelivery
	Commitment string
}

// TeamKeyDistributor prepares per-recipient epoch-key envelopes. It never
// persists a key, never returns one, and produces nothing publishable except
// gift wraps.
type TeamKeyDistributor struct {
	signer NIP44Encryptor
}

// NewTeamKeyDistributor constructs a distributor over an encrypting signer.
func NewTeamKeyDistributor(signer NIP44Encryptor) (*TeamKeyDistributor, error) {
	if signer == nil {
		return nil, fmt.Errorf("team key distribution requires an encrypting signer")
	}
	return &TeamKeyDistributor{signer: signer}, nil
}

// Distribute builds one NIP-59 envelope per authorized recipient.
//
// Operates on layer 1 (rumor, kind 1900), produces layer 3 (gift wrap,
// kind 1059). The rumor is unsigned, as NIP-59 requires: what proves who
// sent it is the seal, which the sender signs and which the recipient
// verifies while unwrapping.
//
// The rotation event is validated first and the recipient set is checked
// against the commitment the rotation already published, so a distribution can
// never address a key the signed rotation did not account for.
//
// The three-layer NIP-59 envelope: layer 1 rumor (unsigned) → layer 2 seal
// (kind 13, signed + encrypted) → layer 3 gift wrap (kind 1059/21059,
// ephemeral key). See docs/designs/web-semantic-certification.md.
func (d *TeamKeyDistributor) Distribute(ctx context.Context, request TeamKeyDistributionRequest) (TeamKeyDistributionResult, error) {
	if request.Rotation == nil {
		return TeamKeyDistributionResult{}, fmt.Errorf("a signed rotation event is required")
	}
	operation, err := protocol.ValidateOperationEvent(request.Rotation)
	if err != nil {
		return TeamKeyDistributionResult{}, fmt.Errorf("validate rotation event: %w", err)
	}
	payload, err := protocol.DecodeSecurityOperation(*operation, int64(request.Rotation.CreatedAt))
	if err != nil {
		return TeamKeyDistributionResult{}, fmt.Errorf("decode rotation payload: %w", err)
	}
	rotation, ok := payload.(protocol.TeamKeyRotationV1)
	if !ok {
		return TeamKeyDistributionResult{}, fmt.Errorf("event %s is not a team key rotation", request.Rotation.ID.Hex())
	}
	signerKey, err := d.signer.GetPublicKey(ctx)
	if err != nil {
		return TeamKeyDistributionResult{}, err
	}
	if signerKey != request.Rotation.PubKey {
		return TeamKeyDistributionResult{}, fmt.Errorf("only the rotation signer may distribute its epoch key")
	}

	recipients := sortedUniqueLower(request.Recipients)
	if len(recipients) == 0 {
		return TeamKeyDistributionResult{}, fmt.Errorf("at least one recipient is required")
	}
	if rotation.RecipientDigest != protocol.TeamKeyRecipientDigest(rotation.Epoch, recipients) || int(rotation.RecipientCount) != len(recipients) {
		return TeamKeyDistributionResult{}, fmt.Errorf("recipient set disagrees with the rotation's published commitment")
	}
	at := request.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	notAfter := request.NotAfter.UTC()
	if notAfter.IsZero() {
		notAfter = at.Add(DefaultTeamKeyDistributionNotAfter)
	}

	rotationEventID := request.Rotation.ID.Hex()
	parents := sortedUniqueLower(append(append([]string(nil), operation.Parents...), rotationEventID))
	result := TeamKeyDistributionResult{Team: rotation.Team, Epoch: rotation.Epoch}
	commitments := make([]protocol.TeamKeyDelivery, 0, len(recipients))
	for _, recipient := range recipients {
		recipientKey, err := gonostr.PubKeyFromHex(recipient)
		if err != nil {
			return TeamKeyDistributionResult{}, fmt.Errorf("recipient %q is not a public key", recipient)
		}
		ciphertext, err := d.signer.Encrypt(ctx, request.Key.encoded(), recipientKey)
		if err != nil {
			return TeamKeyDistributionResult{}, fmt.Errorf("encrypt epoch key for %s: %w", recipient, err)
		}
		rumor, err := BuildTeamKeyDistributionRumor(SecurityOperationRequest{
			Policy:        operation.Policy,
			PolicyEventID: operation.PolicyEventID,
			Team:          rotation.Team,
			Parents:       parents,
			Payload: protocol.TeamKeyDistributionV1{
				Schema:          protocol.SchemaTeamKeyDistributionV1,
				Team:            rotation.Team,
				Epoch:           rotation.Epoch,
				RotationEventID: rotationEventID,
				Recipient:       recipient,
				KeyCiphertext:   ciphertext,
				NotAfter:        notAfter.Unix(),
			},
		}, at)
		if err != nil {
			return TeamKeyDistributionResult{}, err
		}
		rumor.PubKey = signerKey
		rumor.SetID()
		wrap, err := nip59.GiftWrap(*rumor, recipientKey,
			func(plaintext string) (string, error) { return d.signer.Encrypt(ctx, plaintext, recipientKey) },
			func(event *gonostr.Event) error { return d.signer.SignEvent(ctx, event) },
			nil)
		if err != nil {
			return TeamKeyDistributionResult{}, fmt.Errorf("gift wrap epoch key for %s: %w", recipient, err)
		}
		wrapped := wrap
		result.Deliveries = append(result.Deliveries, TeamKeyDelivery{Recipient: recipient, Rumor: rumor, GiftWrap: &wrapped})
		commitments = append(commitments, protocol.TeamKeyDelivery{Recipient: recipient, InnerEventID: rumor.ID.Hex()})
	}
	result.Commitment = protocol.TeamKeyDistributionCommitment(rotationEventID, commitments)
	return result, nil
}


// Sentinel errors for epoch-key delivery classification. Callers use errors.Is
// instead of substring-matching error messages so drift cannot silently break
// classification.
var (
	// ErrForeignEnvelope is any delivery that is not an epoch-key delivery at
	// all: wrong key, wrong shape, or a different security operation.
	ErrForeignEnvelope = errors.New("not an epoch-key delivery")
	// ErrEpochDeliveryExpired is a past-NotAfter delivery.
	ErrEpochDeliveryExpired = errors.New("epoch delivery has expired")
	// ErrEpochKeyDecryptFailed is an inner-key NIP-44 decryption failure.
	ErrEpochKeyDecryptFailed = errors.New("epoch key decryption failed")
	// ErrEpochKeyValidationFailed is a decrypted payload that is not a valid
	// 32-byte epoch key, or an Adopt failure.
	ErrEpochKeyValidationFailed = errors.New("epoch key validation failed")
)

// TeamKeyReceiver unwraps epoch deliveries addressed to one key.
type TeamKeyReceiver struct {
	signer NIP44Decryptor
	seen   map[string]struct{}
}

// NewTeamKeyReceiver constructs a receiver over a decrypting signer.
func NewTeamKeyReceiver(signer NIP44Decryptor) (*TeamKeyReceiver, error) {
	if signer == nil {
		return nil, fmt.Errorf("team key reception requires a decrypting signer")
	}
	return &TeamKeyReceiver{signer: signer, seen: map[string]struct{}{}}, nil
}

// ReceivedEpochKey is one accepted delivery. The key material is returned to
// the caller and is never retained by the receiver.
type ReceivedEpochKey struct {
	Team      string
	Epoch     uint64
	Rotation  string
	Recipient string
	Key       TeamEpochKey
	Duplicate bool
}

// Receive unwraps one gift wrap and returns the epoch key it carries.
//
// Operates on layer 3 (gift wrap, kind 1059), returns layer 1 (rumor,
// kind 1900). The outer wrap proves nothing: it is signed by an ephemeral
// key, so anybody can encrypt anything to anybody. What proves the sender
// is the seal inside it, which NIP-59 unwrapping verifies; what this adds
// is that the rumor's own ID is intact, that it is a well formed key
// distribution, and that it names this key as its recipient.
//
// It refuses an envelope addressed to another key, a payload for a different
// rotation, an expired delivery, and a replay of one already accepted, so a
// removed member gains nothing by re-presenting an envelope it once held.
func (r *TeamKeyReceiver) Receive(ctx context.Context, outer *gonostr.Event, now time.Time) (ReceivedEpochKey, error) {
	if outer == nil {
		return ReceivedEpochKey{}, fmt.Errorf("gift wrap is required")
	}
	self, err := r.signer.GetPublicKey(ctx)
	if err != nil {
		return ReceivedEpochKey{}, err
	}
	rumor, err := nip59.GiftUnwrap(*outer, func(sender gonostr.PubKey, ciphertext string) (string, error) {
		return r.signer.Decrypt(ctx, ciphertext, sender)
	})
	if err != nil {
		return ReceivedEpochKey{}, fmt.Errorf("%w: unwrap epoch delivery: %v", ErrForeignEnvelope, err)
	}
	operation, err := protocol.ValidateOperationEvent(&rumor)
	if err != nil {
		return ReceivedEpochKey{}, fmt.Errorf("%w: validate epoch delivery: %v", ErrForeignEnvelope, err)
	}
	payload, err := protocol.DecodeSecurityOperation(*operation, int64(rumor.CreatedAt))
	if err != nil {
		return ReceivedEpochKey{}, fmt.Errorf("%w: decode epoch delivery: %v", ErrForeignEnvelope, err)
	}
	distribution, ok := payload.(protocol.TeamKeyDistributionV1)
	if !ok {
		return ReceivedEpochKey{}, fmt.Errorf("%w: epoch delivery is not a key distribution", ErrForeignEnvelope)
	}
	if distribution.Recipient != self.Hex() {
		return ReceivedEpochKey{}, fmt.Errorf("%w: epoch delivery is addressed to another recipient", ErrForeignEnvelope)
	}
	if now.UTC().Unix() > distribution.NotAfter {
		return ReceivedEpochKey{}, fmt.Errorf("%w", ErrEpochDeliveryExpired)
	}
	identity := distribution.RotationEventID + "\x00" + distribution.Recipient
	if _, duplicate := r.seen[identity]; duplicate {
		return ReceivedEpochKey{Team: distribution.Team, Epoch: distribution.Epoch, Rotation: distribution.RotationEventID, Recipient: distribution.Recipient, Duplicate: true}, nil
	}
	plaintext, err := r.signer.Decrypt(ctx, distribution.KeyCiphertext, rumor.PubKey)
	if err != nil {
		return ReceivedEpochKey{}, fmt.Errorf("%w: decrypt epoch key: %v", ErrEpochKeyDecryptFailed, err)
	}
	material, err := base64.StdEncoding.DecodeString(plaintext)
	if err != nil || len(material) != 32 {
		return ReceivedEpochKey{}, fmt.Errorf("%w: epoch key is not 32 bytes", ErrEpochKeyValidationFailed)
	}
	var key [32]byte
	copy(key[:], material)
	r.seen[identity] = struct{}{}
	return ReceivedEpochKey{
		Team: distribution.Team, Epoch: distribution.Epoch, Rotation: distribution.RotationEventID,
		Recipient: distribution.Recipient, Key: NewTeamEpochKey(key),
	}, nil
}

func sortedUniqueLower(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
