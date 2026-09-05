package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// SLAPolicyRecord is one retained sla-policy revision or the current
// projection. Like every projection it is disposable: retained signed events
// remain authoritative and rebuild recreates these rows.
type SLAPolicyRecord struct {
	Repository                      string               `json:"repository"`
	ProjectionGeneration            string               `json:"projection_generation"`
	SLAPolicy                       protocol.SLAPolicyV1 `json:"sla_policy"`
	SLAPolicyJSON                   json.RawMessage      `json:"sla_policy_json"`
	EventID                         string               `json:"event_id"`
	Author                          string               `json:"author"`
	CreatedAt                       int64                `json:"created_at"`
	CanonicalDataDigest             string               `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string               `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness         `json:"completeness"`
	Reason                          ReasonCode           `json:"reason,omitempty"`
	ProjectionDigest                string               `json:"projection_digest"`
	RowRevision                     uint64               `json:"row_revision"`
}

type SLAPolicyQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
}

func CanonicalSLAPolicyRecord(input SLAPolicyRecord) (SLAPolicyRecord, error) {
	out := input
	canonical, err := protocol.CanonicalSLAPolicyV1(input.SLAPolicy)
	if err != nil {
		return SLAPolicyRecord{}, err
	}
	if input.Repository != "" && input.Repository != canonical.Repository {
		return SLAPolicyRecord{}, fmt.Errorf("sla policy repository mismatch")
	}
	if !lowerHexEventID(input.EventID) {
		return SLAPolicyRecord{}, fmt.Errorf("sla policy event id must be lowercase hex")
	}
	out.Repository, out.SLAPolicy = canonical.Repository, canonical
	if out.SLAPolicyJSON, err = canonicalPayloadJSON(canonical, input.SLAPolicyJSON, "sla policy"); err != nil {
		return SLAPolicyRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.SLAPolicyJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("sla-policy", out.Repository, out.EventID, out.Author, out.CreatedAt, out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}

func (r SLAPolicyRecord) Clone() SLAPolicyRecord {
	out := r
	out.SLAPolicyJSON = append(json.RawMessage(nil), r.SLAPolicyJSON...)
	out.SLAPolicy.Tiers = append([]protocol.SLATierTargetV1(nil), r.SLAPolicy.Tiers...)
	return out
}
