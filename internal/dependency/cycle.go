package dependency

import (
	"sort"
)

type adjacency map[string]map[string]struct{}

func validateCycles(snapshot GraphSnapshot, policy Policy, delta EdgeDelta) error {
	removed := make(map[string]struct{}, len(delta.Removes))
	for _, id := range delta.Removes {
		removed[id] = struct{}{}
	}
	graph := adjacency{}
	for _, edge := range snapshot.Edges {
		if _, drop := removed[edge.Dependency.EdgeID]; drop {
			continue
		}
		rule, ok := policy.Rule(edge.Relation)
		if !ok || !rule.Acyclic || edge.TargetKind != TargetLocalTask {
			continue
		}
		graph.add(edge.SourceTaskID, edge.Dependency.Target)
	}
	for _, edge := range delta.Adds {
		relation := Relation(edge.Type)
		rule, ok := policy.Rule(relation)
		if !ok || !rule.Acyclic {
			continue
		}
		target, err := NormalizeTarget(edge.Target)
		if err != nil || target.Kind != TargetLocalTask {
			continue
		}
		if edge.Source == target.TaskID {
			return &CycleError{EdgeID: edge.ID, Relation: relation, Path: []string{edge.Source, edge.Source}}
		}
		if path := shortestLexPath(graph, target.TaskID, edge.Source); len(path) != 0 {
			cycle := make([]string, 0, len(path)+1)
			cycle = append(cycle, edge.Source)
			cycle = append(cycle, path...)
			return &CycleError{EdgeID: edge.ID, Relation: relation, Path: cycle}
		}
		graph.add(edge.Source, target.TaskID)
	}
	return nil
}

func (a adjacency) add(source, target string) {
	if a[source] == nil {
		a[source] = map[string]struct{}{}
	}
	a[source][target] = struct{}{}
	if a[target] == nil {
		a[target] = map[string]struct{}{}
	}
}

// shortestLexPath uses sorted layer expansion and keeps the lexicographically
// smallest complete path to each vertex at a given shortest distance.
func shortestLexPath(graph adjacency, start, goal string) []string {
	if start == goal {
		return []string{start}
	}
	paths := map[string][]string{start: {start}}
	frontier := []string{start}
	visited := map[string]struct{}{start: {}}
	for len(frontier) != 0 {
		nextPaths := map[string][]string{}
		for _, vertex := range frontier {
			neighbors := sortedNeighbors(graph[vertex])
			for _, neighbor := range neighbors {
				if _, seen := visited[neighbor]; seen {
					continue
				}
				candidate := append(append([]string(nil), paths[vertex]...), neighbor)
				if current, ok := nextPaths[neighbor]; !ok || lexPathLess(candidate, current) {
					nextPaths[neighbor] = candidate
				}
			}
		}
		if path, ok := nextPaths[goal]; ok {
			return path
		}
		frontier = frontier[:0]
		for vertex := range nextPaths {
			frontier = append(frontier, vertex)
			visited[vertex] = struct{}{}
			paths[vertex] = nextPaths[vertex]
		}
		sort.Strings(frontier)
	}
	return nil
}

func sortedNeighbors(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func lexPathLess(left, right []string) bool {
	for i := 0; i < len(left) && i < len(right); i++ {
		if left[i] != right[i] {
			return left[i] < right[i]
		}
	}
	return len(left) < len(right)
}
