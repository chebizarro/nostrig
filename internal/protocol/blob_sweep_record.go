package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
)

const (
	SchemaBlobSweepRecordV1 = "manifest.blob-sweep-record.v1"

	MaxSweptBlobs            = 512
	MinBlobSweepGraceSeconds = 24 * 60 * 60
)

type SweptBlobV1 struct {
	Digest    string `json:"digest"`
	Signal    string `json:"signal"`
	RetiredAt int64  `json:"retired_at"`
}

type BlobSweepRecordV1 struct {
	Schema                     string        `json:"schema"`
	Repository                 string        `json:"repository"`
	RetentionPolicyEventID     string        `json:"retention_policy_event_id"`
	UnreferencedAsOfGeneration string        `json:"unreferenced_as_of_generation"`
	CorpusInputSetDigest       string        `json:"corpus_input_set_digest"`
	SweptBlobs                 []SweptBlobV1 `json:"swept_blobs"`
	GraceSeconds               int64         `json:"grace_seconds"`
	SweptAt                    int64         `json:"swept_at"`
}

func CanonicalBlobSweepRecordV1(input BlobSweepRecordV1) (BlobSweepRecordV1, error) {
	out := input
	if out.Schema != SchemaBlobSweepRecordV1 {
		return BlobSweepRecordV1{}, fmt.Errorf("blob sweep record schema must be %s", SchemaBlobSweepRecordV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return BlobSweepRecordV1{}, fmt.Errorf("repository: %w", err)
	}
	if !lowerHexID(out.RetentionPolicyEventID) {
		return BlobSweepRecordV1{}, fmt.Errorf("retention_policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(out.UnreferencedAsOfGeneration) {
		return BlobSweepRecordV1{}, fmt.Errorf("unreferenced_as_of_generation must be a lowercase hex generation ID")
	}
	if !lowerHexID(out.CorpusInputSetDigest) {
		return BlobSweepRecordV1{}, fmt.Errorf("corpus_input_set_digest must be a lowercase sha-256 digest")
	}
	if out.SweptAt <= 0 {
		return BlobSweepRecordV1{}, fmt.Errorf("swept_at must be positive")
	}
	if out.GraceSeconds < MinBlobSweepGraceSeconds {
		return BlobSweepRecordV1{}, fmt.Errorf("grace_seconds must be at least %d", MinBlobSweepGraceSeconds)
	}
	if len(out.SweptBlobs) == 0 {
		return BlobSweepRecordV1{}, fmt.Errorf("blob sweep record must name at least one swept blob")
	}
	if len(out.SweptBlobs) > MaxSweptBlobs {
		return BlobSweepRecordV1{}, fmt.Errorf("blob sweep record must name at most %d swept blobs", MaxSweptBlobs)
	}
	// Require sorted-unique digests on the wire, not sorted here, so two
	// encodings of the same record produce the same bytes.
	for i := range out.SweptBlobs {
		if !lowerHexID(out.SweptBlobs[i].Digest) {
			return BlobSweepRecordV1{}, fmt.Errorf("swept_blobs[%d].digest must be a lowercase SHA-256 hex digest", i)
		}
		if out.SweptBlobs[i].Signal != "orphaned" && out.SweptBlobs[i].Signal != "expired" && out.SweptBlobs[i].Signal != "purged" {
			return BlobSweepRecordV1{}, fmt.Errorf("swept_blobs[%d].signal must be orphaned, expired, or purged", i)
		}
		if out.SweptBlobs[i].RetiredAt <= 0 {
			return BlobSweepRecordV1{}, fmt.Errorf("swept_blobs[%d].retired_at must be positive", i)
		}
	}
	digests := make([]string, len(out.SweptBlobs))
	for i, s := range out.SweptBlobs {
		digests[i] = s.Digest
	}
	if !sortedUniqueHexIDs(digests) {
		return BlobSweepRecordV1{}, fmt.Errorf("swept_blobs must be sorted unique digest")
	}
	return out, nil
}

func ValidateBlobSweepRecordV1(payload BlobSweepRecordV1) error {
	canonical, err := CanonicalBlobSweepRecordV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("blob sweep record is not in canonical form")
	}
	return nil
}

func CanonicalBlobSweepRecordPayload(operation *Operation) (BlobSweepRecordV1, json.RawMessage, error) {
	if operation == nil {
		return BlobSweepRecordV1{}, nil, fmt.Errorf("operation is required")
	}
	if operation.Domain != DomainRetention {
		return BlobSweepRecordV1{}, nil, fmt.Errorf("operation domain %q is not %q", operation.Domain, DomainRetention)
	}
	if operation.Op != OpRetentionBlobSweep {
		return BlobSweepRecordV1{}, nil, fmt.Errorf("operation %q is not %q", operation.Op, OpRetentionBlobSweep)
	}
	if operation.TaskID != "" {
		return BlobSweepRecordV1{}, nil, fmt.Errorf("retention/blob-sweep must not name a task")
	}
	var payload BlobSweepRecordV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return BlobSweepRecordV1{}, nil, fmt.Errorf("decode blob sweep record: %w", err)
	}
	canonical, err := CanonicalBlobSweepRecordV1(payload)
	if err != nil {
		return BlobSweepRecordV1{}, nil, err
	}
	if canonical.Repository != operation.Repository {
		return BlobSweepRecordV1{}, nil, fmt.Errorf("blob sweep record repository does not match its operation")
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return BlobSweepRecordV1{}, nil, err
	}
	return canonical, encoded, nil
}

func DecodeBlobSweepRecord(operation Operation) (BlobSweepRecordV1, error) {
	payload, _, err := CanonicalBlobSweepRecordPayload(&operation)
	return payload, err
}

func BuildBlobSweepRecordOperation(record BlobSweepRecordV1, policy, policyEventID string) (Operation, error) {
	canonical, err := CanonicalBlobSweepRecordV1(record)
	if err != nil {
		return Operation{}, err
	}
	value, err := json.Marshal(canonical)
	if err != nil {
		return Operation{}, err
	}
	return Operation{
		Schema:        SchemaOperationV1,
		Domain:        DomainRetention,
		Op:            OpRetentionBlobSweep,
		Repository:    canonical.Repository,
		Policy:        policy,
		PolicyEventID: policyEventID,
		Value:         value,
	}, nil
}

func BlobSweepRecordDigest(payload BlobSweepRecordV1) (string, error) {
	canonical, err := CanonicalBlobSweepRecordV1(payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}
