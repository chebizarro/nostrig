package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// PolicyRecord is one retained repository-policy revision or the current
// projection. Like every projection it is disposable: the retained signed
// events remain authoritative and a rebuild recreates these rows.
type PolicyRecord struct {
	Repository                      string                    `json:"repository"`
	ProjectionGeneration            string                    `json:"projection_generation"`
	Policy                          protocol.RepositoryPolicy `json:"policy"`
	PolicyJSON                      json.RawMessage           `json:"policy_json"`
	EventID                         string                    `json:"event_id"`
	Author                          string                    `json:"author"`
	CreatedAt                       int64                     `json:"created_at"`
	CanonicalDataDigest             string                    `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                    `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness              `json:"completeness"`
	Reason                          ReasonCode                `json:"reason,omitempty"`
	ProjectionDigest                string                    `json:"projection_digest"`
	RowRevision                     uint64                    `json:"row_revision"`
}

type PolicyQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
}

func CanonicalPolicyRecord(input PolicyRecord) (PolicyRecord, error) {
	out := input
	if err := protocol.ValidateRepositoryPolicy(input.Policy); err != nil {
		return PolicyRecord{}, err
	}
	if !lowerHexEventID(input.EventID) {
		return PolicyRecord{}, fmt.Errorf("repository policy event id must be lowercase hex")
	}
	var err error
	if out.PolicyJSON, err = canonicalPayloadJSON(input.Policy, input.PolicyJSON, "repository policy"); err != nil {
		return PolicyRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.PolicyJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("repository-policy", out.Repository, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}

func (r PolicyRecord) Clone() PolicyRecord {
	out := r
	out.PolicyJSON = append(json.RawMessage(nil), r.PolicyJSON...)
	out.Policy.Writers = append([]string(nil), r.Policy.Writers...)
	out.Policy.CheckpointPublishers = append([]string(nil), r.Policy.CheckpointPublishers...)
	out.Policy.Coordination.Authorities = append([]string(nil), r.Policy.Coordination.Authorities...)
	if r.Policy.Intake != nil {
		intake := *r.Policy.Intake
		intake.Allowlist = append([]string(nil), r.Policy.Intake.Allowlist...)
		out.Policy.Intake = &intake
	}
	return out
}

// PolicyRevisionFloorRecord is the durable monotonic watermark for one
// repository's repository-policy revisions. It lives outside the generation
// tables so rebuild and generation swap cannot lower it: a projection can be
// rebuilt from retained history, but if the newest accepted revision has been
// compacted away the rebuilt winner would be older and "current policy" would
// move backwards. Keeping the floor means a stale winner is refused instead.
type PolicyRevisionFloorRecord struct {
	Repository string `json:"repository"`
	CreatedAt  int64  `json:"created_at"`
	EventID    string `json:"event_id"`
}

func (f PolicyRevisionFloorRecord) Clone() PolicyRevisionFloorRecord { return f }
