package indexstore

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type ConversationOriginsRecord struct {
	Repository                      string                         `json:"repository"`
	ProjectionGeneration            string                         `json:"projection_generation"`
	Origins                         protocol.ConversationOriginsV1 `json:"origins"`
	OriginsJSON                     json.RawMessage                `json:"origins_json"`
	EventID                         string                         `json:"event_id"`
	Author                          string                         `json:"author"`
	CreatedAt                       int64                          `json:"created_at"`
	CanonicalDataDigest             string                         `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                         `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness                   `json:"completeness"`
	Reason                          ReasonCode                     `json:"reason,omitempty"`
	ProjectionDigest                string                         `json:"projection_digest"`
	RowRevision                     uint64                         `json:"row_revision"`
}

type ConversationOriginsQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
}

func CanonicalConversationOriginsRecord(input ConversationOriginsRecord) (ConversationOriginsRecord, error) {
	out := input
	canonical, err := protocol.CanonicalConversationOriginsV1(input.Origins)
	if err != nil {
		return ConversationOriginsRecord{}, err
	}
	if input.Repository != "" && input.Repository != canonical.Repository {
		return ConversationOriginsRecord{}, fmt.Errorf("conversation origins repository mismatch")
	}
	if !lowerHexEventID(input.EventID) {
		return ConversationOriginsRecord{}, fmt.Errorf("conversation origins event id must be lowercase hex")
	}
	out.Repository, out.Origins = canonical.Repository, canonical
	if out.OriginsJSON, err = canonicalPayloadJSON(canonical, input.OriginsJSON, "conversation origins"); err != nil {
		return ConversationOriginsRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.OriginsJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("conversation-origins", out.Repository, out.EventID, out.Author, out.CreatedAt, out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, nil)
	return out, nil
}

func (r ConversationOriginsRecord) Clone() ConversationOriginsRecord {
	out := r
	out.OriginsJSON = append(json.RawMessage(nil), r.OriginsJSON...)
	out.Origins.Origins = append([]string(nil), r.Origins.Origins...)
	return out
}

type ConversationTargetKey struct {
	Repository string                          `json:"repository"`
	Kind       protocol.ConversationTargetKind `json:"kind"`
	Target     string                          `json:"target"`
}

type ConversationReferenceState struct {
	ReferenceID string                           `json:"reference_id"`
	Reference   protocol.ConversationReferenceV1 `json:"reference"`
}

type ConversationProjectionRecord struct {
	Key                  ConversationTargetKey        `json:"key"`
	ProjectionGeneration string                       `json:"projection_generation"`
	References           []ConversationReferenceState `json:"references,omitempty"`
	AppliedEventIDs      []string                     `json:"applied_event_ids,omitempty"`
	PendingEventIDs      []string                     `json:"pending_event_ids,omitempty"`
	RejectedEventIDs     []string                     `json:"rejected_event_ids,omitempty"`
	Frontier             []string                     `json:"frontier,omitempty"`
	FrontierDigest       string                       `json:"frontier_digest"`
	Completeness         Completeness                 `json:"completeness"`
	Reason               ReasonCode                   `json:"reason,omitempty"`
	ProjectionDigest     string                       `json:"projection_digest"`
	RowRevision          uint64                       `json:"row_revision"`
}

type ConversationProjectionQuery struct {
	Repository string                          `json:"repository"`
	Kind       protocol.ConversationTargetKind `json:"kind,omitempty"`
	Target     string                          `json:"target,omitempty"`
}

func CanonicalConversationProjectionRecord(input ConversationProjectionRecord) (ConversationProjectionRecord, error) {
	out := input
	if out.Key.Repository == "" || !out.Key.Kind.Valid() || out.Key.Target == "" || out.ProjectionGeneration == "" {
		return ConversationProjectionRecord{}, fmt.Errorf("conversation projection identity is incomplete")
	}
	out.References = append([]ConversationReferenceState(nil), input.References...)
	for index := range out.References {
		canonical, err := protocol.CanonicalConversationReferenceV1(out.References[index].Reference)
		if err != nil {
			return ConversationProjectionRecord{}, err
		}
		id, _ := protocol.ConversationReferenceID(canonical)
		if out.References[index].ReferenceID != id {
			return ConversationProjectionRecord{}, fmt.Errorf("conversation projection reference id mismatch")
		}
		out.References[index].Reference = canonical
	}
	sort.Slice(out.References, func(i, j int) bool { return out.References[i].ReferenceID < out.References[j].ReferenceID })
	for index := 1; index < len(out.References); index++ {
		if out.References[index].ReferenceID == out.References[index-1].ReferenceID {
			return ConversationProjectionRecord{}, fmt.Errorf("conversation projection contains a duplicate reference")
		}
	}
	for _, values := range [][]string{out.AppliedEventIDs, out.PendingEventIDs, out.RejectedEventIDs, out.Frontier} {
		if !sort.StringsAreSorted(values) {
			return ConversationProjectionRecord{}, fmt.Errorf("conversation projection evidence is not sorted")
		}
	}
	if out.FrontierDigest != protocol.FrontierDigest(out.Frontier) {
		return ConversationProjectionRecord{}, fmt.Errorf("conversation projection frontier digest mismatch")
	}
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	body, err := json.Marshal(struct {
		Key        ConversationTargetKey        `json:"key"`
		References []ConversationReferenceState `json:"references,omitempty"`
		Applied    []string                     `json:"applied,omitempty"`
		Pending    []string                     `json:"pending,omitempty"`
		Rejected   []string                     `json:"rejected,omitempty"`
		Frontier   []string                     `json:"frontier,omitempty"`
		Complete   Completeness                 `json:"completeness"`
		Reason     ReasonCode                   `json:"reason,omitempty"`
	}{out.Key, out.References, out.AppliedEventIDs, out.PendingEventIDs, out.RejectedEventIDs, out.Frontier, out.Completeness, out.Reason})
	if err != nil {
		return ConversationProjectionRecord{}, err
	}
	out.ProjectionDigest = DigestBytes(body)
	return out, nil
}

func (r ConversationProjectionRecord) Clone() ConversationProjectionRecord {
	out := r
	out.References = append([]ConversationReferenceState(nil), r.References...)
	out.AppliedEventIDs = append([]string(nil), r.AppliedEventIDs...)
	out.PendingEventIDs = append([]string(nil), r.PendingEventIDs...)
	out.RejectedEventIDs = append([]string(nil), r.RejectedEventIDs...)
	out.Frontier = append([]string(nil), r.Frontier...)
	return out
}
