package dependency

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ErrTaskNotInSnapshot means the requested root is absent from the loaded
// generation. It is distinct from an empty tree: the caller asked about a task
// this graph does not contain.
var ErrTaskNotInSnapshot = errors.New("task is not present in the dependency snapshot")

// Bounds for tree inspection. They exist so a pathological graph produces a
// qualified, truncated report instead of an unbounded traversal.
const (
	DefaultInspectMaxDepth = 8
	MaxInspectDepth        = 32
	DefaultInspectMaxNodes = 2000
	MaxInspectNodes        = 20000
)

// TreeDirection selects which way edges are followed from the root.
type TreeDirection string

const (
	// TreeDependencies follows edges away from the root: what the root waits on.
	TreeDependencies TreeDirection = "dependencies"
	// TreeDependents follows edges toward the root: what waits on the root.
	TreeDependents TreeDirection = "dependents"
	// TreeBoth follows edges in both directions.
	TreeBoth TreeDirection = "both"
)

// TreeRequest bounds one inspection. Zero values select the defaults above.
type TreeRequest struct {
	RootTaskID string        `json:"root_task_id"`
	Direction  TreeDirection `json:"direction,omitempty"`
	MaxDepth   int           `json:"max_depth,omitempty"`
	MaxNodes   int           `json:"max_nodes,omitempty"`
	// AcyclicOnly restricts traversal to relations the policy declares acyclic.
	// Informational relations are otherwise included and marked on the edge.
	AcyclicOnly bool `json:"acyclic_only,omitempty"`
}

// TreeNode is one reachable task. Boundary marks a node whose own edges were
// not expanded because a bound was reached, so a consumer can tell "leaf" from
// "not explored".
type TreeNode struct {
	TaskID         string                  `json:"task_id"`
	Depth          int                     `json:"depth"`
	Path           []string                `json:"path"`
	Status         string                  `json:"status,omitempty"`
	StatusCategory protocol.StatusCategory `json:"status_category,omitempty"`
	Priority       *int32                  `json:"priority,omitempty"`
	Title          string                  `json:"title,omitempty"`
	Boundary       bool                    `json:"boundary"`
	// Missing marks a referenced task that is not present in the snapshot.
	Missing bool `json:"missing"`
}

// TreeEdge is one traversed edge, reported with its stable edge identity.
type TreeEdge struct {
	EdgeID     string     `json:"edge_id"`
	Source     string     `json:"source"`
	Target     string     `json:"target"`
	Relation   Relation   `json:"relation"`
	TargetKind TargetKind `json:"target_kind"`
	Depth      int        `json:"depth"`
	Acyclic    bool       `json:"acyclic"`
}

// TreeReport is bound to exactly the snapshot it was computed from. A truncated
// or incomplete report is never presented as a whole graph.
type TreeReport struct {
	Repository     string                  `json:"repository"`
	GenerationID   string                  `json:"generation_id"`
	SnapshotToken  string                  `json:"snapshot_token"`
	PolicyRevision string                  `json:"policy_revision,omitempty"`
	Completeness   indexstore.Completeness `json:"completeness"`
	Root           string                  `json:"root"`
	Direction      TreeDirection           `json:"direction"`
	MaxDepth       int                     `json:"max_depth"`
	MaxNodes       int                     `json:"max_nodes"`
	Nodes          []TreeNode              `json:"nodes"`
	Edges          []TreeEdge              `json:"edges"`
	Gaps           []GraphGap              `json:"gaps"`
	Truncated      bool                    `json:"truncated"`
	// TruncationReason is empty unless Truncated is true.
	TruncationReason string `json:"truncation_reason,omitempty"`
}

// InspectTree performs a deterministic bounded traversal from one root over a
// snapshot the caller already holds.
//
// It loads nothing: the caller owns generation selection, so a tree can never
// mix two generations. Traversal visits sorted neighbors at each depth, so the
// same snapshot always yields byte-identical output regardless of the order
// tasks and edges were inserted.
func InspectTree(snapshot GraphSnapshot, policy Policy, request TreeRequest) (TreeReport, error) {
	root := strings.TrimSpace(request.RootTaskID)
	if root == "" {
		return TreeReport{}, fmt.Errorf("dependency tree root task ID is required")
	}
	direction := request.Direction
	switch direction {
	case "":
		direction = TreeDependencies
	case TreeDependencies, TreeDependents, TreeBoth:
	default:
		return TreeReport{}, fmt.Errorf("invalid dependency tree direction %q", direction)
	}
	maxDepth := boundedValue(request.MaxDepth, DefaultInspectMaxDepth, MaxInspectDepth)
	maxNodes := boundedValue(request.MaxNodes, DefaultInspectMaxNodes, MaxInspectNodes)

	tasks := make(map[string]GraphTask, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		tasks[task.TaskID] = task
	}
	report := TreeReport{
		Repository: snapshot.Repository, GenerationID: snapshot.GenerationID,
		SnapshotToken: snapshot.SnapshotToken, PolicyRevision: snapshot.PolicyRevision,
		Completeness: snapshot.Completeness, Root: root, Direction: direction,
		MaxDepth: maxDepth, MaxNodes: maxNodes,
		Nodes: []TreeNode{}, Edges: []TreeEdge{}, Gaps: append([]GraphGap(nil), snapshot.Gaps...),
	}
	if _, found := tasks[root]; !found {
		return TreeReport{}, fmt.Errorf("%w: %s", ErrTaskNotInSnapshot, root)
	}

	outgoing, incoming := indexTreeEdges(snapshot, policy, request.AcyclicOnly)

	type queued struct {
		taskID string
		depth  int
		path   []string
	}
	visited := map[string]bool{root: true}
	emittedEdges := map[string]bool{}
	queue := []queued{{taskID: root, depth: 0, path: []string{root}}}
	report.Nodes = append(report.Nodes, treeNode(tasks, root, 0, []string{root}, false))

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]

		if current.depth >= maxDepth {
			markBoundary(&report, current.taskID, "max_depth")
			continue
		}
		for _, edge := range neighborEdges(outgoing, incoming, direction, current.taskID) {
			// Follow the endpoint that is not the node being expanded. A self
			// loop resolves to the same node and is skipped by the visited check.
			next := edge.Target
			if edge.Target == current.taskID {
				next = edge.Source
			}
			if !emittedEdges[edge.EdgeID] {
				emittedEdges[edge.EdgeID] = true
				traversed := edge
				traversed.Depth = current.depth + 1
				report.Edges = append(report.Edges, traversed)
			}
			if visited[next] {
				continue
			}
			if len(report.Nodes) >= maxNodes {
				markBoundary(&report, current.taskID, "max_nodes")
				break
			}
			visited[next] = true
			path := append(append([]string(nil), current.path...), next)
			_, present := tasks[next]
			report.Nodes = append(report.Nodes, treeNode(tasks, next, current.depth+1, path, !present))
			if present {
				queue = append(queue, queued{taskID: next, depth: current.depth + 1, path: path})
			}
		}
	}

	sort.SliceStable(report.Nodes, func(i, j int) bool {
		if report.Nodes[i].Depth != report.Nodes[j].Depth {
			return report.Nodes[i].Depth < report.Nodes[j].Depth
		}
		return report.Nodes[i].TaskID < report.Nodes[j].TaskID
	})
	sort.SliceStable(report.Edges, func(i, j int) bool {
		if report.Edges[i].Depth != report.Edges[j].Depth {
			return report.Edges[i].Depth < report.Edges[j].Depth
		}
		if report.Edges[i].Source != report.Edges[j].Source {
			return report.Edges[i].Source < report.Edges[j].Source
		}
		if report.Edges[i].Target != report.Edges[j].Target {
			return report.Edges[i].Target < report.Edges[j].Target
		}
		return report.Edges[i].EdgeID < report.Edges[j].EdgeID
	})
	if snapshot.Completeness != indexstore.CompletenessComplete && !report.Truncated {
		report.Truncated = true
		report.TruncationReason = string(snapshot.CompletenessReason)
		if report.TruncationReason == "" {
			report.TruncationReason = "snapshot_incomplete"
		}
	}
	return report, nil
}

// Cycle is one policy-forbidden strongly connected component.
type Cycle struct {
	Tasks []string `json:"tasks"`
}

// CycleReport carries the cycles plus the evidence they were proven against.
type CycleReport struct {
	Repository     string                  `json:"repository"`
	GenerationID   string                  `json:"generation_id"`
	SnapshotToken  string                  `json:"snapshot_token"`
	PolicyRevision string                  `json:"policy_revision,omitempty"`
	Completeness   indexstore.Completeness `json:"completeness"`
	Cycles         []Cycle                 `json:"cycles"`
	Gaps           []GraphGap              `json:"gaps"`
}

// FindCycles reports every cycle formed by relations the policy declares
// acyclic.
//
// It delegates to the same snapshot check the validator uses, so cycle
// semantics exist in exactly one place: an informational relation can never
// become a cycle here without also becoming one for hygiene and mutation
// validation.
func FindCycles(snapshot GraphSnapshot, policy Policy) CycleReport {
	report := checkHygieneSnapshot(snapshot, policy)
	cycles := make([]Cycle, 0, len(report.Findings))
	for _, finding := range report.Findings {
		if finding.Code != "dependency_cycle" {
			continue
		}
		cycles = append(cycles, Cycle{Tasks: append([]string(nil), finding.Tasks...)})
	}
	return CycleReport{
		Repository: snapshot.Repository, GenerationID: snapshot.GenerationID,
		SnapshotToken: snapshot.SnapshotToken, PolicyRevision: snapshot.PolicyRevision,
		Completeness: snapshot.Completeness, Cycles: cycles,
		Gaps: append([]GraphGap(nil), snapshot.Gaps...),
	}
}

func indexTreeEdges(snapshot GraphSnapshot, policy Policy, acyclicOnly bool) (outgoing, incoming map[string][]TreeEdge) {
	outgoing, incoming = map[string][]TreeEdge{}, map[string][]TreeEdge{}
	for _, edge := range snapshot.Edges {
		if edge.TargetKind != TargetLocalTask {
			continue
		}
		rule, ok := policy.Rule(edge.Relation)
		if !ok {
			continue
		}
		if acyclicOnly && !rule.Acyclic {
			continue
		}
		tree := TreeEdge{
			EdgeID: edge.Dependency.EdgeID, Source: edge.SourceTaskID, Target: edge.Dependency.Target,
			Relation: edge.Relation, TargetKind: edge.TargetKind, Acyclic: rule.Acyclic,
		}
		outgoing[tree.Source] = append(outgoing[tree.Source], tree)
		incoming[tree.Target] = append(incoming[tree.Target], tree)
	}
	for _, index := range []map[string][]TreeEdge{outgoing, incoming} {
		for key := range index {
			edges := index[key]
			sort.SliceStable(edges, func(i, j int) bool {
				if edges[i].Target != edges[j].Target {
					return edges[i].Target < edges[j].Target
				}
				if edges[i].Source != edges[j].Source {
					return edges[i].Source < edges[j].Source
				}
				return edges[i].EdgeID < edges[j].EdgeID
			})
			index[key] = edges
		}
	}
	return outgoing, incoming
}

func neighborEdges(outgoing, incoming map[string][]TreeEdge, direction TreeDirection, taskID string) []TreeEdge {
	switch direction {
	case TreeDependents:
		return incoming[taskID]
	case TreeBoth:
		combined := append(append([]TreeEdge(nil), outgoing[taskID]...), incoming[taskID]...)
		sort.SliceStable(combined, func(i, j int) bool { return combined[i].EdgeID < combined[j].EdgeID })
		return combined
	default:
		return outgoing[taskID]
	}
}

func treeNode(tasks map[string]GraphTask, taskID string, depth int, path []string, missing bool) TreeNode {
	node := TreeNode{TaskID: taskID, Depth: depth, Path: append([]string(nil), path...), Missing: missing}
	if task, ok := tasks[taskID]; ok {
		node.Status = task.State.Status
		node.StatusCategory = task.State.StatusCategory
		node.Priority = task.State.Priority
		node.Title = task.State.Title
	}
	return node
}

func markBoundary(report *TreeReport, taskID, reason string) {
	for index := range report.Nodes {
		if report.Nodes[index].TaskID == taskID {
			report.Nodes[index].Boundary = true
			break
		}
	}
	report.Truncated = true
	if report.TruncationReason == "" {
		report.TruncationReason = reason
	}
}

func boundedValue(requested, fallback, maximum int) int {
	if requested <= 0 {
		requested = fallback
	}
	if requested > maximum {
		return maximum
	}
	return requested
}
