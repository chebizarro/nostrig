package dependency

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ResolutionState is the closed state vocabulary shared by gate and external
// target resolvers.
type ResolutionState string

const (
	ResolutionSatisfied   ResolutionState = "satisfied"
	ResolutionUnsatisfied ResolutionState = "unsatisfied"
	ResolutionUnresolved  ResolutionState = "unresolved"
)

func (s ResolutionState) valid() bool {
	switch s {
	case ResolutionSatisfied, ResolutionUnsatisfied, ResolutionUnresolved:
		return true
	default:
		return false
	}
}

// GateRequest is an immutable, canonically ordered gate group. Edges are
// grouped by source, relation, mode, and gate ID.
type GateRequest struct {
	Repository     string      `json:"repository"`
	GenerationID   string      `json:"generation_id"`
	SnapshotToken  string      `json:"snapshot_token"`
	PolicyRevision string      `json:"policy_revision"`
	SourceTaskID   string      `json:"source_task_id"`
	Relation       Relation    `json:"relation"`
	Mode           GateMode    `json:"mode"`
	GateID         string      `json:"gate_id"`
	At             time.Time   `json:"at"`
	Targets        []Target    `json:"targets"`
	Edges          []GraphEdge `json:"edges"`
}

// GateResult is a resolver decision. Adapter results that claim satisfied or
// unsatisfied must carry a non-empty immutable ProofRevision.
type GateResult struct {
	State         ResolutionState `json:"state"`
	ProofRevision string          `json:"proof_revision,omitempty"`
	Detail        string          `json:"detail,omitempty"`
}

// HumanGateRequest binds an asynchronous human decision to the exact graph
// proof being evaluated. Providers must not perform unbounded remote polling.
type HumanGateRequest struct {
	Repository     string    `json:"repository"`
	GenerationID   string    `json:"generation_id"`
	SnapshotToken  string    `json:"snapshot_token"`
	PolicyRevision string    `json:"policy_revision"`
	SourceTaskID   string    `json:"source_task_id"`
	RunID          string    `json:"run_id"`
	GateID         string    `json:"gate_id"`
	EdgeIDs        []string  `json:"edge_ids"`
	At             time.Time `json:"at"`
}

type HumanGateResult struct {
	State         ResolutionState `json:"state"`
	ProofRevision string          `json:"proof_revision,omitempty"`
	Detail        string          `json:"detail,omitempty"`
}

type HumanGateStateProvider interface {
	ResolveHumanGate(context.Context, HumanGateRequest) (HumanGateResult, error)
}

// GateResolver resolves one CI, forge, or cross-project group.
type GateResolver interface {
	ResolveGate(context.Context, GateRequest) (GateResult, error)
}

// ExternalTargetRequest resolves one non-local target for an ungated edge.
type ExternalTargetRequest struct {
	Repository     string    `json:"repository"`
	GenerationID   string    `json:"generation_id"`
	SnapshotToken  string    `json:"snapshot_token"`
	PolicyRevision string    `json:"policy_revision"`
	SourceTaskID   string    `json:"source_task_id"`
	Relation       Relation  `json:"relation"`
	At             time.Time `json:"at"`
	EdgeID         string    `json:"edge_id"`
	Target         Target    `json:"target"`
}

// ExternalTargetResult is a proof-backed decision for an external target.
type ExternalTargetResult struct {
	State         ResolutionState `json:"state"`
	ProofRevision string          `json:"proof_revision,omitempty"`
	Detail        string          `json:"detail,omitempty"`
}

// ExternalTargetResolver resolves external capabilities and opaque addressable
// coordinates. This package deliberately supplies no implementation.
type ExternalTargetResolver interface {
	ResolveTarget(context.Context, ExternalTargetRequest) (ExternalTargetResult, error)
}

// GateResolverRegistry is a closed registry: arbitrary resolver keys cannot be
// installed. Child, human, and timer gates are always evaluated internally.
type GateResolverRegistry struct {
	Human          HumanGateStateProvider
	CI             GateResolver
	Forge          GateResolver
	CrossProject   GateResolver
	ExternalTarget ExternalTargetResolver
}

func (r GateResolverRegistry) resolver(mode GateMode) (GateResolver, bool) {
	var resolver GateResolver
	switch mode {
	case GateCI:
		resolver = r.CI
	case GateForge:
		resolver = r.Forge
	case GateCrossProject:
		resolver = r.CrossProject
	default:
		return nil, false
	}
	return resolver, resolver != nil
}

type childGateMetadata struct {
	GateID string `json:"gate_id,omitempty"`
}

type humanGateMetadata struct {
	GateID           string `json:"gate_id"`
	RunID            string `json:"run_id,omitempty"`
	State            string `json:"state"`
	ResponseRequired *bool  `json:"response_required,omitempty"`
	Actor            string `json:"actor,omitempty"`
	Role             string `json:"role,omitempty"`
	CheckedAt        *int64 `json:"checked_at,omitempty"`
}

type timerGateMetadata struct {
	GateID    string `json:"gate_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	NotBefore *int64 `json:"not_before"`
}

func gateMetadata(mode GateMode, raw json.RawMessage) (string, json.RawMessage, error) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	canonical, err := canonicalObject(raw)
	if err != nil {
		return "", nil, err
	}
	switch mode {
	case GateNone:
		if !bytes.Equal(canonical, []byte(`{}`)) {
			return "", nil, fmt.Errorf("none gate metadata must be empty")
		}
		return "", canonical, nil
	case GateAllChild, GateAnyChild:
		var metadata childGateMetadata
		if err := decodeStrictGateMetadata(canonical, &metadata); err != nil {
			return "", nil, err
		}
		return metadata.GateID, canonical, nil
	case GateHuman:
		var metadata humanGateMetadata
		if err := decodeStrictGateMetadata(canonical, &metadata); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(metadata.GateID) == "" || metadata.GateID != strings.TrimSpace(metadata.GateID) {
			return "", nil, fmt.Errorf("human gate requires canonical gate_id")
		}
		if metadata.RunID != "" && (strings.TrimSpace(metadata.RunID) == "" || metadata.RunID != strings.TrimSpace(metadata.RunID)) {
			return "", nil, fmt.Errorf("human gate run_id must be canonical")
		}
		switch metadata.State {
		case "pending", "approved", "rejected":
		default:
			return "", nil, fmt.Errorf("human gate state must be pending, approved, or rejected")
		}
		if metadata.ResponseRequired != nil && *metadata.ResponseRequired && metadata.State != "pending" {
			return "", nil, fmt.Errorf("response-required human gate must have embedded pending state")
		}
		return metadata.GateID, canonical, nil
	case GateTimer:
		var metadata timerGateMetadata
		if err := decodeStrictGateMetadata(canonical, &metadata); err != nil {
			return "", nil, err
		}
		if metadata.NotBefore == nil {
			return "", nil, fmt.Errorf("timer gate requires integer not_before")
		}
		if metadata.GateID != "" && (strings.TrimSpace(metadata.GateID) == "" || metadata.GateID != strings.TrimSpace(metadata.GateID)) {
			return "", nil, fmt.Errorf("timer gate gate_id must be canonical")
		}
		return metadata.GateID, canonical, nil
	case GateCI, GateForge, GateCrossProject:
		var object map[string]json.RawMessage
		if err := json.Unmarshal(canonical, &object); err != nil {
			return "", nil, err
		}
		value, ok := object["gate_id"]
		if !ok {
			return "", nil, fmt.Errorf("%s gate requires gate_id", mode)
		}
		var gateID string
		if err := json.Unmarshal(value, &gateID); err != nil || strings.TrimSpace(gateID) == "" || gateID != strings.TrimSpace(gateID) {
			return "", nil, fmt.Errorf("%s gate requires canonical string gate_id", mode)
		}
		return gateID, canonical, nil
	default:
		return "", nil, fmt.Errorf("unknown gate mode %q", mode)
	}
}

func decodeStrictGateMetadata(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("gate metadata contains trailing JSON")
		}
		return err
	}
	return nil
}

func builtInGateResult(request GateRequest, tasks map[string]GraphTask, canceledSatisfies bool) (GateResult, error) {
	if len(request.Edges) == 0 {
		return GateResult{State: ResolutionUnresolved, Detail: "gate group has no edges"}, nil
	}
	metadata := make([]json.RawMessage, len(request.Edges))
	for index, edge := range request.Edges {
		gateID, canonical, err := gateMetadata(request.Mode, edge.Dependency.Metadata)
		if err != nil {
			return GateResult{State: ResolutionUnresolved, Detail: err.Error()}, nil
		}
		if gateID != request.GateID {
			return GateResult{State: ResolutionUnresolved, Detail: "gate group has inconsistent gate IDs"}, nil
		}
		metadata[index] = canonical
	}
	for index := 1; index < len(metadata); index++ {
		if !bytes.Equal(metadata[0], metadata[index]) && request.Mode != GateAllChild && request.Mode != GateAnyChild {
			return GateResult{State: ResolutionUnresolved, Detail: "gate group has inconsistent metadata"}, nil
		}
	}

	switch request.Mode {
	case GateAllChild, GateAnyChild:
		satisfied := 0
		for _, target := range request.Targets {
			if target.Kind != TargetLocalTask {
				return GateResult{State: ResolutionUnresolved, Detail: "child gate target is not a local task"}, nil
			}
			task, ok := tasks[target.TaskID]
			if ok && task.Completeness == indexstore.CompletenessComplete && !task.MissingSeedProvenance && task.State.DeletedAt == nil &&
				(task.State.StatusCategory == "completed" || (canceledSatisfies && task.State.StatusCategory == "canceled")) {
				satisfied++
			}
		}
		if request.Mode == GateAllChild && satisfied == len(request.Targets) {
			return GateResult{State: ResolutionSatisfied}, nil
		}
		if request.Mode == GateAnyChild && satisfied > 0 {
			return GateResult{State: ResolutionSatisfied}, nil
		}
		return GateResult{State: ResolutionUnsatisfied}, nil
	case GateHuman:
		var parsed humanGateMetadata
		if err := json.Unmarshal(metadata[0], &parsed); err != nil {
			return GateResult{State: ResolutionUnresolved, Detail: err.Error()}, nil
		}
		if parsed.State == "approved" {
			return GateResult{State: ResolutionSatisfied}, nil
		}
		return GateResult{State: ResolutionUnsatisfied, Detail: "human gate is " + parsed.State}, nil
	case GateTimer:
		var parsed timerGateMetadata
		if err := json.Unmarshal(metadata[0], &parsed); err != nil || parsed.NotBefore == nil {
			return GateResult{State: ResolutionUnresolved, Detail: "timer gate metadata is unavailable"}, nil
		}
		if request.At.Unix() >= *parsed.NotBefore {
			return GateResult{State: ResolutionSatisfied}, nil
		}
		return GateResult{State: ResolutionUnsatisfied, Detail: "timer has not elapsed"}, nil
	default:
		return GateResult{}, fmt.Errorf("gate mode %q is not built in", request.Mode)
	}
}

func (r GateResolverRegistry) resolveHumanGate(ctx context.Context, request GateRequest) (GateResult, error) {
	if len(request.Edges) == 0 {
		return GateResult{State: ResolutionUnresolved, Detail: "gate group has no edges"}, nil
	}
	var first []byte
	var metadata humanGateMetadata
	for index, edge := range request.Edges {
		gateID, canonical, err := gateMetadata(GateHuman, edge.Dependency.Metadata)
		if err != nil {
			return GateResult{State: ResolutionUnresolved, Detail: err.Error()}, nil
		}
		if gateID != request.GateID {
			return GateResult{State: ResolutionUnresolved, Detail: "gate group has inconsistent gate IDs"}, nil
		}
		if index == 0 {
			first = canonical
			if err := json.Unmarshal(canonical, &metadata); err != nil {
				return GateResult{State: ResolutionUnresolved, Detail: err.Error()}, nil
			}
		} else if !bytes.Equal(first, canonical) {
			return GateResult{State: ResolutionUnresolved, Detail: "gate group has inconsistent metadata"}, nil
		}
	}
	if metadata.ResponseRequired == nil || !*metadata.ResponseRequired {
		return builtInGateResult(request, nil, false)
	}
	if r.Human == nil {
		return GateResult{State: ResolutionUnresolved, Detail: "human gate state provider is not registered"}, nil
	}
	edges := make([]string, len(request.Edges))
	for index, edge := range request.Edges {
		edges[index] = edge.Dependency.EdgeID
	}
	sort.Strings(edges)
	resolved, err := r.Human.ResolveHumanGate(ctx, HumanGateRequest{
		Repository: request.Repository, GenerationID: request.GenerationID, SnapshotToken: request.SnapshotToken,
		PolicyRevision: request.PolicyRevision, SourceTaskID: request.SourceTaskID, RunID: metadata.RunID,
		GateID: request.GateID, EdgeIDs: edges, At: request.At.UTC(),
	})
	if err != nil {
		return GateResult{}, err
	}
	result := GateResult{State: resolved.State, ProofRevision: strings.TrimSpace(resolved.ProofRevision), Detail: resolved.Detail}
	if !result.State.valid() || result.State != ResolutionUnresolved && result.ProofRevision == "" {
		return GateResult{State: ResolutionUnresolved, Detail: "human gate provider returned invalid or incomplete proof"}, nil
	}
	return result, nil
}

func cloneGateRequest(request GateRequest) GateRequest {
	clone := request
	clone.Targets = append([]Target(nil), request.Targets...)
	clone.Edges = make([]GraphEdge, len(request.Edges))
	for index, edge := range request.Edges {
		clone.Edges[index] = edge
		clone.Edges[index].Dependency.Metadata = append(json.RawMessage(nil), edge.Dependency.Metadata...)
	}
	return clone
}

func sortGateRequest(request *GateRequest) {
	sort.Slice(request.Edges, func(i, j int) bool {
		return request.Edges[i].Dependency.EdgeID < request.Edges[j].Dependency.EdgeID
	})
	sort.Slice(request.Targets, func(i, j int) bool {
		if request.Targets[i].Canonical != request.Targets[j].Canonical {
			return request.Targets[i].Canonical < request.Targets[j].Canonical
		}
		return request.Targets[i].Kind < request.Targets[j].Kind
	})
}
