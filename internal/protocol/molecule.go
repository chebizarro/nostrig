package protocol

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const SchemaMoleculeRunV1 = "manifest.molecule-run.v1"

type MoleculeMode string

const (
	MoleculeModePersistent MoleculeMode = "persistent"
	MoleculeModeWisp       MoleculeMode = "wisp"
)

func (m MoleculeMode) Valid() bool { return m == MoleculeModePersistent || m == MoleculeModeWisp }

type MoleculeLifecycle string

const (
	MoleculeLifecyclePreparing MoleculeLifecycle = "preparing"
	MoleculeLifecycleActive    MoleculeLifecycle = "active"
	MoleculeLifecyclePromoted  MoleculeLifecycle = "promoted"
	MoleculeLifecycleBurning   MoleculeLifecycle = "burning"
	MoleculeLifecycleBurned    MoleculeLifecycle = "burned"
)

func (l MoleculeLifecycle) Valid() bool {
	switch l {
	case MoleculeLifecyclePreparing, MoleculeLifecycleActive, MoleculeLifecyclePromoted, MoleculeLifecycleBurning, MoleculeLifecycleBurned:
		return true
	default:
		return false
	}
}

type MoleculeStepBindingV1 struct {
	StepKey      string `json:"step_key"`
	TaskID       string `json:"task_id"`
	Queue        string `json:"queue"`
	TemplateID   string `json:"template_id"`
	DisplayAlias string `json:"display_alias,omitempty"`
}

type MoleculeEdgeBindingV1 struct {
	EdgeID       string          `json:"edge_id"`
	SourceTaskID string          `json:"source_task_id"`
	TargetTaskID string          `json:"target_task_id"`
	Relation     string          `json:"relation"`
	GateMode     FormulaGateMode `json:"gate_mode,omitempty"`
	GateID       string          `json:"gate_id,omitempty"`
}

type MoleculeRunV1 struct {
	Schema            string                  `json:"schema"`
	Repository        string                  `json:"repository"`
	RunID             string                  `json:"run_id"`
	InstanceKey       string                  `json:"instance_key"`
	FormulaID         string                  `json:"formula_id"`
	FormulaRevision   string                  `json:"formula_revision"`
	ProtoDigest       string                  `json:"proto_digest"`
	PlanDigest        string                  `json:"plan_digest"`
	Category          FormulaCategory         `json:"category"`
	Mode              MoleculeMode            `json:"mode"`
	Lifecycle         MoleculeLifecycle       `json:"lifecycle"`
	LifecycleRevision uint64                  `json:"lifecycle_revision"`
	CreatedAt         int64                   `json:"created_at"`
	ExpiresAt         *int64                  `json:"expires_at,omitempty"`
	PromotedAt        *int64                  `json:"promoted_at,omitempty"`
	BurnedAt          *int64                  `json:"burned_at,omitempty"`
	CommandID         string                  `json:"command_id,omitempty"`
	GroupID           string                  `json:"group_id,omitempty"`
	PreparingEventID  string                  `json:"preparing_event_id,omitempty"`
	RootTaskID        string                  `json:"root_task_id"`
	Steps             []MoleculeStepBindingV1 `json:"steps"`
	Edges             []MoleculeEdgeBindingV1 `json:"edges"`
}

func BuildMoleculeRunEntity(run MoleculeRunV1) (CollaborationEntity, error) {
	canonical, err := CanonicalMoleculeRunV1(run)
	if err != nil {
		return CollaborationEntity{}, err
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return CollaborationEntity{}, fmt.Errorf("encode molecule run: %w", err)
	}
	return CollaborationEntity{Schema: SchemaCollaborationEntityV1, Type: EntityMoleculeRun, Scope: canonical.Repository, ID: canonical.RunID, Data: raw}, nil
}

func DecodeMoleculeRun(entity CollaborationEntity) (MoleculeRunV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityMoleculeRun {
		return MoleculeRunV1{}, fmt.Errorf("entity is not a molecule run")
	}
	var run MoleculeRunV1
	if err := strictFormulaDecode(entity.Data, &run); err != nil {
		return MoleculeRunV1{}, fmt.Errorf("decode molecule run: %w", err)
	}
	canonical, err := CanonicalMoleculeRunV1(run)
	if err != nil {
		return MoleculeRunV1{}, err
	}
	if entity.Scope != canonical.Repository || entity.ID != canonical.RunID {
		return MoleculeRunV1{}, fmt.Errorf("molecule run entity identity does not match data")
	}
	return canonical, nil
}

func CanonicalMoleculeRunV1(input MoleculeRunV1) (MoleculeRunV1, error) {
	run := input
	if run.Schema != SchemaMoleculeRunV1 {
		return MoleculeRunV1{}, fmt.Errorf("molecule run schema must be %s", SchemaMoleculeRunV1)
	}
	if err := validateRepositoryCoordinate(run.Repository); err != nil {
		return MoleculeRunV1{}, fmt.Errorf("molecule repository: %w", err)
	}
	for name, value := range map[string]string{"run_id": run.RunID, "instance_key": run.InstanceKey, "formula_id": run.FormulaID, "root_task_id": run.RootTaskID} {
		if !validIdentifier(value) {
			return MoleculeRunV1{}, fmt.Errorf("%s is invalid", name)
		}
	}
	for name, value := range map[string]string{"formula_revision": run.FormulaRevision, "proto_digest": run.ProtoDigest, "plan_digest": run.PlanDigest} {
		if !lowerHexDigest(value) {
			return MoleculeRunV1{}, fmt.Errorf("%s must be a lowercase SHA-256 digest", name)
		}
	}
	if !run.Category.Valid() || !run.Mode.Valid() || !run.Lifecycle.Valid() {
		return MoleculeRunV1{}, fmt.Errorf("molecule category, mode, or lifecycle is invalid")
	}
	if run.LifecycleRevision == 0 || run.CreatedAt <= 0 {
		return MoleculeRunV1{}, fmt.Errorf("lifecycle_revision and created_at must be positive")
	}
	if run.Mode == MoleculeModeWisp {
		if run.ExpiresAt == nil || *run.ExpiresAt <= run.CreatedAt {
			return MoleculeRunV1{}, fmt.Errorf("wisp expires_at must be after created_at")
		}
	} else if run.ExpiresAt != nil {
		return MoleculeRunV1{}, fmt.Errorf("persistent molecule cannot have expires_at")
	}
	if run.PromotedAt != nil && *run.PromotedAt < run.CreatedAt {
		return MoleculeRunV1{}, fmt.Errorf("promoted_at precedes created_at")
	}
	if run.BurnedAt != nil && *run.BurnedAt < run.CreatedAt {
		return MoleculeRunV1{}, fmt.Errorf("burned_at precedes created_at")
	}
	if run.Lifecycle == MoleculeLifecyclePromoted && run.PromotedAt == nil {
		return MoleculeRunV1{}, fmt.Errorf("promoted lifecycle requires promoted_at")
	}
	if run.Lifecycle == MoleculeLifecycleBurned && run.BurnedAt == nil {
		return MoleculeRunV1{}, fmt.Errorf("burned lifecycle requires burned_at")
	}
	if run.CommandID != "" && !isHex(run.CommandID, 32) {
		return MoleculeRunV1{}, fmt.Errorf("command_id must be an event ID")
	}
	if run.PreparingEventID != "" && !isHex(run.PreparingEventID, 32) {
		return MoleculeRunV1{}, fmt.Errorf("preparing_event_id must be an event ID")
	}
	if run.GroupID != "" && !validIdentifier(run.GroupID) {
		return MoleculeRunV1{}, fmt.Errorf("group_id is invalid")
	}
	if run.Lifecycle != MoleculeLifecyclePreparing && (run.CommandID == "" || run.GroupID == "" || run.PreparingEventID == "") {
		return MoleculeRunV1{}, fmt.Errorf("non-preparing molecule requires group provenance")
	}
	if len(run.Steps) == 0 || len(run.Steps) > MaxFormulaSteps || len(run.Edges) > MaxFormulaEdges {
		return MoleculeRunV1{}, fmt.Errorf("molecule structure limit exceeded")
	}
	run.Steps = append([]MoleculeStepBindingV1(nil), input.Steps...)
	sort.Slice(run.Steps, func(i, j int) bool { return run.Steps[i].StepKey < run.Steps[j].StepKey })
	seenSteps, seenTasks := map[string]struct{}{}, map[string]struct{}{}
	for _, step := range run.Steps {
		if !formulaStepKey(step.StepKey) || !validIdentifier(step.TaskID) || strings.TrimSpace(step.Queue) == "" || !utf8.ValidString(step.Queue) || !validFormulaTemplateID(step.TemplateID) {
			return MoleculeRunV1{}, fmt.Errorf("molecule step binding is invalid")
		}
		if step.DisplayAlias != "" && (!utf8.ValidString(step.DisplayAlias) || len(step.DisplayAlias) > MaxFormulaFieldBytes) {
			return MoleculeRunV1{}, fmt.Errorf("molecule display alias is invalid")
		}
		if _, ok := seenSteps[step.StepKey]; ok {
			return MoleculeRunV1{}, fmt.Errorf("duplicate molecule step %q", step.StepKey)
		}
		seenSteps[step.StepKey] = struct{}{}
		if _, ok := seenTasks[step.TaskID]; ok {
			return MoleculeRunV1{}, fmt.Errorf("duplicate molecule task %q", step.TaskID)
		}
		seenTasks[step.TaskID] = struct{}{}
	}
	run.Edges = append([]MoleculeEdgeBindingV1(nil), input.Edges...)
	sort.Slice(run.Edges, func(i, j int) bool { return run.Edges[i].EdgeID < run.Edges[j].EdgeID })
	seenEdges := map[string]struct{}{}
	for _, edge := range run.Edges {
		if !validIdentifier(edge.EdgeID) || !validFormulaRelation(edge.Relation) {
			return MoleculeRunV1{}, fmt.Errorf("molecule edge binding is invalid")
		}
		if _, ok := seenTasks[edge.SourceTaskID]; !ok {
			return MoleculeRunV1{}, fmt.Errorf("edge source task is not bound")
		}
		if edge.GateMode != "" {
			if !edge.GateMode.Valid() || !validIdentifier(edge.GateID) || edge.TargetTaskID != "external:molecule:"+edge.GateID {
				return MoleculeRunV1{}, fmt.Errorf("gated edge requires valid gate identity and external molecule target")
			}
		} else {
			if edge.GateID != "" {
				return MoleculeRunV1{}, fmt.Errorf("ungated edge cannot define gate_id")
			}
			if _, ok := seenTasks[edge.TargetTaskID]; !ok {
				return MoleculeRunV1{}, fmt.Errorf("edge target task is not bound")
			}
		}
		if _, ok := seenEdges[edge.EdgeID]; ok {
			return MoleculeRunV1{}, fmt.Errorf("duplicate molecule edge %q", edge.EdgeID)
		}
		seenEdges[edge.EdgeID] = struct{}{}
	}
	return run, nil
}

func validFormulaTemplateID(value string) bool {
	return value != "" && len(value) <= MaxFormulaFieldBytes && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\x00\r\n") && utf8.ValidString(value)
}
