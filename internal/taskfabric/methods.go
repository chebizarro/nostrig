package taskfabric

import "strings"

// ResourceExpectation describes which repository-scoped resource a method
// resolves before its handler is invoked.
type ResourceExpectation string

const (
	ResourceTaskCreate ResourceExpectation = "task-create"
	ResourceTask       ResourceExpectation = "task"
	ResourceTaskSet    ResourceExpectation = "task-set"
	ResourceQueue      ResourceExpectation = "queue"
	ResourceQueueTask  ResourceExpectation = "queue-task"
)

// RevisionExpectation records which optimistic-concurrency revision, if any,
// is expected in base_event_id.
type RevisionExpectation string

const (
	RevisionNone  RevisionExpectation = "none"
	RevisionTask  RevisionExpectation = "task"
	RevisionQueue RevisionExpectation = "queue"
)

type ParameterExpectations struct {
	Required []string
	Optional []string
}

type FieldAuthorization struct {
	Role                  Role
	AllowedFields         []string
	DeniedFields          []string
	RequireAssignee       bool
	AllowUnassigned       bool
	EnforceWorkerIdentity bool
}

type MutationKind string

const (
	MutationNone  MutationKind = ""
	MutationTask  MutationKind = "task"
	MutationQueue MutationKind = "queue"
)

type methodHandler uint8

const (
	handleTaskCreate methodHandler = iota
	handleTaskClaim
	handleTaskAssign
	handleTaskUpdate
	handleTaskClose
	handleTaskDelete
	handleTaskQualityStatus
	handleQueueEnqueue
	handleQueueDequeue
	handleQueueList
)

// MethodDescriptor is the single source of truth for the supported ContextVM
// method surface.
type MethodDescriptor struct {
	Name               string
	Parameters         ParameterExpectations
	Resource           ResourceExpectation
	Revision           RevisionExpectation
	AllowedRoles       []Role
	FieldAuthorization []FieldAuthorization
	Handler            methodHandler
	Mutation           MutationKind
	CLIOperation       string
}

var methodRegistry = []MethodDescriptor{
	{
		Name: "task/create", CLIOperation: "task-create", Handler: handleTaskCreate, Mutation: MutationTask,
		Resource: ResourceTaskCreate, Revision: RevisionNone,
		Parameters: ParameterExpectations{
			Required: []string{"repo_addr", "task_id", "title"},
			Optional: []string{"description", "status", "priority", "epic", "assignee", "labels", "depends_on", "issue_type", "owner", "acceptance_criteria", "notes", "project", "queue", "review_required", "review_requirements", "quality_required", "feature_id", "nip34_event_id", "nip34_kind", "dependencies"},
		},
		AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/claim", CLIOperation: "task-claim", Handler: handleTaskClaim, Mutation: MutationTask,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:         ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "claimer", "dispatch", "execution_attempt_id", "agent_session_id", "branch"}},
		AllowedRoles:       append(allWriteRoles(), RoleWorker),
		FieldAuthorization: []FieldAuthorization{{Role: RoleWorker, RequireAssignee: true, AllowUnassigned: true, EnforceWorkerIdentity: true}},
	},
	{
		Name: "task/assign", CLIOperation: "task-assign", Handler: handleTaskAssign, Mutation: MutationTask,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"task_id", "assignee", "base_event_id"}, Optional: []string{"repo_addr", "execution_attempt_id", "agent_session_id", "branch"}},
		AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/update", CLIOperation: "task-update", Handler: handleTaskUpdate, Mutation: MutationTask,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters: ParameterExpectations{
			Required: []string{"task_id", "base_event_id"},
			Optional: []string{"repo_addr", "status", "assignee", "title", "description", "priority", "epic", "set_labels", "add_labels", "remove_labels", "add_dependencies", "remove_dependencies", "add_typed_dependencies", "remove_typed_dependencies", "feature_id", "nip34_event_id", "nip34_kind", "status_reason", "blocker_description", "notes", "evidence_ids", "checkpoint_summary", "checkpoint_id", "checkpoint_status", "checkpoint_evidence_ids", "request_validation", "reviewer", "review_requirements", "execution_attempt_id", "attempt_status", "attempt_status_reason", "attempt_branch", "attempt_commits", "attempt_pull_requests", "attempt_evidence_ids", "agent_session_status"},
		},
		AllowedRoles: append(allWriteRoles(), RoleWorker),
		FieldAuthorization: []FieldAuthorization{
			{Role: RoleWorker, RequireAssignee: true, DeniedFields: []string{"assignee", "priority", "title", "epic", "feature_id", "nip34_event_id", "nip34_kind", "add_dependencies", "remove_dependencies", "add_typed_dependencies", "remove_typed_dependencies", "status:closed"}},
			{Role: RoleDispatcher, AllowedFields: []string{"task_id", "repo_addr", "priority"}},
		},
	},
	{
		Name: "task/close", CLIOperation: "task-close", Handler: handleTaskClose, Mutation: MutationTask,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:         ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr", "close_reason", "acceptance_evidence_ids"}},
		AllowedRoles:       append(append(allWriteRoles(), RoleWorker), RoleReviewer),
		FieldAuthorization: []FieldAuthorization{{Role: RoleWorker, RequireAssignee: true}},
	},
	{
		Name: "task/delete", CLIOperation: "task-delete", Handler: handleTaskDelete, Mutation: MutationTask,
		Resource: ResourceTask, Revision: RevisionTask,
		Parameters:   ParameterExpectations{Required: []string{"task_id", "base_event_id"}, Optional: []string{"repo_addr"}},
		AllowedRoles: allWriteRoles(),
	},
	{
		Name: "task/quality-status", CLIOperation: "task-quality-status", Handler: handleTaskQualityStatus,
		Resource: ResourceTaskSet, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"task_id", "task_ids", "queue"}},
		AllowedRoles: append(append(append(allWriteRoles(), RoleWorker), RoleReviewer), RoleReadOnly),
	},
	{
		Name: "queue/enqueue", CLIOperation: "queue-enqueue", Handler: handleQueueEnqueue, Mutation: MutationQueue,
		Resource: ResourceQueueTask, Revision: RevisionQueue,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "task_id", "base_event_id"}, Optional: []string{"queue"}},
		AllowedRoles: allWriteRoles(),
	},
	{
		Name: "queue/dequeue", CLIOperation: "queue-dequeue", Handler: handleQueueDequeue, Mutation: MutationQueue,
		Resource: ResourceQueue, Revision: RevisionQueue,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr", "base_event_id"}, Optional: []string{"queue", "lease_seconds"}},
		AllowedRoles: append(allWriteRoles(), RoleWorker),
	},
	{
		Name: "queue/list", CLIOperation: "queue-list", Handler: handleQueueList,
		Resource: ResourceQueue, Revision: RevisionNone,
		Parameters:   ParameterExpectations{Required: []string{"repo_addr"}, Optional: []string{"queue"}},
		AllowedRoles: append(append(append(allWriteRoles(), RoleWorker), RoleReviewer), RoleReadOnly),
	},
}

func allWriteRoles() []Role {
	return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher}
}

func methodDescriptor(name string) (MethodDescriptor, bool) {
	for _, descriptor := range methodRegistry {
		if descriptor.Name == name {
			return descriptor, true
		}
	}
	return MethodDescriptor{}, false
}

func methodDescriptorForCLI(operation string) (MethodDescriptor, bool) {
	operation = strings.TrimSpace(operation)
	for _, descriptor := range methodRegistry {
		if descriptor.CLIOperation == operation {
			return descriptor, true
		}
	}
	return MethodDescriptor{}, false
}

// MethodDescriptors returns a defensive copy in stable registry order.
func MethodDescriptors() []MethodDescriptor {
	out := make([]MethodDescriptor, len(methodRegistry))
	for i, descriptor := range methodRegistry {
		out[i] = descriptor
		out[i].Parameters.Required = append([]string(nil), descriptor.Parameters.Required...)
		out[i].Parameters.Optional = append([]string(nil), descriptor.Parameters.Optional...)
		out[i].AllowedRoles = append([]Role(nil), descriptor.AllowedRoles...)
		out[i].FieldAuthorization = append([]FieldAuthorization(nil), descriptor.FieldAuthorization...)
		for j := range out[i].FieldAuthorization {
			out[i].FieldAuthorization[j].AllowedFields = append([]string(nil), descriptor.FieldAuthorization[j].AllowedFields...)
			out[i].FieldAuthorization[j].DeniedFields = append([]string(nil), descriptor.FieldAuthorization[j].DeniedFields...)
		}
	}
	return out
}

// MethodNameForCLIOperation resolves the stable CLI operation to its ContextVM
// method name.
func MethodNameForCLIOperation(operation string) (string, bool) {
	descriptor, ok := methodDescriptorForCLI(operation)
	return descriptor.Name, ok
}

func fieldAuthorizationFor(descriptor MethodDescriptor, role Role) (FieldAuthorization, bool) {
	for _, authorization := range descriptor.FieldAuthorization {
		if authorization.Role == role {
			return authorization, true
		}
	}
	return FieldAuthorization{}, false
}
