package materializer

import (
	"encoding/json"
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type appendStreams map[StreamKind]map[string]AppendEntry

func cloneStreams(input appendStreams) appendStreams {
	output := make(appendStreams, len(input))
	for stream, entries := range input {
		cloned := make(map[string]AppendEntry, len(entries))
		for eventID, entry := range entries {
			entry.Parents = append([]string(nil), entry.Parents...)
			entry.Value = cloneRaw(entry.Value)
			cloned[eventID] = entry
		}
		output[stream] = cloned
	}
	return output
}

func addStreamEntry(streams appendStreams, stream StreamKind, node *operationNode, value json.RawMessage) {
	entries := streams[stream]
	if entries == nil {
		entries = make(map[string]AppendEntry)
		streams[stream] = entries
	}
	entries[node.context.EventID] = AppendEntry{
		Stream: stream, Version: versionRef(node.context),
		Parents: append([]string(nil), node.parents...), Value: cloneRaw(value),
	}
}

func orderedStreamEntries(entries map[string]AppendEntry, nodes map[string]*operationNode) []AppendEntry {
	if len(entries) == 0 {
		return nil
	}
	indegree := make(map[string]int, len(entries))
	children := make(map[string][]string, len(entries))
	for eventID := range entries {
		indegree[eventID] = 0
	}
	for descendantID := range entries {
		descendant := nodes[descendantID]
		if descendant == nil {
			continue
		}
		for ancestorID := range entries {
			if ancestorID == descendantID {
				continue
			}
			if _, causal := descendant.ancestors[ancestorID]; causal {
				children[ancestorID] = append(children[ancestorID], descendantID)
				indegree[descendantID]++
			}
		}
	}
	ready := make([]string, 0)
	for eventID, degree := range indegree {
		if degree == 0 {
			ready = append(ready, eventID)
		}
	}
	sortReadyEntries(ready, entries)
	output := make([]AppendEntry, 0, len(entries))
	for len(ready) != 0 {
		eventID := ready[0]
		ready = ready[1:]
		entry := entries[eventID]
		entry.Parents = append([]string(nil), entry.Parents...)
		entry.Value = cloneRaw(entry.Value)
		output = append(output, entry)
		for _, childID := range children[eventID] {
			indegree[childID]--
			if indegree[childID] == 0 {
				ready = append(ready, childID)
			}
		}
		sortReadyEntries(ready, entries)
	}
	return output
}

func sortReadyEntries(ready []string, entries map[string]AppendEntry) {
	sort.Slice(ready, func(i, j int) bool {
		return compareVersion(entries[ready[i]].Version, entries[ready[j]].Version) < 0
	})
}

// AppendEntries returns one immutable stream in deterministic causal order.
func (m *TaskMaterializer) AppendEntries(stream StreamKind) []AppendEntry {
	if m == nil {
		return nil
	}
	return orderedStreamEntries(m.streams[stream], m.nodes)
}

func projectStreams(task *protocol.TaskStateV3, streams appendStreams, nodes map[string]*operationNode) error {
	checkpointEntries := orderedStreamEntries(streams[StreamCheckpoint], nodes)
	for _, entry := range checkpointEntries {
		var payload CheckpointAppendPayload
		if err := json.Unmarshal(entry.Value, &payload); err != nil {
			return err
		}
		createdAt := entry.Version.CreatedAt
		if payload.AssertedCreatedAt != nil {
			createdAt = *payload.AssertedCreatedAt
		}
		// The actor the checkpoint names, or the signer when it named none.
		// Under dual-write the signer is the coordinator, so deriving the actor
		// from it would attribute every agent's checkpoint to the service.
		actor := payload.Actor
		if actor == "" {
			actor = entry.Version.Signer
		}
		record := protocol.TaskCheckpointRecord{
			ID: payload.ID, Actor: actor, Status: payload.Status,
			Summary: payload.Summary, CreatedAt: &createdAt,
			Evidence: cloneArtifacts(payload.Evidence),
		}
		task.Checkpoints = append(task.Checkpoints, record)
	}
	return nil
}

func cloneArtifacts(input []protocol.TaskArtifact) []protocol.TaskArtifact {
	if len(input) == 0 {
		return nil
	}
	return append([]protocol.TaskArtifact(nil), input...)
}
