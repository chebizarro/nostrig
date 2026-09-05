// Package integrationsdk defines the module-internal integration adapter SDK.
//
// Version 1 is intentionally transport-neutral. Public packaging and external
// compatibility guarantees are deferred; adapters in this module compile
// against these contracts directly.
package integrationsdk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const Version = "v1"

const (
	ForgeWriteComment     = "comment"
	ForgeWriteStatus      = "status"
	ManifestStatusContext = "manifest"
)

var ErrStaleGeneration = errors.New("integration adapter cursor generation is stale")

// Cursor is opaque durable adapter state. A successful Poll returns the cursor
// for the entire completed traversal. Callers must retain the input cursor when
// Poll fails and persist a returned cursor only with the complete batch.
type Cursor string

// LogicalKey identifies a forge-neutral logical fact. Commit observations use
// the commit SHA as their logical identity; provider-specific facts enrich that
// record through Origins rather than creating competing logical records.
type LogicalKey string

// ObservationOrigin identifies one immutable provider-local revision that
// enriched an observation. Runtimes persist these as origin_links.
type ObservationOrigin struct {
	Source     string `json:"source"`
	ExternalID string `json:"external_id"`
	Revision   string `json:"revision"`
}

// SourceReference identifies one exact immutable source observation.
type SourceReference struct {
	Binding    string `json:"binding" yaml:"binding"`
	ExternalID string `json:"external_id" yaml:"external_id"`
	Revision   string `json:"revision" yaml:"revision"`
	Digest     string `json:"digest" yaml:"digest"`
}

// Observation is a transport-neutral fact supplied by a source adapter.
type Observation struct {
	LogicalKey LogicalKey          `json:"logical_key"`
	Reference  SourceReference     `json:"reference"`
	Origins    []ObservationOrigin `json:"origins,omitempty"`
	ObservedAt time.Time           `json:"observed_at"`
	Payload    json.RawMessage     `json:"payload"`
}

// ObservationBatch is the result of one complete source traversal. Unchanged
// means the provider proved that the input cursor still names current content
// (for example, every conditional HTTP read returned 304).
type ObservationBatch struct {
	Observations []Observation
	Cursor       Cursor
	Unchanged    bool
}

// ObservationSource supplies normalized observations. Poll must either return
// a complete batch and its next cursor or return an error without a new cursor.
// It must reject a cursor from a stale adapter generation with
// ErrStaleGeneration and must contact only its configured origins.
type ObservationSource interface {
	Poll(context.Context, Cursor) (ObservationBatch, error)
}

// ForgeWrite describes one idempotent external forge side effect. Payload must
// already be redacted and must never contain credentials. RevisionPrecondition,
// when non-nil, applies only to provider state.
type ForgeWrite struct {
	IdempotencyKey       string          `json:"idempotency_key"`
	OriginMarker         string          `json:"origin_marker"`
	RevisionPrecondition *string         `json:"revision_precondition,omitempty"`
	Payload              json.RawMessage `json:"payload"`
}

// ForgeWritePayload is the version-1 redacted payload shared by forge writers.
// It contains only forge routing identity plus canonical Manifest IDs.
type ForgeWritePayload struct {
	Kind        string `json:"kind"`
	Number      int64  `json:"number,omitempty"`
	CommitSHA   string `json:"commit_sha,omitempty"`
	TaskID      string `json:"task_id"`
	OperationID string `json:"operation_id"`
	State       string `json:"state,omitempty"`
}

func OriginMarker(actionKey string) string {
	return "<!-- manifest-integration:v1 action=" + strings.TrimSpace(actionKey) + " -->"
}

func StatusDescription(actionKey string) string {
	return "manifest-integration:v1 action=" + strings.TrimSpace(actionKey)
}

func IsManifestStatusEcho(contextName, description string) bool {
	return strings.TrimSpace(contextName) == ManifestStatusContext && strings.HasPrefix(strings.TrimSpace(description), "manifest-integration:v1 action=")
}

// ForgeWriteReceipt identifies the provider object/revision produced by a
// ForgeWriter. It is operational side-effect evidence, never Manifest state.
type ForgeWriteReceipt struct {
	ProviderID       string `json:"provider_id"`
	ProviderRevision string `json:"provider_revision"`
}

// ForgeWriter performs a forge side effect only after the corresponding
// caller-signed Manifest operation has materialized. A write is never a
// precondition for that operation, never journal authority, and never Manifest
// state. ACK of a Manifest operation is not materialization.
type ForgeWriter interface {
	Write(context.Context, ForgeWrite) (ForgeWriteReceipt, error)
}

// ActionSink is the role name for ForgeWriter in adapter pipelines.
type ActionSink = ForgeWriter

type cursorEnvelope struct {
	SDKVersion string          `json:"sdk_version"`
	Generation string          `json:"generation"`
	State      json.RawMessage `json:"state"`
}

// CursorGeneration returns a stable generation identifier from public adapter
// configuration. Callers must never include tokens or other secrets in parts.
func CursorGeneration(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		part = strings.TrimSpace(part)
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// EncodeCursor binds provider state to one adapter configuration generation.
func EncodeCursor(generation string, state any) (Cursor, error) {
	generation = strings.TrimSpace(generation)
	if generation == "" {
		return "", errors.New("integration adapter cursor generation is required")
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	envelope, err := json.Marshal(cursorEnvelope{SDKVersion: Version, Generation: generation, State: raw})
	return Cursor(envelope), err
}

// DecodeCursor decodes a version-1 cursor and rejects use by another adapter
// generation. Empty cursors initialize dest without error.
func DecodeCursor(cursor Cursor, generation string, dest any) error {
	if strings.TrimSpace(string(cursor)) == "" {
		return nil
	}
	var envelope cursorEnvelope
	if err := json.Unmarshal([]byte(cursor), &envelope); err != nil {
		return errors.New("invalid integration adapter cursor")
	}
	if envelope.SDKVersion == "" {
		// Version 1 sources accept their pre-SDK cursor once so deployed
		// operational databases can migrate on the next successful traversal.
		if err := json.Unmarshal([]byte(cursor), dest); err != nil {
			return errors.New("invalid integration adapter cursor")
		}
		return nil
	}
	if envelope.SDKVersion != Version || len(envelope.State) == 0 {
		return errors.New("invalid integration adapter cursor")
	}
	if envelope.Generation != strings.TrimSpace(generation) {
		return ErrStaleGeneration
	}
	if err := json.Unmarshal(envelope.State, dest); err != nil {
		return errors.New("invalid integration adapter cursor")
	}
	return nil
}
