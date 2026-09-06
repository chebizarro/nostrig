package indexstore

import (
	"encoding/json"
	"fmt"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type IdentityAuthorityRecord struct {
	Repository                      string                       `json:"repository"`
	ProjectionGeneration            string                       `json:"projection_generation"`
	Authority                       protocol.IdentityAuthorityV1 `json:"authority"`
	AuthorityJSON                   json.RawMessage              `json:"authority_json"`
	EventID                         string                       `json:"event_id"`
	Author                          string                       `json:"author"`
	CreatedAt                       int64                        `json:"created_at"`
	CanonicalDataDigest             string                       `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                       `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness                 `json:"completeness"`
	Reason                          ReasonCode                   `json:"reason,omitempty"`
	ProjectionDigest                string                       `json:"projection_digest"`
	RowRevision                     uint64                       `json:"row_revision"`
}
type IdentityAuthorityQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
}

func CanonicalIdentityAuthorityRecord(in IdentityAuthorityRecord) (IdentityAuthorityRecord, error) {
	out := in
	c, err := protocol.CanonicalIdentityAuthorityV1(in.Authority)
	if err != nil {
		return out, err
	}
	if in.Repository != "" && in.Repository != c.Repository {
		return out, fmt.Errorf("identity authority repository mismatch")
	}
	if !lowerHexEventID(in.EventID) {
		return out, fmt.Errorf("identity authority event id must be lowercase hex")
	}
	out.Repository, out.Authority = c.Repository, c
	if out.AuthorityJSON, err = canonicalPayloadJSON(c, in.AuthorityJSON, "identity authority"); err != nil {
		return out, err
	}
	out.CanonicalDataDigest = DigestBytes(out.AuthorityJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("identity-authority", out.Repository, out.EventID, out.Author, out.CreatedAt, out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}
func (r IdentityAuthorityRecord) Clone() IdentityAuthorityRecord {
	o := r
	o.AuthorityJSON = append(json.RawMessage(nil), r.AuthorityJSON...)
	o.Authority.OIDCIssuers = append([]string(nil), r.Authority.OIDCIssuers...)
	return o
}

type IdentityBindingKey struct {
	Repository  string `json:"repository"`
	SubjectHash string `json:"subject_hash"`
}
type IdentityBindingRecord struct {
	Repository                      string                     `json:"repository"`
	SubjectHash                     string                     `json:"subject_hash"`
	ProjectionGeneration            string                     `json:"projection_generation"`
	Binding                         protocol.IdentityBindingV1 `json:"binding"`
	BindingJSON                     json.RawMessage            `json:"binding_json"`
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
type IdentityBindingQuery struct {
	Repository  string `json:"repository"`
	SubjectHash string `json:"subject_hash,omitempty"`
	EventID     string `json:"event_id,omitempty"`
	PubKey      string `json:"pubkey,omitempty"`
	Issuer      string `json:"issuer,omitempty"`
	ActiveOnly  bool   `json:"active_only,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}

func CanonicalIdentityBindingRecord(in IdentityBindingRecord) (IdentityBindingRecord, error) {
	out := in
	c, err := protocol.CanonicalIdentityBindingV1(in.Binding)
	if err != nil {
		return out, err
	}
	if in.Repository != "" && in.Repository != c.Repository {
		return out, fmt.Errorf("identity binding repository mismatch")
	}
	if in.SubjectHash != "" && in.SubjectHash != c.SubjectHash {
		return out, fmt.Errorf("identity binding subject hash mismatch")
	}
	if !lowerHexEventID(in.EventID) {
		return out, fmt.Errorf("identity binding event id must be lowercase hex")
	}
	out.Repository, out.SubjectHash, out.Binding = c.Repository, c.SubjectHash, c
	if out.BindingJSON, err = canonicalPayloadJSON(c, in.BindingJSON, "identity binding"); err != nil {
		return out, err
	}
	out.CanonicalDataDigest = DigestBytes(out.BindingJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("identity-binding", out.Repository, out.EventID, out.Author, out.CreatedAt, out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}
func (r IdentityBindingRecord) Clone() IdentityBindingRecord {
	o := r
	o.BindingJSON = append(json.RawMessage(nil), r.BindingJSON...)
	return o
}
