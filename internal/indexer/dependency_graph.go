package indexer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Bounds for one dependency traversal. They are constants rather than options
// because a traversal is a repository scan: a caller who could raise the scan
// bound could make one query read the whole projection.
const (
	// MaxDependencyGraphDepth bounds how far a traversal may walk. It is the
	// hierarchy depth bound deliberately: the two graphs are different shapes
	// over the same tasks, and two different depth ceilings would be two
	// different answers to "how deep may a caller look".
	MaxDependencyGraphDepth = indexstore.MaxHierarchyDepth
	// MaxDependencyGraphNodes bounds one emitted page.
	MaxDependencyGraphNodes = 500
	// MaxDependencyGraphScan bounds the repository scan the adjacency lists are
	// built from. Exceeding it is reported, never silently truncated: a graph
	// built from part of a repository is not a smaller graph, it is a different
	// one.
	MaxDependencyGraphScan = indexstore.MaxHierarchyNodes
	// dependencyScanPage is the store page size the scan walks with.
	dependencyScanPage = 500
	// dependencyCursorVersion is the only cursor version this build accepts.
	// An unknown version fails closed rather than being interpreted.
	dependencyCursorVersion = "v1"
)

// DependencyDirection selects which edges a traversal follows.
type DependencyDirection string

const (
	// DependencyOutbound follows the edges a task declares: what it depends on.
	DependencyOutbound DependencyDirection = "outbound"
	// DependencyInbound follows the edges that name a task: what depends on it.
	DependencyInbound DependencyDirection = "inbound"
	// DependencyBoth follows both, and every emitted edge still records which
	// direction reached it, so a caller can tell a blocker from a blocked task.
	DependencyBoth DependencyDirection = "both"
)

// Valid reports whether the direction is one this traversal implements.
func (d DependencyDirection) Valid() bool {
	switch d {
	case DependencyOutbound, DependencyInbound, DependencyBoth:
		return true
	default:
		return false
	}
}

// DependencyGraphQuery is one bounded dependency traversal rooted at a task.
type DependencyGraphQuery struct {
	Repository     string              `json:"repository"`
	RootTaskID     string              `json:"root_task_id"`
	Direction      DependencyDirection `json:"direction,omitempty"`
	MaxDepth       int                 `json:"max_depth,omitempty"`
	IncludeDeleted bool                `json:"include_deleted,omitempty"`
	Limit          int                 `json:"limit,omitempty"`
	Cursor         string              `json:"cursor,omitempty"`
}

// DependencyEdge is one traversed dependency edge.
//
// TargetPresent is carried because a dependency may name a task this generation
// has not projected. Dropping the edge would make the graph look settled; the
// edge is reported with the gap instead.
type DependencyEdge struct {
	EdgeID        string              `json:"edge_id"`
	SourceTaskID  string              `json:"source_task_id"`
	TargetTaskID  string              `json:"target_task_id"`
	Type          string              `json:"type,omitempty"`
	Direction     DependencyDirection `json:"direction"`
	Depth         int                 `json:"depth"`
	TargetPresent bool                `json:"target_present"`
}

// DependencyNode is one reached task with the depth it was first reached at.
type DependencyNode struct {
	Key                   indexstore.TaskKey   `json:"key"`
	Task                  protocol.TaskStateV3 `json:"task"`
	ProjectionRevision    string               `json:"projection_revision"`
	CompatibilityRevision string               `json:"compatibility_revision"`
	Depth                 int                  `json:"depth"`
}

// DependencyGraphProof binds the whole reachable scope, not one page.
//
// It is the dependency analogue of indexstore.HierarchyProof and exists for the
// same reason: a page of nodes says nothing about whether the traversal saw
// everything it should have.
type DependencyGraphProof struct {
	Repository       string                  `json:"repository"`
	GenerationID     string                  `json:"generation_id"`
	RootTaskID       string                  `json:"root_task_id"`
	Direction        DependencyDirection     `json:"direction"`
	MaxDepth         int                     `json:"max_depth"`
	ScannedTasks     int                     `json:"scanned_tasks"`
	ScanTruncated    bool                    `json:"scan_truncated"`
	NodeCount        int                     `json:"node_count"`
	EdgeCount        int                     `json:"edge_count"`
	DeepestReached   int                     `json:"deepest_reached"`
	DepthLimited     bool                    `json:"depth_limited"`
	MissingTargetIDs []string                `json:"missing_target_ids"`
	CyclicTaskIDs    []string                `json:"cyclic_task_ids"`
	Completeness     indexstore.Completeness `json:"completeness"`
	QueryDigest      string                  `json:"query_digest"`
	GraphDigest      string                  `json:"graph_digest"`
}

// DependencyGraphResult is one page of a bounded dependency traversal.
type DependencyGraphResult struct {
	Repository   string               `json:"repository"`
	GenerationID string               `json:"generation_id"`
	Root         DependencyNode       `json:"root"`
	Nodes        []DependencyNode     `json:"nodes"`
	Edges        []DependencyEdge     `json:"edges"`
	Proof        DependencyGraphProof `json:"proof"`
	NextCursor   string               `json:"next_cursor,omitempty"`
	Evidence     TaskReadEvidence     `json:"evidence"`
}

// dependencyCursor is generation- and query-bound exactly as the store's task
// and hierarchy cursors are. A cursor issued against one generation, one
// repository, or one query cannot resume another: the answer would silently be
// a page of a different graph.
type dependencyCursor struct {
	Version     string `json:"v"`
	Repository  string `json:"repository"`
	Generation  string `json:"generation"`
	QueryDigest string `json:"query_digest"`
	AfterDepth  int    `json:"after_depth"`
	AfterTaskID string `json:"after_task_id"`
}

// ReadTaskDependencies traverses the dependency graph beneath one root inside a
// single active-generation snapshot.
//
// The traversal is deterministic: the repository is scanned in task-ID order,
// adjacency is built from the canonical projections rather than from a second
// decoding of stored JSON, and both nodes and edges are canonically ordered
// before the page boundary is drawn. Two processes reading the same generation
// therefore agree on every page, which is what makes the cursor meaningful.
func ReadTaskDependencies(ctx context.Context, store indexstore.Store, query DependencyGraphQuery) (DependencyGraphResult, error) {
	if store == nil {
		return DependencyGraphResult{}, fmt.Errorf("index store is required")
	}
	normalized, err := normalizeDependencyQuery(query)
	if err != nil {
		return DependencyGraphResult{}, err
	}
	digest, err := dependencyQueryDigest(normalized)
	if err != nil {
		return DependencyGraphResult{}, err
	}
	result := DependencyGraphResult{
		Repository: normalized.Repository,
		Nodes:      []DependencyNode{}, Edges: []DependencyEdge{},
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, err := activeGeneration(ctx, tx, normalized.Repository)
		if err != nil {
			return err
		}
		cursor, err := decodeDependencyCursor(normalized.Cursor, normalized.Repository, generation, digest)
		if err != nil {
			return err
		}
		key, found, err := tx.ResolveTaskIdentifier(ctx, generation, normalized.Repository, normalized.RootTaskID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, normalized.RootTaskID)
		}
		scan, err := scanDependencyAdjacency(ctx, tx, generation, normalized)
		if err != nil {
			return err
		}
		rootRecord, ok := scan.records[key.TaskID]
		if !ok {
			// The root resolved in this generation but the bounded scan did not
			// reach it. Answering from a partial scan would be a different
			// graph reported as this one.
			return fmt.Errorf("%w: dependency scan of %d tasks did not reach root %s",
				indexstore.ErrHygieneScanLimit, scan.scanned, key.TaskID)
		}
		root, err := dependencyNodeFromRecord(rootRecord, 0)
		if err != nil {
			return err
		}
		traversal := traverseDependencies(scan, key.TaskID, normalized)
		page, next := pageDependencyNodes(traversal.nodes, cursor, normalized.Limit)
		emitted := make([]indexstore.TaskRecord, 0, len(page)+1)
		emitted = append(emitted, rootRecord)
		nodes := make([]DependencyNode, 0, len(page))
		for _, reached := range page {
			record := scan.records[reached.taskID]
			node, err := dependencyNodeFromRecord(record, reached.depth)
			if err != nil {
				return err
			}
			nodes = append(nodes, node)
			emitted = append(emitted, record)
		}
		proof := DependencyGraphProof{
			Repository: normalized.Repository, GenerationID: generation, RootTaskID: key.TaskID,
			Direction: normalized.Direction, MaxDepth: normalized.MaxDepth,
			ScannedTasks: scan.scanned, ScanTruncated: scan.truncated,
			NodeCount: len(traversal.nodes), EdgeCount: len(traversal.edges),
			DeepestReached: traversal.deepest, DepthLimited: traversal.depthLimited,
			MissingTargetIDs: traversal.missingTargets, CyclicTaskIDs: traversal.cyclic,
			QueryDigest: digest,
		}
		proof.Completeness = indexstore.CompletenessComplete
		if scan.truncated || traversal.depthLimited || len(traversal.missingTargets) != 0 {
			proof.Completeness = indexstore.CompletenessBoundedIncomplete
		}
		graphDigest, err := dependencyGraphDigest(traversal)
		if err != nil {
			return err
		}
		proof.GraphDigest = graphDigest

		result.GenerationID, result.Root, result.Nodes = generation, root, nodes
		result.Edges = traversal.edges
		result.Proof = proof
		if next != "" {
			encoded, err := encodeDependencyCursor(dependencyCursor{
				Version: dependencyCursorVersion, Repository: normalized.Repository,
				Generation: generation, QueryDigest: digest,
				AfterDepth: page[len(page)-1].depth, AfterTaskID: next,
			})
			if err != nil {
				return err
			}
			result.NextCursor = encoded
		}
		result.Evidence, err = taskReadEvidence(ctx, tx, normalized.Repository, generation, emitted)
		if err != nil {
			return err
		}
		if proof.Completeness != indexstore.CompletenessComplete {
			// The traversal's own incompleteness qualifies the read evidence.
			// Without this a bounded graph would be reported beside evidence
			// claiming the answer is authoritative.
			result.Evidence.Completeness = indexstore.CompletenessBoundedIncomplete
			result.Evidence.Authoritative = false
		}
		return nil
	})
	if err != nil {
		return DependencyGraphResult{}, err
	}
	return result, nil
}

func normalizeDependencyQuery(query DependencyGraphQuery) (DependencyGraphQuery, error) {
	query.Repository = strings.TrimSpace(query.Repository)
	query.RootTaskID = strings.TrimSpace(query.RootTaskID)
	if query.Repository == "" || query.RootTaskID == "" {
		return DependencyGraphQuery{}, fmt.Errorf("repository and root task identifier are required")
	}
	if query.Direction == "" {
		query.Direction = DependencyOutbound
	}
	if !query.Direction.Valid() {
		return DependencyGraphQuery{}, fmt.Errorf("direction must be outbound, inbound, or both")
	}
	if query.MaxDepth <= 0 {
		query.MaxDepth = MaxDependencyGraphDepth
	}
	if query.MaxDepth > MaxDependencyGraphDepth {
		return DependencyGraphQuery{}, fmt.Errorf("%w: max depth %d exceeds %d",
			indexstore.ErrHierarchyDepthLimit, query.MaxDepth, MaxDependencyGraphDepth)
	}
	if query.Limit <= 0 {
		query.Limit = 100
	}
	if query.Limit > MaxDependencyGraphNodes {
		return DependencyGraphQuery{}, fmt.Errorf("%w: limit %d exceeds %d",
			indexstore.ErrHierarchyNodeLimit, query.Limit, MaxDependencyGraphNodes)
	}
	return query, nil
}

// dependencyQueryDigest identifies the query a cursor belongs to. Limit and
// cursor are excluded because paging through one graph with a different page
// size is the same query; everything that changes which graph is traversed is
// included.
func dependencyQueryDigest(query DependencyGraphQuery) (string, error) {
	identity := struct {
		Repository     string              `json:"repository"`
		RootTaskID     string              `json:"root_task_id"`
		Direction      DependencyDirection `json:"direction"`
		MaxDepth       int                 `json:"max_depth"`
		IncludeDeleted bool                `json:"include_deleted"`
	}{query.Repository, query.RootTaskID, query.Direction, query.MaxDepth, query.IncludeDeleted}
	body, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	canonical, err := indexstore.CanonicalJSON(body)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(canonical), nil
}

type dependencyScan struct {
	records   map[string]indexstore.TaskRecord
	outbound  map[string][]indexstore.DependencyRecord
	inbound   map[string][]indexstore.DependencyRecord
	scanned   int
	truncated bool
}

// scanDependencyAdjacency reads the repository in task-ID order and builds both
// adjacency lists from canonical projections.
func scanDependencyAdjacency(ctx context.Context, tx indexstore.ReadTx, generation string, query DependencyGraphQuery) (dependencyScan, error) {
	scan := dependencyScan{
		records:  map[string]indexstore.TaskRecord{},
		outbound: map[string][]indexstore.DependencyRecord{},
		inbound:  map[string][]indexstore.DependencyRecord{},
	}
	page := indexstore.TaskQuery{
		Repository: query.Repository, IncludeDeleted: query.IncludeDeleted,
		Sort: indexstore.TaskSortTaskID, Direction: indexstore.SortAscending,
		Limit: dependencyScanPage,
	}
	for {
		result, err := tx.QueryTasks(ctx, generation, page)
		if err != nil {
			return dependencyScan{}, err
		}
		for _, task := range result.Tasks {
			if scan.scanned >= MaxDependencyGraphScan {
				scan.truncated = true
				return scan, nil
			}
			canonical, err := canonicalReadTask(task)
			if err != nil {
				return dependencyScan{}, err
			}
			scan.scanned++
			scan.records[canonical.Key.TaskID] = canonical
			for _, edge := range canonical.Dependencies {
				scan.outbound[canonical.Key.TaskID] = append(scan.outbound[canonical.Key.TaskID], edge)
				target := strings.TrimSpace(edge.TargetTaskID)
				scan.inbound[target] = append(scan.inbound[target], edge)
			}
		}
		if result.NextCursor == "" {
			return scan, nil
		}
		page.Cursor = result.NextCursor
	}
}

type reachedTask struct {
	taskID string
	depth  int
}

type dependencyTraversal struct {
	nodes          []reachedTask
	edges          []DependencyEdge
	missingTargets []string
	cyclic         []string
	deepest        int
	depthLimited   bool
}

// traverseDependencies walks the adjacency lists breadth-first from the root.
//
// A revisit is recorded as a cycle rather than as a second node: a task that is
// reachable twice is one task, and emitting it twice would let a caller count
// the same work twice. The first depth it was reached at is the one reported,
// because breadth-first order makes that the shortest path.
func traverseDependencies(scan dependencyScan, rootTaskID string, query DependencyGraphQuery) dependencyTraversal {
	traversal := dependencyTraversal{nodes: []reachedTask{}, edges: []DependencyEdge{}, missingTargets: []string{}, cyclic: []string{}}
	seen := map[string]int{rootTaskID: 0}
	cyclic := map[string]struct{}{}
	missing := map[string]struct{}{}
	emittedEdges := map[string]struct{}{}
	frontier := []string{rootTaskID}
	for depth := 0; depth < query.MaxDepth && len(frontier) != 0; depth++ {
		next := make([]string, 0, len(frontier))
		for _, source := range frontier {
			for _, edge := range dependencyEdgesFor(scan, source, query.Direction) {
				neighbour := edge.neighbour
				_, present := scan.records[neighbour]
				if !present {
					missing[neighbour] = struct{}{}
				}
				edgeKey := edge.record.EdgeID + "\x00" + string(edge.direction) + "\x00" + source
				if _, duplicate := emittedEdges[edgeKey]; !duplicate {
					emittedEdges[edgeKey] = struct{}{}
					traversal.edges = append(traversal.edges, DependencyEdge{
						EdgeID: edge.record.EdgeID, SourceTaskID: edge.record.Source.TaskID,
						TargetTaskID: strings.TrimSpace(edge.record.TargetTaskID), Type: edge.record.Type,
						Direction: edge.direction, Depth: depth + 1, TargetPresent: present,
					})
				}
				if !present {
					continue
				}
				if _, visited := seen[neighbour]; visited {
					cyclic[neighbour] = struct{}{}
					continue
				}
				seen[neighbour] = depth + 1
				traversal.nodes = append(traversal.nodes, reachedTask{taskID: neighbour, depth: depth + 1})
				traversal.deepest = depth + 1
				next = append(next, neighbour)
			}
		}
		sort.Strings(next)
		frontier = next
		if depth+1 == query.MaxDepth && len(frontier) != 0 {
			// The frontier is non-empty at the ceiling, so there is more graph
			// this answer does not contain. Saying so is the whole point of the
			// bound.
			traversal.depthLimited = true
		}
	}
	sort.Slice(traversal.nodes, func(i, j int) bool {
		if traversal.nodes[i].depth != traversal.nodes[j].depth {
			return traversal.nodes[i].depth < traversal.nodes[j].depth
		}
		return traversal.nodes[i].taskID < traversal.nodes[j].taskID
	})
	sort.Slice(traversal.edges, func(i, j int) bool {
		left, right := traversal.edges[i], traversal.edges[j]
		switch {
		case left.Depth != right.Depth:
			return left.Depth < right.Depth
		case left.SourceTaskID != right.SourceTaskID:
			return left.SourceTaskID < right.SourceTaskID
		case left.Type != right.Type:
			return left.Type < right.Type
		case left.TargetTaskID != right.TargetTaskID:
			return left.TargetTaskID < right.TargetTaskID
		default:
			return left.EdgeID < right.EdgeID
		}
	})
	traversal.missingTargets = sortedKeySet(missing)
	traversal.cyclic = sortedKeySet(cyclic)
	return traversal
}

type directedDependency struct {
	record    indexstore.DependencyRecord
	neighbour string
	direction DependencyDirection
}

func dependencyEdgesFor(scan dependencyScan, taskID string, direction DependencyDirection) []directedDependency {
	edges := make([]directedDependency, 0, 8)
	if direction == DependencyOutbound || direction == DependencyBoth {
		for _, record := range scan.outbound[taskID] {
			edges = append(edges, directedDependency{record: record, neighbour: strings.TrimSpace(record.TargetTaskID), direction: DependencyOutbound})
		}
	}
	if direction == DependencyInbound || direction == DependencyBoth {
		for _, record := range scan.inbound[taskID] {
			edges = append(edges, directedDependency{record: record, neighbour: record.Source.TaskID, direction: DependencyInbound})
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].neighbour != edges[j].neighbour {
			return edges[i].neighbour < edges[j].neighbour
		}
		if edges[i].direction != edges[j].direction {
			return edges[i].direction < edges[j].direction
		}
		return edges[i].record.EdgeID < edges[j].record.EdgeID
	})
	return edges
}

func sortedKeySet(input map[string]struct{}) []string {
	out := make([]string, 0, len(input))
	for value := range input {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// pageDependencyNodes draws the page boundary over the canonical ordering. It
// returns the page and the ordering key a next cursor would resume after.
func pageDependencyNodes(nodes []reachedTask, cursor *dependencyCursor, limit int) ([]reachedTask, string) {
	start := 0
	if cursor != nil {
		for index, node := range nodes {
			if node.depth > cursor.AfterDepth || (node.depth == cursor.AfterDepth && node.taskID > cursor.AfterTaskID) {
				start = index
				break
			}
			start = index + 1
		}
	}
	if start >= len(nodes) {
		return []reachedTask{}, ""
	}
	end := start + limit
	if end >= len(nodes) {
		return nodes[start:], ""
	}
	page := nodes[start:end]
	return page, page[len(page)-1].taskID
}

func dependencyNodeFromRecord(record indexstore.TaskRecord, depth int) (DependencyNode, error) {
	state, checkpoint, err := decodedCanonicalTask(record)
	if err != nil {
		return DependencyNode{}, err
	}
	return DependencyNode{
		Key: record.Key, Task: state, ProjectionRevision: record.ProjectionRevision,
		CompatibilityRevision: strings.TrimSpace(checkpoint.CompatibilityRevision), Depth: depth,
	}, nil
}

func dependencyGraphDigest(traversal dependencyTraversal) (string, error) {
	body, err := json.Marshal(struct {
		Nodes []reachedTaskDigest `json:"nodes"`
		Edges []DependencyEdge    `json:"edges"`
	}{reachedTaskDigests(traversal.nodes), traversal.edges})
	if err != nil {
		return "", err
	}
	canonical, err := indexstore.CanonicalJSON(body)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(canonical), nil
}

type reachedTaskDigest struct {
	TaskID string `json:"task_id"`
	Depth  int    `json:"depth"`
}

func reachedTaskDigests(nodes []reachedTask) []reachedTaskDigest {
	out := make([]reachedTaskDigest, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, reachedTaskDigest{TaskID: node.taskID, Depth: node.depth})
	}
	return out
}

func encodeDependencyCursor(cursor dependencyCursor) (string, error) {
	body, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

// decodeDependencyCursor fails closed. A cursor from another version,
// repository, generation, or query is refused rather than reinterpreted,
// because resuming it would silently answer a different question.
func decodeDependencyCursor(encoded, repository, generation, digest string) (*dependencyCursor, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, nil
	}
	body, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("%w: dependency cursor is not valid base64url", indexstore.ErrInvalidQueryCursor)
	}
	var cursor dependencyCursor
	if err := json.Unmarshal(body, &cursor); err != nil {
		return nil, fmt.Errorf("%w: dependency cursor is malformed", indexstore.ErrInvalidQueryCursor)
	}
	switch {
	case cursor.Version != dependencyCursorVersion:
		return nil, fmt.Errorf("%w: dependency cursor version %q is not supported", indexstore.ErrInvalidQueryCursor, cursor.Version)
	case cursor.Repository != repository:
		return nil, fmt.Errorf("%w: dependency cursor belongs to another repository", indexstore.ErrInvalidQueryCursor)
	case cursor.Generation != generation:
		return nil, fmt.Errorf("%w: dependency cursor was issued against generation %s", indexstore.ErrInvalidQueryCursor, cursor.Generation)
	case cursor.QueryDigest != digest:
		return nil, fmt.Errorf("%w: dependency cursor belongs to another query", indexstore.ErrInvalidQueryCursor)
	}
	return &cursor, nil
}

// Dependencies traverses the dependency graph from an indexer handle.
func (i *Indexer) Dependencies(ctx context.Context, query DependencyGraphQuery) (DependencyGraphResult, error) {
	return ReadTaskDependencies(ctx, i.store, query)
}
