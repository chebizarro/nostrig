package indexstore

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type FormulaKey struct {
	Repository string `json:"repository"`
	FormulaID  string `json:"formula_id"`
}

type FormulaRecord struct {
	Key                             FormulaKey         `json:"key"`
	ProjectionGeneration            string             `json:"projection_generation"`
	Formula                         protocol.FormulaV1 `json:"formula"`
	FormulaJSON                     json.RawMessage    `json:"formula_json"`
	EventID                         string             `json:"event_id"`
	Author                          string             `json:"author"`
	CreatedAt                       int64              `json:"created_at"`
	CanonicalDataDigest             string             `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string             `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness       `json:"completeness"`
	ProjectionDigest                string             `json:"projection_digest"`
	RowRevision                     uint64             `json:"row_revision"`
}

type FormulaQuery struct {
	Repository string                   `json:"repository"`
	FormulaID  string                   `json:"formula_id,omitempty"`
	Category   protocol.FormulaCategory `json:"category,omitempty"`
}

type FormulaPage struct {
	Formulas []FormulaRecord `json:"formulas"`
}

func CanonicalFormulaRecord(input FormulaRecord) (FormulaRecord, error) {
	out := input
	canonical, err := protocol.CanonicalFormulaV1(input.Formula, input.Key.Repository)
	if err != nil {
		return FormulaRecord{}, err
	}
	if canonical.FormulaID != input.Key.FormulaID {
		return FormulaRecord{}, fmt.Errorf("formula identity does not match projection key")
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return FormulaRecord{}, err
	}
	out.FormulaJSON, err = CanonicalJSON(raw)
	if err != nil {
		return FormulaRecord{}, err
	}
	if len(input.FormulaJSON) != 0 {
		provided, e := CanonicalJSON(input.FormulaJSON)
		if e != nil || !bytes.Equal(provided, out.FormulaJSON) {
			return FormulaRecord{}, fmt.Errorf("formula JSON disagrees with typed formula")
		}
	}
	out.Formula = canonical
	out.CanonicalDataDigest = DigestBytes(out.FormulaJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	body, _ := json.Marshal(struct {
		Key                                   FormulaKey `json:"key"`
		EventID, Author, DataDigest, Evidence string
		CreatedAt                             int64
		Completeness                          Completeness
	}{out.Key, out.EventID, out.Author, out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.CreatedAt, out.Completeness})
	out.ProjectionDigest = DigestBytes(body)
	return out, nil
}
