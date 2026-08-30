package materializer

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type dependencyVersion struct {
	ref  VersionRef
	edge protocol.DependencyEdge
}

type dependencyRegister struct {
	versions map[string]dependencyVersion
	removed  map[string]string // add event ID -> removing event ID
}

func cloneDependencies(input map[string]*dependencyRegister) map[string]*dependencyRegister {
	output := make(map[string]*dependencyRegister, len(input))
	for edgeID, register := range input {
		cloned := &dependencyRegister{
			versions: make(map[string]dependencyVersion, len(register.versions)),
			removed:  make(map[string]string, len(register.removed)),
		}
		for eventID, version := range register.versions {
			version.edge.Metadata = cloneRaw(version.edge.Metadata)
			cloned.versions[eventID] = version
		}
		for eventID, remover := range register.removed {
			cloned.removed[eventID] = remover
		}
		output[edgeID] = cloned
	}
	return output
}

func normalizeDependencyAdd(coordinate TaskCoordinate, operation protocol.Operation) (protocol.DependencyEdge, Rejection) {
	if operation.Edge == nil {
		return protocol.DependencyEdge{}, reject(CodeInvalidValue, false, "dependency/add requires an edge")
	}
	edge := *operation.Edge
	edge.Metadata = cloneRaw(operation.Edge.Metadata)
	if operation.EdgeID != "" && operation.EdgeID != edge.ID {
		return protocol.DependencyEdge{}, reject(CodeInvalidValue, false, "edge_id does not match edge.id")
	}
	if !validIdentifier(edge.ID) || edge.Source != coordinate.TaskID ||
		strings.TrimSpace(edge.Target) == "" || strings.TrimSpace(edge.Type) == "" {
		return protocol.DependencyEdge{}, reject(CodeInvalidValue, false, "dependency edge requires stable id, current task source, target, and type")
	}
	if len(edge.Metadata) != 0 {
		canonical, err := canonicalJSON(edge.Metadata)
		if err != nil || len(canonical) < 2 || canonical[0] != '{' || canonical[len(canonical)-1] != '}' {
			return protocol.DependencyEdge{}, reject(CodeInvalidValue, false, "dependency metadata must be a JSON object")
		}
		edge.Metadata = canonical
	}
	return edge, Rejection{}
}

func addDependency(dependencies map[string]*dependencyRegister, node *operationNode, edge protocol.DependencyEdge) {
	register := dependencies[edge.ID]
	if register == nil {
		register = &dependencyRegister{versions: make(map[string]dependencyVersion), removed: make(map[string]string)}
		dependencies[edge.ID] = register
	}
	register.versions[node.context.EventID] = dependencyVersion{ref: versionRef(node.context), edge: edge}
}

func removeDependency(dependencies map[string]*dependencyRegister, node *operationNode, edgeID string) *Rejection {
	if !validIdentifier(edgeID) {
		rejection := reject(CodeInvalidValue, false, "dependency/remove requires a valid edge_id")
		return &rejection
	}
	register := dependencies[edgeID]
	if register == nil {
		return nil
	}
	for eventID := range register.versions {
		if _, causal := node.ancestors[eventID]; causal {
			register.removed[eventID] = node.context.EventID
		}
	}
	return nil
}

func liveDependencyCandidates(register *dependencyRegister, nodes map[string]*operationNode) []dependencyVersion {
	live := make(map[string]dependencyVersion)
	for eventID, version := range register.versions {
		if _, removed := register.removed[eventID]; !removed {
			live[eventID] = version
		}
	}
	candidates := make([]dependencyVersion, 0, len(live))
	for eventID, version := range live {
		dominated := false
		for otherID := range live {
			if eventID == otherID {
				continue
			}
			if other := nodes[otherID]; other != nil {
				if _, ancestor := other.ancestors[eventID]; ancestor {
					dominated = true
					break
				}
			}
		}
		if !dominated {
			candidates = append(candidates, version)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return compareVersion(candidates[i].ref, candidates[j].ref) > 0 })
	return candidates
}

func projectDependencies(task *protocol.TaskStateV3, dependencies map[string]*dependencyRegister, nodes map[string]*operationNode) {
	edgeIDs := make([]string, 0, len(dependencies))
	for edgeID := range dependencies {
		edgeIDs = append(edgeIDs, edgeID)
	}
	sort.Strings(edgeIDs)
	localTargets := make(map[string]struct{})
	for _, edgeID := range edgeIDs {
		candidates := liveDependencyCandidates(dependencies[edgeID], nodes)
		if len(candidates) == 0 {
			continue
		}
		winner := candidates[0]
		createdAt := winner.ref.CreatedAt
		task.Dependencies = append(task.Dependencies, protocol.TaskDependency{
			EdgeID: winner.edge.ID, Source: winner.edge.Source, Target: winner.edge.Target,
			Type: winner.edge.Type, GateMode: winner.edge.GateMode,
			CreatedAt: &createdAt, CreatedBy: winner.ref.Signer, Metadata: cloneRaw(winner.edge.Metadata),
		})
		if isLocalDependencyTarget(winner.edge.Target) {
			localTargets[winner.edge.Target] = struct{}{}
		}
	}
	if len(task.Dependencies) != 0 {
		count := int32(len(task.Dependencies))
		task.DependencyCount = &count
	}
	for target := range localTargets {
		task.DependsOn = append(task.DependsOn, target)
	}
	sort.Strings(task.DependsOn)
}

func isLocalDependencyTarget(target string) bool {
	parts := strings.SplitN(target, ":", 3)
	return len(parts) != 3 || len(parts[1]) != 64
}

func dependencyConflicts(dependencies map[string]*dependencyRegister, nodes map[string]*operationNode) []Conflict {
	var conflicts []Conflict
	for edgeID, register := range dependencies {
		candidates := liveDependencyCandidates(register, nodes)
		if len(candidates) < 2 {
			continue
		}
		winner := candidates[0]
		winnerJSON, _ := json.Marshal(winner.edge)
		for _, loser := range candidates[1:] {
			loserJSON, _ := json.Marshal(loser.edge)
			if bytes.Equal(winnerJSON, loserJSON) {
				continue
			}
			conflicts = append(conflicts, Conflict{
				Kind: ConflictDependencyEdge, Field: "dependency/" + edgeID,
				Winner: winner.ref, Loser: loser.ref,
				WinnerValue: winnerJSON, LoserValue: loserJSON,
			})
		}
	}
	return conflicts
}
