package protocol

import "fmt"

const (
	// SchemaAttachmentEnvelopeV1 names the public binding carried beside one
	// NIP-44-sealed Blossom attachment.
	SchemaAttachmentEnvelopeV1 = "manifest.attachment-envelope.v1"
)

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
	return nil
}
