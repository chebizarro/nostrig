package materializer

import (
	"fmt"
	"sort"
	"strings"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

// ProjectV3ToV2 performs the pure, intentionally lossy compatibility
// projection into the existing Beads/V2 wire model.
func ProjectV3ToV2(state protocol.TaskStateV3) (*beadspb.Issue, error) {
	doc, err := projectV3Document(state)
	if err != nil {
		return nil, err
	}
	return taskmodel.ToProto(doc)
}

// V2CompatibilityRevision hashes the normalized semantic V2 projection. It is
// independent of event signing, publication time, and metadata map insertion
// order.
func V2CompatibilityRevision(state protocol.TaskStateV3) (string, error) {
	doc, err := projectV3Document(state)
	if err != nil {
		return "", err
	}
	revision := taskmodel.MaterialRevision(doc)
	if revision == "" {
		return "", fmt.Errorf("could not compute V2 material revision")
	}
	return revision, nil
}

func projectV3Document(state protocol.TaskStateV3) (*taskmodel.IssueDocument, error) {
	if isPurgedTask(state) {
		state = redactPurgedTask(state)
	}
	priority := ""
	if state.Priority != nil {
		switch *state.Priority {
		case 0, 1, 2, 3, 4, 9:
			priority = fmt.Sprintf("P%d", *state.Priority)
		default:
			return nil, fmt.Errorf("priority %d is not representable in V2", *state.Priority)
		}
	}
	// Rich V3-only planning and lifecycle fields (estimates, deadlines,
	// deferral/archive/delete metadata, design, skills/spec IDs, duplicate and
	// supersede targets, pin/hook flags, and workflow category details) are
	// intentionally omitted. The legacy status vocabulary is projected below.
	parentID := state.ParentID
	if parentID == "" {
		parentID = state.Epic
	}
	doc := &taskmodel.IssueDocument{
		ID: state.ID, Title: state.Title, Description: state.Description,
		Status: v2Status(state.Status, state.StatusCategory), Priority: priority,
		IssueType: state.IssueType, Assignee: state.Assignee, Owner: state.Owner,
		Created: unixRFC3339(state.CreatedAt), CreatedBy: state.CreatedBy, Updated: unixRFC3339(state.UpdatedAt),
		Started: unixRFC3339(state.StartedAt), Claimed: unixRFC3339(state.ClaimedAt),
		Blocked: unixRFC3339(state.BlockedAt), Reviewed: unixRFC3339(state.ReviewedAt), Closed: unixRFC3339(state.ClosedAt),
		CloseReason: state.CloseReason, StatusReason: state.StatusReason,
		BlockerDescription: state.BlockerDescription, AcceptanceCriteria: state.AcceptanceCriteria,
		Notes: state.Notes, Labels: append([]string(nil), state.Labels...),
		DependencyCount: cloneInt32(state.DependencyCount), DependentCount: cloneInt32(state.DependentCount),
		CommentCount: cloneInt32(state.CommentCount), Branch: state.Branch,
		Commits: append([]string(nil), state.Commits...), PullRequests: append([]string(nil), state.PullRequests...),
		Project: state.Project, Epic: parentID, Queue: state.Queue, Repository: state.Repository,
		Metadata: cloneStringMap(state.Metadata),
	}
	for _, dependency := range state.Dependencies {
		if !v2DependencyType(dependency.Type) || !localV2Target(dependency.Target) {
			continue
		}
		doc.Dependencies = append(doc.Dependencies, taskmodel.DependencyDocument{
			IssueID: state.ID, DependsOnID: dependency.Target, Type: dependency.Type,
			Created: unixRFC3339(dependency.CreatedAt), CreatedBy: dependency.CreatedBy,
			Metadata: string(dependency.Metadata),
		})
	}
	if len(state.Dependencies) != 0 {
		// V3 aggregate counts include relations and external targets that V2
		// deliberately cannot represent. Derive the compatibility count only
		// from the edges that survived projection.
		if len(doc.Dependencies) == 0 {
			doc.DependencyCount = nil
		} else {
			count := int32(len(doc.Dependencies))
			doc.DependencyCount = &count
		}
	} else {
		for _, target := range canonicalStrings(state.DependsOn) {
			if localV2Target(target) {
				doc.Dependencies = append(doc.Dependencies, taskmodel.DependencyDocument{
					IssueID: state.ID, DependsOnID: target, Type: "blocks",
				})
			}
		}
	}
	// Legacy checkpoints are representable; new comment stream bodies are not
	// embedded in TaskStateV3 and therefore remain joined data.
	for _, checkpoint := range state.Checkpoints {
		doc.Checkpoints = append(doc.Checkpoints, taskmodel.CheckpointDocument{
			ID: checkpoint.ID, Actor: checkpoint.Actor, Status: checkpoint.Status,
			Summary: checkpoint.Summary, Created: unixRFC3339(checkpoint.CreatedAt),
			Evidence: projectArtifacts(checkpoint.Evidence),
		})
	}
	doc.Patches = projectArtifacts(state.Patches)
	doc.Evidence = projectArtifacts(state.Evidence)
	if state.Review != nil {
		doc.Review = &taskmodel.ReviewDocument{
			Required: state.Review.Required, Requirements: append([]string(nil), state.Review.Requirements...),
			Reviewer: state.Review.Reviewer, State: state.Review.State,
		}
	}
	if state.QualityGate != nil {
		doc.QualityGate = &taskmodel.QualityGateDocument{
			Required: state.QualityGate.Required, State: state.QualityGate.State,
			Source: state.QualityGate.Source, Reason: state.QualityGate.Reason,
			Checked: unixRFC3339(state.QualityGate.CheckedAt), Evidence: projectArtifacts(state.QualityGate.Evidence),
		}
	}
	for _, execution := range state.ExecutionAttempts {
		doc.ExecutionAttempts = append(doc.ExecutionAttempts, taskmodel.ExecutionDocument{
			ID: execution.ID, Agent: execution.Agent, AgentSession: execution.AgentSession,
			Status: execution.Status, Started: unixRFC3339(execution.StartedAt), Ended: unixRFC3339(execution.EndedAt),
			Branch: execution.Branch, Commits: append([]string(nil), execution.Commits...),
			Patches: projectArtifacts(execution.Patches), PullRequests: append([]string(nil), execution.PullRequests...),
			Evidence: projectArtifacts(execution.Evidence), StatusReason: execution.StatusReason,
		})
	}
	for _, session := range state.AgentSessions {
		projected := taskmodel.AgentSessionDocument{
			ID: session.ID, Agent: session.Agent, Status: session.Status,
			Started: unixRFC3339(session.StartedAt), Ended: unixRFC3339(session.EndedAt),
		}
		if session.Transcript != nil {
			artifact := projectArtifact(*session.Transcript)
			projected.Transcript = &artifact
		}
		doc.AgentSessions = append(doc.AgentSessions, projected)
	}
	// taskmodel.Normalize requires legacy DependsOn to agree with typed edges.
	sort.Slice(doc.Dependencies, func(i, j int) bool {
		if doc.Dependencies[i].DependsOnID != doc.Dependencies[j].DependsOnID {
			return doc.Dependencies[i].DependsOnID < doc.Dependencies[j].DependsOnID
		}
		return doc.Dependencies[i].Type < doc.Dependencies[j].Type
	})
	return taskmodel.Normalize(doc)
}

// V2StatusFor exposes the frozen compatibility mapping so a coordinator can
// keep the V2 document it is about to publish in agreement with the V3 state a
// configured transition produces. It is the same function the projection uses;
// there is deliberately no second mapping.
func V2StatusFor(status string, category protocol.StatusCategory) string {
	return v2Status(status, category)
}

func v2Status(status string, category protocol.StatusCategory) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "open", "in_progress", "blocked", "closed", "deferred":
		return strings.ToLower(strings.TrimSpace(status))
	}
	switch category {
	case protocol.StatusStarted:
		return "in_progress"
	case protocol.StatusCompleted, protocol.StatusCanceled:
		return "closed"
	default:
		return "open"
	}
}

func v2DependencyType(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "blocks", "blocked-by", "parent-child", "discovered-from":
		return true
	default:
		return false
	}
}

func localV2Target(target string) bool {
	if strings.HasPrefix(target, "external:") {
		return false
	}
	parts := strings.SplitN(target, ":", 3)
	return !(len(parts) == 3 && len(parts[1]) == 64)
}

func unixRFC3339(value *int64) string {
	if value == nil {
		return ""
	}
	return time.Unix(*value, 0).UTC().Format(time.RFC3339Nano)
}

func cloneInt32(value *int32) *int32 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func cloneStringMap(input map[string]string) map[string]string {
	if len(input) == 0 {
		return nil
	}
	output := make(map[string]string, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func projectArtifacts(input []protocol.TaskArtifact) []taskmodel.ArtifactDocument {
	if len(input) == 0 {
		return nil
	}
	output := make([]taskmodel.ArtifactDocument, len(input))
	for i, artifact := range input {
		output[i] = projectArtifact(artifact)
	}
	return output
}

func projectArtifact(artifact protocol.TaskArtifact) taskmodel.ArtifactDocument {
	return taskmodel.ArtifactDocument{
		Kind: artifact.Kind, URL: artifact.URL, SHA256: artifact.SHA256,
		MediaType: artifact.MediaType, SizeBytes: artifact.SizeBytes,
		Name: artifact.Name, Reference: artifact.Reference, ExpiresAt: cloneInt64(artifact.ExpiresAt),
	}
}
