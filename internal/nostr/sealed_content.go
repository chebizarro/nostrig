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

	// Reject plaintext at or above 65536 bytes — the NIP-44 >= 2^16
	// extended-length branch in the vendored library is non-interoperable:
	// the reference implementation (nostr-tools, vendored in web/) rejects
	// anything longer, and the branch has no spec. This guard moves the
	// refusal before the encrypt so a large input never pays the encrypt cost.
	// MaxSealedContentBytes already bounds this further (~36 KiB plaintext),
	// making this a tripwire rather than a runtime limit.
	// See docs/designs/nip44-extended-length-branch.md (nostrig-c6t5 / jy0r).
	if len(plaintext) > 65535 {
		return protocol.SealedContentV1{}, fmt.Errorf("plaintext exceeds NIP-44 v2 maximum of 65535 bytes")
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

// TaskContentBinding is the context a sealed task field's plaintext must agree
// with.
//
// It carries one member more than MemoryContentBinding: Field. Two prose fields
// of the same task in the same epoch are sealed under the same key, so without
// naming the field a member could move a task's sealed `notes` into its
// `title`. That splice never leaves the record, so a binding of
// (repository, task_id, team, epoch) alone would open it and report success.
type TaskContentBinding struct {
	Repository string
	TaskID     string
	Team       string
	Epoch      uint64
	Field      string
}

// SealTaskFieldContent seals one task field's prose, binding the ciphertext to
// the task AND the field it belongs to.
//
// It refuses a field the split does not allow before it touches the key. That
// refusal is the load-bearing one: sealing a value the CRDT merges on, or that
// a keyless router reads, does not produce a private task -- it produces a task
// that stops converging. docs/designs/task-content-encryption.md proves that
// for the set-valued fields.
func SealTaskFieldContent(key TeamEpochKey, binding TaskContentBinding, text string) (protocol.SealedContentV1, error) {
	if !protocol.TaskFieldSealable(binding.Field) {
		if reason, ok := protocol.TaskFieldSealRefusal(binding.Field); ok {
			return protocol.SealedContentV1{}, fmt.Errorf("field %q may not be sealed: %s", binding.Field, reason)
		}
		return protocol.SealedContentV1{}, fmt.Errorf("field %q may not be sealed", binding.Field)
	}
	content := protocol.TaskContentV1{
		Schema: protocol.SchemaTaskContentV1, Repository: binding.Repository, TaskID: binding.TaskID,
		Team: binding.Team, Epoch: binding.Epoch, Field: binding.Field, Text: text,
	}
	plaintext, err := json.Marshal(content)
	if err != nil {
		return protocol.SealedContentV1{}, fmt.Errorf("encode task content: %w", err)
	}
	return SealContent(key, binding.Team, binding.Epoch, plaintext)
}

// OpenTaskFieldContent decrypts a sealed task field and refuses any plaintext
// whose binding does not name the task and field it was found in.
//
// Like every other open in this file it returns ErrSealedContent for every
// failure mode, so no caller can distinguish "not for you" from "tampered".
func OpenTaskFieldContent(key TeamEpochKey, sealed *protocol.SealedContentV1, binding TaskContentBinding) (protocol.TaskContentV1, error) {
	if !protocol.TaskFieldSealable(binding.Field) {
		return protocol.TaskContentV1{}, ErrSealedContent
	}
	plaintext, err := OpenContent(key, sealed, binding.Team, binding.Epoch)
	if err != nil {
		return protocol.TaskContentV1{}, err
	}
	var content protocol.TaskContentV1
	if err := json.Unmarshal(plaintext, &content); err != nil {
		return protocol.TaskContentV1{}, ErrSealedContent
	}
	if content.Schema != protocol.SchemaTaskContentV1 ||
		content.Repository != binding.Repository || content.TaskID != binding.TaskID ||
		content.Team != binding.Team || content.Epoch != binding.Epoch ||
		content.Field != binding.Field {
		return protocol.TaskContentV1{}, ErrSealedContent
	}
	return content, nil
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
