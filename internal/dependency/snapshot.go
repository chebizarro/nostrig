package dependency

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// CanonicalSnapshotJSON returns stable JSON for a canonically ordered snapshot.
func CanonicalSnapshotJSON(snapshot GraphSnapshot) (json.RawMessage, error) {
	normalized, err := canonicalGraphSnapshot(snapshot)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	return indexstore.CanonicalJSON(body)
}

func canonicalGraphSnapshot(snapshot GraphSnapshot) (GraphSnapshot, error) {
	output := snapshot
	output.Tasks = append([]GraphTask(nil), snapshot.Tasks...)
	for i := range output.Tasks {
		output.Tasks[i].Frontier = indexstore.SortedUniqueStrings(output.Tasks[i].Frontier)
	}
	sort.Slice(output.Tasks, func(i, j int) bool { return output.Tasks[i].TaskID < output.Tasks[j].TaskID })
	if output.Tasks == nil {
		output.Tasks = []GraphTask{}
	}
	output.Edges = append([]GraphEdge(nil), snapshot.Edges...)
	for i := range output.Edges {
		metadata, err := canonicalObject(output.Edges[i].Dependency.Metadata)
		if err != nil {
			return GraphSnapshot{}, fmt.Errorf("edge %s metadata: %w", output.Edges[i].Dependency.EdgeID, err)
		}
		output.Edges[i].Dependency.Metadata = metadata
	}
	sort.Slice(output.Edges, func(i, j int) bool {
		a, b := output.Edges[i], output.Edges[j]
		if a.SourceTaskID != b.SourceTaskID {
			return a.SourceTaskID < b.SourceTaskID
		}
		if a.Dependency.EdgeID != b.Dependency.EdgeID {
			return a.Dependency.EdgeID < b.Dependency.EdgeID
		}
		if a.Relation != b.Relation {
			return a.Relation < b.Relation
		}
		return a.Dependency.Target < b.Dependency.Target
	})
	if output.Edges == nil {
		output.Edges = []GraphEdge{}
	}
	output.Gaps = append([]GraphGap(nil), snapshot.Gaps...)
	for i := range output.Gaps {
		var err error
		if len(output.Gaps[i].DetailsJSON) == 0 {
			output.Gaps[i].DetailsJSON = json.RawMessage(`{}`)
		} else if output.Gaps[i].DetailsJSON, err = indexstore.CanonicalJSON(output.Gaps[i].DetailsJSON); err != nil {
			return GraphSnapshot{}, fmt.Errorf("gap %s details: %w", output.Gaps[i].ID, err)
		}
	}
	sort.Slice(output.Gaps, func(i, j int) bool {
		a, b := output.Gaps[i], output.Gaps[j]
		if a.Relay != b.Relay {
			return a.Relay < b.Relay
		}
		if a.Stream != b.Stream {
			return a.Stream < b.Stream
		}
		if a.FilterDigest != b.FilterDigest {
			return a.FilterDigest < b.FilterDigest
		}
		return a.ID < b.ID
	})
	if output.Gaps == nil {
		output.Gaps = []GraphGap{}
	}
	return output, nil
}

func snapshotToken(snapshot GraphSnapshot) (string, error) {
	normalized, err := canonicalGraphSnapshot(snapshot)
	if err != nil {
		return "", err
	}
	type tokenTask struct {
		TaskID                string                  `json:"task_id"`
		ProjectionRevision    string                  `json:"projection_revision"`
		FrontierDigest        string                  `json:"frontier_digest"`
		Completeness          indexstore.Completeness `json:"completeness"`
		MissingSeedProvenance bool                    `json:"missing_seed_provenance"`
	}
	tasks := make([]tokenTask, 0, len(normalized.Tasks))
	for _, task := range normalized.Tasks {
		tasks = append(tasks, tokenTask{
			TaskID: task.TaskID, ProjectionRevision: task.ProjectionRevision,
			FrontierDigest: task.FrontierDigest, Completeness: task.Completeness,
			MissingSeedProvenance: task.MissingSeedProvenance,
		})
	}
	body := struct {
		Repository         string                  `json:"repository"`
		GenerationID       string                  `json:"generation_id"`
		Completeness       indexstore.Completeness `json:"completeness"`
		CompletenessReason indexstore.ReasonCode   `json:"completeness_reason,omitempty"`
		PolicyRevision     string                  `json:"policy_revision,omitempty"`
		Tasks              []tokenTask             `json:"tasks"`
		Edges              []GraphEdge             `json:"edges"`
		Gaps               []GraphGap              `json:"gaps"`
	}{
		Repository: normalized.Repository, GenerationID: normalized.GenerationID,
		Completeness: normalized.Completeness, CompletenessReason: normalized.CompletenessReason,
		PolicyRevision: normalized.PolicyRevision, Tasks: tasks, Edges: normalized.Edges, Gaps: normalized.Gaps,
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	canonical, err := indexstore.CanonicalJSON(encoded)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(canonical), nil
}

func canonicalObject(input json.RawMessage) (json.RawMessage, error) {
	if len(input) == 0 {
		return nil, nil
	}
	canonical, err := indexstore.CanonicalJSON(input)
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(canonical, &object); err != nil || object == nil {
		return nil, fmt.Errorf("must be a JSON object")
	}
	return canonical, nil
}
