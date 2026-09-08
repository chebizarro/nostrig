package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	SchemaMemoryAppendV1   = "manifest.memory-append.v1"
	SchemaMemorySnapshotV1 = "manifest.memory-snapshot.v1"
	MaxMemoryKeyBytes      = 256

	// autoMemoryKeyPrefix marks a key derived from the memory's own plaintext.
	// It is named because sealed memories must refuse it: the digest is
	// published in the clear, so anyone with a guess at the title or body can
	// confirm it by recomputing the key.
	autoMemoryKeyPrefix = "auto-"
)

// MemoryAction is the closed correction vocabulary carried by memory/append.
type MemoryAction string

const (
	MemoryActionRemember MemoryAction = "remember"
	MemoryActionForget   MemoryAction = "forget"
)

func (action MemoryAction) Valid() bool {
	return action == MemoryActionRemember || action == MemoryActionForget
}

// MemoryScope is the semantic visibility and ownership scope of one memory.
// Operation.Repository remains the independent policy and storage anchor.
type MemoryScope string

const (
	MemoryScopePersonal   MemoryScope = "personal"
	MemoryScopeAgent      MemoryScope = "agent"
	MemoryScopeTeam       MemoryScope = "team"
	MemoryScopeRepository MemoryScope = "repository"
)

func (scope MemoryScope) Valid() bool {
	switch scope {
	case MemoryScopePersonal, MemoryScopeAgent, MemoryScopeTeam, MemoryScopeRepository:
		return true
	default:
		return false
	}
}

// MemorySensitivity is the frozen vocabulary. Phase 1 accepts only public and
// internal plaintext; the other values are reserved and fail closed.
type MemorySensitivity string

const (
	MemorySensitivityPublic            MemorySensitivity = "public"
	MemorySensitivityInternal          MemorySensitivity = "internal"
	MemorySensitivityPrivate           MemorySensitivity = "private"
	MemorySensitivitySecret            MemorySensitivity = "secret"
	MemorySensitivityEncryptedRequired MemorySensitivity = "encrypted-required"
)

func (sensitivity MemorySensitivity) Valid() bool {
	switch sensitivity {
	case MemorySensitivityPublic, MemorySensitivityInternal, MemorySensitivityPrivate,
		MemorySensitivitySecret, MemorySensitivityEncryptedRequired:
		return true
	default:
		return false
	}
}

func (sensitivity MemorySensitivity) SupportedPlaintext() bool {
	return sensitivity == MemorySensitivityPublic || sensitivity == MemorySensitivityInternal
}

// RequiresSealing reports a known sensitivity whose content may not travel in
// the clear. It is the exact complement of SupportedPlaintext over the valid
// vocabulary; an unknown value is neither, so it still fails closed.
func (sensitivity MemorySensitivity) RequiresSealing() bool {
	return sensitivity.Valid() && !sensitivity.SupportedPlaintext()
}

// MemoryCompleteness qualifies whether a snapshot is backed by exact local
// operation history or is only a bounded snapshot seed.
type MemoryCompleteness string

const (
	MemoryCompletenessComplete          MemoryCompleteness = "complete"
	MemoryCompletenessBoundedIncomplete MemoryCompleteness = "bounded_incomplete"
)

func (completeness MemoryCompleteness) Valid() bool {
	return completeness == MemoryCompletenessComplete || completeness == MemoryCompletenessBoundedIncomplete
}

// MemoryAppendPayload is the typed value for memory/append. Actor identity and
// operation time come exclusively from the outer event signer and created_at.
type MemoryAppendPayload struct {
	Schema         string            `json:"schema"`
	Action         MemoryAction      `json:"action"`
	MemoryID       string            `json:"memory_id"`
	Key            string            `json:"key"`
	Scope          MemoryScope       `json:"scope"`
	ScopeRef       string            `json:"scope_ref,omitempty"`
	Owner          string            `json:"owner"`
	Title          string            `json:"title,omitempty"`
	Body           string            `json:"body,omitempty"`
	Tags           []string          `json:"tags,omitempty"`
	SourceTaskIDs  []string          `json:"source_task_ids,omitempty"`
	SourceEventIDs []string          `json:"source_event_ids,omitempty"`
	ExpiresAt      *int64            `json:"expires_at,omitempty"`
	Sensitivity    MemorySensitivity `json:"sensitivity,omitempty"`
	// Sealed carries title, body, and tags as ciphertext under the team epoch
	// key. It is present exactly when Sensitivity requires sealing, and the
	// plaintext fields above are then absent from the wire entirely.
	Sealed *SealedContentV1 `json:"sealed,omitempty"`
}

// MemoryIdentitySeed contains the canonical inputs used for explicit IDs and
// deterministic auto-generated keys.
type MemoryIdentitySeed struct {
	Repository     string      `json:"repository"`
	Scope          MemoryScope `json:"scope"`
	ScopeRef       string      `json:"scope_ref,omitempty"`
	Owner          string      `json:"owner"`
	Key            string      `json:"key,omitempty"`
	Title          string      `json:"title,omitempty"`
	Body           string      `json:"body,omitempty"`
	Tags           []string    `json:"tags,omitempty"`
	SourceTaskIDs  []string    `json:"source_task_ids,omitempty"`
	SourceEventIDs []string    `json:"source_event_ids,omitempty"`
}

// MemorySnapshotV1 is the typed data object embedded in a kind-30910
// memory-snapshot CollaborationEntity.
type MemorySnapshotV1 struct {
	Schema                string             `json:"schema"`
	Repository            string             `json:"repository"`
	Policy                string             `json:"policy"`
	PolicyEventID         string             `json:"policy_event_id"`
	MemoryID              string             `json:"memory_id"`
	Key                   string             `json:"key"`
	Scope                 MemoryScope        `json:"scope"`
	ScopeRef              string             `json:"scope_ref,omitempty"`
	Owner                 string             `json:"owner"`
	Deleted               bool               `json:"deleted"`
	Title                 string             `json:"title,omitempty"`
	Body                  string             `json:"body,omitempty"`
	Tags                  []string           `json:"tags,omitempty"`
	SourceTaskIDs         []string           `json:"source_task_ids,omitempty"`
	SourceEventIDs        []string           `json:"source_event_ids,omitempty"`
	Sensitivity           MemorySensitivity  `json:"sensitivity,omitempty"`
	Sealed                *SealedContentV1   `json:"sealed,omitempty"`
	ExpiresAt             *int64             `json:"expires_at,omitempty"`
	CreatedAt             int64              `json:"created_at"`
	UpdatedAt             int64              `json:"updated_at"`
	WinnerEventID         string             `json:"winner_event_id"`
	Frontier              []string           `json:"frontier"`
	FrontierDigest        string             `json:"frontier_digest"`
	StateDigest           string             `json:"state_digest"`
	Completeness          MemoryCompleteness `json:"completeness"`
	MissingSeedProvenance bool               `json:"missing_seed_provenance"`
}

// NormalizeMemoryKey returns the canonical lowercase ASCII key.
func NormalizeMemoryKey(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > MaxMemoryKeyBytes {
		return "", fmt.Errorf("memory key must be 1..%d bytes", MaxMemoryKeyBytes)
	}
	for index, b := range []byte(value) {
		valid := b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
		if index > 0 {
			valid = valid || b == '.' || b == '_' || b == '/' || b == '-'
		}
		if !valid {
			return "", fmt.Errorf("memory key must match [a-z0-9][a-z0-9._/-]*")
		}
	}
	return value, nil
}

// GenerateMemoryKey creates a deterministic collision-resistant key for a
// content-defined memory. Callers must use an explicit key for later updates.
func GenerateMemoryKey(seed MemoryIdentitySeed) (string, error) {
	canonical, err := canonicalIdentitySeed(seed, false)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(canonical.Title) == "" && strings.TrimSpace(canonical.Body) == "" {
		return "", fmt.Errorf("auto memory key requires title or body")
	}
	canonical.Key = ""
	raw, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode memory key seed: %w", err)
	}
	digest := sha256.Sum256(raw)
	return autoMemoryKeyPrefix + hex.EncodeToString(digest[:]), nil
}

// IsAutoMemoryKey reports whether a key was derived from the memory's own
// plaintext rather than chosen by the caller.
//
// It is exported because a sealed memory must refuse one, and the refusal is
// worth stating before the payload is signed as well as after: the digest is a
// public commitment to the very title and body being hidden, so an attacker
// with a guess at the content could confirm it against the key alone.
func IsAutoMemoryKey(key string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(key)), autoMemoryKeyPrefix)
}

// MemoryID returns the deterministic ID for the repository, semantic identity,
// owner, and canonical key.
func MemoryID(repository string, payload MemoryAppendPayload) (string, error) {
	seed, err := canonicalIdentitySeed(MemoryIdentitySeed{
		Repository: repository, Scope: payload.Scope, ScopeRef: payload.ScopeRef,
		Owner: payload.Owner, Key: payload.Key,
	}, true)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(struct {
		Repository string      `json:"repository"`
		Scope      MemoryScope `json:"scope"`
		ScopeRef   string      `json:"scope_ref,omitempty"`
		Owner      string      `json:"owner"`
		Key        string      `json:"key"`
	}{seed.Repository, seed.Scope, seed.ScopeRef, seed.Owner, seed.Key})
	if err != nil {
		return "", fmt.Errorf("encode memory identity: %w", err)
	}
	digest := sha256.Sum256(raw)
	return "mem-" + hex.EncodeToString(digest[:]), nil
}

// CanonicalMemoryAppendPayload strictly decodes, validates, and normalizes a
// typed memory value. signerPubKey may be empty only while constructing an
// unsigned event; a present signer is authoritative for owner checks.
func CanonicalMemoryAppendPayload(operation *Operation, signerPubKey string) (MemoryAppendPayload, json.RawMessage, error) {
	if operation == nil || operation.Op != OpMemoryAppend || operation.Domain != DomainMemory {
		return MemoryAppendPayload{}, nil, fmt.Errorf("memory payload requires memory/append operation")
	}
	if len(operation.Value) == 0 {
		return MemoryAppendPayload{}, nil, fmt.Errorf("memory/append requires value")
	}
	var payload MemoryAppendPayload
	if err := decodeStrict(string(operation.Value), &payload); err != nil {
		return MemoryAppendPayload{}, nil, fmt.Errorf("decode memory payload: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(operation.Value, &fields); err != nil {
		return MemoryAppendPayload{}, nil, fmt.Errorf("decode memory payload fields: %w", err)
	}
	has := func(name string) bool { _, ok := fields[name]; return ok }
	for _, required := range []string{"schema", "action", "memory_id", "key", "scope", "owner"} {
		if !has(required) {
			return MemoryAppendPayload{}, nil, fmt.Errorf("%s is required", required)
		}
	}
	if payload.Schema != SchemaMemoryAppendV1 {
		return MemoryAppendPayload{}, nil, fmt.Errorf("schema must be %s", SchemaMemoryAppendV1)
	}
	if !payload.Action.Valid() {
		return MemoryAppendPayload{}, nil, fmt.Errorf("action must be remember or forget")
	}
	if !payload.Scope.Valid() {
		return MemoryAppendPayload{}, nil, fmt.Errorf("scope must be personal, agent, team, or repository")
	}
	key, err := NormalizeMemoryKey(payload.Key)
	if err != nil {
		return MemoryAppendPayload{}, nil, err
	}
	payload.Key = key
	if payload.Scope == MemoryScopeAgent {
		payload.ScopeRef, err = NormalizeMemoryKey(payload.ScopeRef)
		if err != nil {
			return MemoryAppendPayload{}, nil, fmt.Errorf("agent scope_ref: %w", err)
		}
	}
	if err := validateMemoryIdentity(operation.Repository, payload.Scope, payload.ScopeRef, payload.Owner); err != nil {
		return MemoryAppendPayload{}, nil, err
	}
	if authoritativeSigner(signerPubKey) && (payload.Scope == MemoryScopePersonal || payload.Scope == MemoryScopeAgent) && payload.Owner != signerPubKey {
		return MemoryAppendPayload{}, nil, fmt.Errorf("personal and agent memory owner must equal the outer signer")
	}
	expectedID, err := MemoryID(operation.Repository, payload)
	if err != nil {
		return MemoryAppendPayload{}, nil, err
	}
	if payload.MemoryID != expectedID {
		return MemoryAppendPayload{}, nil, fmt.Errorf("memory_id does not match canonical identity")
	}

	if payload.Action == MemoryActionForget {
		for _, field := range []string{"title", "body", "tags", "source_task_ids", "source_event_ids", "expires_at", "sensitivity", "sealed"} {
			if has(field) {
				return MemoryAppendPayload{}, nil, fmt.Errorf("forget forbids %s", field)
			}
		}
	} else {
		if !has("sensitivity") || !payload.Sensitivity.Valid() {
			return MemoryAppendPayload{}, nil, fmt.Errorf("remember requires a known sensitivity")
		}
		if payload.Sensitivity.RequiresSealing() {
			if err := validateSealedMemoryRemember(payload, has); err != nil {
				return MemoryAppendPayload{}, nil, err
			}
		} else {
			if !payload.Sensitivity.SupportedPlaintext() {
				return MemoryAppendPayload{}, nil, fmt.Errorf("sensitivity %q is not a supported plaintext sensitivity", payload.Sensitivity)
			}
			if has("sealed") {
				return MemoryAppendPayload{}, nil, fmt.Errorf("sensitivity %q is plaintext and forbids sealed content", payload.Sensitivity)
			}
			if strings.TrimSpace(payload.Title) == "" && strings.TrimSpace(payload.Body) == "" {
				return MemoryAppendPayload{}, nil, fmt.Errorf("remember requires a non-whitespace title or body")
			}
			if !utf8.ValidString(payload.Title) || !utf8.ValidString(payload.Body) {
				return MemoryAppendPayload{}, nil, fmt.Errorf("title and body must be UTF-8")
			}
		}
		if payload.ExpiresAt != nil && *payload.ExpiresAt <= 0 {
			return MemoryAppendPayload{}, nil, fmt.Errorf("expires_at must be positive")
		}
		if err := validateMemoryCollections(payload.Tags, payload.SourceTaskIDs, payload.SourceEventIDs); err != nil {
			return MemoryAppendPayload{}, nil, err
		}
	}
	payload.Sealed = cloneSealedContent(payload.Sealed)
	payload.Tags = cloneStrings(payload.Tags)
	payload.SourceTaskIDs = cloneStrings(payload.SourceTaskIDs)
	payload.SourceEventIDs = cloneStrings(payload.SourceEventIDs)
	payload.ExpiresAt = cloneInt64(payload.ExpiresAt)
	canonical, err := json.Marshal(payload)
	if err != nil {
		return MemoryAppendPayload{}, nil, fmt.Errorf("encode memory payload: %w", err)
	}
	return payload, canonical, nil
}

// validateSealedMemoryRemember applies the rules that make a sealed memory
// meaningfully sealed rather than nominally sealed.
//
// Each rule closes a way the sentence "removed members cannot read this" could
// be false while the record still validated: plaintext left beside the
// ciphertext, a scope with no epoch key behind it, a sealing team that is not
// the team the memory belongs to, or a key that is itself a digest of the
// plaintext it is supposed to be hiding.
func validateSealedMemoryRemember(payload MemoryAppendPayload, has func(string) bool) error {
	for _, field := range []string{"title", "body", "tags"} {
		if has(field) {
			return fmt.Errorf("sensitivity %q seals content, so %s must be absent from the wire", payload.Sensitivity, field)
		}
	}
	if err := ValidateSealedContent(payload.Sealed); err != nil {
		return fmt.Errorf("sensitivity %q requires sealed content: %w", payload.Sensitivity, err)
	}
	// Defence in depth, and currently redundant: no non-team scope can satisfy
	// the scope_ref rule below anyway, because personal forbids a scope_ref,
	// agent requires a canonical memory key (which cannot contain a colon),
	// and repository requires the repository coordinate (kind 30617, not the
	// kind 30910 a team coordinate must be). Mutation testing confirms removing
	// this line breaks nothing today. It stays because it states the actual
	// reason -- there is no epoch key outside a team -- rather than leaving it
	// to be inferred from three coordinate rules in another function.
	if payload.Scope != MemoryScopeTeam {
		return fmt.Errorf("sealed memory requires team scope; %q scope has no epoch key to seal under", payload.Scope)
	}
	if payload.Sealed.Team != payload.ScopeRef {
		return fmt.Errorf("sealed memory team must equal the memory's team scope_ref")
	}
	if IsAutoMemoryKey(payload.Key) {
		return fmt.Errorf("sealed memory requires an explicit key; an auto key is a public digest of the plaintext it hides")
	}
	return nil
}

// MemorySnapshotStateDigest returns the digest of every canonical snapshot
// field with state_digest cleared. FrontierDigest must be populated first.
func MemorySnapshotStateDigest(snapshot MemorySnapshotV1) (string, error) {
	snapshot.StateDigest = ""
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return "", fmt.Errorf("encode memory snapshot digest input: %w", err)
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

// DecodeMemorySnapshot strictly validates the typed data in a memory entity.
func DecodeMemorySnapshot(entity CollaborationEntity) (MemorySnapshotV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityMemorySnapshot {
		return MemorySnapshotV1{}, fmt.Errorf("memory snapshot requires a memory-snapshot collaboration entity")
	}
	var snapshot MemorySnapshotV1
	if err := decodeStrict(string(entity.Data), &snapshot); err != nil {
		return MemorySnapshotV1{}, fmt.Errorf("decode memory snapshot: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entity.Data, &fields); err != nil {
		return MemorySnapshotV1{}, fmt.Errorf("decode memory snapshot fields: %w", err)
	}
	for _, required := range []string{
		"schema", "repository", "policy", "policy_event_id", "memory_id", "key", "scope", "owner", "deleted",
		"created_at", "updated_at", "winner_event_id", "frontier", "frontier_digest", "state_digest", "completeness", "missing_seed_provenance",
	} {
		if _, ok := fields[required]; !ok {
			return MemorySnapshotV1{}, fmt.Errorf("memory snapshot %s is required", required)
		}
	}
	if err := validateMemorySnapshot(snapshot); err != nil {
		return MemorySnapshotV1{}, err
	}
	if entity.Scope != snapshot.Repository || entity.ID != snapshot.MemoryID {
		return MemorySnapshotV1{}, fmt.Errorf("memory entity identity does not match snapshot")
	}
	return cloneMemorySnapshot(snapshot), nil
}

// BuildMemorySnapshotEntity embeds an already reduced snapshot into the generic
// kind-30910 CollaborationEntity schema.
func BuildMemorySnapshotEntity(snapshot MemorySnapshotV1) (CollaborationEntity, error) {
	if err := validateMemorySnapshot(snapshot); err != nil {
		return CollaborationEntity{}, err
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return CollaborationEntity{}, fmt.Errorf("encode memory snapshot: %w", err)
	}
	return CollaborationEntity{
		Schema: SchemaCollaborationEntityV1,
		Type:   EntityMemorySnapshot,
		Scope:  snapshot.Repository,
		ID:     snapshot.MemoryID,
		Data:   raw,
	}, nil
}

func validateMemorySnapshot(snapshot MemorySnapshotV1) error {
	if snapshot.Schema != SchemaMemorySnapshotV1 {
		return fmt.Errorf("memory snapshot schema must be %s", SchemaMemorySnapshotV1)
	}
	if err := validateRepositoryCoordinate(snapshot.Repository); err != nil {
		return fmt.Errorf("memory snapshot repository: %w", err)
	}
	if err := validatePolicyCoordinate(snapshot.Policy, snapshot.Repository); err != nil {
		return fmt.Errorf("memory snapshot policy: %w", err)
	}
	if !lowerHexID(snapshot.PolicyEventID) {
		return fmt.Errorf("memory snapshot policy_event_id must be a lowercase event ID")
	}
	key, err := NormalizeMemoryKey(snapshot.Key)
	if err != nil || key != snapshot.Key {
		return fmt.Errorf("memory snapshot key is not canonical")
	}
	if err := validateMemoryIdentity(snapshot.Repository, snapshot.Scope, snapshot.ScopeRef, snapshot.Owner); err != nil {
		return err
	}
	expectedID, err := MemoryID(snapshot.Repository, MemoryAppendPayload{
		Key: snapshot.Key, Scope: snapshot.Scope, ScopeRef: snapshot.ScopeRef, Owner: snapshot.Owner,
	})
	if err != nil || snapshot.MemoryID != expectedID {
		return fmt.Errorf("memory snapshot memory_id does not match canonical identity")
	}
	if snapshot.Deleted {
		if snapshot.Title != "" || snapshot.Body != "" || len(snapshot.Tags) != 0 || len(snapshot.SourceTaskIDs) != 0 ||
			len(snapshot.SourceEventIDs) != 0 || snapshot.ExpiresAt != nil || snapshot.Sensitivity != "" ||
			snapshot.Sealed != nil {
			return fmt.Errorf("deleted memory snapshot must be a content-free tombstone")
		}
	} else {
		if snapshot.Sensitivity.RequiresSealing() {
			if snapshot.Title != "" || snapshot.Body != "" || len(snapshot.Tags) != 0 {
				return fmt.Errorf("sealed memory snapshot must carry no plaintext title, body, or tags")
			}
			if err := ValidateSealedContent(snapshot.Sealed); err != nil {
				return fmt.Errorf("sealed memory snapshot: %w", err)
			}
			if snapshot.Scope != MemoryScopeTeam || snapshot.Sealed.Team != snapshot.ScopeRef {
				return fmt.Errorf("sealed memory snapshot must be team scoped under its sealing team")
			}
			if IsAutoMemoryKey(snapshot.Key) {
				return fmt.Errorf("sealed memory snapshot requires an explicit key")
			}
		} else {
			if snapshot.Sealed != nil {
				return fmt.Errorf("plaintext memory snapshot sensitivity %q forbids sealed content", snapshot.Sensitivity)
			}
			if strings.TrimSpace(snapshot.Title) == "" && strings.TrimSpace(snapshot.Body) == "" {
				return fmt.Errorf("memory snapshot requires title or body")
			}
			if !snapshot.Sensitivity.SupportedPlaintext() {
				return fmt.Errorf("memory snapshot sensitivity %q is not supported in Phase 1", snapshot.Sensitivity)
			}
		}
		if snapshot.ExpiresAt != nil && *snapshot.ExpiresAt <= 0 {
			return fmt.Errorf("memory snapshot expires_at must be positive")
		}
		if err := validateMemoryCollections(snapshot.Tags, snapshot.SourceTaskIDs, snapshot.SourceEventIDs); err != nil {
			return err
		}
	}
	if snapshot.CreatedAt <= 0 || snapshot.UpdatedAt <= 0 {
		return fmt.Errorf("memory snapshot times must be positive outer-event seconds")
	}
	if !lowerHexID(snapshot.WinnerEventID) {
		return fmt.Errorf("memory snapshot winner_event_id must be a lowercase event ID")
	}
	if len(snapshot.Frontier) == 0 || len(snapshot.Frontier) > MaxFrontier || !sortedUniqueHexIDs(snapshot.Frontier) {
		return fmt.Errorf("memory snapshot frontier must be non-empty sorted unique event IDs")
	}
	if !containsString(snapshot.Frontier, snapshot.WinnerEventID) {
		return fmt.Errorf("memory snapshot winner must be in frontier")
	}
	if snapshot.FrontierDigest != FrontierDigest(snapshot.Frontier) {
		return fmt.Errorf("memory snapshot frontier_digest does not match frontier")
	}
	if !snapshot.Completeness.Valid() {
		return fmt.Errorf("memory snapshot completeness is invalid")
	}
	if (snapshot.Completeness == MemoryCompletenessComplete && snapshot.MissingSeedProvenance) ||
		(snapshot.Completeness == MemoryCompletenessBoundedIncomplete && !snapshot.MissingSeedProvenance) {
		return fmt.Errorf("memory snapshot completeness and provenance disagree")
	}
	digest, err := MemorySnapshotStateDigest(snapshot)
	if err != nil || snapshot.StateDigest != digest {
		return fmt.Errorf("memory snapshot state_digest does not match state")
	}
	return nil
}

func canonicalIdentitySeed(seed MemoryIdentitySeed, requireKey bool) (MemoryIdentitySeed, error) {
	if err := validateRepositoryCoordinate(seed.Repository); err != nil {
		return MemoryIdentitySeed{}, fmt.Errorf("memory repository: %w", err)
	}
	if seed.Scope == MemoryScopeAgent {
		var err error
		seed.ScopeRef, err = NormalizeMemoryKey(seed.ScopeRef)
		if err != nil {
			return MemoryIdentitySeed{}, fmt.Errorf("agent scope_ref: %w", err)
		}
	}
	if err := validateMemoryIdentity(seed.Repository, seed.Scope, seed.ScopeRef, seed.Owner); err != nil {
		return MemoryIdentitySeed{}, err
	}
	if requireKey {
		key, err := NormalizeMemoryKey(seed.Key)
		if err != nil {
			return MemoryIdentitySeed{}, err
		}
		seed.Key = key
	}
	var err error
	seed.Tags, err = sortedIdentityStrings(seed.Tags, "tags", false)
	if err != nil {
		return MemoryIdentitySeed{}, err
	}
	seed.SourceTaskIDs, err = sortedIdentityStrings(seed.SourceTaskIDs, "source_task_ids", false)
	if err != nil {
		return MemoryIdentitySeed{}, err
	}
	for _, taskID := range seed.SourceTaskIDs {
		if !validIdentifier(taskID) {
			return MemoryIdentitySeed{}, fmt.Errorf("source_task_ids contain an invalid task ID")
		}
	}
	seed.SourceEventIDs, err = sortedIdentityStrings(seed.SourceEventIDs, "source_event_ids", true)
	if err != nil {
		return MemoryIdentitySeed{}, err
	}
	return seed, nil
}

func validateMemoryIdentity(repository string, scope MemoryScope, scopeRef, owner string) error {
	if !scope.Valid() {
		return fmt.Errorf("memory scope is invalid")
	}
	if !lowerHexID(owner) || strings.Trim(owner, "0") == "" {
		return fmt.Errorf("memory owner must be a non-zero lowercase pubkey")
	}
	switch scope {
	case MemoryScopePersonal:
		if scopeRef != "" {
			return fmt.Errorf("personal memory forbids scope_ref")
		}
	case MemoryScopeAgent:
		canonical, err := NormalizeMemoryKey(scopeRef)
		if err != nil || canonical != scopeRef {
			return fmt.Errorf("agent memory requires a canonical agent scope_ref")
		}
	case MemoryScopeTeam:
		parts := strings.SplitN(scopeRef, ":", 3)
		kind, err := coordinateKind(scopeRef)
		if err != nil || kind != KindCollaborationEntity || len(parts) != 3 {
			return fmt.Errorf("team memory requires a kind %d team scope_ref", KindCollaborationEntity)
		}
		d, err := ParseDValue(parts[2])
		if err != nil || d.Namespace != "team" {
			return fmt.Errorf("team memory requires a canonical team scope_ref")
		}
	case MemoryScopeRepository:
		if scopeRef != repository {
			return fmt.Errorf("repository memory scope_ref must equal repository")
		}
	}
	return nil
}

func validateMemoryCollections(tags, taskIDs, eventIDs []string) error {
	for name, values := range map[string][]string{"tags": tags, "source_task_ids": taskIDs, "source_event_ids": eventIDs} {
		if len(values) > MaxCollectionValues || !sort.StringsAreSorted(values) || !uniqueStrings(values) {
			return fmt.Errorf("%s must be sorted, unique, non-empty values with at most %d entries", name, MaxCollectionValues)
		}
		for _, value := range values {
			if len(value) > MaxTagValueBytes || !utf8.ValidString(value) {
				return fmt.Errorf("%s contains an invalid or oversized value", name)
			}
		}
	}
	for _, taskID := range taskIDs {
		if !validIdentifier(taskID) {
			return fmt.Errorf("source_task_ids contain an invalid task ID")
		}
	}
	for _, eventID := range eventIDs {
		if !lowerHexID(eventID) {
			return fmt.Errorf("source_event_ids must be lowercase event IDs")
		}
	}
	return nil
}

func sortedIdentityStrings(values []string, name string, eventIDs bool) ([]string, error) {
	out := cloneStrings(values)
	for _, value := range out {
		if value == "" || len(value) > MaxTagValueBytes || !utf8.ValidString(value) {
			return nil, fmt.Errorf("%s contains an invalid or oversized value", name)
		}
		if eventIDs && !lowerHexID(value) {
			return nil, fmt.Errorf("%s must contain lowercase event IDs", name)
		}
	}
	sort.Strings(out)
	for index := 1; index < len(out); index++ {
		if out[index] == out[index-1] {
			return nil, fmt.Errorf("%s must be unique", name)
		}
	}
	if len(out) > MaxCollectionValues {
		return nil, fmt.Errorf("%s exceeds %d values", name, MaxCollectionValues)
	}
	return out, nil
}

func lowerHexID(value string) bool {
	return len(value) == 64 && value == strings.ToLower(value) && isHex(value, 32)
}

func authoritativeSigner(value string) bool {
	return lowerHexID(value) && strings.Trim(value, "0") != ""
}

func containsString(values []string, target string) bool {
	index := sort.SearchStrings(values, target)
	return index < len(values) && values[index] == target
}

func cloneStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return append([]string(nil), values...)
}

// cloneSealedContent copies the sealed record so a caller cannot mutate the
// ciphertext a validated snapshot committed to.
func cloneSealedContent(sealed *SealedContentV1) *SealedContentV1 {
	if sealed == nil {
		return nil
	}
	copied := *sealed
	return &copied
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneMemorySnapshot(snapshot MemorySnapshotV1) MemorySnapshotV1 {
	snapshot.Sealed = cloneSealedContent(snapshot.Sealed)
	snapshot.Tags = cloneStrings(snapshot.Tags)
	snapshot.SourceTaskIDs = cloneStrings(snapshot.SourceTaskIDs)
	snapshot.SourceEventIDs = cloneStrings(snapshot.SourceEventIDs)
	snapshot.Frontier = cloneStrings(snapshot.Frontier)
	snapshot.ExpiresAt = cloneInt64(snapshot.ExpiresAt)
	return snapshot
}
