package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// AbuseBudgetRecord is one retained abuse-budget revision or the current
// projection. Like every projection it is disposable: the retained signed
// events remain authoritative and a rebuild recreates these rows.
type AbuseBudgetRecord struct {
	Repository                      string                 `json:"repository"`
	ProjectionGeneration            string                 `json:"projection_generation"`
	AbuseBudget                     protocol.AbuseBudgetV1 `json:"abuse_budget"`
	AbuseBudgetJSON                 json.RawMessage        `json:"abuse_budget_json"`
	EventID                         string                 `json:"event_id"`
	Author                          string                 `json:"author"`
	CreatedAt                       int64                  `json:"created_at"`
	CanonicalDataDigest             string                 `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                 `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness           `json:"completeness"`
	Reason                          ReasonCode             `json:"reason,omitempty"`
	ProjectionDigest                string                 `json:"projection_digest"`
	RowRevision                     uint64                 `json:"row_revision"`
}

type AbuseBudgetQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
}

func CanonicalAbuseBudgetRecord(input AbuseBudgetRecord) (AbuseBudgetRecord, error) {
	out := input
	canonical, err := protocol.CanonicalAbuseBudgetV1(input.AbuseBudget)
	if err != nil {
		return AbuseBudgetRecord{}, err
	}
	if input.Repository != "" && input.Repository != canonical.Repository {
		return AbuseBudgetRecord{}, fmt.Errorf("abuse budget repository mismatch")
	}
	if !lowerHexEventID(input.EventID) {
		return AbuseBudgetRecord{}, fmt.Errorf("abuse budget event id must be lowercase hex")
	}
	out.Repository, out.AbuseBudget = canonical.Repository, canonical
	if out.AbuseBudgetJSON, err = canonicalPayloadJSON(canonical, input.AbuseBudgetJSON, "abuse budget"); err != nil {
		return AbuseBudgetRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.AbuseBudgetJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("abuse-budget", out.Repository, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}

func (r AbuseBudgetRecord) Clone() AbuseBudgetRecord {
	out := r
	out.AbuseBudgetJSON = append(json.RawMessage(nil), r.AbuseBudgetJSON...)
	out.AbuseBudget.Limits = append([]protocol.AbuseBudgetLimitV1(nil), r.AbuseBudget.Limits...)
	return out
}
