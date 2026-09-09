package protocol

import (
	"errors"
	"fmt"
)

const (
	// SchemaAttachmentEnvelopeV1 names the public binding carried beside one
	// NIP-44-sealed Blossom attachment.
	SchemaAttachmentEnvelopeV1 = "manifest.attachment-envelope.v1"
)

// ErrAttachmentExpiryBinding identifies a disagreement between the optional
// retention expiry carried by an attachment reference and its sealed envelope.
var ErrAttachmentExpiryBinding = errors.New("attachment expiry binding is invalid")

// AttachmentEnvelopeV1 is the public context a sealed attachment must agree
// with after it is opened.
//
// NIP-44 v2 has no associated-data parameter. The Blossom transport therefore
// carries this envelope inside the authenticated plaintext as well as beside
// the ciphertext, then compares the two copies on open. Changing any member
// while retaining the ciphertext and MAC makes the attachment fail closed.
// PlaintextDigest is the lowercase SHA-256 of the unsealed attachment bytes;
// the Blossom reference's SHA256 remains the digest of the stored ciphertext.
type AttachmentEnvelopeV1 struct {
	Schema          string `json:"schema"`
	Repository      string `json:"repository"`
	ID              string `json:"id"`
	Team            string `json:"team"`
	Epoch           uint64 `json:"epoch"`
	PlaintextDigest string `json:"plaintext_digest"`
	// ExpiresAt is the author's optional retention opt-in in Unix seconds. It
	// is sealed with the other binding fields so removing or changing the
	// public reference copy is detectable. Nil means no expiry.
	ExpiresAt *int64 `json:"expires_at,omitempty"`
}

// Equal compares every envelope member by value. ExpiresAt is a pointer so a
// direct struct comparison would compare pointer identity after JSON decoding.
func (envelope AttachmentEnvelopeV1) Equal(other AttachmentEnvelopeV1) bool {
	return envelope.Schema == other.Schema &&
		envelope.Repository == other.Repository &&
		envelope.ID == other.ID &&
		envelope.Team == other.Team &&
		envelope.Epoch == other.Epoch &&
		envelope.PlaintextDigest == other.PlaintextDigest &&
		equalOptionalInt64(envelope.ExpiresAt, other.ExpiresAt)
}

func equalOptionalInt64(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

// ValidateAttachmentExpiryBinding requires the reference and envelope copies
// to be absent together or present with the same Unix-second value.
func ValidateAttachmentExpiryBinding(referenceExpiresAt, envelopeExpiresAt *int64) error {
	if !equalOptionalInt64(referenceExpiresAt, envelopeExpiresAt) {
		return fmt.Errorf("attachment reference and envelope expires_at must be set together and agree: %w", ErrAttachmentExpiryBinding)
	}
	return nil
}

// ValidateAttachmentEnvelopeV1Binding validates the envelope and its public
// reference-side expiry copy as one inseparable binding.
func ValidateAttachmentEnvelopeV1Binding(envelope *AttachmentEnvelopeV1, referenceExpiresAt *int64) error {
	if err := ValidateAttachmentEnvelopeV1(envelope); err != nil {
		return err
	}
	return ValidateAttachmentExpiryBinding(referenceExpiresAt, envelope.ExpiresAt)
}

// ValidateAttachmentEnvelopeV1 checks the public attachment binding without
// opening the ciphertext. Cryptographic agreement with the sealed copy is
// checked by the Blossom transport after NIP-44 authentication succeeds.
func ValidateAttachmentEnvelopeV1(envelope *AttachmentEnvelopeV1) error {
	if envelope == nil {
		return fmt.Errorf("attachment envelope is required")
	}
	if envelope.Schema != SchemaAttachmentEnvelopeV1 {
		return fmt.Errorf("attachment envelope schema must be %s", SchemaAttachmentEnvelopeV1)
	}
	if err := validateRepositoryCoordinate(envelope.Repository); err != nil {
		return fmt.Errorf("attachment envelope repository: %w", err)
	}
	if !lowerHexID(envelope.ID) {
		return fmt.Errorf("attachment envelope id must be a lowercase event ID")
	}
	if err := validateTeamEntityCoordinate(envelope.Team); err != nil {
		return fmt.Errorf("attachment envelope team: %w", err)
	}
	if envelope.Epoch == 0 {
		return fmt.Errorf("attachment envelope epoch must be positive")
	}
	if !lowerHexID(envelope.PlaintextDigest) {
		return fmt.Errorf("attachment envelope plaintext_digest must be lowercase SHA-256 hex")
	}
	if envelope.ExpiresAt != nil && *envelope.ExpiresAt <= 0 {
		return fmt.Errorf("attachment envelope expires_at must be positive Unix seconds: %w", ErrAttachmentExpiryBinding)
	}
	return nil
}
