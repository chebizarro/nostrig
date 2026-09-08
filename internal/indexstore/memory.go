package indexstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// MemoryKey identifies one memory within a repository coordinate.
type MemoryKey struct {
	Repository string `json:"repository"`
	MemoryID   string `json:"memory_id"`
}

// MemoryPendingRecord is one reducer-pending memory operation.
type MemoryPendingRecord struct {
	EventID        string     `json:"event_id"`
	Memory         MemoryKey  `json:"memory"`
	Reason         ReasonCode `json:"reason"`
	MissingParents []string   `json:"missing_parents"`
}

// MemoryRecord is one complete replaceable memory projection.
type MemoryRecord struct {
	Key                   MemoryKey                 `json:"key"`
	ProjectionGeneration  string                    `json:"projection_generation"`
	Snapshot              protocol.MemorySnapshotV1 `json:"snapshot"`
	SnapshotJSON          json.RawMessage           `json:"snapshot_json"`
	SnapshotDigest        string                    `json:"snapshot_digest"`
	ReplayBasisJSON       json.RawMessage           `json:"replay_basis_json,omitempty"`
	ReplayBasisDigest     string                    `json:"replay_basis_digest,omitempty"`
	Frontier              []string                  `json:"frontier"`
	FrontierDigest        string                    `json:"frontier_digest"`
	Pending               []MemoryPendingRecord     `json:"pending"`
	PendingDigest         string                    `json:"pending_digest"`
	Completeness          Completeness              `json:"completeness"`
	MissingSeedProvenance bool                      `json:"missing_seed_provenance"`
	NormalizedSearchText  string                    `json:"normalized_search_text"`
	ProjectionDigest      string                    `json:"projection_digest"`
	RowRevision           uint64                    `json:"row_revision"`
}

// MemoryQuery selects deterministic memory projections. Tags use AND semantics.
type MemoryQuery struct {
	Repository     string                 `json:"repository"`
	MemoryIDs      []string               `json:"memory_ids,omitempty"`
	Key            string                 `json:"key,omitempty"`
	Scopes         []protocol.MemoryScope `json:"scopes,omitempty"`
	ScopeRef       string                 `json:"scope_ref,omitempty"`
	Owner          string                 `json:"owner,omitempty"`
	Tags           []string               `json:"tags,omitempty"`
	Search         string                 `json:"search,omitempty"`
	IncludeDeleted bool                   `json:"include_deleted,omitempty"`
}

// MemorySnapshotCandidate preserves every authorized memory snapshot entity.
type MemorySnapshotCandidate struct {
	EventID           string          `json:"event_id"`
	Memory            MemoryKey       `json:"memory"`
	PubKey            string          `json:"pubkey"`
	CreatedAt         int64           `json:"created_at"`
	SnapshotJSON      json.RawMessage `json:"snapshot_json"`
	SnapshotDigest    string          `json:"snapshot_digest"`
	SeedQuality       SeedQuality     `json:"seed_quality"`
	ReplayBasisJSON   json.RawMessage `json:"replay_basis_json,omitempty"`
	ReplayBasisDigest string          `json:"replay_basis_digest,omitempty"`
	StateDigest       string          `json:"state_digest"`
	FrontierDigest    string          `json:"frontier_digest"`
	SelectionReason   ReasonCode      `json:"selection_reason,omitempty"`
}

// MemoryDerivedMetadata stores generation-scoped local-only derived facts.
type MemoryDerivedMetadata struct {
	Memory                 MemoryKey `json:"memory"`
	GenerationID           string    `json:"generation_id"`
	EmbeddingModel         *string   `json:"embedding_model,omitempty"`
	EmbeddingVersion       *string   `json:"embedding_version,omitempty"`
	EmbeddingRef           *string   `json:"embedding_ref,omitempty"`
	SourceProjectionDigest string    `json:"source_projection_digest"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// CanonicalMemoryRecord defensively canonicalizes and digests a projection.
func CanonicalMemoryRecord(input MemoryRecord) (MemoryRecord, error) {
	output := input
	output.Snapshot.Tags = SortedUniqueStrings(input.Snapshot.Tags)
	output.Snapshot.SourceTaskIDs = SortedUniqueStrings(input.Snapshot.SourceTaskIDs)
	output.Snapshot.SourceEventIDs = SortedUniqueStrings(input.Snapshot.SourceEventIDs)
	output.Snapshot.Frontier = SortedUniqueStrings(input.Snapshot.Frontier)
	output.Snapshot.FrontierDigest = protocol.FrontierDigest(output.Snapshot.Frontier)
	output.Snapshot.StateDigest = ""
	var err error
	output.Snapshot.StateDigest, err = protocol.MemorySnapshotStateDigest(output.Snapshot)
	if err != nil {
		return MemoryRecord{}, err
	}
	entity, err := protocol.BuildMemorySnapshotEntity(output.Snapshot)
	if err != nil {
		return MemoryRecord{}, fmt.Errorf("validate memory snapshot: %w", err)
	}
	if entity.Scope != input.Key.Repository || entity.ID != input.Key.MemoryID {
		return MemoryRecord{}, fmt.Errorf("memory snapshot identity does not match projection key")
	}
	encoded, err := json.Marshal(output.Snapshot)
	if err != nil {
		return MemoryRecord{}, err
	}
	output.SnapshotJSON, err = CanonicalJSON(encoded)
	if err != nil {
		return MemoryRecord{}, fmt.Errorf("canonicalize memory snapshot: %w", err)
	}
	if len(input.SnapshotJSON) != 0 {
		provided, canonicalErr := CanonicalJSON(input.SnapshotJSON)
		if canonicalErr != nil || !bytes.Equal(provided, output.SnapshotJSON) {
			return MemoryRecord{}, fmt.Errorf("memory snapshot JSON disagrees with typed snapshot")
		}
	}
	if bytes.Equal(bytes.TrimSpace(input.ReplayBasisJSON), []byte("null")) {
		output.ReplayBasisJSON = nil
	} else if output.ReplayBasisJSON, err = CanonicalJSON(input.ReplayBasisJSON); err != nil {
		return MemoryRecord{}, fmt.Errorf("canonicalize memory replay basis: %w", err)
	}
	output.Frontier = SortedUniqueStrings(input.Frontier)
	if len(output.Frontier) == 0 {
		output.Frontier = append([]string(nil), output.Snapshot.Frontier...)
	}
	if !equalStrings(output.Frontier, output.Snapshot.Frontier) {
		return MemoryRecord{}, fmt.Errorf("memory frontier disagrees with snapshot")
	}
	output.Pending = append([]MemoryPendingRecord(nil), input.Pending...)
	for index := range output.Pending {
		if output.Pending[index].Memory != output.Key {
			return MemoryRecord{}, fmt.Errorf("memory pending operation identity disagrees with projection")
		}
		output.Pending[index].MissingParents = SortedUniqueStrings(output.Pending[index].MissingParents)
	}
	sort.Slice(output.Pending, func(i, j int) bool {
		if output.Pending[i].EventID != output.Pending[j].EventID {
			return output.Pending[i].EventID < output.Pending[j].EventID
		}
		return strings.Join(output.Pending[i].MissingParents, "\n") < strings.Join(output.Pending[j].MissingParents, "\n")
	})
	if output.Pending == nil {
		output.Pending = []MemoryPendingRecord{}
	}
	pendingJSON, err := json.Marshal(output.Pending)
	if err != nil {
		return MemoryRecord{}, err
	}
	if output.MissingSeedProvenance != output.Snapshot.MissingSeedProvenance {
		return MemoryRecord{}, fmt.Errorf("memory completeness provenance disagrees with snapshot")
	}
	if output.Snapshot.Completeness == protocol.MemoryCompletenessBoundedIncomplete && output.Completeness != CompletenessBoundedIncomplete {
		return MemoryRecord{}, fmt.Errorf("bounded memory snapshot requires bounded-incomplete projection")
	}
	if output.Snapshot.Completeness == protocol.MemoryCompletenessComplete && output.Completeness != CompletenessComplete && output.Completeness != CompletenessPendingParents {
		return MemoryRecord{}, fmt.Errorf("complete memory snapshot has incompatible projection completeness")
	}
	output.SnapshotDigest = DigestBytes(output.SnapshotJSON)
	output.ReplayBasisDigest = DigestBytes(output.ReplayBasisJSON)
	output.FrontierDigest = protocol.FrontierDigest(output.Frontier)
	output.PendingDigest = DigestBytes(pendingJSON)
	// A sealed memory contributes its key and nothing else. The projection
	// holds ciphertext, and the decision recorded in
	// docs/designs/content-encryption-boundary.md is that search over sealed
	// content is local-after-decryption rather than an encrypted shared index.
	// Deriving search text from a sealed record here would either index
	// ciphertext (useless) or plaintext (which would put the content straight
	// back on disk and forfeit the sealing). The consequence is stated rather
	// than hidden: sealed memories are not findable by title or body.
	if output.Snapshot.Sealed != nil {
		output.NormalizedSearchText = strings.ToLower(output.Snapshot.Key)
	} else {
		output.NormalizedSearchText = strings.ToLower(strings.Join([]string{output.Snapshot.Key, output.Snapshot.Title, output.Snapshot.Body, strings.Join(output.Snapshot.Tags, " ")}, " "))
	}
	revisionJSON, err := json.Marshal(struct {
		Key                   MemoryKey    `json:"key"`
		SnapshotDigest        string       `json:"snapshot_digest"`
		ReplayBasisDigest     string       `json:"replay_basis_digest"`
		FrontierDigest        string       `json:"frontier_digest"`
		PendingDigest         string       `json:"pending_digest"`
		Completeness          Completeness `json:"completeness"`
		MissingSeedProvenance bool         `json:"missing_seed_provenance"`
	}{output.Key, output.SnapshotDigest, output.ReplayBasisDigest, output.FrontierDigest, output.PendingDigest, output.Completeness, output.MissingSeedProvenance})
	if err != nil {
		return MemoryRecord{}, err
	}
	output.ProjectionDigest = DigestBytes(revisionJSON)
	return output, nil
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
