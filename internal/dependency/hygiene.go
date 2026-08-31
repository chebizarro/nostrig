package dependency

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// HygieneRequest selects one repository graph for a full deterministic check.
type HygieneRequest struct {
	Repository string `json:"repository"`
}

// HygieneFinding describes one graph defect. Tasks are sorted and owned.
type HygieneFinding struct {
	Code         string                  `json:"code"`
	EdgeID       string                  `json:"edge_id,omitempty"`
	Relation     Relation                `json:"relation,omitempty"`
	Tasks        []string                `json:"tasks,omitempty"`
	Detail       string                  `json:"detail,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
}

// HygieneReport never treats an incomplete snapshot as clean.
type HygieneReport struct {
	SnapshotToken string                  `json:"snapshot_token"`
	Completeness  indexstore.Completeness `json:"completeness"`
	Clean         bool                    `json:"clean"`
	Findings      []HygieneFinding        `json:"findings"`
}

// CheckHygiene inspects even incomplete snapshots, validates all edge shapes,
// and finds every SCC formed by policy-declared acyclic local relations.
func (v *Validator) CheckHygiene(ctx context.Context, request HygieneRequest) (HygieneReport, error) {
	snapshot, policy, err := v.load(ctx, request.Repository, false)
	if err != nil {
		return HygieneReport{}, err
	}
	return checkHygieneSnapshot(snapshot, policy), nil
}

// CheckHygieneSnapshot applies exactly the CheckHygiene rules to a graph the
// caller already holds, without loading a second one. Read-only consumers that
// must compose graph findings with other proven facts use it so the findings
// and the evidence token they are reported against describe the same graph.
func (v *Validator) CheckHygieneSnapshot(ctx context.Context, snapshot GraphSnapshot) (HygieneReport, error) {
	if v == nil || v.Policies == nil {
		return HygieneReport{}, ErrPolicyUnresolved
	}
	repository := strings.TrimSpace(snapshot.Repository)
	if repository == "" {
		return HygieneReport{}, fmt.Errorf("dependency repository is required")
	}
	policy, err := v.Policies.ResolveDependencyPolicy(ctx, repository)
	if err != nil {
		return HygieneReport{}, err
	}
	if policy.Repository != repository {
		return HygieneReport{}, fmt.Errorf("dependency policy repository %q does not match %q", policy.Repository, repository)
	}
	return checkHygieneSnapshot(snapshot, policy), nil
}

func checkHygieneSnapshot(snapshot GraphSnapshot, policy Policy) HygieneReport {
	report := HygieneReport{SnapshotToken: snapshot.SnapshotToken, Completeness: snapshot.Completeness, Findings: []HygieneFinding{}}
	if snapshot.Completeness != indexstore.CompletenessComplete {
		report.Findings = append(report.Findings, HygieneFinding{
			Code: "snapshot_incomplete", Detail: string(snapshot.CompletenessReason), Completeness: snapshot.Completeness,
		})
	}
	tasks := make(map[string]struct{}, len(snapshot.Tasks))
	graph := adjacency{}
	for _, task := range snapshot.Tasks {
		tasks[task.TaskID] = struct{}{}
		graph.add(task.TaskID, task.TaskID)
		delete(graph[task.TaskID], task.TaskID)
	}
	for _, edge := range snapshot.Edges {
		finding := func(code, detail string) {
			report.Findings = append(report.Findings, HygieneFinding{
				Code: code, EdgeID: edge.Dependency.EdgeID, Relation: edge.Relation,
				Tasks: []string{edge.SourceTaskID}, Detail: detail, Completeness: snapshot.Completeness,
			})
		}
		relation, relErr := NormalizeRelation(edge.Dependency.Type)
		if relErr != nil {
			finding("unknown_relation", relErr.Error())
			continue
		}
		rule, ok := policy.Rule(relation)
		if !ok {
			finding("unknown_policy_relation", fmt.Sprintf("policy has no rule for %s", relation))
			continue
		}
		target, targetErr := NormalizeTarget(edge.Dependency.Target)
		if targetErr != nil {
			finding("malformed_target", targetErr.Error())
			continue
		}
		gate, gateErr := NormalizeGateMode(edge.Dependency.GateMode)
		if gateErr != nil || !gateAllowed(rule, gate) {
			detail := fmt.Sprintf("gate mode %q is not allowed", edge.Dependency.GateMode)
			if gateErr != nil {
				detail = gateErr.Error()
			}
			finding("invalid_gate", detail)
			continue
		}
		if target.Kind == TargetLocalTask {
			if _, found := tasks[target.TaskID]; !found {
				finding("missing_local_target", target.TaskID)
			}
			if rule.Acyclic {
				graph.add(edge.SourceTaskID, target.TaskID)
			}
		}
	}
	for _, component := range stronglyConnected(graph) {
		if len(component) == 1 {
			vertex := component[0]
			if _, self := graph[vertex][vertex]; !self {
				continue
			}
		}
		report.Findings = append(report.Findings, HygieneFinding{
			Code: "dependency_cycle", Tasks: append([]string(nil), component...), Completeness: snapshot.Completeness,
		})
	}
	sort.Slice(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.EdgeID != b.EdgeID {
			return a.EdgeID < b.EdgeID
		}
		if joined(a.Tasks) != joined(b.Tasks) {
			return joined(a.Tasks) < joined(b.Tasks)
		}
		if a.Relation != b.Relation {
			return a.Relation < b.Relation
		}
		return a.Detail < b.Detail
	})
	report.Clean = snapshot.Completeness == indexstore.CompletenessComplete && len(report.Findings) == 0
	return report
}

func joined(values []string) string {
	result := ""
	for _, value := range values {
		result += "\x00" + value
	}
	return result
}

// stronglyConnected is deterministic Tarjan traversal over sorted vertices and
// neighbors. Components and the returned collection are canonically ordered.
func stronglyConnected(graph adjacency) [][]string {
	verticesMap := map[string]struct{}{}
	for source, targets := range graph {
		verticesMap[source] = struct{}{}
		for target := range targets {
			verticesMap[target] = struct{}{}
		}
	}
	vertices := make([]string, 0, len(verticesMap))
	for vertex := range verticesMap {
		vertices = append(vertices, vertex)
	}
	sort.Strings(vertices)
	index := 0
	indices, low := map[string]int{}, map[string]int{}
	onStack := map[string]bool{}
	stack := []string{}
	components := [][]string{}
	var visit func(string)
	visit = func(vertex string) {
		indices[vertex], low[vertex] = index, index
		index++
		stack = append(stack, vertex)
		onStack[vertex] = true
		for _, neighbor := range sortedNeighbors(graph[vertex]) {
			neighborIndex, visited := indices[neighbor]
			if !visited {
				visit(neighbor)
				if low[neighbor] < low[vertex] {
					low[vertex] = low[neighbor]
				}
			} else if onStack[neighbor] && neighborIndex < low[vertex] {
				low[vertex] = neighborIndex
			}
		}
		if low[vertex] != indices[vertex] {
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
		if _, visited := indices[vertex]; !visited {
			visit(vertex)
		}
	}
	sort.Slice(components, func(i, j int) bool { return joined(components[i]) < joined(components[j]) })
	return components
}
