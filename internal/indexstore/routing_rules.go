package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// RoutingRulesRecord is one retained routing-rules revision or the current
// projection. Disposable: retained signed events remain authoritative.
type RoutingRulesRecord struct {
	Repository                      string                  `json:"repository"`
	ProjectionGeneration            string                  `json:"projection_generation"`
	RoutingRules                    protocol.RoutingRulesV1 `json:"routing_rules"`
	RoutingRulesJSON                json.RawMessage         `json:"routing_rules_json"`
	EventID                         string                  `json:"event_id"`
	Author                          string                  `json:"author"`
	CreatedAt                       int64                   `json:"created_at"`
	CanonicalDataDigest             string                  `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                  `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness            `json:"completeness"`
	Reason                          ReasonCode              `json:"reason,omitempty"`
	ProjectionDigest                string                  `json:"projection_digest"`
	RowRevision                     uint64                  `json:"row_revision"`
}

type RoutingRulesQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
}

func CanonicalRoutingRulesRecord(input RoutingRulesRecord) (RoutingRulesRecord, error) {
	out := input
	canonical, err := protocol.CanonicalRoutingRulesV1(input.RoutingRules)
	if err != nil {
		return RoutingRulesRecord{}, err
	}
	if input.Repository != "" && input.Repository != canonical.Repository {
		return RoutingRulesRecord{}, fmt.Errorf("routing rules repository mismatch")
	}
	if !lowerHexEventID(input.EventID) {
		return RoutingRulesRecord{}, fmt.Errorf("routing rules event id must be lowercase hex")
	}
	out.Repository, out.RoutingRules = canonical.Repository, canonical
	if out.RoutingRulesJSON, err = canonicalPayloadJSON(canonical, input.RoutingRulesJSON, "routing rules"); err != nil {
		return RoutingRulesRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.RoutingRulesJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("routing-rules", out.Repository, out.EventID, out.Author, out.CreatedAt, out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}

func (r RoutingRulesRecord) Clone() RoutingRulesRecord {
	out := r
	out.RoutingRulesJSON = append(json.RawMessage(nil), r.RoutingRulesJSON...)
	out.RoutingRules.Rules = append([]protocol.RoutingRuleV1(nil), r.RoutingRules.Rules...)
	return out
}
