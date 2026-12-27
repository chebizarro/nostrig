package dependency

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Automatic dispatch selects, from the swarm validator's waves, the tasks the
// calling worker claims next. It is a pure function of one SwarmReport.
//
// Dispatch has no method of its own and no role of its own, and both are
// decisions rather than omissions -- see docs/designs/dispatch-caller-authority.md.
//
// Every command a dispatch plan produces is an ordinary `task/claim`: it is
// authorized by the caller's ordinary claim authority, checked by the ordinary
// field authorization on that descriptor, and published through the ordinary
// path under the caller's own key. A `dispatch/run` method would therefore be a
// registered name with no distinct handler and no distinct capability behind it
// -- the exact defect the registry discipline exists to prevent (nostrig-xuf) --
// and a dispatcher-worker grant would gate nothing, because running dispatch
// confers no ability the caller did not already have.
//
// `RoleDispatcher` already exists and is not a counterexample: it is a caller
// role describing an ability (assign, reprioritize) a person has whether or not
// this feature exists. What the plan rules out is an automation principal -- a
// key the system holds and signs with on nobody's behalf. Dispatch has a caller,
// holds no key, and grants `RoleDispatcher` no new method.
//
// The planner reads no clock and performs no I/O. The evaluation instant is the
// one the caller supplied to the validator, which is what makes a rerun, a
// replay, a second operator, and a relay-direct client compute the same plan.
const (
	// DefaultDispatchMax bounds a plan that did not ask for a bound. An
	// unbounded plan is an unbounded burst of signed events.
	DefaultDispatchMax = 32
	// MaxDispatchMax is the frozen ceiling; a request above it is refused
	// rather than silently clamped, so a caller never believes it planned more
	// than it did.
	MaxDispatchMax = 256
)

var (
	// ErrDispatchStructurallyInvalid refuses a whole plan. A subgraph that does
	// not validate is not a subgraph dispatch may act on.
	ErrDispatchStructurallyInvalid = errors.New("dispatch refuses a structurally invalid swarm subgraph")
	// ErrDispatchCycle refuses a whole plan. The validator already suppresses
	// every wave when a cycle exists, so a cyclic subgraph has nothing to
	// dispatch; saying so is better than reporting an empty plan as success.
	ErrDispatchCycle = errors.New("dispatch refuses a swarm subgraph containing a dependency cycle")
	// ErrDispatchEvidenceIncomplete refuses a whole plan. Acting on partial
	// evidence creates state under rules that may not survive, which is the
	// same reason recurrence skips a template that is merely qualified.
	ErrDispatchEvidenceIncomplete = errors.New("dispatch refuses incomplete dependency evidence")
	// ErrDispatchMaxOutOfRange refuses a bound outside the frozen range.
	ErrDispatchMaxOutOfRange = fmt.Errorf("dispatch --max must be between 1 and %d", MaxDispatchMax)
	// ErrDispatchAccountingIncomplete is an internal invariant breach: every
	// report node must be either claimed or excluded with a named reason.
	ErrDispatchAccountingIncomplete = errors.New("dispatch plan did not account for every subgraph node")
)

// DispatchExclusionCode names why a node the validator reported is not being
// claimed. Readiness exclusions keep the readiness engine's own codes; these
// three are the ones dispatch itself decides.
type DispatchExclusionCode string

const (
	// DispatchNotReady is the readiness engine's verdict, not dispatch's. The
	// engine's own exclusion codes travel in Reasons unmodified -- assigned,
	// claim_confirmed, deferred, pinned, hooked, archived, expired, review and
	// quality gates, and not-in-an-actionable-status are all already covered
	// there, so dispatch does not re-derive any of them.
	DispatchNotReady DispatchExclusionCode = "not_ready"
	// DispatchStructuralContainer excludes an epic or a node that has a child in the same
	// report. The subgraph root is an epic and an epic is a container, not a
	// unit of work; generalising root-exclusion to container-exclusion costs
	// nothing and removes the "is this parent claimable?" question entirely.
	DispatchStructuralContainer DispatchExclusionCode = DispatchExclusionCode(ReasonStructuralContainer)
	// DispatchBoundExhausted excludes an otherwise dispatchable candidate that
	// fell beyond --max. It is reported rather than dropped.
	DispatchBoundExhausted DispatchExclusionCode = "bound_exhausted"
)

// DispatchRequest carries the bound and, when the caller supplies an explicit
// roster, the principals to distribute work across.
//
// There is deliberately no claimer field. Dispatch claims for the caller and
// only for the caller: the emitted command omits the `claimer` parameter
// entirely so the coordinator derives the authorized worker from the signature.
// A dispatch that could name a claimer would be an assignment engine wearing a
// claim's clothes, and that is the automation-principal shape the plan rules
// out.
//
// Roster is the one thing the caller may supply that names another principal.
// It is validated by the CLI against ListRoleGrants before reaching the planner,
// so the planner receives only principals the grants already confirm. The
// planner assigns each claim a round-robin slot over the canonically sorted
// roster but writes no `assignee` into the operation; the assignment is a
// decorative companion mapping the caller iterates separately.
type DispatchRequest struct {
	// Max bounds the claims in one plan. Zero means DefaultDispatchMax.
	Max int
	// Roster is the canonically sorted list of principals to distribute
	// claims across via round-robin. An empty roster means self-claim
	// (today's behaviour).
	Roster []string
}

// DispatchClaim is one planned `task/claim`.
type DispatchClaim struct {
	TaskID string `json:"task_id"`
	// WaveIndex is the validator's Kahn layer. Lower is nearer the frontier.
	WaveIndex int `json:"wave_index"`
	// BaseEventID is the CAS basis, taken from the report node dispatch planned
	// against rather than re-read. A claim whose basis has moved is refused by
	// the ordinary compare-and-swap rather than retried, so a plan computed
	// against a stale snapshot cannot act on it.
	BaseEventID    string                  `json:"base_event_id"`
	IssueType      string                  `json:"issue_type,omitempty"`
	Status         string                  `json:"status,omitempty"`
	StatusCategory protocol.StatusCategory `json:"status_category,omitempty"`
	// Assignee is a decorative companion annotation: the intended worker this
	// claim should be assigned to. It is NOT written into the task/claim
	// operation and is NOT a signed field. The caller iterates the
	// (task_id, assignee) mapping as a separate step.
	Assignee string `json:"assignee,omitempty"`
}

// DispatchExclusion is one node the plan declined, with the reason.
type DispatchExclusion struct {
	TaskID    string                `json:"task_id"`
	WaveIndex int                   `json:"wave_index"`
	Code      DispatchExclusionCode `json:"code"`
	// Reasons is the readiness engine's verdict, carried unmodified when Code
	// is DispatchNotReady. Empty otherwise.
	Reasons []ExclusionReason `json:"reasons,omitempty"`
	Detail  string            `json:"detail,omitempty"`
}

// DispatchPlan is what dispatch decided, plus the evidence a reader needs to
// recompute it. All seven evidence fields come from the report unchanged: a plan
// without them is an assertion, and a plan with them is a claim somebody else
// can check.
type DispatchPlan struct {
	Repository      string              `json:"repository"`
	GenerationID    string              `json:"generation_id"`
	SnapshotToken   string              `json:"snapshot_token"`
	PolicyRevision  string              `json:"policy_revision"`
	EvaluatedAt     time.Time           `json:"evaluated_at"`
	Completeness    string              `json:"completeness"`
	RootTaskID      string              `json:"root_task_id"`
	HierarchyDigest string              `json:"hierarchy_digest"`
	Max             int                 `json:"max"`
	Roster          []string            `json:"roster,omitempty"`
	Claims          []DispatchClaim     `json:"claims"`
	Excluded        []DispatchExclusion `json:"excluded"`
	Truncated       bool                `json:"truncated,omitempty"`
}

// PlanDispatch converts a swarm validation report into the ordered claims the
// calling worker submits, and the reason every other node was declined.
//
// It is a pure function: no clock, no I/O, and no map iteration reaches the
// output. Same report, same bound, same plan -- byte for byte.
func PlanDispatch(report SwarmReport, request DispatchRequest) (DispatchPlan, error) {
	bound := request.Max
	if bound == 0 {
		bound = DefaultDispatchMax
	}
	if bound < 1 || bound > MaxDispatchMax {
		return DispatchPlan{}, ErrDispatchMaxOutOfRange
	}
	if err := dispatchAdmitsReport(report); err != nil {
		return DispatchPlan{}, err
	}

	roster := canonicalRoster(request.Roster)

	plan := DispatchPlan{
		Repository: report.Repository, GenerationID: report.GenerationID,
		SnapshotToken: report.SnapshotToken, PolicyRevision: report.PolicyRevision,
		EvaluatedAt: report.EvaluatedAt, Completeness: string(report.Completeness),
		RootTaskID: report.RootTaskID, HierarchyDigest: report.HierarchyDigest,
		Max:    bound,
		Roster: roster,
		Claims: []DispatchClaim{}, Excluded: []DispatchExclusion{},
	}

	nodes := make(map[string]SwarmNode, len(report.Nodes))
	container := make(map[string]bool, len(report.Nodes))
	for _, node := range report.Nodes {
		nodes[node.TaskID] = node
		if strings.TrimSpace(node.ParentID) != "" {
			container[node.ParentID] = true
		}
	}
	readiness := make(map[string][]ExclusionReason, len(report.Readiness))
	ready := make(map[string]bool, len(report.Readiness))
	for _, value := range report.Readiness {
		ready[value.TaskID] = value.Ready
		readiness[value.TaskID] = value.Exclusions
	}

	// Wave order is the validator's scheduling order and task order within a
	// wave is already task-ID sorted, so walking the waves in index order is
	// both canonical and the priority the layering expresses. Later waves are
	// still considered: a ready task is dispatchable wherever it sits, and
	// skipping it would starve work the readiness engine has already admitted.
	accounted := make(map[string]bool, len(report.Nodes))
	for _, wave := range report.Waves {
		for _, taskID := range wave.TaskIDs {
			if accounted[taskID] {
				// A node cannot appear in two Kahn layers; if it somehow does,
				// account for it once rather than claim it twice.
				continue
			}
			accounted[taskID] = true
			node := nodes[taskID]
			switch {
			case protocol.IsEpicIssueType(node.IssueType) || container[taskID]:
				plan.Excluded = append(plan.Excluded, DispatchExclusion{
					TaskID: taskID, WaveIndex: wave.Index, Code: DispatchStructuralContainer,
					Detail: "an epic or a node with children in this subgraph is a container, not a unit of work",
				})
			case !ready[taskID]:
				plan.Excluded = append(plan.Excluded, DispatchExclusion{
					TaskID: taskID, WaveIndex: wave.Index, Code: DispatchNotReady,
					Reasons: append([]ExclusionReason(nil), readiness[taskID]...),
				})
			case len(plan.Claims) >= bound:
				plan.Truncated = true
				plan.Excluded = append(plan.Excluded, DispatchExclusion{
					TaskID: taskID, WaveIndex: wave.Index, Code: DispatchBoundExhausted,
					Detail: fmt.Sprintf("plan bound of %d claims was already reached", bound),
				})
			default:
				claim := DispatchClaim{
					TaskID: taskID, WaveIndex: wave.Index, BaseEventID: node.ProjectionRevision,
					IssueType: node.IssueType, Status: node.Status, StatusCategory: node.StatusCategory,
				}
				if len(roster) > 0 {
					claim.Assignee = roster[len(plan.Claims)%len(roster)]
				}
				plan.Claims = append(plan.Claims, claim)
			}
		}
	}

	// Every node in the report is either claimed or excluded with a reason, so
	// a node cannot fall out of the accounting silently. A node the validator
	// reported but laid into no wave is such a fallout, and it is a defect in
	// the report rather than a thing to dispatch.
	if len(plan.Claims)+len(plan.Excluded) != len(report.Nodes) {
		missing := make([]string, 0)
		for _, node := range report.Nodes {
			if !accounted[node.TaskID] {
				missing = append(missing, node.TaskID)
			}
		}
		sort.Strings(missing)
		return DispatchPlan{}, fmt.Errorf("%w: %s", ErrDispatchAccountingIncomplete, strings.Join(missing, ","))
	}
	return plan, nil
}

// dispatchAdmitsReport applies the three whole-plan refusals. Each one refuses
// rather than degrades, because a partially dispatched invalid subgraph has
// already published signed events by the time anyone notices.
func dispatchAdmitsReport(report SwarmReport) error {
	if len(report.Cycles) != 0 {
		return fmt.Errorf("%w: %d cyclic component(s)", ErrDispatchCycle, len(report.Cycles))
	}
	if !report.Connected {
		return fmt.Errorf("%w: subgraph is disconnected", ErrDispatchStructurallyInvalid)
	}
	if report.Completeness != indexstore.CompletenessComplete || strings.TrimSpace(report.GenerationID) == "" ||
		strings.TrimSpace(report.SnapshotToken) == "" {
		return fmt.Errorf("%w: completeness=%q generation=%q snapshot=%q",
			ErrDispatchEvidenceIncomplete, report.Completeness, report.GenerationID, report.SnapshotToken)
	}
	// Any finding refuses. `dependency_incomplete` is evidence the reader does
	// not have; every other code is structure the validator judged wrong. The
	// two are distinguished so the operator is told which of the two problems
	// they have, not merged because both happen to refuse.
	for _, finding := range report.Findings {
		if finding.Code == dispatchIncompleteFinding {
			return fmt.Errorf("%w: %s %s", ErrDispatchEvidenceIncomplete, finding.TaskID, finding.Detail)
		}
		return fmt.Errorf("%w: finding %q on %s", ErrDispatchStructurallyInvalid, finding.Code, finding.TaskID)
	}
	if !report.Valid {
		return fmt.Errorf("%w: report is not valid", ErrDispatchStructurallyInvalid)
	}
	return nil
}

// canonicalRoster produces a sorted, deduplicated copy of the roster so the
// round-robin assignment is a pure function over two canonically sorted lists.
func canonicalRoster(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

const dispatchIncompleteFinding = "dependency_incomplete"
