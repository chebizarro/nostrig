package materializer

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type scalarVersion struct {
	ref    VersionRef
	value  json.RawMessage
	clear  bool
	nodeID string
}

type scalarRegister struct {
	candidates map[string]scalarVersion
}

func cloneRegisters(input map[string]*scalarRegister) map[string]*scalarRegister {
	output := make(map[string]*scalarRegister, len(input))
	for field, register := range input {
		cloned := &scalarRegister{candidates: make(map[string]scalarVersion, len(register.candidates))}
		for id, version := range register.candidates {
			version.value = cloneRaw(version.value)
			cloned.candidates[id] = version
		}
		output[field] = cloned
	}
	return output
}

func addScalarVersion(registers map[string]*scalarRegister, node *operationNode, value json.RawMessage, clear bool) {
	addRegisterVersion(registers, node.context.Operation.Field, node, value, clear)
}

func addRegisterVersion(registers map[string]*scalarRegister, field string, node *operationNode, value json.RawMessage, clear bool) {
	register := registers[field]
	if register == nil {
		register = &scalarRegister{candidates: make(map[string]scalarVersion)}
		registers[field] = register
	}
	for id := range register.candidates {
		if _, dominated := node.ancestors[id]; dominated {
			delete(register.candidates, id)
		}
	}
	register.candidates[node.context.EventID] = scalarVersion{
		ref: VersionRef{
			EventID:   node.context.EventID,
			Signer:    node.context.Signer,
			CreatedAt: node.context.CreatedAt,
			Operation: node.context.Operation.Op,
		},
		value:  cloneRaw(value),
		clear:  clear,
		nodeID: node.context.EventID,
	}
}

func registerWinner(register *scalarRegister) scalarVersion {
	var winner scalarVersion
	first := true
	for _, candidate := range register.candidates {
		if first || compareVersion(candidate.ref, winner.ref) > 0 {
			winner = candidate
			first = false
		}
	}
	return winner
}

func materializeScalars(coordinate TaskCoordinate, base *protocol.TaskStateV3, registers map[string]*scalarRegister) (protocol.TaskStateV3, error) {
	task := protocol.TaskStateV3{ID: coordinate.TaskID, Repository: coordinate.Repository}
	if base != nil {
		cloned, err := cloneTaskState(*base)
		if err != nil {
			return protocol.TaskStateV3{}, err
		}
		task = cloned
		task.ID = coordinate.TaskID
		task.Repository = coordinate.Repository
	}
	fields := make([]string, 0, len(registers))
	for field := range registers {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		winner := registerWinner(registers[field])
		if err := applyRegisterValue(&task, field, winner.value, winner.clear); err != nil {
			return protocol.TaskStateV3{}, err
		}
	}
	return task, nil
}

func applyRegisterValue(task *protocol.TaskStateV3, field string, raw json.RawMessage, clear bool) error {
	if _, direct := scalarFields[field]; direct || strings.HasPrefix(field, "metadata/") {
		return applyScalarValue(task, field, raw, clear)
	}
	if clear {
		switch field {
		case "status":
			task.Status = ""
		case "status_category":
			task.StatusCategory = ""
		case "workflow_state_id":
			task.WorkflowStateID = ""
		case "status_reason":
			task.StatusReason = ""
		case "close_reason":
			task.CloseReason = ""
		case "started_at":
			task.StartedAt = nil
		case "claimed_at":
			task.ClaimedAt = nil
		case "blocked_at":
			task.BlockedAt = nil
		case "reviewed_at":
			task.ReviewedAt = nil
		case "closed_at":
			task.ClosedAt = nil
		case "deleted_at":
			task.DeletedAt = nil
		case "review":
			task.Review = nil
		case "quality_gate":
			task.QualityGate = nil
		default:
			return fmt.Errorf("unknown internal register %q", field)
		}
		return nil
	}
	switch field {
	case "status":
		return json.Unmarshal(raw, &task.Status)
	case "status_category":
		return json.Unmarshal(raw, &task.StatusCategory)
	case "workflow_state_id":
		return json.Unmarshal(raw, &task.WorkflowStateID)
	case "status_reason":
		return json.Unmarshal(raw, &task.StatusReason)
	case "close_reason":
		return json.Unmarshal(raw, &task.CloseReason)
	case "started_at":
		return json.Unmarshal(raw, &task.StartedAt)
	case "claimed_at":
		return json.Unmarshal(raw, &task.ClaimedAt)
	case "blocked_at":
		return json.Unmarshal(raw, &task.BlockedAt)
	case "reviewed_at":
		return json.Unmarshal(raw, &task.ReviewedAt)
	case "closed_at":
		return json.Unmarshal(raw, &task.ClosedAt)
	case "deleted_at":
		return json.Unmarshal(raw, &task.DeletedAt)
	case "review":
		var value protocol.TaskReview
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		task.Review = &value
		return nil
	case "quality_gate":
		var value protocol.TaskQualityGate
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		task.QualityGate = &value
		return nil
	default:
		if strings.HasPrefix(field, "execution_attempts/") {
			var value protocol.TaskExecution
			if err := json.Unmarshal(raw, &value); err != nil {
				return err
			}
			task.ExecutionAttempts = append(task.ExecutionAttempts, value)
			return nil
		}
		if strings.HasPrefix(field, "agent_sessions/") {
			var value protocol.TaskAgentSession
			if err := json.Unmarshal(raw, &value); err != nil {
				return err
			}
			task.AgentSessions = append(task.AgentSessions, value)
			return nil
		}
		return fmt.Errorf("unknown internal register %q", field)
	}
}

func scalarConflicts(registers map[string]*scalarRegister) []Conflict {
	var conflicts []Conflict
	for field, register := range registers {
		if len(register.candidates) < 2 {
			continue
		}
		winner := registerWinner(register)
		for _, candidate := range register.candidates {
			if candidate.ref.EventID == winner.ref.EventID {
				continue
			}
			conflicts = append(conflicts, Conflict{
				Kind:        ConflictScalar,
				Field:       field,
				Winner:      winner.ref,
				Loser:       candidate.ref,
				WinnerValue: cloneRaw(winner.value),
				LoserValue:  cloneRaw(candidate.value),
			})
		}
	}
	sortConflicts(conflicts)
	return conflicts
}

func sortConflicts(conflicts []Conflict) {
	sort.Slice(conflicts, func(i, j int) bool {
		if conflicts[i].Kind != conflicts[j].Kind {
			return conflicts[i].Kind < conflicts[j].Kind
		}
		if conflicts[i].Field != conflicts[j].Field {
			return conflicts[i].Field < conflicts[j].Field
		}
		if conflicts[i].Winner.EventID != conflicts[j].Winner.EventID {
			return conflicts[i].Winner.EventID < conflicts[j].Winner.EventID
		}
		return conflicts[i].Loser.EventID < conflicts[j].Loser.EventID
	})
}

func cloneConflicts(input []Conflict) []Conflict {
	if len(input) == 0 {
		return nil
	}
	output := make([]Conflict, len(input))
	copy(output, input)
	for i := range output {
		output[i].WinnerValue = cloneRaw(input[i].WinnerValue)
		output[i].LoserValue = cloneRaw(input[i].LoserValue)
	}
	return output
}

func protocolConflicts(input []Conflict) []protocol.FieldConflict {
	if len(input) == 0 {
		return nil
	}
	output := make([]protocol.FieldConflict, len(input))
	for i, conflict := range input {
		output[i] = protocol.FieldConflict{
			Field:         conflict.Field,
			WinnerEventID: conflict.Winner.EventID,
			LoserEventID:  conflict.Loser.EventID,
			WinnerValue:   cloneRaw(conflict.WinnerValue),
			LoserValue:    cloneRaw(conflict.LoserValue),
		}
	}
	return output
}
