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
	o.Authority = cloneIdentityAuthority(r.Authority)
	return o
}

// cloneIdentityAuthority deep-copies every reference an authority holds, so a
// reader cannot edit signed allowlist state in place through a clone.
//
// The three reference-bearing fields are not equally forgiving, which is why
// this is a helper rather than one more line in Clone. OIDCIssuers is a flat
// string list. SAMLIssuers is a slice whose elements each carry their own
// TrustAnchors list, so copying only the outer slice would leave every clone's
// trust anchors pointing at the source's array. SCIM is a pointer: without an
// explicit copy a clone does not merely alias the group mappings, it shares
// the whole provisioning struct, and assigning to clone.SCIM.Issuer writes
// straight through to the record it was cloned from.
//
// What these fields hold is why in-place editing has to be impossible rather
// than merely discouraged: a SAML trust anchor is the one thing standing
// between an attacker-supplied certificate and a trusted assertion, and a SCIM
// group mapping decides which team's roles an enterprise group is granted.
func cloneIdentityAuthority(in protocol.IdentityAuthorityV1) protocol.IdentityAuthorityV1 {
	out := in
	out.OIDCIssuers = cloneIdentityStrings(in.OIDCIssuers)
	if in.SAMLIssuers != nil {
		out.SAMLIssuers = make([]protocol.IdentitySAMLIssuerV1, len(in.SAMLIssuers))
		for index, issuer := range in.SAMLIssuers {
			cloned := issuer
			cloned.TrustAnchors = cloneIdentityStrings(issuer.TrustAnchors)
			out.SAMLIssuers[index] = cloned
		}
	}
	if in.SCIM != nil {
		scim := *in.SCIM
		if in.SCIM.Groups != nil {
			scim.Groups = make([]protocol.IdentitySCIMGroupMappingV1, len(in.SCIM.Groups))
			for index, group := range in.SCIM.Groups {
				cloned := group
				if group.Roles != nil {
					cloned.Roles = make([]protocol.GrantRole, len(group.Roles))
					copy(cloned.Roles, group.Roles)
				}
				cloned.RepositoryScopes = cloneIdentityStrings(group.RepositoryScopes)
				cloned.ProjectScopes = cloneIdentityStrings(group.ProjectScopes)
				cloned.MethodScopes = cloneIdentityStrings(group.MethodScopes)
				scim.Groups[index] = cloned
			}
		}
		out.SCIM = &scim
	}
	return out
}

// cloneIdentityStrings copies a list while preserving the difference between an
// absent list and a present empty one. Several of these fields are serialized
// without omitempty, where nil renders as null and an empty slice renders as
// [], so a clone that collapsed the two would not be equal to its source.
func cloneIdentityStrings(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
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
