package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type CustomerKey struct {
	Repository string `json:"repository"`
	ID         string `json:"id"`
}

func CustomerKeyForCoordinate(coordinate string) (CustomerKey, error) {
	_, repository, id, err := protocol.ParseCustomerCoordinate(coordinate)
	if err != nil {
		return CustomerKey{}, err
	}
	return CustomerKey{Repository: repository, ID: id}, nil
}

type CustomerRecord struct {
	Key                             CustomerKey         `json:"key"`
	Coordinate                      string              `json:"coordinate"`
	ProjectionGeneration            string              `json:"projection_generation"`
	Customer                        protocol.CustomerV1 `json:"customer"`
	CustomerJSON                    json.RawMessage     `json:"customer_json"`
	EventID                         string              `json:"event_id"`
	PreviousEventID                 string              `json:"previous_event_id,omitempty"`
	Author                          string              `json:"author"`
	CreatedAt                       int64               `json:"created_at"`
	Policy                          string              `json:"policy"`
	PolicyEventID                   string              `json:"policy_event_id"`
	CanonicalDataDigest             string              `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string              `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness        `json:"completeness"`
	Reason                          ReasonCode          `json:"reason,omitempty"`
	ProjectionDigest                string              `json:"projection_digest"`
	RowRevision                     uint64              `json:"row_revision"`
}

type CustomerQuery struct {
	Repository      string                       `json:"repository"`
	Coordinate      string                       `json:"coordinate,omitempty"`
	Tier            string                       `json:"tier,omitempty"`
	RequestKind     protocol.CustomerRequestKind `json:"request_kind,omitempty"`
	RequestRef      string                       `json:"request_ref,omitempty"`
	EventID         string                       `json:"event_id,omitempty"`
	IncludeArchived bool                         `json:"include_archived,omitempty"`
	Limit           int                          `json:"limit,omitempty"`
}

func CanonicalCustomerRecord(input CustomerRecord) (CustomerRecord, error) {
	out := input
	canonical, err := protocol.CanonicalCustomerV1(input.Customer)
	if err != nil {
		return CustomerRecord{}, err
	}
	key, err := CustomerKeyForCoordinate(canonical.CustomerCoordinate)
	if err != nil {
		return CustomerRecord{}, err
	}
	if key != input.Key {
		return CustomerRecord{}, fmt.Errorf("customer identity does not match projection key")
	}
	if input.Coordinate != "" && input.Coordinate != canonical.CustomerCoordinate {
		return CustomerRecord{}, fmt.Errorf("customer coordinate disagrees with its payload")
	}
	out.Coordinate = canonical.CustomerCoordinate
	if !lowerHexEventID(input.EventID) {
		return CustomerRecord{}, fmt.Errorf("customer event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return CustomerRecord{}, fmt.Errorf("customer previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return CustomerRecord{}, fmt.Errorf("customer policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return CustomerRecord{}, fmt.Errorf("customer policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID, out.Customer = canonical.Policy, canonical.PolicyEventID, canonical
	if out.CustomerJSON, err = canonicalPayloadJSON(canonical, input.CustomerJSON, "customer"); err != nil {
		return CustomerRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.CustomerJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("customer", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

func (r CustomerRecord) Clone() CustomerRecord {
	out := r
	out.CustomerJSON = append(json.RawMessage(nil), r.CustomerJSON...)
	out.Customer.ExternalRefs = append([]protocol.CustomerExternalReferenceV1(nil), r.Customer.ExternalRefs...)
	out.Customer.Contacts = append([]protocol.CustomerContactV1(nil), r.Customer.Contacts...)
	out.Customer.RequestLinks = append([]protocol.CustomerRequestLinkV1(nil), r.Customer.RequestLinks...)
	return out
}
