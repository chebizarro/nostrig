package indexstore

import (
	"encoding/json"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type GateKey struct {
	Repository   string `json:"repository"`
	SourceTaskID string `json:"source_task_id"`
	GateID       string `json:"gate_id"`
}

type GateResponseEvent struct {
	EventID                         string                  `json:"event_id"`
	PubKey                          string                  `json:"pubkey"`
	CreatedAt                       int64                   `json:"created_at"`
	Parents                         []string                `json:"parents"`
	Response                        protocol.GateResponseV1 `json:"response"`
	AuthorizationEvidenceCoordinate string                  `json:"authorization_evidence_coordinate,omitempty"`
}

type GateStateRecord struct {
	Key                             GateKey               `json:"key"`
	ProjectionGeneration            string                `json:"projection_generation"`
	RunID                           string                `json:"run_id"`
	Decision                        protocol.GateDecision `json:"decision,omitempty"`
	WinnerEventID                   string                `json:"winner_event_id,omitempty"`
	Frontier                        []string              `json:"frontier"`
	ProofRevision                   string                `json:"proof_revision"`
	AuthorizationEvidenceCoordinate string                `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness          `json:"completeness"`
	Responses                       []GateResponseEvent   `json:"responses"`
	ProjectionDigest                string                `json:"projection_digest"`
	RowRevision                     uint64                `json:"row_revision"`
}

func CanonicalGateStateRecord(input GateStateRecord) GateStateRecord {
	out := input
	out.Frontier = SortedUniqueStrings(input.Frontier)
	out.Responses = append([]GateResponseEvent(nil), input.Responses...)
	for i := range out.Responses {
		out.Responses[i].Parents = SortedUniqueStrings(out.Responses[i].Parents)
	}
	sort.Slice(out.Responses, func(i, j int) bool { return out.Responses[i].EventID < out.Responses[j].EventID })
	if out.Frontier == nil {
		out.Frontier = []string{}
	}
	if out.Responses == nil {
		out.Responses = []GateResponseEvent{}
	}
	body, _ := json.Marshal(struct {
		Key           GateKey
		RunID         string
		Decision      protocol.GateDecision
		WinnerEventID string
		Frontier      []string
		ProofRevision string
		Completeness  Completeness
		Responses     []GateResponseEvent
	}{out.Key, out.RunID, out.Decision, out.WinnerEventID, out.Frontier, out.ProofRevision, out.Completeness, out.Responses})
	out.ProjectionDigest = DigestBytes(body)
	return out
}
