package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	SchemaGateResponseV1 = "manifest.gate-response.v1"
	MaxGateDetailBytes   = 16 << 10
)

type GateDecision string

const (
	GateDecisionApproved GateDecision = "approved"
	GateDecisionRejected GateDecision = "rejected"
)

func (d GateDecision) Valid() bool { return d == GateDecisionApproved || d == GateDecisionRejected }

type GateResponseV1 struct {
	Schema                string       `json:"schema"`
	RunID                 string       `json:"run_id"`
	GateID                string       `json:"gate_id"`
	Decision              GateDecision `json:"decision"`
	Detail                string       `json:"detail,omitempty"`
	ExpectedProofRevision string       `json:"expected_proof_revision"`
}

func CanonicalGateResponseV1(raw json.RawMessage) (GateResponseV1, json.RawMessage, error) {
	var response GateResponseV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil {
		return GateResponseV1{}, nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return GateResponseV1{}, nil, fmt.Errorf("gate response must contain exactly one JSON value")
	}
	if response.Schema != SchemaGateResponseV1 {
		return GateResponseV1{}, nil, fmt.Errorf("gate response schema must be %s", SchemaGateResponseV1)
	}
	if !validIdentifier(response.RunID) || !validIdentifier(response.GateID) || !response.Decision.Valid() {
		return GateResponseV1{}, nil, fmt.Errorf("gate response run_id, gate_id, or decision is invalid")
	}
	if len(response.Detail) > MaxGateDetailBytes || !utf8.ValidString(response.Detail) || response.Detail != strings.TrimSpace(response.Detail) {
		return GateResponseV1{}, nil, fmt.Errorf("gate response detail is invalid")
	}
	if response.ExpectedProofRevision != "" && !lowerHexDigest(response.ExpectedProofRevision) {
		return GateResponseV1{}, nil, fmt.Errorf("expected_proof_revision must be empty or a lowercase SHA-256 digest")
	}
	canonical, err := json.Marshal(response)
	return response, canonical, err
}
