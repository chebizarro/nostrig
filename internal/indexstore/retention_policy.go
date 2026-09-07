package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// RetentionPolicyRecord is one retained retention-policy revision or the current
// projection. Like every projection it is disposable: the retained signed
// events remain authoritative and a rebuild recreates these rows.
type RetentionPolicyRecord struct {
	Repository                      string                     `json:"repository"`
	ProjectionGeneration            string                     `json:"projection_generation"`
	RetentionPolicy                 protocol.RetentionPolicyV1 `json:"retention_policy"`
	RetentionPolicyJSON             json.RawMessage            `json:"retention_policy_json"`
	EventID                         string                     `json:"event_id"`
	Author                          string                     `json:"author"`
	CreatedAt                       int64                      `json:"created_at"`
	CanonicalDataDigest             string                     `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                     `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness               `json:"completeness"`
	Reason                          ReasonCode                 `json:"reason,omitempty"`
	ProjectionDigest                string                     `json:"projection_digest"`
	RowRevision                     uint64                     `json:"row_revision"`
}

type RetentionPolicyQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
}

func CanonicalRetentionPolicyRecord(input RetentionPolicyRecord) (RetentionPolicyRecord, error) {
	out := input
	canonical, err := protocol.CanonicalRetentionPolicyV1(input.RetentionPolicy)
	if err != nil {
		return RetentionPolicyRecord{}, err
	}
	if input.Repository != "" && input.Repository != canonical.Repository {
		return RetentionPolicyRecord{}, fmt.Errorf("retention policy repository mismatch")
	}
	if !lowerHexEventID(input.EventID) {
		return RetentionPolicyRecord{}, fmt.Errorf("retention policy event id must be lowercase hex")
	}
	out.Repository, out.RetentionPolicy = canonical.Repository, canonical
	if out.RetentionPolicyJSON, err = canonicalPayloadJSON(canonical, input.RetentionPolicyJSON, "retention policy"); err != nil {
		return RetentionPolicyRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.RetentionPolicyJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("retention-policy", out.Repository, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}

func (r RetentionPolicyRecord) Clone() RetentionPolicyRecord {
	out := r
	out.RetentionPolicyJSON = append(json.RawMessage(nil), r.RetentionPolicyJSON...)
	out.RetentionPolicy.Windows = append([]protocol.RetentionWindowV1(nil), r.RetentionPolicy.Windows...)
	return out
}
