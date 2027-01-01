package nostr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// ErrNotificationInterests is returned for every open failure so callers
// cannot distinguish a wrong key, malformed frame, or spliced binding.
var ErrNotificationInterests = errors.New("notification interests could not be opened")

// MaxCoordinatorSealedInterestsBytes is the largest padded plaintext a
// coordinator-addressed seal may carry. Over NIP-46 the ciphertext travels
// inside a NIP-44-encrypted request that must itself stay under the standard
// 65,535-byte cap: 40,960 bytes of padded plaintext produces a ~54.7 KB
// request, while the next Padme bucket (49,152) produces ~65.6 KB and is
// rejected by Signet and any standard bunker. See
// docs/designs/notification-architecture-correction.md S7 (nostrig-bsyh).
const MaxCoordinatorSealedInterestsBytes = 40_960

// NotificationPreferencesBinding is the public context repeated inside the
// ciphertext because NIP-44 v2 has no associated data.
type NotificationPreferencesBinding struct {
	Owner      string
	Repository string
	Recipient  string
}

// NotificationInterestEncrypter is the NIP-44 capability shared by local and
// NIP-46 signers.
type NotificationInterestEncrypter interface {
	Encrypt(context.Context, string, gonostr.PubKey) (string, error)
}

// Decrypter is the NIP-44 capability needed to open coordinator-addressed
// notification interests. The peer is the owner's sending public key.
//
// A remote implementation can forward the sender key and ciphertext to a
// NIP-46-style, operator-owned service. The capability must be bound to one
// policy-verified coordinator identity when it is constructed; the coordinator
// secret then remains in that service instead of the worker process or environment.
type Decrypter interface {
	Decrypt(context.Context, string, gonostr.PubKey) (string, error)
	// CoordinatorPubkey returns the coordinator public key this decrypter's
	// capability is bound to. It is the same identity the policy pin names,
	// and callers compare the two to confirm the decrypter is authorised.
	CoordinatorPubkey() (gonostr.PubKey, error)
}

// SealNotificationInterests seals the three interest collections using the
// symmetric owner/coordinator NIP-44 conversation key.
func SealNotificationInterests(ownerSecret gonostr.SecretKey, coordinatorPubkey string, binding NotificationPreferencesBinding, payload protocol.NotificationPreferencesV1) (protocol.NotificationPreferencesV1, error) {
	if ownerSecret.Public().Hex() != binding.Owner {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification interest owner secret does not match binding")
	}
	coordinator, err := notificationCoordinatorKey(coordinatorPubkey)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, err
	}
	conversation, err := nip44.GenerateConversationKey(coordinator, ownerSecret)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("derive notification interest conversation key: %w", err)
	}
	return sealNotificationInterests(binding, payload, coordinator, func(plaintext string) (string, error) {
		return nip44.Encrypt(plaintext, conversation)
	})
}

// SealNotificationInterestsWithEncrypter is the signer-backed writer path. It
// preserves NIP-46 support rather than requiring production callers to export a
// raw owner secret.
func SealNotificationInterestsWithEncrypter(ctx context.Context, ownerSecret NotificationInterestEncrypter, coordinatorPubkey string, binding NotificationPreferencesBinding, payload protocol.NotificationPreferencesV1) (protocol.NotificationPreferencesV1, error) {
	if ctx == nil || ownerSecret == nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification interest encrypter is required")
	}
	coordinator, err := notificationCoordinatorKey(coordinatorPubkey)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, err
	}
	return sealNotificationInterests(binding, payload, coordinator, func(plaintext string) (string, error) {
		return ownerSecret.Encrypt(ctx, plaintext, coordinator)
	})
}

func sealNotificationInterests(binding NotificationPreferencesBinding, payload protocol.NotificationPreferencesV1, coordinator gonostr.PubKey, encrypt func(string) (string, error)) (protocol.NotificationPreferencesV1, error) {
	canonical, err := protocol.CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, err
	}
	if canonical.Owner != binding.Owner || canonical.Repository != binding.Repository {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification interest binding does not match preferences")
	}
	if canonical.Sealed != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification interests are already sealed")
	}
	if len(canonical.Mutes) == 0 && len(canonical.TaskSubscriptions) == 0 && len(canonical.ProjectFollows) == 0 {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification preferences contain no interests to seal")
	}
	content := protocol.NotificationPreferencesInterestsV2{
		Schema: protocol.SchemaNotificationPreferencesInterestsV2, Owner: binding.Owner,
		Repository: binding.Repository, Recipient: coordinator.Hex(),
		Mutes: canonical.Mutes, TaskSubscriptions: canonical.TaskSubscriptions, ProjectFollows: canonical.ProjectFollows,
	}
	plaintext, err := json.Marshal(content)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("encode notification interests: %w", err)
	}
	bucket := protocol.PadmeBucket(uint64(len(plaintext)))
	if bucket > MaxCoordinatorSealedInterestsBytes {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification interests exceed the %d-byte NIP-46 transport ceiling", MaxCoordinatorSealedInterestsBytes)
	}
	plaintext = append(plaintext, bytes.Repeat([]byte{' '}, int(bucket)-len(plaintext))...)
	ciphertext, err := encrypt(string(plaintext))
	if err != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("seal notification interests: %w", err)
	}
	canonical.Mutes, canonical.TaskSubscriptions, canonical.ProjectFollows = nil, nil, nil
	canonical.Sealed = &protocol.NotificationPreferencesSealedV1{
		Schema: protocol.SchemaNotificationPreferencesSealedV2, Recipient: coordinator.Hex(),
		Ciphertext: ciphertext,
	}
	return protocol.CanonicalNotificationPreferencesV1(canonical)
}

// OpenNotificationInterestsWithDecrypter is the capability-backed coordinator
// reader path. It restores the same plaintext-only canonical value as the local
// raw-secret variant without requiring the coordinator key in this process.
func OpenNotificationInterestsWithDecrypter(ctx context.Context, decrypter Decrypter, coordinatorPubkey string, binding NotificationPreferencesBinding, payload protocol.NotificationPreferencesV1) (protocol.NotificationPreferencesV1, error) {
	if ctx == nil || nilDecrypter(decrypter) {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	canonical, err := protocol.CanonicalNotificationPreferencesV1(payload)
	if err != nil || canonical.Sealed == nil ||
		(canonical.Sealed.Schema != protocol.SchemaNotificationPreferencesSealedV1 &&
			canonical.Sealed.Schema != protocol.SchemaNotificationPreferencesSealedV2) {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	coordinator, err := notificationCoordinatorKey(coordinatorPubkey)
	if err != nil || canonical.Sealed.Recipient != coordinator.Hex() ||
		canonical.Owner != binding.Owner || canonical.Repository != binding.Repository {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	owner, err := gonostr.PubKeyFromHex(binding.Owner)
	if err != nil || owner.Hex() != binding.Owner {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	plaintext, err := decrypter.Decrypt(ctx, canonical.Sealed.Ciphertext, owner)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	return openedNotificationInterests(canonical, binding, plaintext)
}

// OpenNotificationInterests opens a sealed payload for either its owner or the
// pinned coordinator and restores a plaintext-only canonical preference value.
func OpenNotificationInterests(readerSecret gonostr.SecretKey, coordinatorPubkey string, binding NotificationPreferencesBinding, payload protocol.NotificationPreferencesV1) (protocol.NotificationPreferencesV1, error) {
	canonical, err := protocol.CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	if canonical.Sealed == nil {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	coordinator, err := notificationCoordinatorKey(coordinatorPubkey)
	if err != nil || canonical.Sealed.Recipient != coordinator.Hex() ||
		canonical.Owner != binding.Owner || canonical.Repository != binding.Repository {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	reader := readerSecret.Public()
	peer := coordinator
	if reader.Hex() == coordinator.Hex() {
		peer, err = gonostr.PubKeyFromHex(binding.Owner)
	} else if reader.Hex() != binding.Owner {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	if err != nil {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	conversation, err := nip44.GenerateConversationKey(peer, readerSecret)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	plaintext, err := nip44.Decrypt(canonical.Sealed.Ciphertext, conversation)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	return openedNotificationInterests(canonical, binding, plaintext)
}

func nilDecrypter(decrypter Decrypter) bool {
	if decrypter == nil {
		return true
	}
	value := reflect.ValueOf(decrypter)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

func openedNotificationInterests(canonical protocol.NotificationPreferencesV1, binding NotificationPreferencesBinding, plaintext string) (protocol.NotificationPreferencesV1, error) {
	var schema string
	{
		var probe struct {
			Schema string `json:"schema"`
		}
		decoder := json.NewDecoder(strings.NewReader(plaintext))
		if decoder.Decode(&probe) != nil {
			return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
		}
		schema = probe.Schema
	}
	switch schema {
	case protocol.SchemaNotificationPreferencesInterestsV1:
		var content protocol.NotificationPreferencesInterestsV1
		decoder := json.NewDecoder(strings.NewReader(plaintext))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&content) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
			content.Owner != binding.Owner || content.Repository != binding.Repository ||
			content.PolicyEventID != canonical.PolicyEventID {
			return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
		}
		canonical.Sealed = nil
		canonical.Mutes = content.Mutes
		canonical.TaskSubscriptions = content.TaskSubscriptions
		canonical.ProjectFollows = content.ProjectFollows
	case protocol.SchemaNotificationPreferencesInterestsV2:
		var content protocol.NotificationPreferencesInterestsV2
		decoder := json.NewDecoder(strings.NewReader(plaintext))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&content) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
			content.Owner != binding.Owner || content.Repository != binding.Repository ||
			content.Recipient != binding.Recipient {
			return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
		}
		canonical.Sealed = nil
		canonical.Mutes = content.Mutes
		canonical.TaskSubscriptions = content.TaskSubscriptions
		canonical.ProjectFollows = content.ProjectFollows
	default:
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	opened, err := protocol.CanonicalNotificationPreferencesV1(canonical)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, ErrNotificationInterests
	}
	return opened, nil
}

func notificationCoordinatorKey(value string) (gonostr.PubKey, error) {
	value = strings.TrimSpace(value)
	if len(value) != 64 || strings.ToLower(value) != value {
		return gonostr.ZeroPK, fmt.Errorf("coordinator must be a lowercase public key")
	}
	key, err := gonostr.PubKeyFromHex(value)
	if err != nil || key.Hex() != value {
		return gonostr.ZeroPK, fmt.Errorf("coordinator must be a lowercase public key")
	}
	return key, nil
}

// SealOwnerInterests self-seals the three interest collections to the owner's
// own public key using NIP-44. The seal lives in owner_interests so the owner's
// other devices can sync it without the coordinator reading it.
func SealOwnerInterests(ownerSecret gonostr.SecretKey, payload protocol.NotificationPreferencesV1) (protocol.NotificationPreferencesV1, error) {
	if ownerSecret.Public().Hex() != payload.Owner {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification interest owner secret does not match preferences owner")
	}
	canonical, err := protocol.CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, err
	}
	if canonical.OwnerInterests != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification owner interests are already self-sealed")
	}
	if len(canonical.Mutes) == 0 && len(canonical.TaskSubscriptions) == 0 && len(canonical.ProjectFollows) == 0 {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification preferences contain no interests to self-seal")
	}
	content := protocol.NotificationPreferencesOwnerInterestsContentsV1{
		Schema: protocol.SchemaNotificationPreferencesOwnerInterestsContentsV1, Owner: canonical.Owner,
		Repository: canonical.Repository,
		Mutes:      canonical.Mutes, TaskSubscriptions: canonical.TaskSubscriptions, ProjectFollows: canonical.ProjectFollows,
	}
	plaintext, err := json.Marshal(content)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("encode owner interests: %w", err)
	}
	conversation, err := nip44.GenerateConversationKey(ownerSecret.Public(), ownerSecret)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("derive owner interests conversation key: %w", err)
	}
	bucket := protocol.PadmeBucket(uint64(len(plaintext)))
	if bucket > 65535 {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("owner interests exceed the NIP-44 65535-byte limit")
	}
	plaintext = append(plaintext, bytes.Repeat([]byte{' '}, int(bucket)-len(plaintext))...)
	ciphertext, err := nip44.Encrypt(string(plaintext), conversation)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("self-seal owner interests: %w", err)
	}
	canonical.Mutes, canonical.TaskSubscriptions, canonical.ProjectFollows = nil, nil, nil
	canonical.OwnerInterests = &protocol.NotificationPreferencesOwnerInterestsV1{
		Schema: protocol.SchemaNotificationPreferencesOwnerInterestsV1, Recipient: canonical.Owner,
		Ciphertext: ciphertext,
	}
	return protocol.CanonicalNotificationPreferencesV1(canonical)
}

// OpenOwnerInterests opens a self-sealed owner_interests payload for the owner.
func OpenOwnerInterests(ownerSecret gonostr.SecretKey, payload protocol.NotificationPreferencesV1) (protocol.NotificationPreferencesV1, bool, error) {
	if payload.OwnerInterests == nil {
		return payload, false, nil
	}
	if ownerSecret.Public().Hex() != payload.Owner {
		return protocol.NotificationPreferencesV1{}, false, fmt.Errorf("owner secret does not match preferences owner")
	}
	canonical, err := protocol.CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, false, ErrNotificationInterests
	}
	if canonical.OwnerInterests.Schema != protocol.SchemaNotificationPreferencesOwnerInterestsV1 {
		return protocol.NotificationPreferencesV1{}, false, ErrNotificationInterests
	}
	conversation, err := nip44.GenerateConversationKey(ownerSecret.Public(), ownerSecret)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, false, ErrNotificationInterests
	}
	plaintext, err := nip44.Decrypt(canonical.OwnerInterests.Ciphertext, conversation)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, false, ErrNotificationInterests
	}
	var content protocol.NotificationPreferencesOwnerInterestsContentsV1
	decoder := json.NewDecoder(strings.NewReader(plaintext))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&content) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		content.Schema != protocol.SchemaNotificationPreferencesOwnerInterestsContentsV1 ||
		content.Owner != canonical.Owner || content.Repository != canonical.Repository {
		return protocol.NotificationPreferencesV1{}, false, ErrNotificationInterests
	}
	canonical.OwnerInterests = nil
	canonical.Mutes = content.Mutes
	canonical.TaskSubscriptions = content.TaskSubscriptions
	canonical.ProjectFollows = content.ProjectFollows
	opened, err := protocol.CanonicalNotificationPreferencesV1(canonical)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, false, ErrNotificationInterests
	}
	return opened, true, nil
}
