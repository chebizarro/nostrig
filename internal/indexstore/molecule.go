package indexstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type MoleculeRunKey struct {
	Repository string `json:"repository"`
	RunID      string `json:"run_id"`
}

type MoleculeRunRecord struct {
	Key                             MoleculeRunKey         `json:"key"`
	ProjectionGeneration            string                 `json:"projection_generation"`
	Run                             protocol.MoleculeRunV1 `json:"run"`
	RunJSON                         json.RawMessage        `json:"run_json"`
	EventID                         string                 `json:"event_id"`
	Author                          string                 `json:"author"`
	EventCreatedAt                  int64                  `json:"event_created_at"`
	AuthorizationEvidenceCoordinate string                 `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness           `json:"completeness"`
	ProjectionDigest                string                 `json:"projection_digest"`
	RowRevision                     uint64                 `json:"row_revision"`
}

type MoleculeRunQuery struct {
	Repository  string                     `json:"repository"`
	RunID       string                     `json:"run_id,omitempty"`
	InstanceKey string                     `json:"instance_key,omitempty"`
	FormulaID   string                     `json:"formula_id,omitempty"`
	Category    protocol.FormulaCategory   `json:"category,omitempty"`
	Mode        protocol.MoleculeMode      `json:"mode,omitempty"`
	Lifecycle   protocol.MoleculeLifecycle `json:"lifecycle,omitempty"`
}

type MoleculeRunPage struct {
	Runs []MoleculeRunRecord `json:"runs"`
}

func CanonicalMoleculeRunRecord(input MoleculeRunRecord) (MoleculeRunRecord, error) {
	out := input
	canonical, err := protocol.CanonicalMoleculeRunV1(input.Run)
	if err != nil {
		return MoleculeRunRecord{}, err
	}
	if canonical.Repository != input.Key.Repository || canonical.RunID != input.Key.RunID {
		return MoleculeRunRecord{}, fmt.Errorf("molecule identity does not match projection key")
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return MoleculeRunRecord{}, err
	}
	out.RunJSON, err = CanonicalJSON(raw)
	if err != nil {
		return MoleculeRunRecord{}, err
	}
	if len(input.RunJSON) != 0 {
		provided, e := CanonicalJSON(input.RunJSON)
		if e != nil || !bytes.Equal(provided, out.RunJSON) {
			return MoleculeRunRecord{}, fmt.Errorf("molecule JSON disagrees with typed run")
		}
	}
	out.Run = canonical
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	body, _ := json.Marshal(struct {
		Key                                  MoleculeRunKey
		EventID, Author, RunDigest, Evidence string
		EventCreatedAt                       int64
		Completeness                         Completeness
	}{out.Key, out.EventID, out.Author, DigestBytes(out.RunJSON), out.AuthorizationEvidenceCoordinate, out.EventCreatedAt, out.Completeness})
	out.ProjectionDigest = DigestBytes(body)
	return out, nil
}

func SortMoleculeRuns(records []MoleculeRunRecord) {
	sort.Slice(records, func(i, j int) bool {
		if records[i].Key.Repository != records[j].Key.Repository {
			return records[i].Key.Repository < records[j].Key.Repository
		}
		return records[i].Key.RunID < records[j].Key.RunID
	})
}
