package taskfabric

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultDependencyType              = "blocks"
	executionAttemptStatusSuperseded   = "superseded"
	executionAttemptSupersededByPrefix = "superseded by "
)

type typedDependencyMutation struct {
	TaskID   string
	Type     string
	Metadata string
}

func normalizeTaskIssue(issue *beadspb.Issue) (*beadspb.Issue, error) {
	doc, err := taskmodel.FromProto(issue)
	if err != nil {
		return nil, err
	}
	return taskmodel.ToProto(doc)
}

// applyDependencyMutations keeps typed v2 dependencies authoritative. Legacy
// add/remove parameters remain compatible and map only to the "blocks" type.
func applyDependencyMutations(issue *beadspb.Issue, params map[string]any, actor string, now time.Time) error {
	legacyAdds := cleanTaskIDs(paramList(params, "add_dependencies"))
	legacyRemoves := cleanTaskIDs(paramList(params, "remove_dependencies"))
	typedAdds, err := typedDependencyParams(params, "add_typed_dependencies", true)
	if err != nil {
		return err
	}
	typedRemoves, err := typedDependencyParams(params, "remove_typed_dependencies", false)
	if err != nil {
		return err
	}
	if len(legacyAdds)+len(legacyRemoves)+len(typedAdds)+len(typedRemoves) == 0 {
		return nil
	}
	doc, err := taskmodel.FromProto(issue)
	if err != nil {
		return err
	}
	for _, id := range legacyAdds {
		typedAdds = append(typedAdds, typedDependencyMutation{TaskID: id, Type: defaultDependencyType})
	}
	for _, id := range legacyRemoves {
		typedRemoves = append(typedRemoves, typedDependencyMutation{TaskID: id, Type: defaultDependencyType})
	}
	remove := map[string]struct{}{}
	for _, dep := range typedRemoves {
		remove[dependencyKey(dep.TaskID, dep.Type)] = struct{}{}
	}
	kept := doc.Dependencies[:0]
	seen := map[string]struct{}{}
	for _, dep := range doc.Dependencies {
		key := dependencyKey(dep.DependsOnID, dep.Type)
		if _, drop := remove[key]; drop {
			continue
		}
		kept = append(kept, dep)
		seen[key] = struct{}{}
	}
	doc.Dependencies = kept
	for _, dep := range typedAdds {
		if dep.TaskID == doc.ID {
			return fmt.Errorf("task cannot depend on itself")
		}
		key := dependencyKey(dep.TaskID, dep.Type)
		if _, exists := seen[key]; exists {
			continue
		}
		doc.Dependencies = append(doc.Dependencies, taskmodel.DependencyDocument{
			IssueID: doc.ID, DependsOnID: dep.TaskID, Type: dep.Type,
			Created: now.UTC().Format(time.RFC3339Nano), CreatedBy: actor, Metadata: dep.Metadata,
		})
		seen[key] = struct{}{}
	}
	// Normalize derives the compatibility target list from typed relations.
	doc.DependsOn = nil
	normalized, err := taskmodel.ToProto(doc)
	if err != nil {
		return err
	}
	proto.Reset(issue)
	proto.Merge(issue, normalized)
	alignDependencyCompatibilityCount(issue)
	return nil
}

func typedDependencyParams(params map[string]any, key string, allowMetadata bool) ([]typedDependencyMutation, error) {
	raw, ok := params[key]
	if !ok || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array", key)
	}
	out := make([]typedDependencyMutation, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s entries must be objects", key)
		}
		for field := range m {
			if field != "task_id" && field != "depends_on_id" && field != "type" && (field != "metadata" || !allowMetadata) {
				return nil, fmt.Errorf("unknown %s field %q", key, field)
			}
		}
		id := strings.TrimPrefix(mapString(m, "task_id"), "task:")
		if id == "" {
			id = strings.TrimPrefix(mapString(m, "depends_on_id"), "task:")
		}
		typ := strings.ToLower(mapString(m, "type"))
		if id == "" || typ == "" {
			return nil, fmt.Errorf("%s entries require task_id and type", key)
		}
		switch typ {
		case "blocks", "blocked-by", "parent-child", "discovered-from":
		default:
			return nil, fmt.Errorf("invalid dependency type %q", typ)
		}
		out = append(out, typedDependencyMutation{TaskID: id, Type: typ, Metadata: mapString(m, "metadata")})
	}
	return out, nil
}

// protocolDependencyDelta parses the strict V3-only request vocabulary. It
// never mutates the compatibility issue; callers must carry the returned delta
// through validation and operation compilation.
func protocolDependencyDelta(params map[string]any, taskID, commandID string) (dependency.EdgeDelta, bool, error) {
	_, hasAdds := params["add_edges"]
	_, hasRemoves := params["remove_edge_ids"]
	if !hasAdds && !hasRemoves {
		return dependency.EdgeDelta{}, false, nil
	}
	delta := dependency.EdgeDelta{}
	if hasAdds {
		raw := params["add_edges"]
		items, ok := raw.([]any)
		if !ok {
			return dependency.EdgeDelta{}, true, fmt.Errorf("add_edges must be an array")
		}
		for _, item := range items {
			values, ok := item.(map[string]any)
			if !ok {
				return dependency.EdgeDelta{}, true, fmt.Errorf("add_edges entries must be objects")
			}
			for field := range values {
				switch field {
				case "edge_id", "target", "type", "gate_mode", "metadata":
				default:
					return dependency.EdgeDelta{}, true, fmt.Errorf("unknown add_edges field %q", field)
				}
			}
			edge := protocol.DependencyEdge{Source: strings.TrimPrefix(strings.TrimSpace(taskID), "task:")}
			for field, destination := range map[string]*string{"edge_id": &edge.ID, "target": &edge.Target, "type": &edge.Type, "gate_mode": &edge.GateMode} {
				value, present := values[field]
				if !present {
					continue
				}
				text, ok := value.(string)
				if !ok {
					return dependency.EdgeDelta{}, true, fmt.Errorf("add_edges field %s must be a string", field)
				}
				*destination = text
			}
			if edge.Target == "" || edge.Type == "" {
				return dependency.EdgeDelta{}, true, fmt.Errorf("add_edges entries require target and type")
			}
			if metadata, present := values["metadata"]; present {
				object, ok := metadata.(map[string]any)
				if !ok || object == nil {
					return dependency.EdgeDelta{}, true, fmt.Errorf("add_edges metadata must be an object")
				}
				edge.Metadata, _ = json.Marshal(object)
			}
			delta.Adds = append(delta.Adds, edge)
		}
	}
	if hasRemoves {
		items, ok := params["remove_edge_ids"].([]any)
		if !ok {
			return dependency.EdgeDelta{}, true, fmt.Errorf("remove_edge_ids must be an array")
		}
		for _, item := range items {
			id, ok := item.(string)
			if !ok {
				return dependency.EdgeDelta{}, true, fmt.Errorf("remove_edge_ids entries must be strings")
			}
			delta.Removes = append(delta.Removes, id)
		}
	}
	canonical, err := dependency.NormalizeDelta(dependency.MutationRequest{
		SourceTaskID: taskID, CommandID: commandID, Delta: delta,
	})
	if err != nil {
		return dependency.EdgeDelta{}, true, err
	}
	return canonical, true, nil
}

func mergeDependencyDeltas(taskID, commandID string, legacy dependency.EdgeDelta, explicit *dependency.EdgeDelta) (dependency.EdgeDelta, error) {
	combined := dependency.EdgeDelta{Adds: append([]protocol.DependencyEdge(nil), legacy.Adds...), Removes: append([]string(nil), legacy.Removes...)}
	if explicit != nil {
		combined.Adds = append(combined.Adds, explicit.Adds...)
		combined.Removes = append(combined.Removes, explicit.Removes...)
	}
	return dependency.NormalizeDelta(dependency.MutationRequest{SourceTaskID: taskID, CommandID: commandID, Delta: combined})
}

// applyExplicitDependencyCompatibility mirrors only the four representable
// local relation types into the desired V2 document. Expanded relations, gates,
// and external targets remain exclusively V3.
func applyExplicitDependencyCompatibility(issue *beadspb.Issue, current []protocol.TaskDependency, delta dependency.EdgeDelta, actor string, at time.Time) (*beadspb.Issue, error) {
	out := cloneIssue(issue)
	if out == nil {
		return nil, fmt.Errorf("desired issue is required")
	}
	removed := map[string]struct{}{}
	for _, id := range delta.Removes {
		removed[id] = struct{}{}
	}
	remainingKeys := map[string]struct{}{}
	removedKeys := map[string]struct{}{}
	for _, edge := range current {
		if !v2DependencyRelation(edge.Type) || !localDependencyTarget(edge.Target) {
			continue
		}
		key := dependencyKey(edge.Target, edge.Type)
		if _, drop := removed[edge.EdgeID]; drop {
			removedKeys[key] = struct{}{}
		} else {
			remainingKeys[key] = struct{}{}
		}
	}
	kept := out.Dependencies[:0]
	seen := map[string]struct{}{}
	for _, item := range out.Dependencies {
		if item == nil {
			continue
		}
		key := dependencyKey(item.DependsOnId, item.Type)
		_, wasRemoved := removedKeys[key]
		_, stillLive := remainingKeys[key]
		if wasRemoved && !stillLive {
			continue
		}
		kept = append(kept, item)
		seen[key] = struct{}{}
	}
	out.Dependencies = kept
	for _, edge := range delta.Adds {
		if !v2DependencyRelation(edge.Type) || !localDependencyTarget(edge.Target) {
			continue
		}
		key := dependencyKey(edge.Target, edge.Type)
		if _, exists := seen[key]; exists {
			continue
		}
		out.Dependencies = append(out.Dependencies, &beadspb.Dependency{
			IssueId: out.Id, DependsOnId: edge.Target, Type: edge.Type,
			CreatedAt: timestamppb.New(at.UTC()), CreatedBy: actor, Metadata: string(edge.Metadata),
		})
		seen[key] = struct{}{}
	}
	alignDependencyCompatibilityCount(out)
	return normalizeTaskIssue(out)
}

// alignDependencyCompatibilityCount restates the V2 dependency count from the
// projected edge list.
//
// The V2 count is derived data, and the V3 compatibility projection derives it
// from exactly the edges that survive projection. A legacy document that
// carried the count it happened to be created with would disagree with its own
// projection the moment an edge was added, which is a shadow mismatch the
// coordinator is right to refuse -- and, without dual-write, a count that
// silently stopped describing the list beside it.
func alignDependencyCompatibilityCount(issue *beadspb.Issue) {
	if issue == nil {
		return
	}
	if len(issue.Dependencies) == 0 {
		issue.DependencyCount = nil
		return
	}
	count := int32(len(issue.Dependencies))
	issue.DependencyCount = &count
}

// alignCommentCompatibilityProjection restates the V2 comment surface from the
// V3 comment stream.
//
// Comments are not task scalars. They are their own operation stream, and the
// compatibility projection deliberately carries a count and no bodies -- a task
// mutation compiles no comment operation, so it cannot make a comment exist. An
// interchange export states each comment twice, once embedded in its task and
// once as its own record, so a document imported from one claims a comment
// stream this coordinator has not yet been asked to record. Without this, every
// task imported with a comment is refused for a count its own projection cannot
// reach, and the comment record that would have created it is never reached
// either.
func alignCommentCompatibilityProjection(issue *beadspb.Issue, current protocol.TaskStateV3) {
	if issue == nil {
		return
	}
	issue.Comments = nil
	if current.CommentCount == nil || *current.CommentCount == 0 {
		issue.CommentCount = nil
		return
	}
	count := *current.CommentCount
	issue.CommentCount = &count
}

// alignDependencyCompatibilityProvenance restates who recorded each V2
// dependency edge and when.
//
// Edge provenance is not carried by the operation that adds an edge: the
// materializer derives it from the operation event, so an edge the coordinator
// is about to sign will be recorded as authored by the coordinator at the
// mutation's own time, whatever the incoming document claimed. An imported
// document claims the exporting repository's provenance, so without this the
// projection and the legacy document disagree on every imported edge -- and a
// V2 reader would be shown provenance no event supports.
//
// An edge that already exists in V3 keeps the provenance V3 holds for it, so a
// mutation that does not touch an edge cannot appear to re-author it.
func alignDependencyCompatibilityProvenance(issue *beadspb.Issue, current []protocol.TaskDependency, actor string, at time.Time) {
	if issue == nil {
		return
	}
	existing := make(map[string]protocol.TaskDependency, len(current))
	for _, edge := range current {
		existing[dependencyKey(edge.Target, edge.Type)] = edge
	}
	for _, item := range issue.Dependencies {
		if item == nil {
			continue
		}
		if edge, ok := existing[dependencyKey(item.DependsOnId, item.Type)]; ok {
			if edge.CreatedAt != nil {
				item.CreatedAt = timestamppb.New(time.Unix(*edge.CreatedAt, 0).UTC())
			}
			if strings.TrimSpace(edge.CreatedBy) != "" {
				item.CreatedBy = edge.CreatedBy
			}
			continue
		}
		item.CreatedAt, item.CreatedBy = timestamppb.New(at.UTC()), actor
	}
}

func mapString(values map[string]any, key string) string {
	value, ok := values[key]
	if !ok || value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

func dependencyKey(id, typ string) string {
	return strings.TrimPrefix(strings.TrimSpace(id), "task:") + "|" + strings.ToLower(strings.TrimSpace(typ))
}

// recordDispatch creates the execution-attempt and optional session reference
// in the same CAS mutation as assignment/claim.
func recordDispatch(issue *beadspb.Issue, commandID gonostr.ID, agent, status string, params map[string]any, now time.Time) (string, string, error) {
	attemptID := stringParam(params, "execution_attempt_id")
	if attemptID == "" {
		attemptID = "attempt:" + commandID.Hex()
	}
	sessionID := stringParam(params, "agent_session_id")
	branch := stringParam(params, "branch")
	for _, attempt := range issue.ExecutionAttempts {
		if attempt == nil || attempt.Id != attemptID {
			continue
		}
		if attempt.Agent != agent || attempt.AgentSession != sessionID || attempt.Branch != branch {
			return "", "", fmt.Errorf("execution attempt %s already exists with different dispatch data", attemptID)
		}
		if isTerminalAttemptStatus(attempt.Status) {
			return "", "", fmt.Errorf("execution attempt %s is already terminal", attemptID)
		}
		if attempt.Status == status {
			return attemptID, sessionID, nil
		}
		// Claiming an existing assignment is the acknowledgement boundary for
		// its durable dispatch: preserve the attempt identity and advance it
		// atomically with the task claim.
		if attempt.Status == "dispatched" && status == "running" {
			attempt.Status = status
			return attemptID, sessionID, nil
		}
		return "", "", fmt.Errorf("execution attempt %s cannot transition from %s to %s", attemptID, attempt.Status, status)
	}
	for _, active := range issue.ExecutionAttempts {
		if active == nil || isTerminalAttemptStatus(active.Status) {
			continue
		}
		active.Status = executionAttemptStatusSuperseded
		active.StatusReason = executionAttemptSupersededByPrefix + attemptID
		active.EndedAt = timestamppb.New(now)
		if active.AgentSession == "" || active.AgentSession == sessionID {
			continue
		}
		for _, session := range issue.AgentSessions {
			if session == nil || session.Id != active.AgentSession || isTerminalSessionStatus(session.Status) {
				continue
			}
			session.Status = "cancelled"
			session.EndedAt = timestamppb.New(now)
		}
	}
	if active := activeAgentSession(issue); active != nil && active.Id != sessionID {
		return "", "", fmt.Errorf("agent session %s is still active", active.Id)
	}
	issue.ExecutionAttempts = append(issue.ExecutionAttempts, &beadspb.ExecutionAttempt{
		Id: attemptID, Agent: agent, AgentSession: sessionID, Status: status,
		StartedAt: timestamppb.New(now), Branch: branch,
	})
	if sessionID != "" {
		found := false
		for _, session := range issue.AgentSessions {
			if session != nil && session.Id == sessionID {
				if isTerminalSessionStatus(session.Status) {
					return "", "", fmt.Errorf("agent session %s is already terminal", sessionID)
				}
				if session.Agent != agent {
					return "", "", fmt.Errorf("agent session %s belongs to another agent", sessionID)
				}
				found = true
			}
		}
		if !found {
			issue.AgentSessions = append(issue.AgentSessions, &beadspb.AgentSessionReference{
				Id: sessionID, Agent: agent, Status: "active", StartedAt: timestamppb.New(now),
			})
		}
	}
	return attemptID, sessionID, nil
}

func applyExecutionUpdate(issue *beadspb.Issue, params map[string]any, actor string, restrictToActor bool, now time.Time) error {
	keys := []string{"execution_attempt_id", "attempt_status", "attempt_status_reason", "attempt_branch", "attempt_commits", "attempt_pull_requests", "attempt_evidence_ids", "agent_session_status"}
	changed := false
	for _, key := range keys {
		if _, ok := params[key]; ok {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	id := stringParam(params, "execution_attempt_id")
	var attempt *beadspb.ExecutionAttempt
	for i := len(issue.ExecutionAttempts) - 1; i >= 0; i-- {
		candidate := issue.ExecutionAttempts[i]
		if candidate != nil && (candidate.Id == id || id == "") && (!restrictToActor || candidate.Agent == actor) {
			attempt = candidate
			break
		}
	}
	if attempt == nil {
		return fmt.Errorf("execution attempt %q not found", id)
	}
	if restrictToActor && attempt.Agent != actor {
		return fmt.Errorf("worker cannot update another agent's execution attempt")
	}
	status := strings.ToLower(stringParam(params, "attempt_status"))
	if status == "" {
		status = attempt.Status
	}
	if !validAttemptTransition(attempt.Status, status) {
		return fmt.Errorf("invalid execution attempt transition %q to %q", attempt.Status, status)
	}
	attempt.Status = status
	if _, ok := params["attempt_status_reason"]; ok {
		attempt.StatusReason = stringParam(params, "attempt_status_reason")
	}
	if _, ok := params["attempt_branch"]; ok {
		attempt.Branch = stringParam(params, "attempt_branch")
	}
	attempt.Commits = addStrings(attempt.Commits, paramList(params, "attempt_commits"))
	attempt.PullRequests = addStrings(attempt.PullRequests, paramList(params, "attempt_pull_requests"))
	attempt.Evidence = appendUniqueArtifacts(attempt.Evidence, artifactReferences(paramList(params, "attempt_evidence_ids"), "execution")...)
	if attempt.StartedAt == nil {
		attempt.StartedAt = timestamppb.New(now)
	}
	terminal := status == "completed" || status == "failed" || status == "cancelled"
	if terminal && attempt.EndedAt == nil {
		attempt.EndedAt = timestamppb.New(now)
	}
	if status == "blocked" {
		issue.Status = beadspb.Status_STATUS_BLOCKED
		issue.BlockedAt = timestamppb.New(now)
	} else if status == "running" && issue.Status != beadspb.Status_STATUS_CLOSED {
		issue.Status = beadspb.Status_STATUS_IN_PROGRESS
	}
	// Completing an attempt does not request review. Review is requested explicitly, for flagged
	// or protected-class work (fleet policy P0.2); an implicit request here had no requirements,
	// so dual-write refused it and the attempt could never finish.
	if attempt.AgentSession != "" {
		for _, session := range issue.AgentSessions {
			if session == nil || session.Id != attempt.AgentSession {
				continue
			}
			sessionStatus := strings.ToLower(stringParam(params, "agent_session_status"))
			if sessionStatus == "" && terminal {
				sessionStatus = status
			}
			if sessionStatus != "" {
				if !validSessionStatus(sessionStatus) {
					return fmt.Errorf("invalid agent session status %q", sessionStatus)
				}
				if terminal != isTerminalSessionStatus(sessionStatus) {
					return fmt.Errorf("agent session and execution attempt terminal state must agree")
				}
				if isTerminalSessionStatus(session.Status) && session.Status != sessionStatus {
					return fmt.Errorf("agent session %s is already terminal", session.Id)
				}
				session.Status = sessionStatus
				if isTerminalSessionStatus(sessionStatus) && session.EndedAt == nil {
					session.EndedAt = timestamppb.New(now)
				}
			}
		}
	}
	return nil
}

func activeExecutionAttempt(issue *beadspb.Issue) *beadspb.ExecutionAttempt {
	if issue == nil {
		return nil
	}
	for _, attempt := range issue.ExecutionAttempts {
		if attempt != nil && !isTerminalAttemptStatus(attempt.Status) {
			return attempt
		}
	}
	return nil
}

func activeAgentSession(issue *beadspb.Issue) *beadspb.AgentSessionReference {
	if issue == nil {
		return nil
	}
	for _, session := range issue.AgentSessions {
		if session != nil && !isTerminalSessionStatus(session.Status) {
			return session
		}
	}
	return nil
}

func isTerminalAttemptStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "cancelled", executionAttemptStatusSuperseded:
		return true
	default:
		return false
	}
}

func validAttemptTransition(from, to string) bool {
	from, to = strings.ToLower(strings.TrimSpace(from)), strings.ToLower(strings.TrimSpace(to))
	if from == to {
		return true
	}
	if to != "running" && to != "blocked" && to != "completed" && to != "failed" && to != "cancelled" {
		return false
	}
	switch from {
	case "dispatched":
		return to == "running" || to == "blocked" || to == "completed" || to == "cancelled"
	case "running":
		return to == "blocked" || to == "completed" || to == "failed" || to == "cancelled"
	case "blocked":
		return to == "running" || to == "completed" || to == "failed" || to == "cancelled"
	default:
		return false
	}
}

func validSessionStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "active", "running", "blocked", "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func isTerminalSessionStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func (h *Handler) mutationActor(caller string) (string, bool) {
	policy, ok := h.ACL[strings.ToLower(strings.TrimSpace(caller))]
	if !ok {
		return caller, false
	}
	actor := strings.TrimSpace(policy.WorkerID)
	if actor == "" {
		actor = caller
	}
	restricted := containsRole(policy.Roles, RoleWorker) && !containsRole(policy.Roles, RoleAdmin) && !containsRole(policy.Roles, RoleOperator) && !containsRole(policy.Roles, RoleMaintainer)
	return actor, restricted
}
