package formula

import (
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	MaxInstanceKeyBytes = 128
	MinWispTTLSeconds   = int64(60)
	MaxWispTTLSeconds   = int64(30 * 24 * 60 * 60)
)

// PourRequest is the complete deterministic input to molecule instantiation.
type PourRequest struct {
	Repository  string
	Proto       ProtoV1
	Bindings    map[string]json.RawMessage
	InstanceKey string
	Mode        protocol.MoleculeMode
	TTLSeconds  int64
	AtUnix      int64
}

// MoleculeTaskSpec is protocol-native task creation input. Taskfabric turns it
// into the normal signed operation/checkpoint/compatibility pipeline.
type MoleculeTaskSpec struct {
	StepKey            string
	TaskID             string
	ParentID           string
	Title              string
	Description        string
	AcceptanceCriteria string
	Design             string
	IssueType          string
	Queue              string
	TemplateID         string
	Labels             []string
	Skills             []string
	SpecIDs            []string
	ExpiresAt          *int64
	Dependencies       []protocol.DependencyEdge
}

type MoleculeGatePlan struct {
	GateID       string                   `json:"gate_id"`
	SourceTaskID string                   `json:"source_task_id"`
	Mode         protocol.FormulaGateMode `json:"mode"`
	Metadata     json.RawMessage          `json:"metadata"`
}

// MoleculePlan is fully deterministic and contains no signed events.
type MoleculePlan struct {
	Repository    string                           `json:"repository"`
	InstanceKey   string                           `json:"instance_key"`
	RunID         string                           `json:"run_id"`
	PlanDigest    string                           `json:"plan_digest"`
	RenderedProto ProtoV1                          `json:"rendered_proto"`
	Root          MoleculeTaskSpec                 `json:"root"`
	Children      []MoleculeTaskSpec               `json:"children"`
	Edges         []protocol.MoleculeEdgeBindingV1 `json:"edges"`
	Gates         []MoleculeGatePlan               `json:"gates"`
	PreparingRun  protocol.MoleculeRunV1           `json:"preparing_run"`
	ActiveRun     protocol.MoleculeRunV1           `json:"active_run"`
}
