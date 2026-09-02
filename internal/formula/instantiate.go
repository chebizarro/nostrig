package formula

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// Instantiate renders every remaining variable and derives the complete,
// stable task/run/dependency identity plan without signing or publishing.
func Instantiate(request PourRequest) (MoleculePlan, error) {
	if err := ValidateProto(request.Proto); err != nil {
		return MoleculePlan{}, err
	}
	if request.InstanceKey == "" || request.InstanceKey != strings.TrimSpace(request.InstanceKey) || !utf8.ValidString(request.InstanceKey) || len(request.InstanceKey) > MaxInstanceKeyBytes || strings.ContainsAny(request.InstanceKey, "\x00\r\n") {
		return MoleculePlan{}, domainError(CodeDecode, "instance_key", "instance key must be canonical UTF-8 of at most %d bytes", MaxInstanceKeyBytes)
	}
	if request.AtUnix <= 0 {
		return MoleculePlan{}, domainError(CodeDecode, "at", "evaluation time must be positive Unix seconds")
	}
	if request.Mode == "" {
		request.Mode = protocol.MoleculeModePersistent
	}
	if !request.Mode.Valid() {
		return MoleculePlan{}, domainError(CodeDecode, "mode", "invalid molecule mode %q", request.Mode)
	}
	switch request.Proto.Category {
	case protocol.FormulaCategoryWork, protocol.FormulaCategorySwarm:
	case protocol.FormulaCategoryPatrol:
		return MoleculePlan{}, domainError("patrol_scheduling_unsupported", "category", "patrol formulas cannot be poured")
	default:
		return MoleculePlan{}, domainError(CodeDecode, "category", "invalid formula category")
	}
	var expiresAt *int64
	if request.Mode == protocol.MoleculeModePersistent {
		if request.TTLSeconds != 0 {
			return MoleculePlan{}, domainError(CodeDecode, "ttl", "persistent molecules forbid TTL")
		}
	} else {
		if request.TTLSeconds < MinWispTTLSeconds || request.TTLSeconds > MaxWispTTLSeconds {
			return MoleculePlan{}, domainError(CodeLimitExceeded, "ttl", "wisp TTL must be between %d and %d seconds", MinWispTTLSeconds, MaxWispTTLSeconds)
		}
		value := request.AtUnix + request.TTLSeconds
		expiresAt = &value
	}

	rendered, bindings, err := renderPourProto(request.Proto, request.Bindings)
	if err != nil {
		return MoleculePlan{}, err
	}
	runID := "mol-" + stableFormulaDigest("manifest.molecule-run.v1", request.Repository, request.InstanceKey)
	rootID := runID + "-root"
	queue := string(request.Proto.Category)
	rootTemplate := request.Proto.FormulaID + "@" + request.Proto.FormulaRevision
	root := MoleculeTaskSpec{StepKey: "", TaskID: rootID, Title: request.Proto.FormulaID + " molecule", IssueType: "epic", Queue: queue, TemplateID: rootTemplate, ExpiresAt: cloneInt64(expiresAt)}

	byStep := make(map[string]string, len(rendered.Steps))
	truncated := make(map[string]string, len(rendered.Steps))
	children := make([]MoleculeTaskSpec, 0, len(rendered.Steps))
	bindingsOut := make([]protocol.MoleculeStepBindingV1, 0, len(rendered.Steps))
	for _, step := range rendered.Steps {
		hash := sha256.Sum256([]byte(step.Key))
		suffix := hex.EncodeToString(hash[:])[:16]
		if prior, collision := truncated[suffix]; collision && prior != step.Key {
			return MoleculePlan{}, domainError(CodeDecode, "steps", "truncated task identity collision between %q and %q", prior, step.Key)
		}
		truncated[suffix] = step.Key
		taskID := runID + "-s-" + suffix
		byStep[step.Key] = taskID
		stepQueue := strings.TrimSpace(step.Queue)
		if stepQueue == "" {
			stepQueue = queue
		}
		templateID := rootTemplate + "/" + step.Key
		issueType := strings.TrimSpace(step.IssueType)
		if issueType == "" {
			issueType = "task"
		}
		children = append(children, MoleculeTaskSpec{
			StepKey: step.Key, TaskID: taskID, ParentID: rootID, Title: step.Title, Description: step.Description,
			AcceptanceCriteria: step.AcceptanceCriteria, Design: step.Design, IssueType: issueType, Queue: stepQueue,
			TemplateID: templateID, Labels: append([]string(nil), step.Labels...), Skills: append([]string(nil), step.Skills...),
			SpecIDs: append([]string(nil), step.SpecIDs...), ExpiresAt: cloneInt64(expiresAt),
		})
		bindingsOut = append(bindingsOut, protocol.MoleculeStepBindingV1{StepKey: step.Key, TaskID: taskID, Queue: stepQueue, TemplateID: templateID})
	}

	edges := make([]protocol.MoleculeEdgeBindingV1, 0, len(rendered.Dependencies))
	gates := make([]MoleculeGatePlan, 0)
	for _, definition := range rendered.Dependencies {
		sourceID, sourceOK := byStep[definition.Step]
		targetID, targetOK := byStep[definition.Requires]
		if !sourceOK || !targetOK {
			return MoleculePlan{}, domainError(CodeDecode, "dependencies", "dependency references an unknown rendered step")
		}
		gateKey := ""
		gateMode := protocol.FormulaGateMode("")
		var metadata json.RawMessage
		if definition.Gate != nil {
			gateKey, gateMode = definition.Gate.Key, definition.Gate.Mode
			gateID := stableFormulaDigest("manifest.molecule-gate.v1", runID, definition.Step, gateKey)
			targetID = "external:molecule:" + gateID
			metadata, err = moleculeGateMetadata(runID, gateID, *definition.Gate)
			if err != nil {
				return MoleculePlan{}, err
			}
			gates = append(gates, MoleculeGatePlan{GateID: gateID, SourceTaskID: sourceID, Mode: gateMode, Metadata: append(json.RawMessage(nil), metadata...)})
		}
		edgeID := stableFormulaDigest("manifest.molecule-edge.v1", runID, definition.Step, definition.Relation, definition.Requires, gateKey)
		edge := protocol.DependencyEdge{ID: edgeID, Source: sourceID, Target: targetID, Type: definition.Relation, GateMode: string(gateMode), Metadata: append(json.RawMessage(nil), metadata...)}
		for index := range children {
			if children[index].TaskID == sourceID {
				children[index].Dependencies = append(children[index].Dependencies, edge)
				break
			}
		}
		binding := protocol.MoleculeEdgeBindingV1{EdgeID: edgeID, SourceTaskID: sourceID, TargetTaskID: targetID, Relation: definition.Relation, GateMode: gateMode}
		if definition.Gate != nil {
			binding.GateID = gates[len(gates)-1].GateID
		}
		edges = append(edges, binding)
	}
	for index := range children {
		sort.Slice(children[index].Dependencies, func(a, b int) bool { return children[index].Dependencies[a].ID < children[index].Dependencies[b].ID })
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].EdgeID < edges[j].EdgeID })
	sort.Slice(gates, func(i, j int) bool { return gates[i].GateID < gates[j].GateID })

	planIdentity := struct {
		Repository, InstanceKey, ProtoDigest string
		Bindings                             map[string]json.RawMessage
		Category                             protocol.FormulaCategory
		Mode                                 protocol.MoleculeMode
		TTLSeconds                           int64
		Root                                 MoleculeTaskSpec
		Children                             []MoleculeTaskSpec
		Edges                                []protocol.MoleculeEdgeBindingV1
	}{request.Repository, request.InstanceKey, request.Proto.ProtoDigest, bindings, request.Proto.Category, request.Mode, request.TTLSeconds, root, children, edges}
	planRaw, err := json.Marshal(planIdentity)
	if err != nil {
		return MoleculePlan{}, err
	}
	planSum := sha256.Sum256(planRaw)
	planDigest := hex.EncodeToString(planSum[:])
	baseRun := protocol.MoleculeRunV1{
		Schema: protocol.SchemaMoleculeRunV1, Repository: request.Repository, RunID: runID, InstanceKey: request.InstanceKey,
		FormulaID: request.Proto.FormulaID, FormulaRevision: request.Proto.FormulaRevision, ProtoDigest: request.Proto.ProtoDigest,
		PlanDigest: planDigest, Category: request.Proto.Category, Mode: request.Mode, CreatedAt: request.AtUnix,
		ExpiresAt: cloneInt64(expiresAt), RootTaskID: rootID, Steps: bindingsOut, Edges: edges,
	}
	preparing := baseRun
	preparing.Lifecycle, preparing.LifecycleRevision = protocol.MoleculeLifecyclePreparing, 1
	active := baseRun
	active.Lifecycle, active.LifecycleRevision = protocol.MoleculeLifecycleActive, 2
	return MoleculePlan{Repository: request.Repository, InstanceKey: request.InstanceKey, RunID: runID, PlanDigest: planDigest, RenderedProto: rendered, Root: root, Children: children, Edges: edges, Gates: gates, PreparingRun: preparing, ActiveRun: active}, nil
}

func renderPourProto(proto ProtoV1, supplied map[string]json.RawMessage) (ProtoV1, map[string]json.RawMessage, error) {
	variables, remaining, finalBindings, err := prepareVariables(proto.Variables, supplied, "")
	if err != nil {
		return ProtoV1{}, nil, err
	}
	if len(remaining) != 0 {
		return ProtoV1{}, nil, domainError(CodeVariableMissing, "bindings", "all required variables must be bound before pour")
	}
	for key, value := range proto.Bindings {
		finalBindings[key] = append(json.RawMessage(nil), value...)
	}
	out := cloneProto(proto)
	out.Variables = []protocol.FormulaVariableV1{}
	out.Bindings = finalBindings
	out.Steps = make([]protocol.FormulaStepV1, 0, len(proto.Steps))
	for index, step := range proto.Steps {
		// Pouring emits the text tasks carry: nothing renders it again, so an
		// escaped opener resolves to the literal it stands for here.
		rendered, err := renderStep(step, variables, "", fmt.Sprintf("steps[%d]", index), renderFinal)
		if err != nil {
			return ProtoV1{}, nil, err
		}
		out.Steps = append(out.Steps, rendered)
	}
	out.Dependencies = make([]protocol.FormulaDependencyV1, 0, len(proto.Dependencies))
	for index, edge := range proto.Dependencies {
		rendered, err := renderDependency(edge, variables, "", fmt.Sprintf("dependencies[%d]", index), renderFinal)
		if err != nil {
			return ProtoV1{}, nil, err
		}
		out.Dependencies = append(out.Dependencies, rendered)
	}
	canonicalizeProto(&out)
	return out, finalBindings, nil
}

func moleculeGateMetadata(runID, gateID string, gate protocol.FormulaGateV1) (json.RawMessage, error) {
	value := map[string]any{"gate_id": gateID, "run_id": runID}
	switch gate.Mode {
	case protocol.FormulaGateHuman:
		value["state"], value["response_required"] = "pending", true
	case protocol.FormulaGateTimer:
		var notBefore int64
		if err := json.Unmarshal(gate.NotBefore, &notBefore); err != nil {
			return nil, domainError(CodeVariableType, "gate.not_before", "rendered timer is not an integer")
		}
		value["not_before"] = notBefore
	default:
		for key, raw := range gate.Configuration {
			var decoded any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				return nil, err
			}
			value[key] = decoded
		}
	}
	return json.Marshal(value)
}

func stableFormulaDigest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
