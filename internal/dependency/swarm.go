package dependency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	DefaultSwarmMaxDepth = 16
	MaxSwarmDepth        = 16
	MaxSwarmNodes        = 10_000
	MaxSwarmEdges        = 250_000
)

var (
	ErrSwarmNodeLimit = errors.New("swarm node limit exceeded")
	ErrSwarmEdgeLimit = errors.New("swarm edge limit exceeded")
)

type SwarmRequest struct {
	Repository     string    `json:"repository"`
	RootIdentifier string    `json:"root_identifier"`
	At             time.Time `json:"at"`
	MaxDepth       int       `json:"max_depth"`
}

type SwarmNode struct {
	TaskID             string                  `json:"task_id"`
	ParentID           string                  `json:"parent_id,omitempty"`
	Depth              int                     `json:"depth"`
	IssueType          string                  `json:"issue_type"`
	Status             string                  `json:"status"`
	StatusCategory     protocol.StatusCategory `json:"status_category"`
	ProjectionRevision string                  `json:"projection_revision"`
}

type SwarmEdge struct {
	EdgeID       string   `json:"edge_id"`
	Kind         string   `json:"kind"`
	SourceTaskID string   `json:"source_task_id"`
	TargetTaskID string   `json:"target_task_id"`
	Relation     Relation `json:"relation"`
	GateMode     GateMode `json:"gate_mode"`
}

type SwarmBoundaryDependency struct {
	EdgeID               string                  `json:"edge_id"`
	SourceTaskID         string                  `json:"source_task_id"`
	Relation             Relation                `json:"relation"`
	Target               string                  `json:"target"`
	TargetKind           TargetKind              `json:"target_kind"`
	GateMode             GateMode                `json:"gate_mode"`
	TargetPresent        bool                    `json:"target_present"`
	TargetStatusCategory protocol.StatusCategory `json:"target_status_category,omitempty"`
}

type SwarmCycle struct {
	Nodes []string `json:"nodes"`
	Path  []string `json:"path"`
}

type SwarmWave struct {
	Index        int      `json:"index"`
	TaskIDs      []string `json:"task_ids"`
	ReadyTaskIDs []string `json:"ready_task_ids"`
}

type SwarmNodeReadiness struct {
	TaskID     string            `json:"task_id"`
	Ready      bool              `json:"ready"`
	Exclusions []ExclusionReason `json:"exclusions"`
	Advisories []ExclusionReason `json:"advisories"`
}

type SwarmFinding struct {
	Code      string `json:"code"`
	TaskID    string `json:"task_id,omitempty"`
	RelatedID string `json:"related_id,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

type SwarmReport struct {
	Repository           string                    `json:"repository"`
	GenerationID         string                    `json:"generation_id"`
	SnapshotToken        string                    `json:"snapshot_token"`
	PolicyRevision       string                    `json:"policy_revision"`
	EvaluatedAt          time.Time                 `json:"evaluated_at"`
	Completeness         indexstore.Completeness   `json:"completeness"`
	Gaps                 []ReadinessGap            `json:"gaps"`
	RootTaskID           string                    `json:"root_task_id"`
	HierarchyDigest      string                    `json:"hierarchy_digest"`
	Valid                bool                      `json:"valid"`
	Connected            bool                      `json:"connected"`
	Findings             []SwarmFinding            `json:"findings"`
	Nodes                []SwarmNode               `json:"nodes"`
	Edges                []SwarmEdge               `json:"edges"`
	BoundaryDependencies []SwarmBoundaryDependency `json:"boundary_dependencies"`
	Cycles               []SwarmCycle              `json:"cycles"`
	Waves                []SwarmWave               `json:"waves"`
	Readiness            []SwarmNodeReadiness      `json:"readiness"`
}

type SwarmAnalyzer struct {
	Source        SnapshotSource
	Policies      PolicyProvider
	Claims        ClaimStateProvider
	GateResolvers GateResolverRegistry
}

type fixedSwarmPolicy struct{ policy Policy }

func (p fixedSwarmPolicy) ResolveDependencyPolicy(context.Context, string) (Policy, error) {
	return p.policy, nil
}

func (a *SwarmAnalyzer) Analyze(ctx context.Context, request SwarmRequest) (SwarmReport, error) {
	if a == nil || a.Source == nil {
		return SwarmReport{}, fmt.Errorf("dependency snapshot source is required")
	}
	request.Repository = strings.TrimSpace(request.Repository)
	request.RootIdentifier = strings.TrimSpace(request.RootIdentifier)
	if request.Repository == "" || request.RootIdentifier == "" {
		return SwarmReport{}, fmt.Errorf("repository and swarm root identifier are required")
	}
	if request.At.IsZero() {
		return SwarmReport{}, fmt.Errorf("swarm evaluation time is required")
	}
	if request.MaxDepth == 0 {
		request.MaxDepth = DefaultSwarmMaxDepth
	}
	if request.MaxDepth < 1 || request.MaxDepth > MaxSwarmDepth {
		return SwarmReport{}, fmt.Errorf("swarm max depth must be between 1 and %d", MaxSwarmDepth)
	}
	if err := ctx.Err(); err != nil {
		return SwarmReport{}, err
	}
	snapshot, err := a.Source.Load(ctx, request.Repository)
	if err != nil {
		return SwarmReport{}, err
	}
	return a.AnalyzeSnapshot(ctx, snapshot, request)
}

// AnalyzeSnapshot applies swarm structure and readiness analysis to one already
// loaded immutable graph. It never loads another generation.
func (a *SwarmAnalyzer) AnalyzeSnapshot(ctx context.Context, snapshot GraphSnapshot, request SwarmRequest) (SwarmReport, error) {
	if a == nil {
		return SwarmReport{}, fmt.Errorf("swarm analyzer is required")
	}
	request.Repository = strings.TrimSpace(request.Repository)
	request.RootIdentifier = strings.TrimSpace(request.RootIdentifier)
	if request.Repository == "" || request.RootIdentifier == "" {
		return SwarmReport{}, fmt.Errorf("repository and swarm root identifier are required")
	}
	if request.At.IsZero() {
		return SwarmReport{}, fmt.Errorf("swarm evaluation time is required")
	}
	if request.MaxDepth == 0 {
		request.MaxDepth = DefaultSwarmMaxDepth
	}
	if request.MaxDepth < 1 || request.MaxDepth > MaxSwarmDepth {
		return SwarmReport{}, fmt.Errorf("swarm max depth must be between 1 and %d", MaxSwarmDepth)
	}
	if err := ctx.Err(); err != nil {
		return SwarmReport{}, err
	}
	var err error
	snapshot, err = canonicalGraphSnapshot(snapshot)
	if err != nil {
		return SwarmReport{}, err
	}
	if snapshot.Repository != request.Repository {
		return SwarmReport{}, fmt.Errorf("dependency graph repository %q does not match %q", snapshot.Repository, request.Repository)
	}
	policyEngine := Engine{Policies: a.Policies}
	policy, err := policyEngine.resolvePolicy(ctx, request.Repository)
	if err != nil {
		return SwarmReport{}, err
	}
	if snapshot.PolicyRevision != "" && snapshot.PolicyRevision != policy.Revision {
		return SwarmReport{}, fmt.Errorf("snapshot policy revision %q does not match resolved revision %q", snapshot.PolicyRevision, policy.Revision)
	}

	tasks, duplicates := canonicalTasks(snapshot.Tasks)
	rootID, err := resolveSwarmRoot(tasks, request.RootIdentifier)
	if err != nil {
		return SwarmReport{}, err
	}
	root := tasks[rootID]
	if !strings.EqualFold(strings.TrimSpace(root.State.IssueType), "epic") {
		return SwarmReport{}, fmt.Errorf("swarm root %s is not an epic", rootID)
	}
	if root.State.DeletedAt != nil || root.State.ArchivedAt != nil || strings.EqualFold(strings.TrimSpace(root.State.Status), "purged") {
		return SwarmReport{}, fmt.Errorf("swarm root %s is not live", rootID)
	}

	report := SwarmReport{
		Repository: request.Repository, GenerationID: snapshot.GenerationID, SnapshotToken: snapshot.SnapshotToken,
		PolicyRevision: policy.Revision, EvaluatedAt: request.At.UTC(), Completeness: snapshot.Completeness,
		RootTaskID: rootID, Gaps: []ReadinessGap{}, Nodes: []SwarmNode{}, Edges: []SwarmEdge{},
		BoundaryDependencies: []SwarmBoundaryDependency{}, Cycles: []SwarmCycle{}, Waves: []SwarmWave{},
		Readiness: []SwarmNodeReadiness{}, Findings: []SwarmFinding{},
	}
	if snapshot.Completeness != indexstore.CompletenessComplete || snapshot.GenerationID == "" || snapshot.SnapshotToken == "" {
		report.Findings = append(report.Findings, SwarmFinding{Code: "dependency_incomplete", TaskID: rootID,
			Detail: fmt.Sprintf("completeness=%s reason=%s", snapshot.Completeness, snapshot.CompletenessReason)})
	}

	children := make(map[string][]string)
	parentConflicts := make(map[string]string)
	for _, task := range snapshot.Tasks {
		if err := ctx.Err(); err != nil {
			return SwarmReport{}, err
		}
		parent := strings.TrimSpace(task.State.ParentID)
		legacy := strings.TrimSpace(task.State.Epic)
		if parent != "" && legacy != "" && parent != legacy {
			parentConflicts[task.TaskID] = legacy
		}
		if parent == "" {
			parent = legacy
		}
		if parent != "" {
			children[parent] = append(children[parent], task.TaskID)
		}
	}
	for parent := range children {
		sort.Strings(children[parent])
	}

	depths := map[string]int{rootID: 0}
	queue := []string{rootID}
	for len(queue) != 0 {
		if err := ctx.Err(); err != nil {
			return SwarmReport{}, err
		}
		current := queue[0]
		queue = queue[1:]
		for _, childID := range children[current] {
			if _, seen := depths[childID]; seen {
				report.Findings = append(report.Findings, SwarmFinding{Code: "hierarchy_cycle", TaskID: childID, RelatedID: current})
				continue
			}
			depth := depths[current] + 1
			if depth > request.MaxDepth {
				report.Findings = append(report.Findings, SwarmFinding{Code: "hierarchy_depth_exceeded", TaskID: childID, RelatedID: current,
					Detail: fmt.Sprintf("maximum depth %d", request.MaxDepth)})
				continue
			}
			if len(depths) >= MaxSwarmNodes {
				return SwarmReport{}, fmt.Errorf("%w: reached %d nodes", ErrSwarmNodeLimit, MaxSwarmNodes)
			}
			depths[childID] = depth
			queue = append(queue, childID)
		}
	}

	nodeIDs := make([]string, 0, len(depths))
	for id := range depths {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)
	for _, id := range nodeIDs {
		task, found := tasks[id]
		if !found {
			report.Findings = append(report.Findings, SwarmFinding{Code: "missing_node", TaskID: id})
			continue
		}
		if duplicates[id] {
			report.Findings = append(report.Findings, SwarmFinding{Code: "duplicate_task", TaskID: id})
		}
		if legacy, conflicted := parentConflicts[id]; conflicted {
			report.Findings = append(report.Findings, SwarmFinding{Code: "parent_conflict", TaskID: id, RelatedID: legacy})
		}
		parent := strings.TrimSpace(task.State.ParentID)
		if parent == "" {
			parent = strings.TrimSpace(task.State.Epic)
		}
		if id != rootID {
			parentTask, ok := tasks[parent]
			switch {
			case !ok:
				report.Findings = append(report.Findings, SwarmFinding{Code: "missing_parent", TaskID: id, RelatedID: parent})
			case !strings.EqualFold(strings.TrimSpace(parentTask.State.IssueType), "epic"):
				report.Findings = append(report.Findings, SwarmFinding{Code: "parent_not_epic", TaskID: id, RelatedID: parent})
			case parentTask.State.DeletedAt != nil || strings.EqualFold(strings.TrimSpace(parentTask.State.Status), "purged"):
				report.Findings = append(report.Findings, SwarmFinding{Code: "parent_deleted", TaskID: id, RelatedID: parent})
			case parentTask.State.ArchivedAt != nil:
				report.Findings = append(report.Findings, SwarmFinding{Code: "parent_archived", TaskID: id, RelatedID: parent})
			}
		}
		if task.State.DeletedAt != nil || strings.EqualFold(strings.TrimSpace(task.State.Status), "purged") {
			report.Findings = append(report.Findings, SwarmFinding{Code: "deleted_node", TaskID: id})
		}
		if task.State.ArchivedAt != nil {
			report.Findings = append(report.Findings, SwarmFinding{Code: "archived_node", TaskID: id})
		}
		report.Nodes = append(report.Nodes, SwarmNode{TaskID: id, ParentID: parent, Depth: depths[id], IssueType: task.State.IssueType,
			Status: task.State.Status, StatusCategory: task.State.StatusCategory, ProjectionRevision: task.ProjectionRevision})
	}

	assertions := make(map[string][]GraphEdge)
	for _, edge := range snapshot.Edges {
		if edge.Relation != RelationParentChild {
			continue
		}
		target, targetErr := NormalizeTarget(edge.Dependency.Target)
		if targetErr != nil || target.Kind != TargetLocalTask {
			if _, inside := depths[edge.SourceTaskID]; inside {
				report.Findings = append(report.Findings, SwarmFinding{Code: "invalid_parent_assertion", TaskID: edge.SourceTaskID,
					RelatedID: edge.Dependency.Target})
			}
			continue
		}
		assertions[target.TaskID] = append(assertions[target.TaskID], edge)
		if _, sourceInside := depths[edge.SourceTaskID]; sourceInside {
			child, found := tasks[target.TaskID]
			if !found {
				report.Findings = append(report.Findings, SwarmFinding{Code: "missing_assertion_target", TaskID: edge.SourceTaskID, RelatedID: target.TaskID})
			} else if strings.TrimSpace(child.State.ParentID) != edge.SourceTaskID {
				report.Findings = append(report.Findings, SwarmFinding{Code: "parent_assertion_mismatch", TaskID: target.TaskID, RelatedID: edge.SourceTaskID})
			}
		}
	}
	for childID, edges := range assertions {
		if _, inside := depths[childID]; inside && len(edges) > 1 {
			report.Findings = append(report.Findings, SwarmFinding{Code: "multiple_parent_assertions", TaskID: childID,
				Detail: fmt.Sprintf("%d assertions", len(edges))})
		}
	}

	for _, childID := range nodeIDs {
		parentID := strings.TrimSpace(tasks[childID].State.ParentID)
		if parentID == "" {
			parentID = strings.TrimSpace(tasks[childID].State.Epic)
		}
		if _, parentInside := depths[parentID]; parentID == "" || !parentInside {
			continue
		}
		edgeID := indexstore.DigestBytes([]byte(strings.Join([]string{"manifest.parent-child.v1", request.Repository, parentID, childID}, "\x00")))
		if candidates := assertions[childID]; len(candidates) != 0 {
			sort.Slice(candidates, func(i, j int) bool { return candidates[i].Dependency.EdgeID < candidates[j].Dependency.EdgeID })
			edgeID = candidates[0].Dependency.EdgeID
		}
		report.Edges = append(report.Edges, SwarmEdge{EdgeID: edgeID, Kind: "hierarchy", SourceTaskID: parentID,
			TargetTaskID: childID, Relation: RelationParentChild, GateMode: GateNone})
	}

	for _, edge := range snapshot.Edges {
		if err := ctx.Err(); err != nil {
			return SwarmReport{}, err
		}
		if edge.Relation != RelationBlocks {
			continue
		}
		if _, inside := depths[edge.SourceTaskID]; !inside {
			continue
		}
		target, targetErr := NormalizeTarget(edge.Dependency.Target)
		if targetErr != nil {
			report.Findings = append(report.Findings, SwarmFinding{Code: "invalid_block_target", TaskID: edge.SourceTaskID,
				RelatedID: edge.Dependency.Target, Detail: targetErr.Error()})
			continue
		}
		mode, modeErr := NormalizeGateMode(edge.Dependency.GateMode)
		if modeErr != nil {
			report.Findings = append(report.Findings, SwarmFinding{Code: "invalid_gate_mode", TaskID: edge.SourceTaskID,
				RelatedID: edge.Dependency.EdgeID, Detail: modeErr.Error()})
			continue
		}
		if len(report.Edges)+len(report.BoundaryDependencies) >= MaxSwarmEdges {
			return SwarmReport{}, fmt.Errorf("%w: reached %d edges", ErrSwarmEdgeLimit, MaxSwarmEdges)
		}
		if target.Kind == TargetLocalTask {
			if _, targetInside := depths[target.TaskID]; targetInside {
				report.Edges = append(report.Edges, SwarmEdge{EdgeID: edge.Dependency.EdgeID, Kind: "blocks", SourceTaskID: edge.SourceTaskID,
					TargetTaskID: target.TaskID, Relation: RelationBlocks, GateMode: mode})
				continue
			}
		}
		boundary := SwarmBoundaryDependency{EdgeID: edge.Dependency.EdgeID, SourceTaskID: edge.SourceTaskID, Relation: RelationBlocks,
			Target: target.Canonical, TargetKind: target.Kind, GateMode: mode}
		if target.Kind == TargetLocalTask {
			if task, found := tasks[target.TaskID]; found {
				boundary.TargetPresent = true
				boundary.TargetStatusCategory = task.State.StatusCategory
			}
		}
		report.BoundaryDependencies = append(report.BoundaryDependencies, boundary)
	}

	sortSwarmEdges(report.Edges)
	sort.Slice(report.BoundaryDependencies, func(i, j int) bool {
		a, b := report.BoundaryDependencies[i], report.BoundaryDependencies[j]
		if a.SourceTaskID != b.SourceTaskID {
			return a.SourceTaskID < b.SourceTaskID
		}
		if a.Relation != b.Relation {
			return a.Relation < b.Relation
		}
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		return a.EdgeID < b.EdgeID
	})

	report.HierarchyDigest, err = swarmHierarchyDigest(report.RootTaskID, report.Nodes, report.Edges)
	if err != nil {
		return SwarmReport{}, err
	}
	scheduling := schedulingGraph(nodeIDs, report.Edges)
	report.Connected = swarmConnected(rootID, nodeIDs, report.Edges)
	if !report.Connected {
		report.Findings = append(report.Findings, SwarmFinding{Code: "disconnected", TaskID: rootID})
	}
	report.Cycles = swarmCycles(ctx, scheduling, nodeIDs)
	if err := ctx.Err(); err != nil {
		return SwarmReport{}, err
	}

	readinessEngine := Engine{Policies: fixedSwarmPolicy{policy: policy}, Claims: a.Claims, GateResolvers: a.GateResolvers}
	readiness, err := readinessEngine.evaluateSnapshot(ctx, snapshot, ReadinessRequest{
		Repository: request.Repository, At: request.At.UTC(), TaskIDs: append([]string(nil), nodeIDs...),
	})
	if err != nil {
		return SwarmReport{}, err
	}
	report.GenerationID, report.SnapshotToken, report.PolicyRevision = readiness.GenerationID, readiness.SnapshotToken, readiness.PolicyRevision
	report.Completeness, report.Gaps = readiness.Completeness, append([]ReadinessGap(nil), readiness.Gaps...)
	report.Readiness = swarmReadiness(nodeIDs, readiness)
	if len(report.Cycles) == 0 {
		report.Waves = swarmWaves(nodeIDs, scheduling, tasks, policy, report.Readiness)
	}
	sort.Slice(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.TaskID != b.TaskID {
			return a.TaskID < b.TaskID
		}
		if a.RelatedID != b.RelatedID {
			return a.RelatedID < b.RelatedID
		}
		return a.Detail < b.Detail
	})
	report.Valid = report.Connected && len(report.Cycles) == 0 && len(report.Findings) == 0 &&
		report.Completeness == indexstore.CompletenessComplete && report.GenerationID != "" && report.SnapshotToken != ""
	return report, nil
}

func resolveSwarmRoot(tasks map[string]GraphTask, identifier string) (string, error) {
	if _, found := tasks[identifier]; found {
		return identifier, nil
	}
	finalMatches, genericMatches := make([]string, 0), make([]string, 0)
	for id, task := range tasks {
		for _, alias := range task.State.Aliases {
			if strings.TrimSpace(alias) == identifier {
				genericMatches = append(genericMatches, id)
				break
			}
		}
		if task.State.Metadata != nil && strings.TrimSpace(task.State.Metadata[protocol.DisplayAliasMetadataKey]) == identifier {
			finalMatches = append(finalMatches, id)
		}
	}
	sort.Strings(finalMatches)
	sort.Strings(genericMatches)
	if len(finalMatches) == 1 {
		return finalMatches[0], nil
	}
	if len(finalMatches) > 1 {
		return "", fmt.Errorf("%w: swarm final alias %s resolves to %s", indexstore.ErrIntegrityViolation, identifier, strings.Join(finalMatches, ","))
	}
	switch len(genericMatches) {
	case 0:
		return "", fmt.Errorf("%w: swarm root %s", indexstore.ErrRevisionNotFound, identifier)
	case 1:
		return genericMatches[0], nil
	default:
		return "", fmt.Errorf("%w: swarm alias %s resolves to %s", indexstore.ErrIntegrityViolation, identifier, strings.Join(genericMatches, ","))
	}
}

func sortSwarmEdges(edges []SwarmEdge) {
	sort.Slice(edges, func(i, j int) bool {
		a, b := edges[i], edges[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.SourceTaskID != b.SourceTaskID {
			return a.SourceTaskID < b.SourceTaskID
		}
		if a.TargetTaskID != b.TargetTaskID {
			return a.TargetTaskID < b.TargetTaskID
		}
		return a.EdgeID < b.EdgeID
	})
}

func swarmHierarchyDigest(root string, nodes []SwarmNode, edges []SwarmEdge) (string, error) {
	hierarchy := make([]SwarmEdge, 0)
	for _, edge := range edges {
		if edge.Kind == "hierarchy" {
			hierarchy = append(hierarchy, edge)
		}
	}
	body, err := json.Marshal(struct {
		Root  string      `json:"root"`
		Nodes []SwarmNode `json:"nodes"`
		Edges []SwarmEdge `json:"edges"`
	}{Root: root, Nodes: nodes, Edges: hierarchy})
	if err != nil {
		return "", err
	}
	canonical, err := indexstore.CanonicalJSON(body)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(canonical), nil
}

func schedulingGraph(nodeIDs []string, edges []SwarmEdge) adjacency {
	graph := adjacency{}
	for _, id := range nodeIDs {
		graph[id] = map[string]struct{}{}
	}
	for _, edge := range edges {
		switch edge.Kind {
		case "hierarchy":
			graph.add(edge.TargetTaskID, edge.SourceTaskID)
		case "blocks":
			graph.add(edge.TargetTaskID, edge.SourceTaskID)
		}
	}
	return graph
}

func swarmConnected(root string, nodeIDs []string, edges []SwarmEdge) bool {
	undirected := adjacency{}
	for _, id := range nodeIDs {
		undirected[id] = map[string]struct{}{}
	}
	for _, edge := range edges {
		undirected.add(edge.SourceTaskID, edge.TargetTaskID)
		undirected.add(edge.TargetTaskID, edge.SourceTaskID)
	}
	seen := map[string]struct{}{root: {}}
	queue := []string{root}
	for len(queue) != 0 {
		current := queue[0]
		queue = queue[1:]
		for _, next := range sortedNeighbors(undirected[current]) {
			if _, found := seen[next]; found {
				continue
			}
			seen[next] = struct{}{}
			queue = append(queue, next)
		}
	}
	return len(seen) == len(nodeIDs)
}

func swarmCycles(ctx context.Context, graph adjacency, vertices []string) []SwarmCycle {
	index := 0
	indices, lowlink := map[string]int{}, map[string]int{}
	onStack := map[string]bool{}
	stack := make([]string, 0)
	components := make([][]string, 0)
	var visit func(string)
	canceled := false
	visit = func(vertex string) {
		if canceled {
			return
		}
		if ctx.Err() != nil {
			canceled = true
			return
		}
		indices[vertex], lowlink[vertex] = index, index
		index++
		stack = append(stack, vertex)
		onStack[vertex] = true
		for _, next := range sortedNeighbors(graph[vertex]) {
			if _, found := indices[next]; !found {
				visit(next)
				if canceled {
					return
				}
				if lowlink[next] < lowlink[vertex] {
					lowlink[vertex] = lowlink[next]
				}
			} else if onStack[next] && indices[next] < lowlink[vertex] {
				lowlink[vertex] = indices[next]
			}
		}
		if lowlink[vertex] != indices[vertex] {
			return
		}
		component := []string{}
		for {
			last := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[last] = false
			component = append(component, last)
			if last == vertex {
				break
			}
		}
		sort.Strings(component)
		components = append(components, component)
	}
	for _, vertex := range vertices {
		if _, found := indices[vertex]; !found {
			visit(vertex)
			if canceled {
				return []SwarmCycle{}
			}
		}
	}
	cycles := make([]SwarmCycle, 0)
	for _, component := range components {
		cyclic := len(component) > 1
		if len(component) == 1 {
			_, cyclic = graph[component[0]][component[0]]
		}
		if !cyclic {
			continue
		}
		cycles = append(cycles, SwarmCycle{Nodes: append([]string(nil), component...), Path: representativeCycle(graph, component)})
	}
	sort.Slice(cycles, func(i, j int) bool {
		return strings.Join(cycles[i].Nodes, "\x00") < strings.Join(cycles[j].Nodes, "\x00")
	})
	return cycles
}

func representativeCycle(graph adjacency, component []string) []string {
	anchor := component[0]
	if _, self := graph[anchor][anchor]; self {
		return []string{anchor, anchor}
	}
	inside := make(map[string]struct{}, len(component))
	for _, id := range component {
		inside[id] = struct{}{}
	}
	reverse := adjacency{}
	for _, source := range component {
		reverse[source] = map[string]struct{}{}
		for target := range graph[source] {
			if _, ok := inside[target]; ok {
				reverse.add(target, source)
			}
		}
	}
	distance := map[string]int{anchor: 0}
	queue := []string{anchor}
	for len(queue) != 0 {
		current := queue[0]
		queue = queue[1:]
		for _, previous := range sortedNeighbors(reverse[current]) {
			if _, found := distance[previous]; found {
				continue
			}
			distance[previous] = distance[current] + 1
			queue = append(queue, previous)
		}
	}
	first := ""
	best := int(^uint(0) >> 1)
	for _, next := range sortedNeighbors(graph[anchor]) {
		if _, ok := inside[next]; !ok {
			continue
		}
		if d, ok := distance[next]; ok && d < best {
			first, best = next, d
		}
	}
	if first == "" {
		return []string{anchor}
	}
	path := []string{anchor, first}
	current := first
	for current != anchor {
		candidates := sortedNeighbors(graph[current])
		nextValue := ""
		for _, next := range candidates {
			if _, ok := inside[next]; !ok {
				continue
			}
			if distance[next] == distance[current]-1 {
				nextValue = next
				break
			}
		}
		if nextValue == "" {
			break
		}
		path = append(path, nextValue)
		current = nextValue
	}
	return path
}

func swarmReadiness(nodeIDs []string, result ReadinessResult) []SwarmNodeReadiness {
	byID := make(map[string]*SwarmNodeReadiness, len(nodeIDs))
	out := make([]SwarmNodeReadiness, len(nodeIDs))
	for i, id := range nodeIDs {
		out[i] = SwarmNodeReadiness{TaskID: id, Exclusions: []ExclusionReason{}, Advisories: []ExclusionReason{}}
		byID[id] = &out[i]
	}
	for _, ready := range result.Ready {
		if value := byID[ready.TaskID]; value != nil {
			value.Ready = true
		}
	}
	for _, excluded := range result.Excluded {
		if value := byID[excluded.TaskID]; value != nil {
			value.Exclusions = append([]ExclusionReason(nil), excluded.Reasons...)
		}
	}
	for _, advisory := range result.Advisories {
		if value := byID[advisory.TaskID]; value != nil {
			value.Advisories = append([]ExclusionReason(nil), advisory.Reasons...)
		}
	}
	return out
}

func swarmWaves(nodeIDs []string, graph adjacency, tasks map[string]GraphTask, policy Policy, readiness []SwarmNodeReadiness) []SwarmWave {
	outstanding := adjacency{}
	indegree := make(map[string]int, len(nodeIDs))
	for _, id := range nodeIDs {
		outstanding[id], indegree[id] = map[string]struct{}{}, 0
	}
	for _, source := range nodeIDs {
		if schedulingPrerequisiteSatisfied(tasks[source], policy) {
			continue
		}
		for target := range graph[source] {
			if _, exists := outstanding[source][target]; exists {
				continue
			}
			outstanding[source][target] = struct{}{}
			indegree[target]++
		}
	}
	readySet := make(map[string]bool, len(readiness))
	for _, value := range readiness {
		readySet[value.TaskID] = value.Ready
	}
	frontier := make([]string, 0)
	for _, id := range nodeIDs {
		if indegree[id] == 0 {
			frontier = append(frontier, id)
		}
	}
	processed := 0
	waves := make([]SwarmWave, 0)
	for len(frontier) != 0 {
		layer := append([]string(nil), frontier...)
		admitted := make([]string, 0)
		for _, id := range layer {
			if readySet[id] {
				admitted = append(admitted, id)
			}
		}
		waves = append(waves, SwarmWave{Index: len(waves), TaskIDs: layer, ReadyTaskIDs: admitted})
		next := make([]string, 0)
		for _, id := range frontier {
			processed++
			for target := range outstanding[id] {
				indegree[target]--
				if indegree[target] == 0 {
					next = append(next, target)
				}
			}
		}
		sort.Strings(next)
		frontier = next
	}
	if processed != len(nodeIDs) {
		return []SwarmWave{}
	}
	return waves
}

func schedulingPrerequisiteSatisfied(task GraphTask, policy Policy) bool {
	if task.State.DeletedAt != nil || task.State.ArchivedAt != nil {
		return false
	}
	switch task.State.StatusCategory {
	case protocol.StatusCompleted:
		return true
	case protocol.StatusCanceled:
		return policy.CanceledTargetSatisfies
	default:
		return false
	}
}
