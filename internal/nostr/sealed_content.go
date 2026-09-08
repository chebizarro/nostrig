package nostr

import (
	"encoding/json"
	"errors"
	"fmt"

	"fiatjaf.com/nostr/nip44"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// ErrSealedContent is the single error every open failure returns.
//
// This is a deliberate refusal to be helpful. Wrong epoch, MAC failure,
// malformed frame, and a spliced binding are all indistinguishable to a caller,
// so no code path can be used to classify a ciphertext it cannot read. A
// receiver learns exactly one bit -- "this did not open for me" -- which is the
// bit it was going to act on anyway.
var ErrSealedContent = errors.New("sealed content could not be opened")

// SealContent encrypts plaintext under a team epoch key.
//
// The epoch key is passed to NIP-44 as the conversation key, which is what that
// parameter already is: thirty-two bytes of symmetric key material. No ECDH is
// performed because there is no pair. NIP-44 v2 draws a fresh random 32-byte
// nonce per message and derives the message keys from (conversation key,
// nonce), so many senders sharing one group key is safe -- there is no counter
// to collide and no nonce to reuse.
func SealContent(key TeamEpochKey, team string, epoch uint64, plaintext []byte) (protocol.SealedContentV1, error) {
	if epoch == 0 {
		return protocol.SealedContentV1{}, fmt.Errorf("sealing requires a positive epoch")
	}
	material := key.Bytes()
	if material == ([32]byte{}) {
		return protocol.SealedContentV1{}, fmt.Errorf("sealing requires epoch key material")
	}
	ciphertext, err := nip44.Encrypt(string(plaintext), material)
	if err != nil {
		return protocol.SealedContentV1{}, fmt.Errorf("seal content: %w", err)
	}
	sealed := protocol.SealedContentV1{
		Schema: protocol.SchemaSealedContentV1, Team: team, Epoch: epoch, Ciphertext: ciphertext,
	}
	if err := protocol.ValidateSealedContent(&sealed); err != nil {
		return protocol.SealedContentV1{}, fmt.Errorf("seal content: %w", err)
	}
	return sealed, nil
}

// OpenContent decrypts a sealed record with the epoch key the caller holds.
//
// team and epoch are what the caller believes the key is for. They are checked
// before the cipher is touched so that using last epoch's key on this epoch's
// record is a stated mismatch rather than a MAC failure that looks like
// corruption -- and so the check cannot be skipped by a record that lies about
// which key it wants.
func OpenContent(key TeamEpochKey, sealed *protocol.SealedContentV1, team string, epoch uint64) ([]byte, error) {
	if err := protocol.ValidateSealedContent(sealed); err != nil {
		return nil, ErrSealedContent
	}
	if sealed.Team != team || sealed.Epoch != epoch {
		return nil, ErrSealedContent
	}
	plaintext, err := nip44.Decrypt(sealed.Ciphertext, key.Bytes())
	if err != nil {
		return nil, ErrSealedContent
	}
	return []byte(plaintext), nil
}

// MemoryContentBinding is the context a sealed memory's plaintext must agree
// with. It is the associated data NIP-44 v2 does not offer, carried inside the
// plaintext instead of alongside it.
type MemoryContentBinding struct {
	Repository string
	MemoryID   string
	Team       string
	Epoch      uint64
}

// SealMemoryContent seals one memory's title, body, and tags, binding the
// ciphertext to the record it belongs to.
//
// Without the binding, every memory in one team and epoch is sealed under the
// same key, so a member could lift another member's ciphertext out of its
// operation and re-sign it under a memory key and owner of their choosing. The
// outer signature would be valid; only the binding catches it.
func SealMemoryContent(key TeamEpochKey, binding MemoryContentBinding, title, body string, tags []string) (protocol.SealedContentV1, error) {
	content := protocol.MemoryContentV1{
		Schema: protocol.SchemaMemoryContentV1, Repository: binding.Repository, MemoryID: binding.MemoryID,
		Team: binding.Team, Epoch: binding.Epoch, Title: title, Body: body,
		Tags: append([]string(nil), tags...),
	}
	plaintext, err := json.Marshal(content)
	if err != nil {
		return protocol.SealedContentV1{}, fmt.Errorf("encode memory content: %w", err)
	}
	return SealContent(key, binding.Team, binding.Epoch, plaintext)
}

// OpenMemoryContent decrypts a sealed memory and refuses any plaintext whose
// binding does not name the record it was found in.
func OpenMemoryContent(key TeamEpochKey, sealed *protocol.SealedContentV1, binding MemoryContentBinding) (protocol.MemoryContentV1, error) {
	plaintext, err := OpenContent(key, sealed, binding.Team, binding.Epoch)
	if err != nil {
		return protocol.MemoryContentV1{}, err
	}
	var content protocol.MemoryContentV1
	if err := json.Unmarshal(plaintext, &content); err != nil {
		return protocol.MemoryContentV1{}, ErrSealedContent
	}
	if content.Schema != protocol.SchemaMemoryContentV1 ||
		content.Repository != binding.Repository || content.MemoryID != binding.MemoryID ||
		content.Team != binding.Team || content.Epoch != binding.Epoch {
		return protocol.MemoryContentV1{}, ErrSealedContent
	}
	return content, nil
}
