package nostr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// BuildManifestOperationEvent constructs an unsigned, structurally valid kind-1900
// event. Signing is deliberately owned by the caller so causal operation chains
// can use each preceding signed event ID as a parent.
func BuildManifestOperationEvent(operation protocol.Operation, at time.Time) (*gonostr.Event, error) {
	operation.Parents = sortedStrings(operation.Parents)
	operation.ObservedAdds = sortedStrings(operation.ObservedAdds)
	operation.Targets = sortedStrings(operation.Targets)
	if operation.Op == protocol.OpMemoryAppend {
		_, canonical, err := protocol.CanonicalMemoryAppendPayload(&operation, "")
		if err != nil {
			return nil, fmt.Errorf("canonicalize memory operation value: %w", err)
		}
		operation.Value = canonical
	}
	if len(operation.Value) != 0 {
		canonical, err := canonicalManifestJSON(operation.Value)
		if err != nil {
			return nil, fmt.Errorf("canonicalize operation value: %w", err)
		}
		operation.Value = canonical
	}
	if operation.Edge != nil && len(operation.Edge.Metadata) != 0 {
		canonical, err := canonicalManifestJSON(operation.Edge.Metadata)
		if err != nil {
			return nil, fmt.Errorf("canonicalize dependency metadata: %w", err)
		}
		operation.Edge.Metadata = canonical
	}
	content, err := json.Marshal(operation)
	if err != nil {
		return nil, fmt.Errorf("encode manifest operation: %w", err)
	}
	tags := gonostr.Tags{
		{protocol.TagSchema, operation.Schema},
		{protocol.TagTopic, operation.Domain.Topic()},
		{protocol.TagOp, string(operation.Op)},
		{protocol.TagAddress, operation.Repository},
		{protocol.TagAddress, operation.Policy},
	}
	for _, target := range operation.Targets {
		tags = append(tags, gonostr.Tag{protocol.TagAddress, target})
	}
	if operation.Workflow != "" {
		tags = append(tags, gonostr.Tag{protocol.TagAddress, operation.Workflow})
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindOperation),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags:      tags,
		Content:   string(content),
	}
	if _, err := protocol.ValidateOperationEvent(event); err != nil {
		return nil, fmt.Errorf("validate manifest operation event: %w", err)
	}
	return event, nil
}

// BuildManifestCollaborationEntityEvent constructs an unsigned, structurally
// valid kind-30910 event. Entity-specific typed data is validated by protocol.
func BuildManifestCollaborationEntityEvent(entity protocol.CollaborationEntity, at time.Time) (*gonostr.Event, error) {
	if len(entity.Data) != 0 {
		canonical, err := canonicalManifestJSON(entity.Data)
		if err != nil {
			return nil, fmt.Errorf("canonicalize collaboration entity data: %w", err)
		}
		entity.Data = canonical
	}
	content, err := json.Marshal(entity)
	if err != nil {
		return nil, fmt.Errorf("encode manifest collaboration entity: %w", err)
	}
	d, err := protocol.EntityDValue(entity.Type, entity.Scope, entity.ID)
	if err != nil {
		return nil, fmt.Errorf("build collaboration entity coordinate: %w", err)
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindCollaborationEntity),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags: gonostr.Tags{
			{protocol.TagSchema, entity.Schema},
			{protocol.TagD, d},
			{protocol.TagTopic, entity.Type.Topic()},
			{protocol.TagAddress, entity.Scope},
		},
		Content: string(content),
	}
	if _, err := protocol.ValidateCollaborationEntityEvent(event); err != nil {
		return nil, fmt.Errorf("validate manifest collaboration entity event: %w", err)
	}
	return event, nil
}

// BuildFormulaEntityEvent constructs an unsigned typed kind-30910 formula entity.
func BuildFormulaEntityEvent(formula protocol.FormulaV1, repository string, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildFormulaEntity(formula, repository)
	if err != nil {
		return nil, fmt.Errorf("build formula entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildMoleculeRunEntityEvent constructs an unsigned typed kind-30910 run entity.
func BuildMoleculeRunEntityEvent(run protocol.MoleculeRunV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildMoleculeRunEntity(run)
	if err != nil {
		return nil, fmt.Errorf("build molecule run entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildWorkflowConfigurationEntityEvent constructs an unsigned typed kind-30910
// workflow-configuration entity. The caller signs it, so a configuration is
// always the statement of an identified author rather than of the service.
func BuildWorkflowConfigurationEntityEvent(configuration protocol.WorkflowConfigurationV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildWorkflowConfigurationEntity(configuration)
	if err != nil {
		return nil, fmt.Errorf("build workflow configuration entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildProjectEntityEvent constructs an unsigned typed kind-30910
// project-family entity. The caller signs it, so a project is always the
// statement of an identified author rather than of the service.
func BuildProjectEntityEvent(payload protocol.ProjectV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildProjectEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build project entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildCycleEntityEvent constructs an unsigned typed kind-30910 cycle entity.
// The caller signs it, so a cycle's schedule, targets, and close facts are
// always the statement of an identified author rather than of the service.
func BuildCycleEntityEvent(payload protocol.CycleV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildCycleEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build cycle entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildSavedViewEntityEvent constructs an unsigned typed kind-30910 saved-view
// entity. The caller signs it, so the question a team looks at is always the
// statement of an identified author rather than of the service -- which is also
// what lets a relay-direct client verify it without asking anyone.
func BuildSavedViewEntityEvent(payload protocol.SavedViewV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildSavedViewEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build saved view entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildViewUserIntentEntityEvent constructs an unsigned typed kind-30910
// per-user view intent. It is signed by its owner, so a favorite is one
// principal's own statement rather than a row somebody wrote for them.
func BuildViewUserIntentEntityEvent(payload protocol.ViewUserIntentV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildViewUserIntentEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build view user intent entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildMemorySnapshotEvent constructs an unsigned kind-30910 memory snapshot.
func BuildMemorySnapshotEvent(snapshot protocol.MemorySnapshotV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildMemorySnapshotEntity(snapshot)
	if err != nil {
		return nil, fmt.Errorf("build memory snapshot entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildManifestCheckpointEvent constructs an unsigned, structurally valid
// kind-30911 event from a frozen-materializer snapshot.
func BuildManifestCheckpointEvent(checkpoint protocol.TaskCheckpointV3, at time.Time) (*gonostr.Event, error) {
	content, err := json.Marshal(checkpoint)
	if err != nil {
		return nil, fmt.Errorf("encode manifest checkpoint: %w", err)
	}
	d, err := protocol.TaskCheckpointDValue(checkpoint.Repository, checkpoint.Task.ID)
	if err != nil {
		return nil, fmt.Errorf("build checkpoint coordinate: %w", err)
	}
	tags := gonostr.Tags{
		{protocol.TagSchema, checkpoint.Schema},
		{protocol.TagD, d},
		{protocol.TagTopic, "manifest:task-checkpoint"},
		{protocol.TagAddress, checkpoint.Repository},
		{protocol.TagAddress, checkpoint.Policy},
	}
	for _, indexed := range []struct{ tag, value string }{
		{"status", checkpoint.Task.Status},
		{"status-category", string(checkpoint.Task.StatusCategory)},
		{"team", checkpoint.Task.TeamID},
		{"workflow-state", checkpoint.Task.WorkflowStateID},
		{"assignee", checkpoint.Task.Assignee},
		{"cycle", checkpoint.Task.CycleID},
	} {
		if indexed.value != "" {
			tags = append(tags, gonostr.Tag{indexed.tag, indexed.value})
		}
	}
	for _, projectID := range sortedStrings(checkpoint.Task.ProjectIDs) {
		tags = append(tags, gonostr.Tag{"project", projectID})
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindTaskCheckpoint),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags:      tags,
		Content:   string(content),
	}
	if _, err := protocol.ValidateTaskCheckpointEvent(event); err != nil {
		return nil, fmt.Errorf("validate manifest checkpoint event: %w", err)
	}
	return event, nil
}

func canonicalManifestJSON(raw json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values")
		}
		return nil, err
	}
	return json.Marshal(value)
}

func sortedStrings(input []string) []string {
	if len(input) == 0 {
		return nil
	}
	output := append([]string(nil), input...)
	sort.Strings(output)
	return output
}
