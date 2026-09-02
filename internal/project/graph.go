package project

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Project graph bounds. They deliberately reuse the task hierarchy's numbers:
// a reader holding both graphs should not have to remember two different
// ceilings, and neither graph is allowed to grow without a stated limit.
const (
	MaxGraphDepth = indexstore.MaxHierarchyDepth
	MaxGraphNodes = indexstore.MaxHierarchyNodes
	// MaxGraphTasks bounds how many task projections one snapshot will read for
	// membership. Exceeding it qualifies the snapshot rather than silently
	// rolling up a prefix of the repository.
	MaxGraphTasks = 50_000
	// graphTaskPage is the read page size for task membership.
	graphTaskPage = 500
)

// GraphNode is one project in the snapshot together with the state a graph
// answer needs about it.
type GraphNode struct {
	Coordinate string                  `json:"coordinate"`
	Variant    protocol.ProjectVariant `json:"variant"`
	Project    protocol.ProjectV1      `json:"project"`
	EventID    string                  `json:"event_id"`
	// Health is the effective health: the fold's winner, or the signed seed.
	Health       protocol.ProjectHealth  `json:"health"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	// Depth is the distance from this node's hierarchy root, zero for a root.
	Depth int `json:"depth"`
}

// GraphEdgeKind distinguishes the two independent project relations. They are
// separate because they mean different things and are checked for cycles
// separately: a parent places a project, a dependency sequences it.
type GraphEdgeKind string

const (
	GraphEdgeParent     GraphEdgeKind = "parent"
	GraphEdgeDependency GraphEdgeKind = "dependency"
)

// GraphEdge is one directed relation. For a parent edge, From is the child; for
// a dependency edge, From depends on To.
type GraphEdge struct {
	Kind GraphEdgeKind `json:"kind"`
	From string        `json:"from"`
	To   string        `json:"to"`
}

// GraphGap is one reason a graph answer is not authoritative. Gaps are values
// rather than errors because a partial graph is still worth showing, as long as
// no reader can mistake it for a complete one.
type GraphGap struct {
	Kind       GraphEdgeKind         `json:"kind,omitempty"`
	Coordinate string                `json:"coordinate,omitempty"`
	Reference  string                `json:"reference,omitempty"`
	Reason     indexstore.ReasonCode `json:"reason"`
	Detail     string                `json:"detail,omitempty"`
}

// GraphProof is the evidence one snapshot rests on.
type GraphProof struct {
	Generation   string                  `json:"generation,omitempty"`
	NodeCount    int                     `json:"node_count"`
	TaskCount    int                     `json:"task_count"`
	MaximumDepth int                     `json:"maximum_depth"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	// Authoritative is true only when the graph, its health folds, and the
	// relay coverage the membership rests on are all settled. A caller that
	// must not act on partial data reads this and nothing else.
	Authoritative bool `json:"authoritative"`
}

// GraphSnapshot is one transaction-consistent view of a repository's project
// graph and the task membership that hangs off it.
type GraphSnapshot struct {
	Repository string               `json:"repository"`
	Nodes      map[string]GraphNode `json:"nodes"`
	// Children maps a parent coordinate to its direct children, sorted.
	Children map[string][]string `json:"children"`
	// DependsOn maps a project to what it waits for; Blocking is the derived
	// reverse view, computed here so the two can never disagree.
	DependsOn map[string][]string `json:"depends_on"`
	Blocking  map[string][]string `json:"blocking"`
	// Members maps a project coordinate to the tasks that named it.
	Members map[string][]GraphTask `json:"members"`
	Gaps    []GraphGap             `json:"gaps"`
	Proof   GraphProof             `json:"proof"`
}

// GraphTask is the task state a rollup counts. It is flattened here so a rollup
// never has to decode a checkpoint.
type GraphTask struct {
	TaskID         string                  `json:"task_id"`
	StatusCategory protocol.StatusCategory `json:"status_category"`
	Deleted        bool                    `json:"deleted"`
	Archived       bool                    `json:"archived"`
	Completeness   indexstore.Completeness `json:"completeness"`
}

// GraphInput is everything BuildGraph reduces. Separating the read from the
// reduction is what lets the graph rules be exercised exhaustively without a
// database.
type GraphInput struct {
	Repository string
	Generation string
	Projects   []indexstore.ProjectRecord
	Health     map[string]indexstore.ProjectHealthProjectionRecord
	Tasks      []GraphTaskMembership
	// CoverageIncomplete reports that the relay evidence the membership rests
	// on has not settled. It qualifies the whole snapshot.
	CoverageIncomplete bool
	CoverageReason     indexstore.ReasonCode
	// Truncated reports that a bound was hit while reading.
	Truncated       bool
	TruncatedDetail string
}

// GraphTaskMembership is one task and the projects it named.
type GraphTaskMembership struct {
	Task     GraphTask
	Projects []string
}

// SnapshotSource produces one graph input.
type SnapshotSource interface {
	Snapshot(ctx context.Context, repository string) (GraphInput, error)
}

// BuildGraph reduces one input into a snapshot, enforcing every rule the
// coordinate namespace could not decide on its own.
//
// Three rules become decidable only here, because they need the referenced
// project's own projected variant rather than its coordinate:
//   - a project's parent is never a milestone;
//   - a milestone has no project-family children;
//   - a parent must belong to the same repository, which the contract already
//     checks, and to a project this workspace has actually observed.
//
// A violation qualifies the offending edge rather than dropping it: an edge
// silently removed would make a project look like a root, and a reader would
// have no way to tell that from a project that genuinely has no parent.
func BuildGraph(input GraphInput) GraphSnapshot {
	snapshot := GraphSnapshot{
		Repository: input.Repository,
		Nodes:      make(map[string]GraphNode, len(input.Projects)),
		Children:   map[string][]string{},
		DependsOn:  map[string][]string{},
		Blocking:   map[string][]string{},
		Members:    map[string][]GraphTask{},
		Gaps:       []GraphGap{},
		Proof:      GraphProof{Generation: input.Generation, Completeness: indexstore.CompletenessComplete},
	}
	addGap := func(gap GraphGap) { snapshot.Gaps = append(snapshot.Gaps, gap) }

	if len(input.Projects) > MaxGraphNodes {
		// An overflowing graph has no partial answer that is authoritative, so
		// the whole result is terminal rather than a prefix nobody bounded.
		addGap(GraphGap{Reason: ReasonProjectGraphNodeLimit,
			Detail: fmt.Sprintf("%d projects exceed the %d one graph supports", len(input.Projects), MaxGraphNodes)})
		snapshot.Proof.Completeness = indexstore.CompletenessBoundedIncomplete
		snapshot.Proof.Reason = ReasonProjectGraphNodeLimit
		return snapshot
	}

	for _, record := range input.Projects {
		health := record.Project.Health
		if fold, ok := input.Health[record.Coordinate]; ok && fold.Health.Valid() {
			health = fold.Health
			if fold.Completeness != indexstore.CompletenessComplete {
				addGap(GraphGap{Coordinate: record.Coordinate, Reason: fold.Reason,
					Detail: "project health evidence has not settled"})
			}
		}
		snapshot.Nodes[record.Coordinate] = GraphNode{
			Coordinate: record.Coordinate, Variant: record.Project.Variant, Project: record.Project,
			EventID: record.EventID, Health: health,
			Completeness: record.Completeness, Reason: record.Reason,
		}
		if record.Completeness != indexstore.CompletenessComplete {
			addGap(GraphGap{Coordinate: record.Coordinate, Reason: record.Reason,
				Detail: "project revision evidence has not settled"})
		}
	}
	snapshot.Proof.NodeCount = len(snapshot.Nodes)

	for _, coordinate := range sortedNodeCoordinates(snapshot.Nodes) {
		node := snapshot.Nodes[coordinate]
		if parent := node.Project.Parent; parent != "" {
			if reason, detail := parentEdgeRefusal(node, parent, snapshot.Nodes); reason != "" {
				addGap(GraphGap{Kind: GraphEdgeParent, Coordinate: coordinate, Reference: parent, Reason: reason, Detail: detail})
			} else {
				snapshot.Children[parent] = append(snapshot.Children[parent], coordinate)
			}
		}
		for _, dependency := range node.Project.DependsOn {
			if _, ok := snapshot.Nodes[dependency]; !ok {
				addGap(GraphGap{Kind: GraphEdgeDependency, Coordinate: coordinate, Reference: dependency,
					Reason: ReasonProjectDependencyUnresolved, Detail: "the dependency has not been observed"})
				continue
			}
			snapshot.DependsOn[coordinate] = append(snapshot.DependsOn[coordinate], dependency)
			// Blocking is derived rather than stored, so the forward and reverse
			// views cannot fall out of step.
			snapshot.Blocking[dependency] = append(snapshot.Blocking[dependency], coordinate)
		}
	}
	for parent := range snapshot.Children {
		sort.Strings(snapshot.Children[parent])
	}
	for coordinate := range snapshot.DependsOn {
		sort.Strings(snapshot.DependsOn[coordinate])
	}
	for coordinate := range snapshot.Blocking {
		sort.Strings(snapshot.Blocking[coordinate])
	}

	// The two graphs are checked separately, so a cycle in one is never
	// reported as a cycle in the other.
	if cycle := detectCycle(snapshot.Nodes, func(coordinate string) []string {
		if parent := snapshot.Nodes[coordinate].Project.Parent; parent != "" {
			if _, ok := snapshot.Nodes[parent]; ok && parentEdgeAccepted(snapshot, coordinate) {
				return []string{parent}
			}
		}
		return nil
	}); cycle != "" {
		addGap(GraphGap{Kind: GraphEdgeParent, Coordinate: cycle, Reason: ReasonProjectHierarchyCycle,
			Detail: "the parent chain repeats"})
	}
	if cycle := detectCycle(snapshot.Nodes, func(coordinate string) []string {
		return snapshot.DependsOn[coordinate]
	}); cycle != "" {
		addGap(GraphGap{Kind: GraphEdgeDependency, Coordinate: cycle, Reason: ReasonProjectDependencyCycle,
			Detail: "the dependency chain repeats"})
	}

	assignDepths(&snapshot, addGap)

	for _, membership := range input.Tasks {
		for _, coordinate := range membership.Projects {
			if _, ok := snapshot.Nodes[coordinate]; !ok {
				addGap(GraphGap{Coordinate: coordinate, Reference: membership.Task.TaskID,
					Reason: ReasonProjectAbsent, Detail: "a task names a project this workspace has not observed"})
				continue
			}
			snapshot.Members[coordinate] = append(snapshot.Members[coordinate], membership.Task)
		}
		snapshot.Proof.TaskCount++
	}
	for coordinate := range snapshot.Members {
		members := snapshot.Members[coordinate]
		sort.Slice(members, func(a, b int) bool { return members[a].TaskID < members[b].TaskID })
		snapshot.Members[coordinate] = members
	}

	if input.Truncated {
		addGap(GraphGap{Reason: ReasonProjectGraphTaskLimit, Detail: input.TruncatedDetail})
	}
	if input.CoverageIncomplete {
		reason := input.CoverageReason
		if reason == "" {
			reason = indexstore.ReasonIncompleteProjectEvidence
		}
		addGap(GraphGap{Reason: reason, Detail: "relay coverage for this repository has not settled"})
	}
	sort.Slice(snapshot.Gaps, func(a, b int) bool {
		if snapshot.Gaps[a].Coordinate != snapshot.Gaps[b].Coordinate {
			return snapshot.Gaps[a].Coordinate < snapshot.Gaps[b].Coordinate
		}
		if snapshot.Gaps[a].Reference != snapshot.Gaps[b].Reference {
			return snapshot.Gaps[a].Reference < snapshot.Gaps[b].Reference
		}
		return snapshot.Gaps[a].Reason < snapshot.Gaps[b].Reason
	})
	if len(snapshot.Gaps) > 0 {
		snapshot.Proof.Completeness = indexstore.CompletenessBoundedIncomplete
		snapshot.Proof.Reason = snapshot.Gaps[0].Reason
	}
	snapshot.Proof.Authoritative = snapshot.Proof.Completeness == indexstore.CompletenessComplete
	return snapshot
}

// parentEdgeRefusal reports why a parent edge cannot be accepted, or "".
func parentEdgeRefusal(node GraphNode, parent string, nodes map[string]GraphNode) (indexstore.ReasonCode, string) {
	target, ok := nodes[parent]
	if !ok {
		return ReasonProjectHierarchyUnresolved, "the parent has not been observed"
	}
	if target.Project.Repository != node.Project.Repository {
		return ReasonProjectHierarchyUnresolved, "the parent belongs to another repository"
	}
	// The contract refuses an initiative parented by anything but an initiative
	// from the coordinate alone. The remaining half needs the parent's variant,
	// which only the projection knows: a milestone is published under the
	// project namespace, so no coordinate can rule one out.
	if target.Variant == protocol.ProjectVariantMilestone {
		return ReasonProjectHierarchyInvalidParent, "a milestone has no project-family children"
	}
	if node.Variant == protocol.ProjectVariantInitiative && target.Variant != protocol.ProjectVariantInitiative {
		return ReasonProjectHierarchyInvalidParent, "an initiative may only be parented by another initiative"
	}
	return "", ""
}

// parentEdgeAccepted reports whether the node's parent edge survived the rules.
func parentEdgeAccepted(snapshot GraphSnapshot, coordinate string) bool {
	parent := snapshot.Nodes[coordinate].Project.Parent
	for _, child := range snapshot.Children[parent] {
		if child == coordinate {
			return true
		}
	}
	return false
}

// assignDepths walks each accepted parent chain and records the depth, refusing
// a chain that exceeds the bound rather than truncating it.
func assignDepths(snapshot *GraphSnapshot, addGap func(GraphGap)) {
	for _, coordinate := range sortedNodeCoordinates(snapshot.Nodes) {
		depth := 0
		seen := map[string]struct{}{coordinate: {}}
		current := coordinate
		for {
			if !parentEdgeAccepted(*snapshot, current) {
				break
			}
			parent := snapshot.Nodes[current].Project.Parent
			if _, repeated := seen[parent]; repeated {
				break
			}
			seen[parent] = struct{}{}
			depth++
			if depth > MaxGraphDepth {
				addGap(GraphGap{Kind: GraphEdgeParent, Coordinate: coordinate,
					Reason: ReasonProjectHierarchyDepth,
					Detail: fmt.Sprintf("the parent chain exceeds depth %d", MaxGraphDepth)})
				break
			}
			current = parent
		}
		node := snapshot.Nodes[coordinate]
		node.Depth = depth
		snapshot.Nodes[coordinate] = node
		if depth > snapshot.Proof.MaximumDepth {
			snapshot.Proof.MaximumDepth = depth
		}
	}
}

// detectCycle returns a coordinate participating in a cycle, or "". Iteration
// is over sorted coordinates so a graph with several cycles always names the
// same one.
func detectCycle(nodes map[string]GraphNode, edges func(string) []string) string {
	const (
		unvisited = 0
		active    = 1
		done      = 2
	)
	state := make(map[string]int, len(nodes))
	var walk func(string) string
	walk = func(coordinate string) string {
		switch state[coordinate] {
		case active:
			return coordinate
		case done:
			return ""
		}
		state[coordinate] = active
		for _, next := range edges(coordinate) {
			if _, ok := nodes[next]; !ok {
				continue
			}
			if found := walk(next); found != "" {
				return found
			}
		}
		state[coordinate] = done
		return ""
	}
	for _, coordinate := range sortedNodeCoordinates(nodes) {
		if found := walk(coordinate); found != "" {
			return found
		}
	}
	return ""
}

// Descendants returns the root and every project beneath it, in deterministic
// order. Recursive reports whether the walk descends past direct children.
func (s GraphSnapshot) Descendants(root string, recursive bool) []string {
	if _, ok := s.Nodes[root]; !ok {
		return nil
	}
	out := []string{}
	seen := map[string]struct{}{root: {}}
	frontier := []string{root}
	for len(frontier) > 0 {
		next := []string{}
		for _, coordinate := range frontier {
			for _, child := range s.Children[coordinate] {
				if _, repeated := seen[child]; repeated {
					continue
				}
				seen[child] = struct{}{}
				out = append(out, child)
				next = append(next, child)
			}
		}
		if !recursive {
			break
		}
		frontier = next
	}
	sort.Strings(out)
	return out
}

// ReverseDependencies returns the projects that wait for this one.
func (s GraphSnapshot) ReverseDependencies(coordinate string) []string {
	return append([]string(nil), s.Blocking[coordinate]...)
}

func sortedNodeCoordinates(nodes map[string]GraphNode) []string {
	out := make([]string, 0, len(nodes))
	for coordinate := range nodes {
		out = append(out, coordinate)
	}
	sort.Strings(out)
	return out
}

// IndexStoreSnapshotSource composes one graph input out of the reads the index
// already exposes, inside a single transaction snapshot.
//
// One transaction matters: a graph built from projects read at one instant and
// tasks read at another could show a task in a project that did not yet exist,
// and no consumer could detect it afterwards.
type IndexStoreSnapshotSource struct{ Store indexstore.Store }

func (s IndexStoreSnapshotSource) Snapshot(ctx context.Context, repository string) (GraphInput, error) {
	if s.Store == nil {
		return GraphInput{}, fmt.Errorf("project graph requires an index store")
	}
	input := GraphInput{Repository: repository}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			if err == nil {
				input.CoverageIncomplete = true
				input.CoverageReason = indexstore.ReasonProjectionUnavailable
			}
			return err
		}
		input.Generation = generation
		if input.Projects, err = tx.ListProjects(ctx, generation, indexstore.ProjectQuery{
			Repository: repository, IncludeArchived: true,
		}); err != nil {
			return err
		}
		input.Health = make(map[string]indexstore.ProjectHealthProjectionRecord, len(input.Projects))
		for _, record := range input.Projects {
			fold, found, err := tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: record.Coordinate}, generation)
			if err != nil {
				return err
			}
			if found {
				input.Health[record.Coordinate] = fold
			}
		}
		if input.Tasks, input.Truncated, err = readGraphMembership(ctx, tx, repository, generation); err != nil {
			return err
		}
		if input.Truncated {
			input.TruncatedDetail = fmt.Sprintf("more than %d tasks were read for membership", MaxGraphTasks)
		}
		coverage, err := tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		state, reason := indexstore.AggregateCoverage(coverage, gaps)
		if state != indexstore.CompletenessComplete {
			input.CoverageIncomplete, input.CoverageReason = true, reason
		}
		return nil
	})
	return input, err
}

// readGraphMembership pages the task projections and flattens the project_ids
// each one names.
func readGraphMembership(ctx context.Context, tx indexstore.ReadTx, repository, generation string) ([]GraphTaskMembership, bool, error) {
	out := []GraphTaskMembership{}
	cursor := ""
	for {
		page, err := tx.QueryTasks(ctx, generation, indexstore.TaskQuery{
			Repository: repository, IncludeDeleted: true, Limit: graphTaskPage, Cursor: cursor,
		})
		if err != nil {
			return nil, false, err
		}
		for _, record := range page.Tasks {
			membership, err := graphMembership(record)
			if err != nil {
				return nil, false, err
			}
			if len(membership.Projects) == 0 {
				continue
			}
			out = append(out, membership)
		}
		if page.NextCursor == "" {
			return out, false, nil
		}
		if len(out) >= MaxGraphTasks {
			// The bound is reported, never silently applied: a rollup over a
			// prefix of a repository is a number nobody asked for.
			return out, true, nil
		}
		cursor = page.NextCursor
	}
}

// graphMembership decodes one task's membership and lifecycle state from its
// canonical checkpoint.
func graphMembership(record indexstore.TaskRecord) (GraphTaskMembership, error) {
	membership := GraphTaskMembership{Task: GraphTask{
		TaskID: record.Key.TaskID, Completeness: record.MaterializerCompleteness,
	}}
	if len(record.CheckpointJSON) == 0 {
		return membership, nil
	}
	var envelope struct {
		Task protocol.TaskStateV3 `json:"task"`
	}
	if err := json.Unmarshal(record.CheckpointJSON, &envelope); err != nil {
		return GraphTaskMembership{}, fmt.Errorf("%w: decode task checkpoint for project membership %s: %v",
			indexstore.ErrCorruptCanonicalJSON, record.Key.TaskID, err)
	}
	membership.Task.StatusCategory = envelope.Task.StatusCategory
	membership.Task.Deleted = envelope.Task.DeletedAt != nil
	membership.Task.Archived = envelope.Task.ArchivedAt != nil
	membership.Projects = indexstore.SortedUniqueStrings(envelope.Task.ProjectIDs)
	return membership, nil
}
