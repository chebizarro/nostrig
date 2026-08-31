package materializer

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// State returns a defensive, canonical view of the currently materialized task.
// Unlike Snapshot, it deliberately permits early revisions that do not yet have
// the title, status, and status category required for checkpoint publication.
func (m *TaskMaterializer) State() (protocol.TaskStateV3, error) {
	if m == nil {
		return protocol.TaskStateV3{}, materializerError(CodeInvalidEvent, "materializer is nil")
	}
	task, err := m.materializedTask()
	if err != nil {
		return protocol.TaskStateV3{}, materializerError(CodeInvalidValue, err.Error())
	}
	return task, nil
}

// Snapshot returns a defensive, canonical, validator-approved checkpoint body.
// It constructs no signature and performs no publication.
func (m *TaskMaterializer) Snapshot() (protocol.TaskCheckpointV3, error) {
	if m == nil {
		return protocol.TaskCheckpointV3{}, materializerError(CodeInvalidEvent, "materializer is nil")
	}
	task, err := m.materializedTask()
	if err != nil {
		return protocol.TaskCheckpointV3{}, materializerError(CodeInvalidValue, err.Error())
	}
	purged := isPurgedTask(task)
	if purged {
		task = redactPurgedTask(task)
	}
	if strings.TrimSpace(task.Title) == "" || strings.TrimSpace(task.Status) == "" || !task.StatusCategory.Valid() {
		return protocol.TaskCheckpointV3{}, materializerError(CodeInvalidValue, "task title, status, and status_category are required")
	}
	compatibilityRevision, err := V2CompatibilityRevision(task)
	if err != nil {
		return protocol.TaskCheckpointV3{}, materializerError(CodeInvalidValue, fmt.Sprintf("V2 compatibility projection: %v", err))
	}
	frontier := m.Frontier()
	policy, policyEventID := m.policyReference()
	conflicts := m.checkpointConflicts()
	if purged {
		conflicts = nil
	}
	checkpoint := protocol.TaskCheckpointV3{
		Schema:                protocol.SchemaTaskCheckpointV3,
		Repository:            m.coordinate.Repository,
		Policy:                policy,
		PolicyEventID:         policyEventID,
		ProtocolVersion:       m.config.ProtocolVersion,
		MaterializerVersion:   m.config.MaterializerVersion,
		Frontier:              frontier,
		FrontierDigest:        protocol.FrontierDigest(frontier),
		CompatibilityRevision: compatibilityRevision,
		Task:                  task,
		Conflicts:             conflicts,
	}
	if _, err := protocol.ValidateTaskCheckpointEvent(checkpointValidationEvent(checkpoint)); err != nil {
		code := CodeInvalidValue
		if strings.Contains(err.Error(), "at most") || strings.Contains(err.Error(), "exceed") || strings.Contains(err.Error(), "too large") {
			code = CodeProtocolLimit
		}
		return protocol.TaskCheckpointV3{}, materializerError(code, fmt.Sprintf("constructed checkpoint failed protocol validation: %v", err))
	}
	return checkpoint, nil
}

func (m *TaskMaterializer) materializedTask() (protocol.TaskStateV3, error) {
	task, err := materializeScalars(m.coordinate, m.baseTask, m.registers)
	if err != nil {
		return protocol.TaskStateV3{}, err
	}
	if err := projectSets(&task, m.sets, m.nodes); err != nil {
		return protocol.TaskStateV3{}, err
	}
	projectDependencies(&task, m.dependencies, m.nodes)
	if err := projectStreams(&task, m.streams, m.nodes); err != nil {
		return protocol.TaskStateV3{}, err
	}
	if err := projectCommentCount(&task, m.comments, m.legacyCommentBaseline); err != nil {
		return protocol.TaskStateV3{}, err
	}
	return canonicalTaskState(task)
}

func materializerError(code RejectionCode, message string) *Error {
	return &Error{Code: code, Message: message}
}

func checkpointValidationEvent(checkpoint protocol.TaskCheckpointV3) *gonostr.Event {
	content, _ := json.Marshal(checkpoint)
	d, _ := protocol.TaskCheckpointDValue(checkpoint.Repository, checkpoint.Task.ID)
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
	for _, projectID := range checkpoint.Task.ProjectIDs {
		tags = append(tags, gonostr.Tag{"project", projectID})
	}
	return &gonostr.Event{Kind: gonostr.Kind(protocol.KindTaskCheckpoint), Tags: tags, Content: string(content)}
}

func cloneTaskState(input protocol.TaskStateV3) (protocol.TaskStateV3, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return protocol.TaskStateV3{}, err
	}
	var output protocol.TaskStateV3
	if err := json.Unmarshal(raw, &output); err != nil {
		return protocol.TaskStateV3{}, err
	}
	return output, nil
}

func canonicalTaskState(task protocol.TaskStateV3) (protocol.TaskStateV3, error) {
	cloned, err := cloneTaskState(task)
	if err != nil {
		return protocol.TaskStateV3{}, err
	}
	if cloned.ParentID == "" && cloned.Epic != "" {
		cloned.ParentID = cloned.Epic
	}
	cloned.Epic = cloned.ParentID
	for _, values := range []*[]string{
		&cloned.Skills, &cloned.SpecIDs, &cloned.ProjectIDs, &cloned.LabelIDs,
		&cloned.Labels, &cloned.DependsOn, &cloned.Commits, &cloned.PullRequests,
		&cloned.CustomerRequestRefs, &cloned.IntakeRequestRefs, &cloned.Aliases,
	} {
		*values = canonicalStrings(*values)
	}
	sort.Slice(cloned.Dependencies, func(i, j int) bool {
		left, right := cloned.Dependencies[i], cloned.Dependencies[j]
		if left.EdgeID != right.EdgeID {
			return left.EdgeID < right.EdgeID
		}
		if left.Target != right.Target {
			return left.Target < right.Target
		}
		return left.Type < right.Type
	})
	sort.Slice(cloned.Patches, func(i, j int) bool { return artifactKey(cloned.Patches[i]) < artifactKey(cloned.Patches[j]) })
	sort.Slice(cloned.Evidence, func(i, j int) bool { return artifactKey(cloned.Evidence[i]) < artifactKey(cloned.Evidence[j]) })
	sort.Slice(cloned.ExecutionAttempts, func(i, j int) bool { return cloned.ExecutionAttempts[i].ID < cloned.ExecutionAttempts[j].ID })
	sort.Slice(cloned.AgentSessions, func(i, j int) bool { return cloned.AgentSessions[i].ID < cloned.AgentSessions[j].ID })
	for i := range cloned.ExecutionAttempts {
		cloned.ExecutionAttempts[i].Commits = canonicalStrings(cloned.ExecutionAttempts[i].Commits)
		cloned.ExecutionAttempts[i].PullRequests = canonicalStrings(cloned.ExecutionAttempts[i].PullRequests)
		sort.Slice(cloned.ExecutionAttempts[i].Patches, func(a, b int) bool {
			return artifactKey(cloned.ExecutionAttempts[i].Patches[a]) < artifactKey(cloned.ExecutionAttempts[i].Patches[b])
		})
		sort.Slice(cloned.ExecutionAttempts[i].Evidence, func(a, b int) bool {
			return artifactKey(cloned.ExecutionAttempts[i].Evidence[a]) < artifactKey(cloned.ExecutionAttempts[i].Evidence[b])
		})
	}
	if cloned.Metadata != nil && len(cloned.Metadata) == 0 {
		cloned.Metadata = nil
	}
	if display := cloned.Metadata[protocol.DisplayAliasMetadataKey]; display != "" {
		if _, err := nip34.ParseDisplayAlias(display); err != nil {
			return protocol.TaskStateV3{}, fmt.Errorf("invalid certified display alias: %w", err)
		}
		found := false
		for _, alias := range cloned.Aliases {
			if alias == display {
				found = true
				break
			}
		}
		if !found {
			return protocol.TaskStateV3{}, fmt.Errorf("certified display alias is absent from aliases")
		}
	}
	return cloned, nil
}

func canonicalStrings(input []string) []string {
	if len(input) == 0 {
		return nil
	}
	output := append([]string(nil), input...)
	sort.Strings(output)
	result := output[:0]
	for _, value := range output {
		if len(result) == 0 || result[len(result)-1] != value {
			result = append(result, value)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func artifactKey(artifact protocol.TaskArtifact) string {
	raw, _ := json.Marshal(artifact)
	return string(raw)
}

func (m *TaskMaterializer) checkpointConflicts() []protocol.FieldConflict {
	output := protocolConflicts(m.Conflicts())
	sort.Slice(output, func(i, j int) bool {
		if output[i].Field != output[j].Field {
			return output[i].Field < output[j].Field
		}
		if output[i].WinnerEventID != output[j].WinnerEventID {
			return output[i].WinnerEventID < output[j].WinnerEventID
		}
		return output[i].LoserEventID < output[j].LoserEventID
	})
	if len(output) == 0 {
		return nil
	}
	return output
}
