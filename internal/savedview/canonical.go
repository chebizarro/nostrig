package savedview

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// CanonicalFactSnapshot validates a fact snapshot and returns its canonical
// form: tasks sorted by ID, every set sorted and duplicate-free, every edge in
// one deterministic order.
//
// Canonicalizing rather than requiring canonical input is deliberate here, and
// the opposite of the rule for signed payloads: facts are assembled by a reader
// from whatever order a store happened to return, and the guarantee that
// matters is that two readers who hold the same facts in different orders
// produce the same answer and the same digest.
func CanonicalFactSnapshot(input FactSnapshot) (FactSnapshot, error) {
	snapshot := input
	if snapshot.Repository == "" {
		return FactSnapshot{}, fmt.Errorf("fact snapshot must name its repository")
	}
	if snapshot.GenerationID == "" {
		return FactSnapshot{}, fmt.Errorf("fact snapshot must name its generation")
	}

	tasks := append([]TaskFact(nil), snapshot.Tasks...)
	sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].TaskID < tasks[j].TaskID })
	for index, task := range tasks {
		if task.TaskID == "" {
			return FactSnapshot{}, fmt.Errorf("fact snapshot contains a task with no id")
		}
		if index > 0 && tasks[index-1].TaskID == task.TaskID {
			return FactSnapshot{}, fmt.Errorf("fact snapshot repeats task %q", task.TaskID)
		}
		if task.State.ID != "" && task.State.ID != task.TaskID {
			return FactSnapshot{}, fmt.Errorf("task %q carries state for task %q", task.TaskID, task.State.ID)
		}
	}
	if len(tasks) == 0 {
		tasks = nil
	}
	snapshot.Tasks = tasks

	for name, facts := range map[string]*ScopeFacts{
		"projects": &snapshot.Projects, "cycles": &snapshot.Cycles, "teams": &snapshot.Teams,
	} {
		coordinates, err := sortedUnique(facts.Coordinates)
		if err != nil {
			return FactSnapshot{}, fmt.Errorf("%s facts: %w", name, err)
		}
		facts.Coordinates = coordinates
	}

	edges := append([]GraphEdgeFact(nil), snapshot.Graph.Edges...)
	sort.SliceStable(edges, func(i, j int) bool {
		if edges[i].SourceTaskID != edges[j].SourceTaskID {
			return edges[i].SourceTaskID < edges[j].SourceTaskID
		}
		if edges[i].Relation != edges[j].Relation {
			return edges[i].Relation < edges[j].Relation
		}
		return edges[i].Target < edges[j].Target
	})
	for index, edge := range edges {
		if edge.SourceTaskID == "" || edge.Target == "" {
			return FactSnapshot{}, fmt.Errorf("graph facts contain an edge with no source or target")
		}
		if !edge.Relation.Valid() {
			return FactSnapshot{}, fmt.Errorf("graph facts contain unknown relation %q", edge.Relation)
		}
		if index > 0 && edges[index-1].SourceTaskID == edge.SourceTaskID &&
			edges[index-1].Relation == edge.Relation && edges[index-1].Target == edge.Target {
			if edges[index-1].TargetIsTask != edge.TargetIsTask {
				return FactSnapshot{}, fmt.Errorf("graph facts classify target %q two ways", edge.Target)
			}
			return FactSnapshot{}, fmt.Errorf("graph facts repeat edge %s -%s-> %s", edge.SourceTaskID, edge.Relation, edge.Target)
		}
	}
	if len(edges) == 0 {
		edges = nil
	}
	snapshot.Graph.Edges = edges

	gaps, err := sortedUnique(snapshot.OpenGaps)
	if err != nil {
		return FactSnapshot{}, fmt.Errorf("open gaps: %w", err)
	}
	snapshot.OpenGaps = gaps
	return snapshot, nil
}

// CanonicalEvaluationInput canonicalizes the whole question: the view payload
// through the protocol canonicalizer, the facts through CanonicalFactSnapshot.
func CanonicalEvaluationInput(input EvaluationInput) (EvaluationInput, error) {
	canonical := input
	view, err := protocol.CanonicalSavedViewV1(input.View)
	if err != nil {
		return EvaluationInput{}, err
	}
	canonical.View = view
	facts, err := CanonicalFactSnapshot(input.Facts)
	if err != nil {
		return EvaluationInput{}, err
	}
	canonical.Facts = facts
	return canonical, nil
}

// EvaluationInputDigest is the stable identity of one canonical question: view
// revision, facts, and evaluation instant. Two runs sharing this digest must
// produce identical results, which is what makes a cached or recomputed answer
// checkable rather than merely plausible.
func EvaluationInputDigest(input EvaluationInput) (string, error) {
	canonical, err := CanonicalEvaluationInput(input)
	if err != nil {
		return "", err
	}
	return digestJSON(canonical)
}

// CanonicalEvaluationEvidence returns the canonical JSON encoding of an
// evidence record and its digest, so a consumer can quote the bytes it verified.
func CanonicalEvaluationEvidence(evidence EvaluationEvidence) (json.RawMessage, string, error) {
	encoded, err := json.Marshal(evidence)
	if err != nil {
		return nil, "", fmt.Errorf("encode evaluation evidence: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return json.RawMessage(encoded), hex.EncodeToString(digest[:]), nil
}

func digestJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode canonical value: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func sortedUnique(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	for index, value := range out {
		if value == "" {
			return nil, fmt.Errorf("collection contains an empty value")
		}
		if index > 0 && out[index-1] == value {
			return nil, fmt.Errorf("collection repeats %q", value)
		}
	}
	return out, nil
}
