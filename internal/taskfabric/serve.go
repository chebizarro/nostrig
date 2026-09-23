package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	memorysvc "github.com/chebizarro/nostrig/internal/memory"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type ClaimCoordinatorService interface {
	PrepareClaim(context.Context, ClaimCommand) (*ClaimPlan, error)
	PrepareRelease(context.Context, ReleaseCommand) (*ClaimPlan, error)
	PrepareAssign(context.Context, AssignCommand) (*ClaimPlan, error)
}

type Handler struct {
	Ledger      Ledger
	Quality     QualityLookup
	RepoAddrs   []string
	Recipient   string
	ACL         map[string]CallerPolicy
	ClosePolicy ClosePolicy
	// AuthorizationMode selects the positive authority source. The zero value
	// is legacy-static, so an unconfigured handler behaves exactly as before.
	AuthorizationMode AuthorizationMode
	// Overlay is the signed-mode local narrowing policy.
	Overlay *LocalAuthorizationOverlay
	// SignedPermissions is the on-Nostr authority source in signed mode.
	SignedPermissions SignedPermissionResolver
	// SignedRepositories bounds which repositories signed mode serves. Empty
	// means every served repository.
	SignedRepositories []string
	Audit              AuthzAuditSink
	DualWrite          *DualWriteConfig
	Coordinator        ClaimCoordinatorService
	// CoordinationUnavailable explains why Coordinator is nil, when Serve knew
	// the reason at startup. It is diagnostic only: an empty value keeps the
	// bare refusal callers already match on, and no value here can ever turn a
	// missing coordinator into a permitted claim.
	CoordinationUnavailable string
	Hierarchy               HierarchyCoordinatorService
	EpicClose               EpicCloseEligibilityService
	MemoryPolicy            MemoryPolicyResolver
	MemoryQueries           *memorysvc.QueryService
	MemoryMutations         MemoryPreparingLedger
	FormulaMutations        FormulaPreparingLedger
	MoleculeMutations       MoleculePreparingLedger
	MoleculeLifecycle       MoleculeLifecyclePreparingLedger
	GateMutations           GatePreparingLedger
	TeamPolicyMutations     TeamPolicyPreparingLedger
	TeamPolicyQueries       *teampolicy.ReadService
	// WorkflowMutations prepares caller-signed workflow configuration.
	WorkflowMutations WorkflowConfigurationPreparingLedger
	// WorkflowConfigurations reads the projected workflow configuration a read
	// answers from. It is nil until a deployment indexes workflow entities, and
	// a nil reader refuses rather than reporting an empty configuration.
	WorkflowConfigurations WorkflowConfigurationStateRepository
	// WorkflowResolver answers the read-only transition explanation from the
	// same projection the coordinator enforces against.
	WorkflowResolver WorkflowMutationResolver
	// WorkflowPolicies reads the activation mode of a pinned policy revision.
	WorkflowPolicies WorkflowPolicyModeResolver
	// TemplateMutations prepares caller-signed template entities.
	TemplateMutations TemplatePreparingLedger
	// Templates reads the projected template a read and the publication CAS are
	// both taken against. It is nil until a deployment indexes template
	// entities, and a nil reader refuses rather than reporting no templates.
	Templates TemplateStateRepository
	// TemplateInstantiation resolves an exact template revision into ordinary
	// task-creation parameters. It is nil until a deployment can read templates
	// and workflow evidence together; a nil instantiator refuses a
	// template-backed create rather than creating an unvalidated task.
	TemplateInstantiation *TemplateInstantiator
	// ProjectMutations prepares caller-signed project-family entities.
	ProjectMutations ProjectPreparingLedger
	// CustomerMutations prepares caller-signed customer directory revisions.
	CustomerMutations CustomerPreparingLedger
	// Customers reads the same active projection used for customer CAS.
	Customers             CustomerStateRepository
	ConversationMutations ConversationPreparingLedger
	Conversations         ConversationStateRepository
	SLAPolicyMutations    SLAPolicyPreparingLedger
	SLAPolicies           SLAPolicyStateRepository
	AbuseBudgetMutations  AbuseBudgetPreparingLedger
	AbuseBudgets          AbuseBudgetStateRepository
	// Retention reads the retention window table and the accepted compaction
	// frontier. RetentionMutations stages the two retention-domain mutations.
	Retention             RetentionStateRepository
	RetentionMutations    RetentionPreparingLedger
	IdentityMutations     IdentityPreparingLedger
	Identities            IdentityStateRepository
	RoutingRulesMutations RoutingRulesPreparingLedger
	RoutingRules          RoutingRulesStateRepository
	// CycleMutations prepares caller-signed cycle entities.
	CycleMutations CyclePreparingLedger
	// Cycles reads the projected cycle the publication CAS is taken against. It
	// is nil until a deployment indexes cycle entities, and a nil reader refuses
	// rather than reporting an empty schedule.
	Cycles CycleStateRepository
	// CycleResolver answers cycle reads from the same projection, so a list and
	// the update that follows it cannot be taken against different revisions.
	CycleResolver CycleReadService
	// SavedViewMutations prepares caller-signed saved-view entities.
	SavedViewMutations SavedViewPreparingLedger
	// ViewIntentMutations prepares owner-signed favorite and subscription
	// intents.
	ViewIntentMutations ViewUserIntentPreparingLedger
	// SavedViews reads the projected view a read and the publication CAS are
	// both taken against, so a get and the update that follows it cannot be
	// taken against different revisions. It is nil until a deployment indexes
	// view entities, and a nil reader refuses rather than reporting no views.
	SavedViews SavedViewStateRepository
	// ViewIntents reads the projected intent a publication CAS is taken against.
	ViewIntents ViewUserIntentStateRepository
	// SavedViewRuns executes a view against the local index. It is nil until a
	// deployment indexes tasks, and a nil runner refuses rather than reporting
	// an empty result.
	SavedViewRuns SavedViewRunService
	// SavedViewDeltas derives entering/leaving evidence between two
	// generations. It produces evidence and delivers nothing.
	SavedViewDeltas SavedViewDeltaService
	// DashboardMutations prepares caller-signed dashboard entities, and
	// Dashboards reads the projected dashboard a read and the publication CAS
	// are both taken against.
	DashboardMutations DashboardPreparingLedger
	Dashboards         DashboardStateRepository
	// AppRegistrationMutations prepares caller-signed app registrations. There
	// is no read counterpart on the handler: the app family publishes through
	// the coordinator and is read from the local projection, exactly as the
	// customer directory is.
	AppRegistrationMutations AppRegistrationPreparingLedger
	// Apps reads projected app registrations. Authorization consults it on
	// every request presenting an installation credential, which is what makes
	// an app revocation take effect without rewriting a single grant.
	Apps AppRegistrationStateRepository
	// NotificationStateMutations prepares owner-signed preference and inbox
	// revisions.
	NotificationStateMutations NotificationStatePreparingLedger
	// NotificationState reads the projected preference and inbox state a read
	// and the publication CAS are both taken against, so a list and the mutation
	// that follows it cannot be taken against different revisions. It is nil
	// until a deployment indexes notification entities, and a nil reader refuses
	// rather than reporting that nobody has any preferences.
	NotificationState NotificationStateRepository
	// Inboxes joins coalesced notifications with their owner's own state. A nil
	// assembler refuses rather than reporting an empty inbox.
	Inboxes InboxAssembler
	// NotificationDeliveries prepares worker-signed private deliveries.
	NotificationDeliveries NotificationDeliveryPreparingLedger
	// RepositoryPolicies resolves the policy revision the virtual default
	// preference document is pinned to. Without it the default has no revision
	// to commit to, so the read refuses rather than inventing one.
	RepositoryPolicies coordination.RepositoryPolicyResolver
	// CycleMembership prepares the scalar cycle_id change a membership command
	// carries. It is nil until a deployment can read both cycles and tasks.
	CycleMembership *CycleMembershipPreparer
	// CycleClose verifies a caller-signed terminal revision against this
	// workspace's own evidence before it can be published.
	CycleClose *CycleClosePreparer
	// CycleRollover assembles the durable group one rollover publishes.
	CycleRollover *CycleRolloverPreparer
	// Projects reads the projected project a read answers from. It is nil until
	// a deployment indexes project entities, and a nil reader refuses rather
	// than reporting an empty roadmap.
	Projects ProjectStateRepository
	// ProjectResolver answers project and health reads from the same projection
	// the publication path takes its CAS basis from.
	ProjectResolver *project.Resolver
	// ProjectGraph builds the graph a rollup and a roadmap are computed over.
	ProjectGraph project.SnapshotSource
	// ProjectMembership validates the project half of a membership change.
	ProjectMembership *ProjectMembershipPreparer
	// ProjectHealthMutations prepares caller-signed health updates.
	ProjectHealthMutations ProjectHealthPreparingLedger
	// TriageMutations prepares caller-signed triage decisions.
	TriageMutations TriagePreparingLedger
	// Intakes reads the projected intake a triage decision is judged against
	// and a read command answers from.
	Intakes IntakeStateRepository
	// TaskReads is the read-only projection the canonical task read methods
	// answer from. It is nil until a deployment indexes tasks, and a nil reader
	// refuses rather than reporting that a repository has no tasks.
	//
	// It is the store rather than a bespoke service because every task read
	// already belongs to a landed indexer or history service that takes one:
	// giving this handler a second task service would be the second semantic
	// model those services exist to prevent.
	TaskReads indexstore.Store
}

func (h *Handler) HandleIntent(ctx context.Context, ev *gonostr.Event, now time.Time) (*gonostr.Event, error) {
	if h == nil || h.Ledger == nil {
		return nil, fmt.Errorf("handler ledger is nil")
	}
	if ev == nil || ev.Kind != nip34.KindContextVMIntent {
		return nil, fmt.Errorf("expected ContextVM intent")
	}
	var req cascontextvm.Request
	if err := json.Unmarshal([]byte(ev.Content), &req); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Method) == "" {
		req.Method, _ = nip34.TagFirst(ev, "method")
	}
	if recipient := strings.TrimSpace(h.Recipient); recipient != "" {
		recipients := nip34.TagAll(ev, "p")
		if len(recipients) != 1 || recipients[0] != recipient {
			return nil, fmt.Errorf("intent recipient does not match this service")
		}
	}
	var resp cascontextvm.Response
	switch {
	case req.JSONRPC != cascontextvm.JSONRPCVersion || strings.TrimSpace(req.Method) == "":
		resp = cascontextvm.NewErrorResponse(req.ID, cascontextvm.InvalidRequestCode, "invalid request")
	case !supportedMethod(req.Method):
		resp = cascontextvm.NewErrorResponse(req.ID, cascontextvm.MethodNotFoundCode, "method not found")
	default:
		result, dispatchErr := h.dispatch(ctx, ev, req.Method, req.Params, ev.PubKey.Hex(), now)
		if dispatchErr == nil {
			resp = cascontextvm.NewResponse(req.ID, result)
		} else {
			var conflict *ConflictError
			var fallback *V3AuthorityFallbackError
			if errors.As(dispatchErr, &conflict) {
				resp = cascontextvm.Response{JSONRPC: cascontextvm.JSONRPCVersion, ID: req.IDOrNull(), Error: &cascontextvm.Error{Code: conflictErrorCode, Message: conflict.Error(), Data: conflict.responseData()}}
			} else if errors.As(dispatchErr, &fallback) {
				resp = cascontextvm.NewErrorResponse(req.ID, v3AuthorityFallbackCode, fallback.Error())
			} else {
				resp = cascontextvm.NewErrorResponse(req.ID, cascontextvm.InternalErrorCode, dispatchErr.Error())
			}
		}
	}
	return newContextVMResponseEvent(ev, req, resp, now)
}

func (h *Handler) responseForDispatchError(ev *gonostr.Event, dispatchErr error, now time.Time) (*gonostr.Event, error) {
	if ev == nil {
		return nil, fmt.Errorf("intent is required")
	}
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(ev.Content), &request); err != nil {
		return nil, err
	}
	var response cascontextvm.Response
	var conflict *ConflictError
	var fallback *V3AuthorityFallbackError
	if errors.As(dispatchErr, &conflict) {
		response = cascontextvm.Response{JSONRPC: cascontextvm.JSONRPCVersion, ID: request.IDOrNull(), Error: &cascontextvm.Error{Code: conflictErrorCode, Message: conflict.Error(), Data: conflict.responseData()}}
	} else if errors.As(dispatchErr, &fallback) {
		response = cascontextvm.NewErrorResponse(request.ID, v3AuthorityFallbackCode, fallback.Error())
	} else {
		response = cascontextvm.NewErrorResponse(request.ID, cascontextvm.InternalErrorCode, dispatchErr.Error())
	}
	return newContextVMResponseEvent(ev, request, response, now)
}

func newContextVMResponseEvent(ev *gonostr.Event, req cascontextvm.Request, resp cascontextvm.Response, now time.Time) (*gonostr.Event, error) {
	content, err := json.Marshal(resp)
	if err != nil {
		return nil, err
	}
	tags := gonostr.Tags{{"e", ev.ID.Hex()}, {"p", ev.PubKey.Hex()}, {"method", req.Method}, {"schema", nip34.TaskIntentSchema}}
	if id := rawIDString(req.ID); id != "" {
		tags = append(tags, gonostr.Tag{"correlation", id}, gonostr.Tag{"request", id})
	}
	return &gonostr.Event{Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: gonostr.Timestamp(now.Unix()), Tags: tags, Content: string(content)}, nil
}

func (h *Handler) registry(ev *gonostr.Event, now time.Time) *cascontextvm.Registry {
	caller := ev.PubKey.Hex()
	r := cascontextvm.NewRegistry()
	for _, descriptor := range MethodDescriptors() {
		methods := append([]string{descriptor.Name}, descriptor.Aliases...)
		for _, registeredMethod := range methods {
			parts := strings.Split(registeredMethod, "/")
			r.Register(parts[0], parts[1], func(method string) cascontextvm.Handler {
				return func(ctx context.Context, req cascontextvm.Request) (any, error) {
					return h.dispatch(ctx, ev, method, req.Params, caller, now)
				}
			}(registeredMethod))
		}
	}
	return r
}

func (h *Handler) dispatch(ctx context.Context, ev *gonostr.Event, method string, raw json.RawMessage, caller string, now time.Time) (any, error) {
	descriptor, ok := methodDescriptor(method)
	if !ok {
		return nil, fmt.Errorf("unsupported method %q", method)
	}
	p, err := decodeParamObject(raw)
	if err != nil {
		return nil, err
	}
	if err := h.authorize(ctx, ev, method, p, caller, now); err != nil {
		return nil, err
	}
	projectionVisibility := ProjectionVisibility{}
	if descriptor.Handler == handleTaskQuery || descriptor.Handler == handleProjectQuery {
		projectionVisibility, err = h.projectionVisibility(ctx, ev, caller, stringParam(p, "repo_addr"), method, p, now)
		if err != nil {
			return nil, err
		}
	}
	if descriptor.Handler == handleBeadsImport {
		_, preview, _, err := h.prepareBeadsImportMutation(ctx, p, caller)
		return preview, err
	}
	if descriptor.Handler == handleBeadsRevert {
		_, preview, _, err := h.prepareBeadsRevertMutation(ctx, p, caller)
		return preview, err
	}
	if _, addEdges := p["add_edges"]; addEdges {
		if _, preparing := h.Ledger.(*preparationLedger); !preparing {
			return nil, fmt.Errorf("add_edges requires dual-write dependency validation")
		}
	}
	if _, removeEdges := p["remove_edge_ids"]; removeEdges {
		if _, preparing := h.Ledger.(*preparationLedger); !preparing {
			return nil, fmt.Errorf("remove_edge_ids requires dual-write dependency validation")
		}
	}
	if descriptor.Resource == ResourceTaskCreate || descriptor.Resource == ResourceTask {
		if err := h.authorizeRepo(ctx, descriptor.Resource, taskResourceID(p), stringParam(p, "repo_addr")); err != nil {
			return nil, err
		}
	}
	switch descriptor.Handler {
	case handleTemplateQuery:
		return h.dispatchTemplateQuery(ctx, descriptor, p)
	case handleConversationQuery:
		return h.dispatchConversationQuery(ctx, p)
	case handleSLAPolicyQuery:
		return h.dispatchSLAPolicyQuery(ctx, p)
	case handleAbuseBudgetQuery:
		return h.dispatchAbuseBudgetQuery(ctx, p)
	case handleRetentionPolicyQuery:
		return h.dispatchRetentionPolicyQuery(ctx, p)
	case handleRoutingRulesQuery:
		return h.dispatchRoutingRulesQuery(ctx, p)
	case handleDashboardQuery:
		return h.dispatchDashboardQuery(ctx, descriptor, p, caller, now.UTC())
	case handleIntakeQuery:
		return h.dispatchIntakeQuery(ctx, descriptor, p, caller, now.UTC())
	case handleTaskQuery:
		return h.dispatchTaskQuery(ctx, descriptor, p, projectionVisibility)
	case handleSavedViewQuery:
		return h.dispatchSavedViewQuery(ctx, descriptor, p, caller, now.UTC())
	case handleNotificationPreferencesQuery:
		return h.dispatchNotificationPreferencesQuery(ctx, p, caller)
	case handleInboxQuery:
		return h.dispatchInboxQuery(ctx, p, caller, now.UTC())
	case handleCycleQuery:
		return h.dispatchCycleQuery(ctx, descriptor, p, now.UTC())
	case handleWorkflowQuery:
		return h.dispatchWorkflowQuery(ctx, descriptor, p, caller, ev, now.UTC())
	case handleProjectQuery:
		return h.dispatchProjectQuery(ctx, descriptor, p, projectionVisibility)
	case handleRoadmapQuery:
		return h.dispatchRoadmapQuery(ctx, p, projectionVisibility)
	case handleMemoryQuery:
		return h.dispatchMemoryQuery(ctx, descriptor, p, caller, now.UTC())
	case handleTeamPolicyQuery:
		return h.dispatchTeamPolicyQuery(ctx, descriptor, p)
	case handleCommentMutation:
		return h.dispatchCommentMutation(ctx, ev, descriptor, p, caller, now.UTC())
	case handleTaskCreate:
		// A template-backed create resolves its exact revision into ordinary
		// creation parameters first, and then travels the identical path a
		// hand-written create does. There is no second creation implementation:
		// everything below this line cannot tell the two apart, which is what
		// keeps workflow enforcement, hierarchy, queueing, and signing from
		// having a template-shaped hole in them.
		instantiation, err := h.resolveTaskCreateTemplate(ctx, p)
		if err != nil {
			return nil, err
		}
		id, title := strings.TrimPrefix(stringParam(p, "task_id"), "task:"), stringParam(p, "title")
		if id == "" {
			return nil, fmt.Errorf("task_id is required")
		}
		if title == "" {
			return nil, fmt.Errorf("title is required")
		}
		statusValue := strings.ToLower(stringParam(p, "status"))
		if statusValue == "closed" {
			return nil, fmt.Errorf("task/create cannot create closed tasks; use task/close after creation")
		}
		status := beadspb.Status_STATUS_OPEN
		if statusValue != "" {
			var statusErr error
			status, statusErr = parseTaskStatusParam(statusValue)
			if statusErr != nil {
				return nil, statusErr
			}
		}
		priorityValue := stringParam(p, "priority")
		priority := parsePriorityParam(priorityValue)
		if priorityValue != "" && priority == beadspb.Priority_PRIORITY_UNSPECIFIED {
			return nil, fmt.Errorf("invalid task priority %q", priorityValue)
		}
		metadata := &beadspb.Metadata{Custom: map[string]string{}}
		if repoAddr := stringParam(p, "repo_addr"); repoAddr != "" {
			metadata.Custom["nip34.repo_addr"] = repoAddr
		}
		issue := &beadspb.Issue{
			Id:                 id,
			Title:              title,
			Description:        stringParam(p, "description"),
			Status:             status,
			Priority:           priority,
			Epic:               stringParam(p, "epic"),
			Assignee:           stringParam(p, "assignee"),
			Labels:             cleanStrings(paramList(p, "labels")),
			DependsOn:          cleanTaskIDs(paramList(p, "depends_on")),
			Created:            timestamppb.New(now),
			Updated:            timestamppb.New(now),
			Metadata:           metadata,
			IssueType:          stringParam(p, "issue_type"),
			Owner:              stringParam(p, "owner"),
			CreatedBy:          caller,
			AcceptanceCriteria: stringParam(p, "acceptance_criteria"),
			Notes:              stringParam(p, "notes"),
			Project:            stringParam(p, "project"),
			Queue:              stringParam(p, "queue"),
			Repository:         stringParam(p, "repo_addr"),
		}
		if boolParam(p, "review_required") || len(paramList(p, "review_requirements")) > 0 {
			// A requested review is "requested", and the instant it was requested
			// is part of it. The V3 review register records both, and under
			// dual-write the compatibility projection has to carry exactly what
			// V3 projects: a create that recorded the requirement without the
			// state and the instant could never equal its own projection, so
			// every review-bearing create was refused (found by nostrig-uh7).
			// task/update's request_validation already wrote the state; only the
			// create had drifted.
			issue.Review = &beadspb.Review{
				Required: true, State: "requested",
				Requirements: cleanStrings(paramList(p, "review_requirements")),
			}
			issue.ReviewedAt = timestamppb.New(now)
		}
		if boolParam(p, "quality_required") {
			issue.QualityGate = &beadspb.QualityGate{Required: true, State: "pending"}
		}
		if err := applyTaskReferenceParams(issue, p); err != nil {
			return nil, err
		}
		if rawDependencies, ok := p["dependencies"]; ok {
			p["add_typed_dependencies"] = rawDependencies
		}
		if err := applyDependencyMutations(issue, p, caller, now); err != nil {
			return nil, err
		}
		richDelta, err := richTaskUpdateDelta(p)
		if err != nil {
			return nil, err
		}
		if richDelta, err = applyTemplateProvenance(richDelta, instantiation); err != nil {
			return nil, err
		}
		richDelta, hierarchyResult, err := prepareHierarchyMutation(ctx, h, p, stringParam(p, "repo_addr"), id, "", ev.ID.Hex(), richDelta)
		if err != nil {
			return nil, err
		}
		_, parentSpecified := p["parent"]
		_, epicSpecified := p["epic"]
		applyHierarchyResult(issue, hierarchyResult, parentSpecified || epicSpecified)
		// A create states its own first transition, so a task created directly
		// into a started category records when it started.
		stampStartedAt(issue, now)
		normalizedIssue, err := normalizeTaskIssue(issue)
		if err != nil {
			return nil, err
		}
		issue = normalizedIssue
		record, err := h.Ledger.MutateTask(ctx, id, func(current *TaskRecord) (TaskMutationResult, error) {
			if current != nil {
				return TaskMutationResult{}, &ConflictError{Resource: "task", Reason: "already_exists", ActualEventID: current.EventID, Assignee: current.Issue.Assignee, Status: nip34.StatusString(current.Issue.Status)}
			}
			return TaskMutationResult{Issue: issue, ProtocolDelta: cloneTaskProtocolDelta(richDelta)}, nil
		})
		if err != nil {
			return nil, err
		}
		r := taskResult(record.Issue, record.EventID)
		h.annotateQuality(ctx, r, []string{record.Issue.Id})
		return r, nil
	case handleClaim, handleTaskRelease:
		plan, err := h.prepareClaimPlan(ctx, ev, descriptor, p, caller)
		if err != nil {
			return nil, err
		}
		claimQueue := stringParam(p, "queue")
		if descriptor.Name == "queue/claim-next" {
			claimQueue = queueName(claimQueue)
		}
		return h.claimResult(ctx, plan, stringParam(p, "repo_addr"), claimQueue, now)
	case handleTaskAssign:
		id, assignee := strings.TrimPrefix(stringParam(p, "task_id"), "task:"), stringParam(p, "assignee")
		if assignee == "" {
			return nil, fmt.Errorf("assignee is required")
		}
		// A configured coordinator records the assignment as a soft grant plus the
		// execution-attempt operations in one bundle. With no coordinator the
		// handler falls back to the legacy ledger path below, so a fixture that
		// leaves h.Coordinator nil records dispatch on the issue and never panics.
		if h.Coordinator != nil {
			plan, err := h.prepareAssignPlan(ctx, ev, descriptor, p, caller)
			if err != nil {
				return nil, err
			}
			return h.claimResult(ctx, plan, stringParam(p, "repo_addr"), "", now)
		}
		base, err := requireBaseParam(p)
		if err != nil {
			return nil, err
		}
		record, err := h.Ledger.MutateTask(ctx, id, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s not found", id)
			}
			if err := checkTaskBase(current, base); err != nil {
				return TaskMutationResult{}, err
			}
			issue := cloneIssue(current.Issue)
			issue.Assignee, issue.Updated = assignee, timestamppb.New(now)
			if _, _, err := recordDispatch(issue, ev.ID, assignee, "dispatched", p, now); err != nil {
				return TaskMutationResult{}, err
			}
			normalizedIssue, normalizeErr := normalizeTaskIssue(issue)
			if normalizeErr != nil {
				return TaskMutationResult{}, normalizeErr
			}
			return TaskMutationResult{Issue: normalizedIssue}, nil
		})
		if err != nil {
			return nil, err
		}
		r := taskResult(record.Issue, record.EventID)
		h.annotateQuality(ctx, r, []string{record.Issue.Id})
		return r, nil
	case handleTaskUpdate:
		id := strings.TrimPrefix(stringParam(p, "task_id"), "task:")
		statusParam := strings.ReplaceAll(strings.ToLower(stringParam(p, "status")), "-", "_")
		if _, hasAssignee := p["assignee"]; hasAssignee && statusParam == "in_progress" {
			return nil, fmt.Errorf("task/update cannot establish a confirmed claim; use task/claim")
		}
		base, err := requireBaseParam(p)
		if err != nil {
			return nil, err
		}
		var updateStatus beadspb.Status
		if _, ok := p["status"]; ok {
			statusValue := strings.ToLower(stringParam(p, "status"))
			if statusValue == "closed" {
				return nil, fmt.Errorf("task/update cannot close tasks; use task/close so review and quality policy is enforced")
			}
			if statusValue == "" {
				return nil, fmt.Errorf("invalid task status %q", statusValue)
			}
			updateStatus, err = parseTaskStatusParam(statusValue)
			if err != nil {
				return nil, err
			}
		}
		richDelta, err := richTaskUpdateDelta(p)
		if err != nil {
			return nil, err
		}
		preflightCurrent, err := h.Ledger.GetTask(ctx, id)
		if err != nil {
			return nil, err
		}
		if preflightCurrent == nil {
			return nil, fmt.Errorf("task %s not found", id)
		}
		richDelta, hierarchyResult, err := prepareHierarchyMutation(ctx, h, p, stringParam(p, "repo_addr"), id, preflightCurrent.Epic, ev.ID.Hex(), richDelta)
		if err != nil {
			return nil, err
		}
		_, parentSpecified := p["parent"]
		_, epicSpecified := p["epic"]
		var updatePriority beadspb.Priority
		if _, ok := p["priority"]; ok {
			priorityValue := stringParam(p, "priority")
			updatePriority = parsePriorityParam(priorityValue)
			if priorityValue == "" || updatePriority == beadspb.Priority_PRIORITY_UNSPECIFIED {
				return nil, fmt.Errorf("invalid task priority %q", priorityValue)
			}
		}
		record, err := h.Ledger.MutateTask(ctx, id, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s not found", id)
			}
			if err := checkTaskBase(current, base); err != nil {
				return TaskMutationResult{}, err
			}
			issue := cloneIssue(current.Issue)
			if err := applyTaskReferenceParams(issue, p); err != nil {
				return TaskMutationResult{}, err
			}
			if _, ok := p["status"]; ok {
				issue.Status = updateStatus
				if issue.Status == beadspb.Status_STATUS_BLOCKED {
					issue.BlockedAt = timestamppb.New(now)
				}
			}
			if _, ok := p["assignee"]; ok {
				issue.Assignee = stringParam(p, "assignee")
			}
			if _, ok := p["title"]; ok {
				issue.Title = stringParam(p, "title")
			}
			if _, ok := p["description"]; ok {
				issue.Description = stringParam(p, "description")
			}
			if _, ok := p["priority"]; ok {
				issue.Priority = updatePriority
			}
			// task/create has always accepted both of these, and the compiler
			// already diffs both into V3 field operations; only the update path
			// never read them, so bd update --type and --acceptance were signed
			// and dropped (nostrig-j1c). An explicitly empty value clears the
			// field, exactly as it does for description and notes.
			if _, ok := p["issue_type"]; ok {
				issue.IssueType = stringParam(p, "issue_type")
			}
			if _, ok := p["acceptance_criteria"]; ok {
				issue.AcceptanceCriteria = stringParam(p, "acceptance_criteria")
			}
			applyHierarchyResult(issue, hierarchyResult, parentSpecified || epicSpecified)
			if _, ok := p["set_labels"]; ok {
				issue.Labels = cleanStrings(paramList(p, "set_labels"))
			}
			issue.Labels = addStrings(issue.Labels, paramList(p, "add_labels"))
			issue.Labels = removeStrings(issue.Labels, paramList(p, "remove_labels"))
			if err := applyDependencyMutations(issue, p, caller, now); err != nil {
				return TaskMutationResult{}, err
			}
			if _, ok := p["status_reason"]; ok {
				issue.StatusReason = stringParam(p, "status_reason")
			}
			if _, ok := p["blocker_description"]; ok {
				if issue.Status != beadspb.Status_STATUS_BLOCKED {
					return TaskMutationResult{}, fmt.Errorf("blocker_description requires blocked status")
				}
				issue.BlockerDescription = stringParam(p, "blocker_description")
			}
			if _, ok := p["notes"]; ok {
				issue.Notes = stringParam(p, "notes")
			}
			evidence := artifactReferences(paramList(p, "evidence_ids"), "evidence")
			issue.Evidence = appendUniqueArtifacts(issue.Evidence, evidence...)
			if summary := stringParam(p, "checkpoint_summary"); summary != "" {
				checkpointID := stringParam(p, "checkpoint_id")
				if checkpointID == "" {
					checkpointID = "checkpoint:" + ev.ID.Hex()
				}
				checkpointEvidence := artifactReferences(paramList(p, "checkpoint_evidence_ids"), "evidence")
				issue.Checkpoints = append(issue.Checkpoints, &beadspb.Checkpoint{
					Id: checkpointID, Actor: caller, Status: stringParam(p, "checkpoint_status"), Summary: summary,
					CreatedAt: timestamppb.New(now), Evidence: checkpointEvidence,
				})
			}
			if boolParam(p, "request_validation") {
				requested := &beadspb.Review{
					Required: true, State: "requested", Reviewer: stringParam(p, "reviewer"),
					Requirements: cleanStrings(paramList(p, "review_requirements")),
				}
				// The V3 review register is stamped with the instant it last
				// changed, and a request is a change. Stamping only when the
				// review actually changes keeps that agreement in both
				// directions: a repeated identical request compiles to no V3
				// operation, so it must not move the compatibility timestamp
				// either.
				if !proto.Equal(issue.Review, requested) {
					issue.Review = requested
					issue.ReviewedAt = timestamppb.New(now)
				}
			}
			actor, restricted := h.mutationActor(caller)
			if err := applyExecutionUpdate(issue, p, actor, restricted, now); err != nil {
				return TaskMutationResult{}, err
			}
			// A status or reason change is what compiles to a V3 lifecycle
			// transition, and a transition into a started category stamps the
			// instant it happened. An execution update can move the status too,
			// so this is decided after it rather than beside the status param.
			if issue.Status != current.Issue.Status || issue.StatusReason != current.Issue.StatusReason {
				stampStartedAt(issue, now)
			}
			issue.Updated = timestamppb.New(now)
			normalizedIssue, normalizeErr := normalizeTaskIssue(issue)
			if normalizeErr != nil {
				return TaskMutationResult{}, normalizeErr
			}
			return TaskMutationResult{Issue: normalizedIssue, ProtocolDelta: cloneTaskProtocolDelta(richDelta)}, nil
		})
		if err != nil {
			return nil, err
		}
		r := taskResult(record.Issue, record.EventID)
		h.annotateQuality(ctx, r, []string{record.Issue.Id})
		return r, nil
	case handleTaskClose:
		id := strings.TrimPrefix(stringParam(p, "task_id"), "task:")
		base, err := requireBaseParam(p)
		if err != nil {
			return nil, err
		}
		record, err := h.Ledger.MutateTask(ctx, id, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s not found", id)
			}
			if err := checkTaskBase(current, base); err != nil {
				return TaskMutationResult{}, err
			}
			issue := cloneIssue(current.Issue)
			if active := activeExecutionAttempt(issue); active != nil {
				return TaskMutationResult{}, fmt.Errorf("execution attempt %s is still active", active.Id)
			}
			if active := activeAgentSession(issue); active != nil {
				return TaskMutationResult{}, fmt.Errorf("agent session %s is still active", active.Id)
			}
			issue.Status, issue.Updated, issue.ClosedAt = beadspb.Status_STATUS_CLOSED, timestamppb.New(now), timestamppb.New(now)
			if issue.Review != nil && issue.Review.Required {
				issue.Review.State = "approved"
				issue.Review.Reviewer = caller
				issue.ReviewedAt = timestamppb.New(now)
			}
			if _, ok := p["close_reason"]; ok {
				issue.CloseReason = stringParam(p, "close_reason")
			}
			issue.Evidence = appendUniqueArtifacts(issue.Evidence, artifactReferences(paramList(p, "acceptance_evidence_ids"), "acceptance")...)
			var delta *TaskProtocolDelta
			if state := strings.TrimSpace(stringParam(p, "workflow_state_id")); state != "" {
				delta = &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{
					Action: materializer.LifecycleActionTransition, WorkflowStateID: state, Reason: strings.TrimSpace(stringParam(p, "close_reason")),
				}}
			}
			return TaskMutationResult{Issue: issue, ProtocolDelta: delta}, nil
		})
		if err != nil {
			return nil, err
		}
		r := taskResult(record.Issue, record.EventID)
		h.annotateQuality(ctx, r, []string{record.Issue.Id})
		return r, nil
	case handleCycleMembership:
		id := strings.TrimPrefix(stringParam(p, "task_id"), "task:")
		if id == "" {
			return nil, fmt.Errorf("task_id is required")
		}
		base, err := requireBaseParam(p)
		if err != nil {
			return nil, err
		}
		if h.CycleMembership == nil {
			return nil, fmt.Errorf("cycle membership state is unavailable")
		}
		add := descriptor.Name == "cycle/add-task"
		request := CycleMembershipRequest{
			Repository: stringParam(p, "repo_addr"), Cycle: strings.TrimSpace(stringParam(p, "cycle")), TaskID: id,
			ExpectedCycleEventID: strings.TrimSpace(stringParam(p, "expected_cycle_event_id")),
			ExpectedCurrentCycle: strings.TrimSpace(stringParam(p, "expected_current_cycle")),
		}
		plan, err := h.CycleMembership.PrepareAddTask(ctx, request)
		if !add {
			plan, err = h.CycleMembership.PrepareRemoveTask(ctx, request)
		}
		if err != nil {
			return nil, err
		}
		record, err := h.Ledger.MutateTask(ctx, id, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s not found", id)
			}
			if err := checkTaskBase(current, base); err != nil {
				return TaskMutationResult{}, err
			}
			if plan.Unchanged {
				return TaskMutationResult{Issue: cloneIssue(current.Issue)}, nil
			}
			return TaskMutationResult{Issue: cloneIssue(current.Issue), ProtocolDelta: cloneTaskProtocolDelta(plan.Delta)}, nil
		})
		if err != nil {
			return nil, err
		}
		return cycleMembershipResult(request, record.EventID, plan, add), nil
	case handleProjectMembership:
		id := strings.TrimPrefix(stringParam(p, "task_id"), "task:")
		if id == "" {
			return nil, fmt.Errorf("task_id is required")
		}
		base, err := requireBaseParam(p)
		if err != nil {
			return nil, err
		}
		if h.ProjectMembership == nil {
			return nil, fmt.Errorf("project membership state is unavailable")
		}
		add := descriptor.Name == "project/add-task"
		request := ProjectMembershipRequest{
			Repository: stringParam(p, "repo_addr"), Project: strings.TrimSpace(stringParam(p, "project")), TaskID: id,
			ExpectedProjectEventID: strings.TrimSpace(stringParam(p, "expected_project_event_id")),
		}
		delta, err := h.ProjectMembership.PrepareAddTask(ctx, request)
		if !add {
			delta, err = h.ProjectMembership.PrepareRemoveTask(ctx, request)
		}
		if err != nil {
			return nil, err
		}
		// A repeated command is idempotent: adding a membership the task already
		// holds is the same statement. The projected membership is the only
		// place that answer lives, because a project never stores its members.
		unchanged, err := h.projectMembershipSettled(ctx, request, add)
		if err != nil {
			return nil, err
		}
		record, err := h.Ledger.MutateTask(ctx, id, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s not found", id)
			}
			if err := checkTaskBase(current, base); err != nil {
				return TaskMutationResult{}, err
			}
			if unchanged {
				return TaskMutationResult{Issue: cloneIssue(current.Issue)}, nil
			}
			return TaskMutationResult{Issue: cloneIssue(current.Issue), ProtocolDelta: cloneTaskProtocolDelta(delta)}, nil
		})
		if err != nil {
			return nil, err
		}
		return projectMembershipResult(request, record.EventID, add, unchanged), nil
	case handleTaskRichMutation:
		id := strings.TrimPrefix(stringParam(p, "task_id"), "task:")
		if id == "" {
			return nil, fmt.Errorf("task_id is required")
		}
		base, err := requireBaseParam(p)
		if err != nil {
			return nil, err
		}
		if descriptor.Name == "task/purge" {
			if err := requirePurgeAuthorization(h); err != nil {
				return nil, err
			}
		}
		delta, err := richLifecycleDelta(descriptor.Name, p, now.UTC())
		if err != nil {
			return nil, err
		}
		if descriptor.Name == "task/duplicate" || descriptor.Name == "task/duplicate-merge" {
			repository, _, err := h.resolveAuthorizationRepo(ctx, descriptor.Name, p)
			if err != nil {
				return nil, err
			}
			if err := preflightDuplicateTarget(ctx, h.Ledger, repository, id, delta.Lifecycle.RelatedTaskID); err != nil {
				return nil, err
			}
		}
		desiredStatus, changesStatus, err := richLifecycleV2Status(descriptor.Name, p)
		if err != nil {
			return nil, err
		}
		record, err := h.Ledger.MutateTask(ctx, id, func(current *TaskRecord) (TaskMutationResult, error) {
			if current == nil || current.Issue == nil {
				return TaskMutationResult{}, fmt.Errorf("task %s not found", id)
			}
			if err := checkTaskBase(current, base); err != nil {
				return TaskMutationResult{}, err
			}
			issue := cloneIssue(current.Issue)
			if changesStatus {
				issue.Status = desiredStatus
				if issue.Status != current.Issue.Status {
					stampStartedAt(issue, now)
				}
			}
			return TaskMutationResult{Issue: issue, ProtocolDelta: cloneTaskProtocolDelta(delta)}, nil
		})
		if err != nil {
			return nil, err
		}
		r := taskResult(record.Issue, record.EventID)
		switch descriptor.Name {
		case "task/delete":
			r["deleted"] = true
		case "task/restore":
			r["restored"] = true
		case "task/purge":
			r["purged"] = true
		}
		return r, nil
	case handleTaskQualityStatus:
		ids := paramList(p, "task_ids")
		if id := stringParam(p, "task_id"); id != "" {
			ids = append(ids, id)
		}
		if q := stringParam(p, "queue"); q != "" && len(ids) == 0 {
			queueRecord, err := h.Ledger.GetQueue(ctx, stringParam(p, "repo_addr"), queueName(q))
			if err != nil {
				return nil, err
			}
			if queueRecord != nil {
				ids = append(ids, availableQueueIDs(queueRecord, now)...)
			}
		}
		ids = cleanStrings(ids)
		if len(ids) == 0 {
			return nil, fmt.Errorf("task_id, task_ids, or queue is required")
		}
		quality := pendingQuality(ids)
		if h.Quality != nil {
			var err error
			quality, err = h.Quality.GetQuality(ctx, ids)
			if err != nil {
				return nil, err
			}
		}
		return map[string]any{"quality": quality}, nil
	case handleQueueEnqueue:
		repo, q, id := stringParam(p, "repo_addr"), queueName(stringParam(p, "queue")), stringParam(p, "task_id")
		if id == "" {
			return nil, fmt.Errorf("task_id is required")
		}
		base, err := requireBaseParam(p)
		if err != nil {
			return nil, err
		}
		record, err := h.Ledger.MutateQueue(ctx, repo, q, func(current *QueueRecord) (QueueMutationResult, error) {
			if err := checkQueueBase(current, base); err != nil {
				return QueueMutationResult{}, err
			}
			if current == nil {
				current = &QueueRecord{}
			}
			if contains(current.TaskIDs, id) {
				return QueueMutationResult{Unchanged: true}, nil
			}
			current.TaskIDs = append(current.TaskIDs, id)
			return QueueMutationResult{Queue: current}, nil
		})
		if err != nil {
			return nil, err
		}
		r := queueResult(q, record, now)
		r["repo_addr"] = repo
		return r, nil
	case handleQueueList:
		repo, q := stringParam(p, "repo_addr"), queueName(stringParam(p, "queue"))
		record, err := h.Ledger.GetQueue(ctx, repo, q)
		if err != nil {
			return nil, err
		}
		r := queueResult(q, record, now)
		r["repo_addr"] = repo
		h.annotateQueueQuality(ctx, r, availableQueueIDs(record, now))
		return r, nil
	default:
		// Every mutation reaching the synchronous legacy dispatch path requires
		// the durable dual-write executor. The queries and the task/queue/
		// comment/claim mutations that can run here have explicit arms above;
		// anything else with a mutation kind is refused rather than executed,
		// collapsing what used to be 29 identical per-family refusal arms.
		if descriptor.Mutation != MutationNone {
			return nil, fmt.Errorf("%s requires durable dual-write execution", method)
		}
		return nil, fmt.Errorf("unsupported method %q", method)
	}
}

func (h *Handler) dispatchMemoryQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any, caller string, now time.Time) (any, error) {
	if h == nil || h.MemoryQueries == nil {
		return nil, fmt.Errorf("memory query service is unavailable")
	}
	service := *h.MemoryQueries
	if service.Access == nil {
		service.Access = handlerMemoryAccessPolicy{Resolver: h.MemoryPolicy}
	}
	callerPolicy := h.ACL[strings.ToLower(strings.TrimSpace(caller))]
	roles := make([]string, len(callerPolicy.Roles))
	for index, role := range callerPolicy.Roles {
		roles[index] = string(role)
	}
	principal := memorysvc.ReadPrincipal{PubKey: strings.ToLower(strings.TrimSpace(caller)), Roles: roles}
	query := indexstore.MemoryQuery{
		Repository: stringParam(params, "repo_addr"), ScopeRef: stringParam(params, "scope_ref"),
		Owner: strings.ToLower(stringParam(params, "owner")), Tags: cleanStrings(paramList(params, "tags")), Search: stringParam(params, "search"),
	}
	if scope := protocol.MemoryScope(stringParam(params, "scope")); scope != "" {
		if !scope.Valid() {
			return nil, fmt.Errorf("invalid memory scope %q", scope)
		}
		query.Scopes = []protocol.MemoryScope{scope}
	}
	var result memorysvc.MemoryQueryResult
	var primeResult *memorysvc.PrimeResult
	switch descriptor.Name {
	case "memory/list":
		var err error
		result, err = service.List(ctx, principal, query)
		if err != nil {
			return nil, err
		}
	case "memory/recall":
		identifier := stringParam(params, "identifier")
		if identifier == "" {
			return nil, fmt.Errorf("identifier is required")
		}
		if strings.HasPrefix(identifier, "mem-") {
			query.MemoryIDs = []string{identifier}
		} else {
			query.Key = identifier
		}
		var err error
		result, err = service.List(ctx, principal, query)
		if err != nil {
			return nil, err
		}
		if len(result.Memories) > 1 {
			return nil, &ConflictError{Resource: "memory", Reason: "ambiguous_identifier"}
		}
	case "memory/prime":
		maxBytes, bytesPresent, err := positiveIntParam(params, "max_bytes")
		if err != nil {
			return nil, err
		}
		maxTokens, tokensPresent, err := positiveIntParam(params, "max_tokens")
		if err != nil {
			return nil, err
		}
		if bytesPresent == tokensPresent {
			return nil, fmt.Errorf("exactly one of max_bytes or max_tokens is required")
		}
		prime, err := service.Prime(ctx, principal, memorysvc.PrimeRequest{
			Repository: query.Repository, Query: stringParam(params, "query"), Scopes: query.Scopes,
			ScopeRef: query.ScopeRef, Owner: query.Owner, Tags: query.Tags,
			MaxBytes: maxBytes, MaxTokens: maxTokens, At: now,
		})
		if err != nil {
			return nil, err
		}
		primeResult = &prime
		result = memorysvc.MemoryQueryResult{Repository: prime.Repository, GenerationID: prime.GenerationID}
	default:
		return nil, fmt.Errorf("unsupported memory query %q", descriptor.Name)
	}
	if primeResult != nil {
		return buildPrimeResponse(primeResult), nil
	}
	return buildListResponse(result, now), nil
}

func positiveIntParam(params map[string]any, key string) (int, bool, error) {
	value, present := params[key]
	if !present || value == nil {
		return 0, false, nil
	}
	text := strings.TrimSpace(fmt.Sprint(value))
	parsed, err := strconv.Atoi(text)
	if err != nil || parsed <= 0 {
		return 0, true, fmt.Errorf("%s must be a positive integer", key)
	}
	return parsed, true, nil
}

func memoryResultQualification(result memorysvc.MemoryQueryResult) (indexstore.Completeness, bool) {
	if result.GenerationID == "" {
		return indexstore.CompletenessStale, true
	}
	completeness := indexstore.CompletenessComplete
	missing := false
	for _, record := range result.Memories {
		missing = missing || record.MissingSeedProvenance
		switch record.Completeness {
		case indexstore.CompletenessBoundedIncomplete:
			completeness = indexstore.CompletenessBoundedIncomplete
		case indexstore.CompletenessPendingParents:
			if completeness == indexstore.CompletenessComplete {
				completeness = indexstore.CompletenessPendingParents
			}
		case indexstore.CompletenessStale:
			if completeness == indexstore.CompletenessComplete {
				completeness = indexstore.CompletenessStale
			}
		}
	}
	return completeness, missing
}

func (h *Handler) task(ctx context.Context, id string) (*beadspb.Issue, error) {
	id = strings.TrimPrefix(strings.TrimSpace(id), "task:")
	if id == "" {
		return nil, fmt.Errorf("task_id is required")
	}
	// Read exemption (nostrig-ygif): the v3-authoritative mutation path is
	// fail-closed against a V2 fallback (the V3AuthorityFallbackError guard in
	// RelayLedger.prepareTaskMutationLocked), but read-only task queries still read
	// the V2 ledger here because no V3-checkpoint-backed query index exists yet.
	// This read is deliberately left routed to V2 under that named follow-up rather
	// than silently breaking every read in v3-authoritative mode; re-routing it is
	// the read half of the cutover.
	issue, err := h.Ledger.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if issue == nil {
		return nil, fmt.Errorf("task %s not found", id)
	}
	return issue, nil
}

func taskResult(i *beadspb.Issue, eventID string) map[string]any {
	r := map[string]any{"task_id": i.Id, "status": nip34.StatusString(i.Status), "assignee": i.Assignee, "evidence_ids": artifactEvidenceIDs(i)}
	if task, err := taskmodel.FromProto(i); err == nil {
		r["task"] = task
	}
	if eventID != "" {
		r["event_id"] = eventID
		r["revision"] = eventID
	}
	return r
}

// coordinationUnavailableSuffix renders the recorded reason, if there is one.
func (h *Handler) coordinationUnavailableSuffix() string {
	if h == nil {
		return ""
	}
	if reason := strings.TrimSpace(h.CoordinationUnavailable); reason != "" {
		return ": " + reason
	}
	return ""
}

func (h *Handler) workerIdentity(caller string) string {
	caller = strings.ToLower(strings.TrimSpace(caller))
	if policy, ok := h.ACL[caller]; ok {
		if worker := strings.TrimSpace(policy.WorkerID); worker != "" {
			return worker
		}
	}
	return caller
}

func (h *Handler) prepareClaimPlan(ctx context.Context, event *gonostr.Event, descriptor MethodDescriptor, params map[string]any, caller string) (*ClaimPlan, error) {
	if h == nil || h.Coordinator == nil {
		// A bare "not configured" is true but unactionable: an operator cannot
		// tell from it whether the service was never asked to coordinate, the
		// policy names a different epoch authority, or no policy was published
		// at all. Serve records the reason it already knows at startup. It is
		// appended rather than substituted, so the refusal callers match on
		// stays byte-stable whenever no reason was recorded.
		return nil, fmt.Errorf("claim coordinator is not configured%s", h.coordinationUnavailableSuffix())
	}
	if event == nil {
		return nil, fmt.Errorf("claim command event is required")
	}
	if _, err := requireBaseParam(params); err != nil {
		return nil, err
	}
	repository, _, err := h.resolveAuthorizationRepo(ctx, descriptor.Name, params)
	if err != nil {
		return nil, err
	}
	worker := h.workerIdentity(caller)
	if descriptor.Handler == handleTaskRelease {
		leaseID := stringParam(params, "lease_id")
		if leaseID == "" {
			return nil, fmt.Errorf("lease_id is required")
		}
		return h.Coordinator.PrepareRelease(ctx, ReleaseCommand{
			Repository: repository, Queue: stringParam(params, "queue"), TaskID: stringParam(params, "task_id"),
			Worker: worker, LeaseID: leaseID, CommandEventID: event.ID.Hex(), CallerPubKey: caller, ProjectV2Lifecycle: true,
		})
	}
	leaseDuration := time.Duration(0)
	leaseValue := ""
	if value, present := params["lease_seconds"]; present && value != nil {
		leaseValue = strings.TrimSpace(fmt.Sprint(value))
	}
	if leaseValue != "" {
		seconds, parseErr := strconv.Atoi(leaseValue)
		if parseErr != nil || seconds < 1 || seconds > 3600 {
			return nil, fmt.Errorf("lease_seconds must be between 1 and 3600")
		}
		leaseDuration = time.Duration(seconds) * time.Second
	}
	requestedWorker := stringParam(params, "claimer")
	if requestedWorker == "" || requestedWorker == strings.TrimSpace(caller) {
		requestedWorker = worker
	}
	command := ClaimCommand{
		Repository: repository, Worker: requestedWorker, RequestedDuration: leaseDuration,
		CommandEventID: event.ID.Hex(), CallerPubKey: caller, ProjectV2Lifecycle: true,
	}
	if descriptor.Name == "queue/claim-next" {
		command.Queue = queueName(stringParam(params, "queue"))
	} else {
		command.TaskID = stringParam(params, "task_id")
	}
	return h.Coordinator.PrepareClaim(ctx, command)
}

// prepareAssignPlan routes task/assign through the soft-grant coordinator while
// preserving the recordDispatch contract: the returned plan's bundle carries the
// soft grant and the execution-attempt/agent-session operations in one bundle.
// Callers guard on h.Coordinator != nil and fall back to the ledger path when it
// is absent, so an uncoordinated handler never reaches here.
func (h *Handler) prepareAssignPlan(ctx context.Context, event *gonostr.Event, descriptor MethodDescriptor, params map[string]any, caller string) (*ClaimPlan, error) {
	if h == nil || h.Coordinator == nil {
		return nil, fmt.Errorf("assign coordinator is not configured%s", h.coordinationUnavailableSuffix())
	}
	if event == nil {
		return nil, fmt.Errorf("assign command event is required")
	}
	if _, err := requireBaseParam(params); err != nil {
		return nil, err
	}
	assignee := stringParam(params, "assignee")
	if assignee == "" {
		return nil, fmt.Errorf("assignee is required")
	}
	repository, _, err := h.resolveAuthorizationRepo(ctx, descriptor.Name, params)
	if err != nil {
		return nil, err
	}
	// Assigning to oneself resolves to the caller's worker identity, exactly as
	// the claim path derives the worker for the same pubkey.
	if strings.EqualFold(strings.TrimSpace(assignee), strings.TrimSpace(caller)) {
		assignee = h.workerIdentity(caller)
	}
	leaseDuration := time.Duration(0)
	if value, present := params["lease_seconds"]; present && value != nil {
		leaseValue := strings.TrimSpace(fmt.Sprint(value))
		if leaseValue != "" {
			seconds, parseErr := strconv.Atoi(leaseValue)
			if parseErr != nil || seconds < 1 || seconds > 3600 {
				return nil, fmt.Errorf("lease_seconds must be between 1 and 3600")
			}
			leaseDuration = time.Duration(seconds) * time.Second
		}
	}
	attemptID := stringParam(params, "execution_attempt_id")
	if attemptID == "" {
		attemptID = "attempt:" + event.ID.Hex()
	}
	return h.Coordinator.PrepareAssign(ctx, AssignCommand{
		Repository: repository, TaskID: stringParam(params, "task_id"), Assignee: assignee,
		LeaseSeconds: leaseDuration, CommandEventID: event.ID.Hex(), CallerPubKey: caller,
		BaseEventID: stringParam(params, "base_event_id"), ProjectV2Lifecycle: false,
		Dispatch: &AssignDispatch{
			AttemptID: attemptID,
			SessionID: stringParam(params, "agent_session_id"),
			Branch:    stringParam(params, "branch"),
		},
	})
}

func (h *Handler) claimResult(ctx context.Context, plan *ClaimPlan, requestedRepository, requestedQueue string, now time.Time) (map[string]any, error) {
	if plan == nil || plan.Bundle == nil {
		return nil, fmt.Errorf("claim coordinator returned no durable bundle")
	}
	repository := strings.TrimSpace(plan.Bundle.Repository)
	if repository == "" {
		repository = strings.TrimSpace(requestedRepository)
	}
	queue := strings.TrimSpace(requestedQueue)
	var result map[string]any
	if queue != "" {
		queue = queueName(queue)
		if projected := projectedClaimQueue(plan.Bundle); projected != nil {
			result = queueResult(queue, projected, now)
		} else {
			current, err := h.Ledger.GetQueue(ctx, repository, queue)
			if err != nil {
				return nil, err
			}
			result = queueResult(queue, current, now)
		}
		result["repo_addr"] = repository
	} else if plan.Bundle.ResultIssue != nil {
		result = taskResult(plan.Bundle.ResultIssue, eventID(plan.Bundle.CompatibilityEvent))
		h.annotateQuality(ctx, result, []string{plan.TaskID})
	} else {
		issue, err := h.Ledger.GetTask(ctx, plan.TaskID)
		if err != nil {
			return nil, err
		}
		if issue == nil {
			return nil, fmt.Errorf("task %s not found", plan.TaskID)
		}
		result = taskResult(issue, "")
	}
	result["confirmed"] = plan.Confirmed
	result["claim_status"] = plan.ClaimStatus
	result["worker"] = plan.Worker
	result["task_id"] = plan.TaskID
	if plan.ClaimStatus == ClaimStatusReleased {
		result["released"] = true
	}
	if plan.Confirmed {
		result["lease_id"] = plan.LeaseID
		result["lease_expires_at"] = plan.LeaseExpiresAt.UTC().Format(time.RFC3339Nano)
		result["request_event_id"] = plan.RequestEventID
		result["grant_event_id"] = plan.GrantEventID
		result["grant_frontier"] = append([]string(nil), plan.GrantFrontier...)
	} else if plan.ClaimStatus == ClaimStatusUnsafeUntilConfirmed {
		result["candidate_request_id"] = plan.CandidateRequestID
		result["candidate_worker"] = plan.CandidateWorker
	} else if plan.LeaseID != "" {
		result["lease_id"] = plan.LeaseID
	}
	return result, nil
}

func projectedClaimQueue(bundle *MutationBundle) *QueueRecord {
	if bundle == nil {
		return nil
	}
	for _, auxiliary := range bundle.AuxiliaryEvents {
		if auxiliary.Stage != BundleStageQueueProjection {
			continue
		}
		record := &QueueRecord{EventID: auxiliary.Event.ID.Hex(), CreatedAt: time.Unix(int64(auxiliary.Event.CreatedAt), 0).UTC()}
		for _, tag := range auxiliary.Event.Tags {
			switch {
			case len(tag) >= 2 && tag[0] == "a":
				parts := strings.SplitN(tag[1], ":", 3)
				if len(parts) == 3 && strings.HasPrefix(parts[2], "task:") {
					record.TaskIDs = append(record.TaskIDs, strings.TrimPrefix(parts[2], "task:"))
				}
			case len(tag) == 5 && tag[0] == "lease":
				expiresAt, err := time.Parse(time.RFC3339Nano, tag[3])
				if err == nil {
					record.Leases = append(record.Leases, QueueLease{TaskID: tag[1], Worker: tag[2], ExpiresAt: expiresAt.UTC(), LeaseID: tag[4]})
				}
			}
		}
		return record
	}
	return nil
}

func applyTaskReferenceParams(issue *beadspb.Issue, params map[string]any) error {
	if issue == nil {
		return fmt.Errorf("task is nil")
	}
	if issue.Metadata == nil {
		issue.Metadata = &beadspb.Metadata{}
	}
	if issue.Metadata.Custom == nil {
		issue.Metadata.Custom = map[string]string{}
	}
	if _, present := params["feature_id"]; present {
		if featureID := stringParam(params, "feature_id"); featureID != "" {
			issue.Metadata.Custom["pstf.feature_id"] = featureID
		} else {
			delete(issue.Metadata.Custom, "pstf.feature_id")
		}
	}
	_, eventChanged := params["nip34_event_id"]
	_, kindChanged := params["nip34_kind"]
	if !eventChanged && !kindChanged {
		return nil
	}
	if eventChanged {
		eventID := stringParam(params, "nip34_event_id")
		if eventID == "" {
			delete(issue.Metadata.Custom, "nostr.id")
		} else {
			if _, err := gonostr.IDFromHex(eventID); err != nil {
				return fmt.Errorf("nip34_event_id must be a 64-character hex event ID")
			}
			issue.Metadata.Custom["nostr.id"] = strings.ToLower(eventID)
		}
	}
	if kindChanged {
		value := strings.TrimSpace(fmt.Sprint(params["nip34_kind"]))
		if value == "" {
			delete(issue.Metadata.Custom, "nostr.kind")
		} else {
			kind, err := strconv.Atoi(value)
			if err != nil || (kind != nip34.KindIssue && kind != nip34.KindPullRequest && kind != nip34.KindPatch) {
				return fmt.Errorf("nip34_kind must be %d (issue), %d (pull request), or %d (patch)", nip34.KindIssue, nip34.KindPullRequest, nip34.KindPatch)
			}
			issue.Metadata.Custom["nostr.kind"] = strconv.Itoa(kind)
		}
	}
	if (strings.TrimSpace(issue.Metadata.Custom["nostr.id"]) == "") != (strings.TrimSpace(issue.Metadata.Custom["nostr.kind"]) == "") {
		return fmt.Errorf("nip34_event_id and nip34_kind must be set or cleared together")
	}
	return nil
}

// loadQuality fetches quality for ids, recording quality_error on r and
// reporting ok=false when there is nothing to annotate.
func (h *Handler) loadQuality(ctx context.Context, r map[string]any, ids []string) (map[string]QualityResult, bool) {
	if h == nil || h.Quality == nil || len(ids) == 0 {
		return nil, false
	}
	quality, err := h.Quality.GetQuality(ctx, ids)
	if err != nil {
		r["quality_error"] = err.Error()
		return nil, false
	}
	return quality, true
}

// annotateQuality attaches quality for a single-task result: one task unwraps to
// that task's quality directly. See annotateQueueQuality for the collection form.
func (h *Handler) annotateQuality(ctx context.Context, r map[string]any, ids []string) {
	quality, ok := h.loadQuality(ctx, r, ids)
	if !ok {
		return
	}
	if len(ids) == 1 {
		if q, ok := quality[ids[0]]; ok {
			r["quality"] = q
			return
		}
	}
	r["quality"] = quality
}

// annotateQueueQuality attaches a queue's quality as a map keyed by task id. It
// deliberately does not unwrap a single task the way annotateQuality does: a
// queue result is a collection even when it holds one task, and unwrapping would
// give a one-task queue a different response shape from a many-task queue.
func (h *Handler) annotateQueueQuality(ctx context.Context, r map[string]any, ids []string) {
	if quality, ok := h.loadQuality(ctx, r, ids); ok {
		r["quality"] = quality
	}
}

func queueResult(q string, record *QueueRecord, now time.Time) map[string]any {
	r := map[string]any{"queue": q, "task_ids": availableQueueIDs(record, now)}
	if record != nil {
		if record.EventID != "" {
			r["event_id"] = record.EventID
			r["revision"] = record.EventID
		}
		r["leases"] = activeQueueLeases(record, now)
	}
	return r
}

func paramList(p map[string]any, key string) []string {
	v, ok := p[key]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			out = append(out, strings.TrimSpace(fmt.Sprint(item)))
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return []string{strings.TrimSpace(fmt.Sprint(x))}
	}
}

// stampStartedAt mirrors the one V3 lifecycle effect the compatibility path did
// not record.
//
// Every lifecycle transition into a started category stamps `started_at` in V3.
// The V2 document declares the same field and nothing ever wrote it, so any
// mutation that moved a task to in_progress or blocked projected a V2 document
// that disagreed with its own V3 state and was refused under strict shadow
// equivalence (nostrig-i6q). It is stamped on the transition rather than only
// the first one, because that is what the V3 effect does and the two have to
// agree exactly.
func stampStartedAt(issue *beadspb.Issue, now time.Time) {
	if issue == nil {
		return
	}
	if _, category, err := v3Lifecycle(issue.Status); err == nil && category == protocol.StatusStarted {
		issue.StartedAt = timestamppb.New(now)
	}
}

func artifactReferences(ids []string, kind string) []*beadspb.ArtifactReference {
	ids = cleanStrings(ids)
	out := make([]*beadspb.ArtifactReference, 0, len(ids))
	for _, id := range ids {
		out = append(out, &beadspb.ArtifactReference{Kind: kind, Reference: id})
	}
	return out
}

func appendUniqueArtifacts(base []*beadspb.ArtifactReference, values ...*beadspb.ArtifactReference) []*beadspb.ArtifactReference {
	seen := map[string]struct{}{}
	out := make([]*beadspb.ArtifactReference, 0, len(base)+len(values))
	for _, ref := range append(append([]*beadspb.ArtifactReference(nil), base...), values...) {
		if ref == nil {
			continue
		}
		key := strings.Join([]string{ref.Kind, ref.Reference, ref.Sha256, ref.Url}, "|")
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, ref)
	}
	return out
}

func artifactEvidenceIDs(issue *beadspb.Issue) []string {
	if issue == nil {
		return []string{}
	}
	ids := make([]string, 0, len(issue.Evidence))
	for _, ref := range issue.Evidence {
		if ref == nil {
			continue
		}
		for _, value := range []string{ref.Reference, ref.Sha256, ref.Url} {
			if value = strings.TrimSpace(value); value != "" {
				ids = append(ids, value)
				break
			}
		}
	}
	return cleanStrings(ids)
}

func (h *Handler) authorizeRepo(ctx context.Context, resource ResourceExpectation, taskID, repoAddr string) error {
	allowed := cleanStrings(h.RepoAddrs)
	if len(allowed) == 0 {
		return nil
	}
	isAllowed := func(candidate string) bool {
		candidate = strings.TrimSpace(candidate)
		for _, addr := range allowed {
			if candidate == addr {
				return true
			}
		}
		return false
	}
	if resource == ResourceTaskCreate {
		if !isAllowed(repoAddr) {
			return fmt.Errorf("repo_addr is not served by this instance")
		}
		return nil
	}
	issue, err := h.Ledger.GetTask(ctx, strings.TrimPrefix(strings.TrimSpace(taskID), "task:"))
	if err != nil {
		return err
	}
	if issue == nil || !isAllowed(issue.GetMetadata().GetCustom()["nip34.repo_addr"]) {
		return fmt.Errorf("task is not served by this instance")
	}
	return nil
}

func (h *Handler) dispatchCommentMutation(ctx context.Context, ev *gonostr.Event, descriptor MethodDescriptor, params map[string]any, caller string, now time.Time) (any, error) {
	adapter, ok := h.Ledger.(*commentPreparationLedger)
	if !ok {
		return nil, fmt.Errorf("comment mutation requires V3 dual-write preparation")
	}
	get := func(key string) string {
		if value, ok := params[key]; ok {
			return strings.TrimSpace(fmt.Sprint(value))
		}
		return ""
	}
	taskID := strings.TrimPrefix(get("task_id"), "task:")
	base := get("base_event_id")
	if taskID == "" || base == "" {
		return nil, fmt.Errorf("task_id and base_event_id are required")
	}
	payload := protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment}
	switch descriptor.Name {
	case "task/comment-edit":
		payload.Action, payload.CommentID = protocol.CommentActionEdit, get("comment_id")
	case "task/comment-delete":
		payload.Action, payload.CommentID = protocol.CommentActionDelete, get("comment_id")
	case "task/note-add":
		payload.Mode = protocol.CommentModeNote
	}
	if payload.Action != protocol.CommentActionDelete {
		payload.Body = fmt.Sprint(params["body"])
		if strings.TrimSpace(payload.Body) == "" {
			return nil, fmt.Errorf("body is required and cannot be whitespace")
		}
		if format := strings.ToLower(get("format")); format != "" {
			payload.Format = protocol.CommentFormat(format)
		}
		payload.ParentID = get("parent_id")
		for _, evidenceID := range cleanStrings(paramList(params, "evidence_ids")) {
			id, err := canonicalEventID(evidenceID, "evidence_id")
			if err != nil {
				return nil, err
			}
			payload.Evidence = append(payload.Evidence, protocol.TaskArtifact{Kind: "nostr-event", URL: "nostr:" + id, SHA256: id, Reference: id})
		}
	}
	if payload.CommentID != "" {
		id, err := canonicalEventID(payload.CommentID, "comment_id")
		if err != nil {
			return nil, err
		}
		payload.CommentID = id
	}
	if payload.ParentID != "" {
		id, err := canonicalEventID(payload.ParentID, "parent_id")
		if err != nil {
			return nil, err
		}
		payload.ParentID = id
	}
	request := CommentMutationRequest{
		TaskID: taskID, BaseEventID: base, Payload: payload,
		ModeratorOverride: (payload.Action == protocol.CommentActionEdit || payload.Action == protocol.CommentActionDelete) && h.callerCanModerateComments(ctx, caller, stringParam(params, "repo_addr"), ev, now),
	}
	bundle, err := adapter.prepare(request)
	if err != nil {
		return nil, err
	}
	if bundle == nil || len(bundle.Operations) != 1 || bundle.CompatibilityEvent == nil {
		return nil, fmt.Errorf("comment mutation did not prepare a complete ordered bundle")
	}
	operationID := bundle.Operations[0].Event.ID.Hex()
	commentID := payload.CommentID
	if payload.Action == protocol.CommentActionCreate {
		commentID = operationID
	}
	result := map[string]any{
		"event_id": bundle.CompatibilityEvent.ID.Hex(), "revision": bundle.CompatibilityEvent.ID.Hex(),
		"task_id": taskID, "comment_id": commentID, "comment_revision_id": operationID,
		"action": payload.Action, "mode": payload.Mode, "deleted": payload.Action == protocol.CommentActionDelete,
	}
	if payload.Mode == protocol.CommentModeNote {
		result["note_id"] = commentID
	}
	return result, nil
}

func canonicalEventID(value, field string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || value != strings.ToLower(value) {
		return "", fmt.Errorf("%s must be a lowercase event ID", field)
	}
	id, err := gonostr.IDFromHex(value)
	if err != nil {
		return "", fmt.Errorf("%s must be a lowercase event ID: %w", field, err)
	}
	return id.Hex(), nil
}

// callerCanModerateComments answers the moderation capability from the same
// resolved authority the request was authorized with, rather than from a second
// direct ACL lookup.
//
// A direct lookup would have kept reading the legacy allowlist in signed mode,
// which is precisely the fallback the mode exists to remove: a caller with no
// signed grant could still have moderated by appearing in a stale local file.
func (h *Handler) callerCanModerateComments(ctx context.Context, caller, repository string, ev *gonostr.Event, now time.Time) bool {
	if h == nil {
		return false
	}
	authority, reason, unresolved := h.resolveAuthority(ctx, ev, caller, repository, "task/comment-edit", map[string]any{}, now)
	if reason != "" || unresolved != nil {
		return false
	}
	if h.authorizationMode() == AuthorizationModeSignedGrants {
		narrowed, overlayReason := narrowByOverlay(h.Overlay, authority, repository, "task/comment-edit", nil)
		if overlayReason != "" {
			return false
		}
		authority = narrowed
	}
	for _, role := range authority.roles {
		if role == RoleAdmin || role == RoleMaintainer {
			return true
		}
	}
	return false
}

func parseTaskStatusParam(value string) (beadspb.Status, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "open":
		return beadspb.Status_STATUS_OPEN, nil
	case "in_progress", "in-progress":
		return beadspb.Status_STATUS_IN_PROGRESS, nil
	case "blocked":
		return beadspb.Status_STATUS_BLOCKED, nil
	case "closed":
		return beadspb.Status_STATUS_CLOSED, nil
	case "deferred":
		return beadspb.Status_STATUS_DEFERRED, nil
	default:
		return beadspb.Status_STATUS_UNSPECIFIED, fmt.Errorf("invalid task status %q", value)
	}
}

func parsePriorityParam(value string) beadspb.Priority {
	value = strings.ToUpper(strings.TrimSpace(value))
	if len(value) == 1 && value[0] >= '0' && value[0] <= '4' {
		value = "P" + value
	}
	return nip34.ParsePriority(value)
}

func addStrings(base, values []string) []string {
	return cleanStrings(append(append([]string(nil), base...), values...))
}

func removeStrings(base, values []string) []string {
	remove := map[string]struct{}{}
	for _, value := range values {
		remove[strings.TrimSpace(value)] = struct{}{}
	}
	out := make([]string, 0, len(base))
	for _, value := range cleanStrings(base) {
		if _, ok := remove[value]; !ok {
			out = append(out, value)
		}
	}
	return out
}

func cleanTaskIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimPrefix(strings.TrimSpace(id), "task:"); id != "" {
			out = append(out, id)
		}
	}
	return cleanStrings(out)
}

func buildListResponse(result memorysvc.MemoryQueryResult, evaluatedAt time.Time) map[string]any {
	completeness, missing := memoryResultQualification(result)
	return map[string]any{
		"schema": "nostrig.memories.v1", "repository": result.Repository, "generation_id": result.GenerationID,
		"evaluated_at": evaluatedAt.UTC(), "completeness": completeness, "missing_seed_provenance": missing,
		"memories": result.Memories, "omitted_sealed": result.OmittedSealed,
	}
}

func buildPrimeResponse(primeResult *memorysvc.PrimeResult) map[string]any {
	return map[string]any{
		"schema": "nostrig.memory-prime.v1", "repository": primeResult.Repository, "generation_id": primeResult.GenerationID,
		"evaluated_at": primeResult.EvaluationTime, "completeness": indexstore.CompletenessComplete,
		"missing_seed_provenance": false, "budget_kind": primeResult.BudgetKind, "budget": primeResult.Budget,
		"used": primeResult.Used, "entries": primeResult.Entries, "text": primeResult.Text, "omitted_sealed": primeResult.OmittedSealed,
	}
}

func queueName(q string) string {
	if strings.TrimSpace(q) == "" {
		return "backlog"
	}
	return strings.TrimSpace(q)
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func containsRole(roles []Role, role Role) bool {
	for _, candidate := range roles {
		if candidate == role {
			return true
		}
	}
	return false
}
