package protocol

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	// Embedded tzdata makes canonical time-zone validation a property of the
	// protocol rather than of the host: a cycle signed on a machine with a
	// system zone database must validate identically on one without it, or the
	// same signed bytes would be valid for one reader and malformed for another.
	_ "time/tzdata"
	"unicode/utf8"
)

// A cycle is the timebox work is planned into: one to eight whole weeks, owned
// by a team or by a teamless repository, numbered in an unbroken per-scope
// sequence, and closed with the velocity facts it actually produced.
//
// A cycle never records its member tasks. Membership lives exclusively in the
// task's own scalar cycle_id, so a task belongs to a cycle by the task's own
// signed statement and there is no second copy to disagree with it. Unlike
// project membership it is a scalar and not a set: a task is in at most one
// cycle at a time, which is what makes "the work of this cycle" a question with
// one answer.
const SchemaCycleV1 = "manifest.cycle.v1"

// Frozen cycle bounds.
const (
	// MaxCycleIdentifierBytes reuses the team-policy identifier rule
	// deliberately: a cycle scope nests a team coordinate, so the two
	// vocabularies have to agree on what a canonical identifier is.
	MaxCycleIdentifierBytes = MaxTeamPolicyIdentifierBytes
	// MaxCycleNameBytes is deliberately tighter than a project's display name.
	// A cycle name is a schedule label -- "Cycle 12", "Sprint 3 (hardening)" --
	// that every task row and every velocity report repeats, so it is bounded at
	// a length that stays readable in a column.
	MaxCycleNameBytes = 128
	// MaxCycleDescriptionBytes bounds the long-form goal statement.
	MaxCycleDescriptionBytes = 4 << 10

	// CycleWeekDays, MinCycleDurationDays, and MaxCycleDurationDays freeze the
	// 1..8 week timebox. A cycle is a whole number of weeks because its start
	// and end weekdays are what make two cycles comparable at all.
	CycleWeekDays        = 7
	MinCycleDurationDays = CycleWeekDays
	MaxCycleDurationDays = 8 * CycleWeekDays
	// MaxCycleCooldownDays bounds the gap between one cycle's end and its
	// successor's start.
	MaxCycleCooldownDays = 28

	// MinCycleSequence and MaxCycleSequence bound the per-scope sequence. It is
	// a presentation and ordering number, not the identity: the stable identity
	// is the cycle coordinate, which does not change when a cycle is renumbered
	// in a reader's head.
	MinCycleSequence = 1
	MaxCycleSequence = 1<<31 - 1

	// MaxCycleCapacityPoints and MaxCycleScopeTarget bound the signed planning
	// thresholds. They are targets a reader reports against, never admission
	// limits: a cycle that is over its target is a fact worth showing, not a
	// reason to refuse the eleventh task.
	MaxCycleCapacityPoints = 1_000_000
	MaxCycleScopeTarget    = 1_000_000

	// MaxCycleTaskFacts bounds the per-task evidence a close snapshot carries.
	MaxCycleTaskFacts = 1000
	// MaxCycleRolloverTasks bounds a rollover manifest.
	MaxCycleRolloverTasks = 1000
	// MaxCyclePointTotal bounds an aggregate point sum so a signed snapshot
	// cannot overflow a reader that adds two of them together.
	MaxCyclePointTotal = 1_000_000_000_000
	// MaxCycleEvidenceFrontier bounds the proof frontier a close snapshot pins.
	MaxCycleEvidenceFrontier = MaxFrontier
)

// CycleRevisionAction is the closed vocabulary of what a cycle revision does.
//
// The action is signed rather than inferred, because two of these are
// indistinguishable from the payload alone: a rollover's closing revision and
// an ordinary close both carry a close snapshot, and only the author knows
// which transition was intended. The action also selects the exact registry
// method a signed grant must scope to, so an author cannot have an ordinary
// update authorized and publish a rollover with it.
type CycleRevisionAction string

const (
	// CycleActionCreate is the root revision of an ordinary cycle.
	CycleActionCreate CycleRevisionAction = "create"
	// CycleActionUpdate revises a live cycle's mutable planning fields.
	CycleActionUpdate CycleRevisionAction = "update"
	// CycleActionClose is the terminal revision carrying the velocity facts.
	CycleActionClose CycleRevisionAction = "close"
	// CycleActionRolloverSuccessor is the root revision of the successor a
	// rollover creates. It carries the intent that produced it.
	CycleActionRolloverSuccessor CycleRevisionAction = "rollover-successor"
	// CycleActionRolloverClose is the terminal revision of the predecessor a
	// rollover closed. It carries the close snapshot and the rollover result.
	CycleActionRolloverClose CycleRevisionAction = "rollover-close"
)

var cycleRevisionActions = map[CycleRevisionAction]struct{}{
	CycleActionCreate: {}, CycleActionUpdate: {}, CycleActionClose: {},
	CycleActionRolloverSuccessor: {}, CycleActionRolloverClose: {},
}

func (a CycleRevisionAction) Valid() bool {
	_, ok := cycleRevisionActions[a]
	return ok
}

// Root reports whether this action opens a new cycle lineage rather than
// succeeding one.
func (a CycleRevisionAction) Root() bool {
	return a == CycleActionCreate || a == CycleActionRolloverSuccessor
}

// Terminal reports whether this action closes a cycle.
func (a CycleRevisionAction) Terminal() bool {
	return a == CycleActionClose || a == CycleActionRolloverClose
}

// CycleRevisionActions returns the complete sorted vocabulary so consumers and
// documentation can be checked against it rather than a hand-kept copy.
func CycleRevisionActions() []CycleRevisionAction {
	out := make([]CycleRevisionAction, 0, len(cycleRevisionActions))
	for action := range cycleRevisionActions {
		out = append(out, action)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// CycleRolloverPolicy is the closed vocabulary of what a cycle does with its
// unfinished work when it closes.
type CycleRolloverPolicy string

const (
	// CycleRolloverNone moves nothing. Closing is then purely a record of what
	// happened, and unfinished tasks keep naming the closed cycle until someone
	// moves them deliberately.
	CycleRolloverNone CycleRolloverPolicy = "none"
	// CycleRolloverUnfinished moves every eligible task to the successor.
	CycleRolloverUnfinished CycleRolloverPolicy = "unfinished"
	// CycleRolloverUnfinishedExceptOptOut moves every eligible task that has not
	// signed an explicit opt-out.
	CycleRolloverUnfinishedExceptOptOut CycleRolloverPolicy = "unfinished-except-opt-out"
)

var cycleRolloverPolicies = map[CycleRolloverPolicy]struct{}{
	CycleRolloverNone: {}, CycleRolloverUnfinished: {}, CycleRolloverUnfinishedExceptOptOut: {},
}

func (p CycleRolloverPolicy) Valid() bool {
	_, ok := cycleRolloverPolicies[p]
	return ok
}

// CycleRolloverPolicies returns the complete sorted vocabulary.
func CycleRolloverPolicies() []CycleRolloverPolicy {
	out := make([]CycleRolloverPolicy, 0, len(cycleRolloverPolicies))
	for policy := range cycleRolloverPolicies {
		out = append(out, policy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// CycleAutoAssignmentRule is the closed vocabulary of when a cycle claims a
// task automatically.
//
// It is signed cycle state rather than a reader's setting because the resulting
// assignment is an ordinary signed task mutation: whoever verifies that
// mutation must be able to see the rule that justified it.
type CycleAutoAssignmentRule string

const (
	// CycleAutoAssignmentDisabled never claims a task.
	CycleAutoAssignmentDisabled CycleAutoAssignmentRule = "disabled"
	// CycleAutoAssignmentOnEnterStarted claims an unassigned task when an
	// authorized mutation moves it from a non-started category into started.
	CycleAutoAssignmentOnEnterStarted CycleAutoAssignmentRule = "on-enter-started"
)

var cycleAutoAssignmentRules = map[CycleAutoAssignmentRule]struct{}{
	CycleAutoAssignmentDisabled: {}, CycleAutoAssignmentOnEnterStarted: {},
}

func (r CycleAutoAssignmentRule) Valid() bool {
	_, ok := cycleAutoAssignmentRules[r]
	return ok
}

// CycleAutoAssignmentRules returns the complete sorted vocabulary.
func CycleAutoAssignmentRules() []CycleAutoAssignmentRule {
	out := make([]CycleAutoAssignmentRule, 0, len(cycleAutoAssignmentRules))
	for rule := range cycleAutoAssignmentRules {
		out = append(out, rule)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// CyclePhase is the closed vocabulary of where a cycle sits relative to an
// evaluation instant. It is derived from signed fields and the reader's clock;
// it is never stored, so two readers of one revision at one instant agree
// without anyone publishing a state change at midnight.
type CyclePhase string

const (
	CyclePhaseUpcoming CyclePhase = "upcoming"
	CyclePhaseCurrent  CyclePhase = "current"
	CyclePhasePast     CyclePhase = "past"
	CyclePhaseClosed   CyclePhase = "closed"
)

var cyclePhases = map[CyclePhase]struct{}{
	CyclePhaseUpcoming: {}, CyclePhaseCurrent: {}, CyclePhasePast: {}, CyclePhaseClosed: {},
}

func (p CyclePhase) Valid() bool {
	_, ok := cyclePhases[p]
	return ok
}

// CyclePhases returns the complete sorted vocabulary.
func CyclePhases() []CyclePhase {
	out := make([]CyclePhase, 0, len(cyclePhases))
	for phase := range cyclePhases {
		out = append(out, phase)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// CycleTaskExclusionReason is the closed vocabulary of why an in-scope task was
// left out of a cycle's rollover or completion accounting.
//
// Missing evidence is deliberately absent from this list. A task whose history,
// checkpoint, or workflow evidence has not arrived is not excluded; the close
// or rollover that would have counted it is refused before anything is
// journaled, because recording an unknown as an exclusion would bake a
// synchronization gap into a signed velocity fact forever.
type CycleTaskExclusionReason string

const (
	CycleExclusionDeleted        CycleTaskExclusionReason = "deleted"
	CycleExclusionArchived       CycleTaskExclusionReason = "archived"
	CycleExclusionCompleted      CycleTaskExclusionReason = "completed"
	CycleExclusionCanceled       CycleTaskExclusionReason = "canceled"
	CycleExclusionRolloverOptOut CycleTaskExclusionReason = "rollover-opt-out"
)

var cycleTaskExclusionReasons = map[CycleTaskExclusionReason]struct{}{
	CycleExclusionDeleted: {}, CycleExclusionArchived: {}, CycleExclusionCompleted: {},
	CycleExclusionCanceled: {}, CycleExclusionRolloverOptOut: {},
}

func (r CycleTaskExclusionReason) Valid() bool {
	_, ok := cycleTaskExclusionReasons[r]
	return ok
}

// CycleTaskExclusionReasons returns the complete sorted vocabulary.
func CycleTaskExclusionReasons() []CycleTaskExclusionReason {
	out := make([]CycleTaskExclusionReason, 0, len(cycleTaskExclusionReasons))
	for reason := range cycleTaskExclusionReasons {
		out = append(out, reason)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// CycleStatusCategories returns the six fixed status categories in the
// canonical order a cycle aggregate uses. Cycles reuse the frozen category
// vocabulary rather than defining a cycle status workflow: a cycle is a
// timebox, and the states its work moves through are the task states a
// configured workflow already governs.
func CycleStatusCategories() []StatusCategory {
	return []StatusCategory{
		StatusBacklog, StatusCanceled, StatusCompleted,
		StatusStarted, StatusTriage, StatusUnstarted,
	}
}

// CycleCategoryCountV1 is one fixed-category bucket of a scope aggregate.
//
// Estimated tasks are counted apart from points because a nil estimate is not a
// zero-point task: it is a task nobody sized, and a velocity figure that cannot
// tell those apart is a velocity figure nobody can act on.
type CycleCategoryCountV1 struct {
	Category StatusCategory `json:"category"`
	Tasks    int32          `json:"tasks"`
	// EstimatedTasks is how many of Tasks carried an estimate.
	EstimatedTasks int32 `json:"estimated_tasks"`
	Points         int64 `json:"points"`
}

// CycleScopeAggregateV1 is one signed scope measurement: the totals plus the
// six fixed-category buckets they are the sum of.
type CycleScopeAggregateV1 struct {
	Tasks          int32 `json:"tasks"`
	EstimatedTasks int32 `json:"estimated_tasks"`
	Points         int64 `json:"points"`
	// Categories carries all six fixed categories, always, in canonical order.
	// A bucket omitted because it was empty would be indistinguishable from a
	// bucket omitted because the writer did not compute it.
	Categories []CycleCategoryCountV1 `json:"categories"`
}

// CycleTaskFactV1 is the per-task evidence one close snapshot rests on. The
// event IDs and frontier digests are what make a historical velocity figure
// reproducible: today's task state cannot reconstruct what the task was when
// the cycle started.
type CycleTaskFactV1 struct {
	TaskID string `json:"task_id"`

	InitialEventID        string `json:"initial_event_id,omitempty"`
	InitialFrontierDigest string `json:"initial_frontier_digest,omitempty"`
	FinalEventID          string `json:"final_event_id,omitempty"`
	FinalFrontierDigest   string `json:"final_frontier_digest,omitempty"`

	InitialCategory StatusCategory `json:"initial_category,omitempty"`
	FinalCategory   StatusCategory `json:"final_category,omitempty"`
	InitialEstimate *int32         `json:"initial_estimate,omitempty"`
	FinalEstimate   *int32         `json:"final_estimate,omitempty"`

	MemberAtStart bool `json:"member_at_start,omitempty"`
	MemberAtClose bool `json:"member_at_close,omitempty"`
	Eligible      bool `json:"eligible,omitempty"`
	Completed     bool `json:"completed,omitempty"`

	Excluded CycleTaskExclusionReason `json:"excluded,omitempty"`
	// RolloverEventID names the signed task operation that moved this task to
	// the successor cycle, when one was published.
	RolloverEventID string `json:"rollover_event_id,omitempty"`
}

// CycleExclusionCountV1 is one exclusion tally of a close snapshot.
type CycleExclusionCountV1 struct {
	Reason CycleTaskExclusionReason `json:"reason"`
	Tasks  int32                    `json:"tasks"`
}

// CycleRolloverIntentV1 is carried by the successor a rollover creates. It
// names the predecessor being closed and the exact manifest digest the whole
// transition is identified by, so a half-published rollover is recognisable as
// one rollover rather than as two unrelated cycles.
type CycleRolloverIntentV1 struct {
	PredecessorCycle   string              `json:"predecessor_cycle"`
	PredecessorEventID string              `json:"predecessor_event_id"`
	Policy             CycleRolloverPolicy `json:"policy"`
	ManifestDigest     string              `json:"manifest_digest"`
}

// CycleRolloverResultV1 is carried by the closing revision of a rollover. It
// names the successor and the tasks actually moved, under the same manifest
// digest the successor cited.
type CycleRolloverResultV1 struct {
	SuccessorCycle   string              `json:"successor_cycle"`
	SuccessorEventID string              `json:"successor_event_id"`
	Policy           CycleRolloverPolicy `json:"policy"`
	// MovedTaskIDs is sorted and duplicate-free.
	MovedTaskIDs   []string `json:"moved_task_ids,omitempty"`
	ManifestDigest string   `json:"manifest_digest"`
}

// CycleCloseSnapshotV1 freezes the velocity source facts of one closed cycle.
//
// It exists because a cycle's velocity cannot be recomputed later. Membership is
// the task's own mutable scalar, so by next quarter the tasks that were in this
// cycle have moved on, been completed elsewhere, or been deleted; a figure
// derived from today's membership would answer a different question every time
// it was asked. The close revision therefore signs what was true at the cutoff,
// together with the evidence that proves it.
type CycleCloseSnapshotV1 struct {
	ClosedAt int64 `json:"closed_at"`
	// EvidenceGeneration is the exact projection generation the facts were read
	// from, so a rebuild can say whether it is looking at the same evidence.
	EvidenceGeneration string `json:"evidence_generation"`

	TaskFacts []CycleTaskFactV1 `json:"task_facts,omitempty"`

	InitialScope   CycleScopeAggregateV1 `json:"initial_scope"`
	FinalScope     CycleScopeAggregateV1 `json:"final_scope"`
	CompletedScope CycleScopeAggregateV1 `json:"completed_scope"`

	Exclusions []CycleExclusionCountV1 `json:"exclusions,omitempty"`

	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	FactsDigest            string   `json:"facts_digest"`

	RolloverResult *CycleRolloverResultV1 `json:"rollover_result,omitempty"`
}

// CycleV1 is the typed payload of a kind-30910 cycle entity.
//
// CycleCoordinate is the stable identity fixed by the root revision. It is
// carried in the payload rather than derived from the outer event because a
// later revision may be signed by a different authorized key -- a new lead, or a
// delegated device -- and every task whose cycle_id names this cycle must keep
// naming the same cycle when that happens. The sequence number is deliberately
// not the identity: it is the human-facing ordinal, and an identity that could
// be renumbered would be no identity at all.
type CycleV1 struct {
	Schema          string              `json:"schema"`
	Repository      string              `json:"repository"`
	Team            string              `json:"team,omitempty"`
	ID              string              `json:"id"`
	CycleCoordinate string              `json:"cycle_coordinate"`
	Action          CycleRevisionAction `json:"action"`
	// Creator is the identity that opened the cycle. It is immutable and purely
	// informational: authority comes from a signed grant, never from a name in a
	// payload.
	Creator         string `json:"creator"`
	Policy          string `json:"policy"`
	PolicyEventID   string `json:"policy_event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`

	Sequence uint32 `json:"sequence"`
	// PredecessorCycle and PredecessorEventID pin the exact revision of the
	// cycle numbered one lower in this scope. They are the chain that makes
	// sequence allocation an event-expressible fact rather than an invisible
	// database counter.
	PredecessorCycle   string `json:"predecessor_cycle,omitempty"`
	PredecessorEventID string `json:"predecessor_event_id,omitempty"`

	Name        string `json:"name"`
	Description string `json:"description,omitempty"`

	// TimeZone is the IANA zone the local dates are read in. Dates rather than
	// instants are signed because a cycle boundary is a working day, not a
	// moment: a team that starts on Monday starts on its own Monday.
	TimeZone  string `json:"time_zone"`
	StartDate string `json:"start_date"`
	// EndDate is exclusive: a cycle ending 2026-09-14 contains no work dated
	// 2026-09-14, which is what makes back-to-back cycles adjacent instead of
	// overlapping by one day.
	EndDate      string `json:"end_date"`
	CooldownDays uint8  `json:"cooldown_days"`

	CapacityPoints    *int32 `json:"capacity_points,omitempty"`
	ScopeTargetTasks  *int32 `json:"scope_target_tasks,omitempty"`
	ScopeTargetPoints *int32 `json:"scope_target_points,omitempty"`

	RolloverPolicy CycleRolloverPolicy     `json:"rollover_policy"`
	AutoAssignment CycleAutoAssignmentRule `json:"auto_assignment"`

	RolloverIntent *CycleRolloverIntentV1 `json:"rollover_intent,omitempty"`
	CloseSnapshot  *CycleCloseSnapshotV1  `json:"close_snapshot,omitempty"`
}

// CycleMembershipField is the scalar task field a cycle membership is recorded
// in. It is the only place membership exists.
//
// It is a scalar and not an observed-remove set on purpose: a task is in at
// most one cycle, so two concurrent assignments are a genuine conflict to be
// resolved by the task's own last-writer rule rather than a union that would
// put one task in two cycles' velocity at once.
const CycleMembershipField = "cycle_id"

// CycleRolloverOptOutMetadataKey is the task metadata key a task sets to keep
// itself out of a rollover. It is task metadata rather than cycle state because
// the decision belongs to the task: a cycle's policy says whether opt-outs are
// honoured at all, and the task says whether it is exercising one.
const CycleRolloverOptOutMetadataKey = "manifest.cycle_rollover"

// CycleRolloverOptOutValue is the only value that opts a task out. A closed
// value keeps "excluded deliberately" distinguishable from "somebody wrote
// something in this key".
const CycleRolloverOptOutValue = "exclude"

// CycleRolloverGroupSource is the import-metadata source every task operation a
// rollover publishes carries, alongside the group's manifest digest as its
// batch. It is what lets a reader recognise one rollover's children as one
// transition rather than as unrelated moves that happened to be adjacent.
const CycleRolloverGroupSource = "cycle-rollover"

// MaxCycleRolloverGroupTasks bounds one rollover's task moves. It is well under
// the durable mutation group's own bound, so a rollover that fits this limit
// always fits the group that carries it.
const MaxCycleRolloverGroupTasks = 256

// Closed reports whether this revision terminates the cycle.
func (c CycleV1) Closed() bool { return c.CloseSnapshot != nil }

// ValidateCycleMembershipOperation enforces the single membership convention on
// a field/set or field/clear naming cycle_id.
//
// The operation's target and (on set) its JSON value must be the same stable
// cycle coordinate. They are read by different consumers -- a relay indexes the
// target, the materializer writes the value into TaskStateV3.CycleID -- so
// letting them disagree would make a task discoverable under one cycle while
// counting toward another. A clear names the cycle being left, which is what
// makes a departure discoverable by the cycle it departs from at all.
func ValidateCycleMembershipOperation(operation *Operation) error {
	if operation == nil || operation.Field != CycleMembershipField {
		return nil
	}
	if operation.Op != OpFieldSet && operation.Op != OpFieldClear {
		return fmt.Errorf("%s is changed only by field/set and field/clear", CycleMembershipField)
	}
	if len(operation.Targets) != 1 {
		return fmt.Errorf("%s requires exactly the cycle coordinate as its target", CycleMembershipField)
	}
	coordinate := operation.Targets[0]
	_, repository, _, _, err := ParseCycleCoordinate(coordinate)
	if err != nil {
		return fmt.Errorf("%s target: %w", CycleMembershipField, err)
	}
	if repository != operation.Repository {
		return fmt.Errorf("%s target must be a cycle in repository %s", CycleMembershipField, operation.Repository)
	}
	if operation.Op == OpFieldClear {
		if len(operation.Value) != 0 {
			return fmt.Errorf("%s field/clear forbids value; the target names the cycle being left", CycleMembershipField)
		}
		return nil
	}
	var value string
	if err := strictFormulaDecode(operation.Value, &value); err != nil {
		return fmt.Errorf("%s value must be the cycle coordinate string: %w", CycleMembershipField, err)
	}
	if value != coordinate {
		return fmt.Errorf("%s value must equal its target", CycleMembershipField)
	}
	return nil
}

// CycleRolloverManifestDigest is the stable identity of one rollover: the
// source cycle revision being closed, the successor identity, the policy, and
// the exact sorted set of tasks the preflight found eligible.
//
// It is computed from the decided plan rather than from a command ID so a retry
// of the same plan produces the same digest and a changed plan cannot reuse it.
func CycleRolloverManifestDigest(sourceCycle, sourceEventID, successorCycle string, policy CycleRolloverPolicy, taskIDs []string) string {
	sorted := append([]string(nil), taskIDs...)
	sort.Strings(sorted)
	parts := []string{
		"cycle-rollover.v1", sourceCycle, sourceEventID, successorCycle, string(policy),
	}
	parts = append(parts, sorted...)
	return FrontierDigest(parts)
}

// Scope returns the canonical entity scope of this cycle.
func (c CycleV1) Scope() (string, error) { return CycleScope(c.Repository, c.Team) }

// CycleScope returns the canonical entity scope for a repository/team pair.
//
// It mirrors the workflow-configuration rule exactly: a cycle planned by a team
// is scoped to that team, and a cycle in a repository that runs no teams is
// scoped to the repository. There is one scope per cycle, so no precedence rule
// is needed and no merge is possible. A task naming a team may only join that
// team's cycles; a teamless task may only join repository-scoped ones.
func CycleScope(repository, team string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("cycle repository: %w", err)
	}
	if strings.TrimSpace(team) == "" {
		return repository, nil
	}
	if team != strings.TrimSpace(team) {
		return "", fmt.Errorf("cycle team must not carry surrounding whitespace")
	}
	anchor, err := TeamAnchorRepository(team)
	if err != nil {
		return "", fmt.Errorf("cycle team: %w", err)
	}
	if anchor != repository {
		return "", fmt.Errorf("cycle team is not anchored in repository %s", repository)
	}
	return team, nil
}

// CycleScopeAnchor decomposes a cycle scope into the repository it is anchored
// in and the team it belongs to, if any.
func CycleScopeAnchor(scope string) (repository, team string, err error) {
	kind, err := coordinateKind(scope)
	if err != nil {
		return "", "", fmt.Errorf("cycle scope: %w", err)
	}
	switch kind {
	case KindRepositoryAnnouncement:
		return scope, "", nil
	case KindCollaborationEntity:
		anchor, anchorErr := TeamAnchorRepository(scope)
		if anchorErr != nil {
			return "", "", fmt.Errorf("cycle scope: %w", anchorErr)
		}
		return anchor, scope, nil
	default:
		return "", "", fmt.Errorf("cycle scope must be a repository or team coordinate")
	}
}

// CycleDValue builds cycle:<encoded-scope>:<cycle-id>.
func CycleDValue(scope, cycleID string) (string, error) {
	if _, _, err := CycleScopeAnchor(scope); err != nil {
		return "", err
	}
	if !cycleIdentifier(cycleID) {
		return "", fmt.Errorf("cycle id must be a canonical lowercase identifier no longer than %d bytes", MaxCycleIdentifierBytes)
	}
	return EntityDValue(EntityCycle, scope, cycleID)
}

// CycleCoordinate builds the addressable kind-30910 coordinate of one author's
// cycle. Callers never assemble one by hand so a scope's colons stay
// canonically encoded.
func CycleCoordinate(author, scope, cycleID string) (string, error) {
	if _, err := CycleDValue(scope, cycleID); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityCycle, author, scope, cycleID)
}

// ParseCycleCoordinate decomposes a cycle coordinate into its scope, anchor
// repository, governed team, and cycle id.
func ParseCycleCoordinate(coordinate string) (scope, repository, team, id string, err error) {
	_, scope, id, err = parseEntityCoordinate(coordinate, EntityCycle)
	if err != nil {
		return "", "", "", "", err
	}
	if !cycleIdentifier(id) {
		return "", "", "", "", fmt.Errorf("cycle coordinate id is not a canonical identifier")
	}
	repository, team, err = CycleScopeAnchor(scope)
	if err != nil {
		return "", "", "", "", err
	}
	return scope, repository, team, id, nil
}

// CycleCoordinateRepository returns the repository a cycle coordinate is
// anchored in, whether it is scoped to that repository or to one of its teams.
func CycleCoordinateRepository(coordinate string) (string, error) {
	_, repository, _, _, err := ParseCycleCoordinate(coordinate)
	return repository, err
}

// CanonicalCycleV1 validates a cycle payload and returns its canonical form:
// every collection sorted by its documented key, duplicate-free, and every
// empty collection normalized to absent.
func CanonicalCycleV1(input CycleV1) (CycleV1, error) {
	payload := input
	if payload.Schema != SchemaCycleV1 {
		return CycleV1{}, fmt.Errorf("cycle schema must be %s", SchemaCycleV1)
	}
	if !payload.Action.Valid() {
		return CycleV1{}, fmt.Errorf("action must be one of create, update, close, rollover-successor, or rollover-close")
	}
	scope, err := CycleScope(payload.Repository, payload.Team)
	if err != nil {
		return CycleV1{}, err
	}
	if !cycleIdentifier(payload.ID) {
		return CycleV1{}, fmt.Errorf("id must be a canonical lowercase identifier no longer than %d bytes", MaxCycleIdentifierBytes)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return CycleV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return CycleV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(payload.Creator) {
		return CycleV1{}, fmt.Errorf("creator must be a lowercase public key")
	}

	// The stable coordinate must agree with the identity it claims. Its author
	// is deliberately unconstrained here: it is the root author, which need not
	// be the signer of this revision.
	coordinateScope, _, _, coordinateID, err := ParseCycleCoordinate(payload.CycleCoordinate)
	if err != nil {
		return CycleV1{}, fmt.Errorf("cycle_coordinate: %w", err)
	}
	if coordinateScope != scope || coordinateID != payload.ID {
		return CycleV1{}, fmt.Errorf("cycle_coordinate does not match the cycle scope and id")
	}

	if err := canonicalCycleLineage(payload); err != nil {
		return CycleV1{}, err
	}
	if err := canonicalCycleSequence(payload, scope); err != nil {
		return CycleV1{}, err
	}
	if !cycleDisplayName(payload.Name) {
		return CycleV1{}, fmt.Errorf("name must be canonical non-empty UTF-8 no longer than %d bytes", MaxCycleNameBytes)
	}
	if payload.Description != "" && !cycleDescription(payload.Description) {
		return CycleV1{}, fmt.Errorf("description must be canonical UTF-8 no longer than %d bytes", MaxCycleDescriptionBytes)
	}
	if err := canonicalCycleSchedule(payload); err != nil {
		return CycleV1{}, err
	}
	for name, value := range map[string]*int32{
		"capacity_points": payload.CapacityPoints, "scope_target_points": payload.ScopeTargetPoints,
	} {
		if value != nil && (*value < 0 || *value > MaxCycleCapacityPoints) {
			return CycleV1{}, fmt.Errorf("%s must be between 0 and %d", name, MaxCycleCapacityPoints)
		}
	}
	if payload.ScopeTargetTasks != nil && (*payload.ScopeTargetTasks < 0 || *payload.ScopeTargetTasks > MaxCycleScopeTarget) {
		return CycleV1{}, fmt.Errorf("scope_target_tasks must be between 0 and %d", MaxCycleScopeTarget)
	}
	if !payload.RolloverPolicy.Valid() {
		return CycleV1{}, fmt.Errorf("rollover_policy must be none, unfinished, or unfinished-except-opt-out")
	}
	if !payload.AutoAssignment.Valid() {
		return CycleV1{}, fmt.Errorf("auto_assignment must be disabled or on-enter-started")
	}

	intent, err := canonicalCycleRolloverIntent(payload)
	if err != nil {
		return CycleV1{}, err
	}
	payload.RolloverIntent = intent

	snapshot, err := canonicalCycleCloseSnapshot(payload)
	if err != nil {
		return CycleV1{}, err
	}
	payload.CloseSnapshot = snapshot
	return payload, nil
}

// ValidateCycle reports whether a cycle is valid and already canonically
// ordered. The wire form is required to be canonical so one cycle has one
// encoding, and so a projection digest means the same thing to every reader.
func ValidateCycle(payload CycleV1) error {
	canonical, err := CanonicalCycleV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("cycle is not canonically ordered")
	}
	return nil
}

// ValidateCycleRevisionSuccession enforces the cross-revision invariants a new
// cycle revision must satisfy against the revision it replaces.
//
// The schedule is immutable because it is the definition of the timebox: tasks
// were planned into these dates, and a revision that moved them would silently
// restate what "in this cycle" meant for work already done. The sequence and
// predecessor pins are immutable for the same reason one place further out --
// the whole scope's chain is validated against them. What a successor may
// change is planning intent: name, description, targets, rollover policy, and
// the auto-assignment rule.
func ValidateCycleRevisionSuccession(previous, next CycleV1) error {
	if previous.CycleCoordinate != next.CycleCoordinate {
		return fmt.Errorf("cycle revision changes its stable coordinate")
	}
	if previous.ID != next.ID || previous.Repository != next.Repository || previous.Team != next.Team {
		return fmt.Errorf("cycle revision changes its identity")
	}
	if previous.Creator != next.Creator {
		return fmt.Errorf("cycle revision changes its creator")
	}
	if previous.Sequence != next.Sequence {
		return fmt.Errorf("cycle revision changes its sequence")
	}
	if previous.PredecessorCycle != next.PredecessorCycle || previous.PredecessorEventID != next.PredecessorEventID {
		return fmt.Errorf("cycle revision changes its predecessor pin")
	}
	if previous.TimeZone != next.TimeZone || previous.StartDate != next.StartDate ||
		previous.EndDate != next.EndDate || previous.CooldownDays != next.CooldownDays {
		return fmt.Errorf("cycle revision changes its schedule")
	}
	if next.Action.Root() {
		return fmt.Errorf("cycle revision %q opens a new lineage and cannot replace a revision", next.Action)
	}
	if next.PreviousEventID == "" {
		return fmt.Errorf("cycle revision must name the revision it replaces")
	}
	if previous.Closed() {
		// Closing is terminal. Admitting any successor would give a closed cycle
		// a live planning surface again and, worse, would let its signed
		// velocity facts be restated after the fact.
		return fmt.Errorf("cycle is closed and accepts no further revisions")
	}
	return nil
}

// ValidateCycleSequenceSuccessor enforces the per-scope chain rules between a
// cycle and the cycle whose sequence it claims to follow.
//
// The chain is what makes sequence allocation deterministic without a counter:
// a successor names its predecessor and pins the exact revision it read, so two
// clients that both believe they are creating cycle 7 produce two events whose
// conflict is visible to every reader instead of two rows a database silently
// numbered 7 and 8.
func ValidateCycleSequenceSuccessor(predecessor, successor CycleV1) error {
	predecessorScope, err := predecessor.Scope()
	if err != nil {
		return err
	}
	successorScope, err := successor.Scope()
	if err != nil {
		return err
	}
	if predecessorScope != successorScope {
		return fmt.Errorf("cycle predecessor belongs to another scope")
	}
	if successor.PredecessorCycle != predecessor.CycleCoordinate {
		return fmt.Errorf("cycle predecessor_cycle does not name this predecessor")
	}
	if successor.Sequence != predecessor.Sequence+1 {
		return fmt.Errorf("cycle sequence %d does not follow predecessor sequence %d", successor.Sequence, predecessor.Sequence)
	}
	if successor.TimeZone != predecessor.TimeZone {
		// Adjacency is computed in local dates, so two zones in one chain would
		// make "starts when the last one ended" mean two different instants.
		return fmt.Errorf("cycle chain changes its time zone")
	}
	end, err := parseCycleDate(predecessor.EndDate)
	if err != nil {
		return err
	}
	start, err := parseCycleDate(successor.StartDate)
	if err != nil {
		return err
	}
	expected := end.AddDate(0, 0, int(predecessor.CooldownDays))
	if !start.Equal(expected) {
		return fmt.Errorf("cycle must start on %s: its predecessor ends %s with a %d-day cooldown",
			expected.Format(cycleDateLayout), predecessor.EndDate, predecessor.CooldownDays)
	}
	return nil
}

// CyclePhaseAt reports where a cycle sits at an evaluation instant.
//
// A closed cycle is closed regardless of the clock: the signed close is a
// statement that the timebox is over, and a reader that called it "current"
// because today falls inside its dates would contradict the signature. An
// invalid payload has no phase, so the empty phase is returned rather than a
// guess.
func CyclePhaseAt(payload CycleV1, at time.Time) CyclePhase {
	if payload.Closed() {
		return CyclePhaseClosed
	}
	location, err := cycleLocation(payload.TimeZone)
	if err != nil {
		return CyclePhase("")
	}
	start, err := parseCycleDate(payload.StartDate)
	if err != nil {
		return CyclePhase("")
	}
	end, err := parseCycleDate(payload.EndDate)
	if err != nil {
		return CyclePhase("")
	}
	local := at.In(location)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	switch {
	case today.Before(start):
		return CyclePhaseUpcoming
	case today.Before(end):
		return CyclePhaseCurrent
	default:
		return CyclePhasePast
	}
}

// NextCycleSchedule returns the local dates a successor of this cycle must
// run to, so a caller producing one cannot accidentally produce a chain the
// sequence fold then refuses. It is the chain rule read forwards: the successor
// starts one cooldown after this cycle ends and runs for the same duration.
func NextCycleSchedule(payload CycleV1) (start, end string, err error) {
	previousEnd, err := parseCycleDate(payload.EndDate)
	if err != nil {
		return "", "", err
	}
	duration, err := CycleDurationDays(payload)
	if err != nil {
		return "", "", err
	}
	startDate := previousEnd.AddDate(0, 0, int(payload.CooldownDays))
	return startDate.Format(cycleDateLayout), startDate.AddDate(0, 0, duration).Format(cycleDateLayout), nil
}

// CycleDurationDays returns the timebox length in whole local days.
func CycleDurationDays(payload CycleV1) (int, error) {
	start, err := parseCycleDate(payload.StartDate)
	if err != nil {
		return 0, err
	}
	end, err := parseCycleDate(payload.EndDate)
	if err != nil {
		return 0, err
	}
	return int(end.Sub(start).Hours() / 24), nil
}

// BuildCycleEntity constructs the kind-30910 cycle entity. Its generic scope is
// the repository or team coordinate and its generic id is the cycle id, so d is
// cycle:<encoded-scope>:<id>.
func BuildCycleEntity(payload CycleV1) (CollaborationEntity, error) {
	canonical, err := CanonicalCycleV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	scope, err := canonical.Scope()
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityCycle, scope, canonical.ID, canonical)
}

// DecodeCycle strictly decodes a cycle entity and proves that its generic
// identity agrees with its typed payload.
func DecodeCycle(entity CollaborationEntity) (CycleV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return CycleV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityCycle {
		return CycleV1{}, fmt.Errorf("entity is not a cycle")
	}
	var payload CycleV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return CycleV1{}, fmt.Errorf("decode cycle: %w", err)
	}
	if err := ValidateCycle(payload); err != nil {
		return CycleV1{}, err
	}
	scope, err := payload.Scope()
	if err != nil {
		return CycleV1{}, err
	}
	if entity.Scope != scope || entity.ID != payload.ID {
		return CycleV1{}, fmt.Errorf("cycle entity identity does not match data")
	}
	return payload, nil
}

// canonicalCycleLineage enforces the action/predecessor agreement. A root
// revision has nothing to replace and a successor must say what it replaces;
// letting either lie would make the revision chain unverifiable.
func canonicalCycleLineage(payload CycleV1) error {
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return fmt.Errorf("previous_event_id must be a lowercase event ID")
	}
	if payload.Action.Root() && payload.PreviousEventID != "" {
		return fmt.Errorf("a %s revision opens a lineage and must not name a previous_event_id", payload.Action)
	}
	if !payload.Action.Root() && payload.PreviousEventID == "" {
		return fmt.Errorf("a %s revision must name the previous_event_id it replaces", payload.Action)
	}
	return nil
}

// canonicalCycleSequence enforces the per-scope chain shape decidable from one
// payload: the first cycle of a scope has no predecessor, and every later one
// pins exactly one.
func canonicalCycleSequence(payload CycleV1, scope string) error {
	if payload.Sequence < MinCycleSequence || payload.Sequence > MaxCycleSequence {
		return fmt.Errorf("sequence must be between %d and %d", MinCycleSequence, MaxCycleSequence)
	}
	if payload.Sequence == MinCycleSequence {
		if payload.PredecessorCycle != "" || payload.PredecessorEventID != "" {
			return fmt.Errorf("the first cycle of a scope has no predecessor")
		}
		return nil
	}
	if payload.PredecessorCycle == "" || payload.PredecessorEventID == "" {
		return fmt.Errorf("sequence %d requires predecessor_cycle and predecessor_event_id", payload.Sequence)
	}
	if !lowerHexID(payload.PredecessorEventID) {
		return fmt.Errorf("predecessor_event_id must be a lowercase event ID")
	}
	predecessorScope, _, _, _, err := ParseCycleCoordinate(payload.PredecessorCycle)
	if err != nil {
		return fmt.Errorf("predecessor_cycle: %w", err)
	}
	if predecessorScope != scope {
		return fmt.Errorf("predecessor_cycle must belong to the same scope")
	}
	if payload.PredecessorCycle == payload.CycleCoordinate {
		return fmt.Errorf("predecessor_cycle must not be the cycle itself")
	}
	return nil
}

// canonicalCycleSchedule enforces the timebox rules: a canonical zone, strict
// local dates, an exclusive end, and a whole number of weeks between one and
// eight.
func canonicalCycleSchedule(payload CycleV1) error {
	if _, err := cycleLocation(payload.TimeZone); err != nil {
		return err
	}
	start, err := parseCycleDate(payload.StartDate)
	if err != nil {
		return fmt.Errorf("start_date: %w", err)
	}
	end, err := parseCycleDate(payload.EndDate)
	if err != nil {
		return fmt.Errorf("end_date: %w", err)
	}
	days := int(end.Sub(start).Hours() / 24)
	if days < MinCycleDurationDays || days > MaxCycleDurationDays || days%CycleWeekDays != 0 {
		return fmt.Errorf("a cycle must run a whole number of weeks between %d and %d days, not %d",
			MinCycleDurationDays, MaxCycleDurationDays, days)
	}
	if payload.CooldownDays > MaxCycleCooldownDays {
		return fmt.Errorf("cooldown_days must be between 0 and %d", MaxCycleCooldownDays)
	}
	return nil
}

// canonicalCycleRolloverIntent enforces that an intent appears exactly where a
// rollover put it and agrees with the predecessor pin it was derived from.
func canonicalCycleRolloverIntent(payload CycleV1) (*CycleRolloverIntentV1, error) {
	if payload.Action != CycleActionRolloverSuccessor {
		if payload.RolloverIntent != nil {
			return nil, fmt.Errorf("rollover_intent belongs only to a rollover-successor revision")
		}
		return nil, nil
	}
	if payload.RolloverIntent == nil {
		return nil, fmt.Errorf("a rollover-successor revision requires a rollover_intent")
	}
	intent := *payload.RolloverIntent
	if !intent.Policy.Valid() {
		return nil, fmt.Errorf("rollover_intent.policy must be none, unfinished, or unfinished-except-opt-out")
	}
	if !cycleDigest(intent.ManifestDigest) {
		return nil, fmt.Errorf("rollover_intent.manifest_digest must be a lowercase SHA-256 digest")
	}
	if intent.PredecessorCycle != payload.PredecessorCycle || intent.PredecessorEventID != payload.PredecessorEventID {
		// The successor already pins its predecessor for the sequence chain. A
		// second, disagreeing pin inside the intent would let the chain and the
		// rollover describe two different transitions.
		return nil, fmt.Errorf("rollover_intent must pin the same predecessor revision as the sequence chain")
	}
	if intent.PredecessorCycle == "" {
		return nil, fmt.Errorf("a rollover-successor revision must follow a predecessor cycle")
	}
	return &intent, nil
}

// canonicalCycleCloseSnapshot enforces the close facts' shape, ordering, and
// internal agreement. Everything checkable without the projection is checked
// here, so a malformed velocity record can never be signed at all.
func canonicalCycleCloseSnapshot(payload CycleV1) (*CycleCloseSnapshotV1, error) {
	if !payload.Action.Terminal() {
		if payload.CloseSnapshot != nil {
			return nil, fmt.Errorf("close_snapshot belongs only to a close or rollover-close revision")
		}
		return nil, nil
	}
	if payload.CloseSnapshot == nil {
		return nil, fmt.Errorf("a %s revision requires a close_snapshot", payload.Action)
	}
	snapshot := *payload.CloseSnapshot
	if snapshot.ClosedAt <= 0 {
		return nil, fmt.Errorf("close_snapshot.closed_at must be a positive Unix timestamp")
	}
	if !validIdentifier(snapshot.EvidenceGeneration) {
		return nil, fmt.Errorf("close_snapshot.evidence_generation is required")
	}
	facts, err := canonicalCycleTaskFacts(snapshot.TaskFacts)
	if err != nil {
		return nil, err
	}
	snapshot.TaskFacts = facts
	for name, aggregate := range map[string]CycleScopeAggregateV1{
		"initial_scope": snapshot.InitialScope, "final_scope": snapshot.FinalScope,
		"completed_scope": snapshot.CompletedScope,
	} {
		if err := validateCycleAggregate(name, aggregate); err != nil {
			return nil, err
		}
	}
	exclusions, err := canonicalCycleExclusions(snapshot.Exclusions)
	if err != nil {
		return nil, err
	}
	snapshot.Exclusions = exclusions
	if len(snapshot.EvidenceFrontier) > MaxCycleEvidenceFrontier || !sortedUniqueHexIDs(snapshot.EvidenceFrontier) {
		return nil, fmt.Errorf("close_snapshot.evidence_frontier must be at most %d sorted unique event IDs", MaxCycleEvidenceFrontier)
	}
	if len(snapshot.EvidenceFrontier) == 0 {
		snapshot.EvidenceFrontier = nil
	}
	if snapshot.EvidenceFrontierDigest != FrontierDigest(snapshot.EvidenceFrontier) {
		return nil, fmt.Errorf("close_snapshot.evidence_frontier_digest does not match evidence_frontier")
	}
	if !cycleDigest(snapshot.FactsDigest) {
		return nil, fmt.Errorf("close_snapshot.facts_digest must be a lowercase SHA-256 digest")
	}
	result, err := canonicalCycleRolloverResult(payload.Action, snapshot.RolloverResult)
	if err != nil {
		return nil, err
	}
	snapshot.RolloverResult = result
	return &snapshot, nil
}

func canonicalCycleTaskFacts(input []CycleTaskFactV1) ([]CycleTaskFactV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxCycleTaskFacts {
		return nil, fmt.Errorf("close_snapshot.task_facts must contain at most %d entries", MaxCycleTaskFacts)
	}
	facts := append([]CycleTaskFactV1(nil), input...)
	sort.SliceStable(facts, func(i, j int) bool { return facts[i].TaskID < facts[j].TaskID })
	for index, fact := range facts {
		if !validIdentifier(fact.TaskID) {
			return nil, fmt.Errorf("close_snapshot.task_facts contains an invalid task_id")
		}
		if index > 0 && facts[index-1].TaskID == fact.TaskID {
			return nil, fmt.Errorf("close_snapshot.task_facts repeats task %q", fact.TaskID)
		}
		for name, value := range map[string]string{
			"initial_event_id": fact.InitialEventID, "final_event_id": fact.FinalEventID,
			"initial_frontier_digest": fact.InitialFrontierDigest, "final_frontier_digest": fact.FinalFrontierDigest,
			"rollover_event_id": fact.RolloverEventID,
		} {
			if value != "" && !lowerHexID(value) {
				return nil, fmt.Errorf("close_snapshot.task_facts %q %s must be a lowercase digest or event ID", fact.TaskID, name)
			}
		}
		for name, category := range map[string]StatusCategory{
			"initial_category": fact.InitialCategory, "final_category": fact.FinalCategory,
		} {
			if category != "" && !category.Valid() {
				return nil, fmt.Errorf("close_snapshot.task_facts %q %s is not a fixed status category", fact.TaskID, name)
			}
		}
		for name, estimate := range map[string]*int32{
			"initial_estimate": fact.InitialEstimate, "final_estimate": fact.FinalEstimate,
		} {
			if estimate != nil && (*estimate < 0 || *estimate > MaxCycleCapacityPoints) {
				return nil, fmt.Errorf("close_snapshot.task_facts %q %s must be between 0 and %d", fact.TaskID, name, MaxCycleCapacityPoints)
			}
		}
		if fact.Excluded != "" && !fact.Excluded.Valid() {
			return nil, fmt.Errorf("close_snapshot.task_facts %q excluded reason %q is unknown", fact.TaskID, fact.Excluded)
		}
		if fact.Eligible && fact.Excluded != "" {
			// An eligible task is one the cycle still owned; an excluded task is
			// one it did not. Recording both would leave every reader to guess
			// which of the two counters this task belongs in.
			return nil, fmt.Errorf("close_snapshot.task_facts %q is both eligible and excluded", fact.TaskID)
		}
	}
	return facts, nil
}

func canonicalCycleExclusions(input []CycleExclusionCountV1) ([]CycleExclusionCountV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > len(cycleTaskExclusionReasons) {
		return nil, fmt.Errorf("close_snapshot.exclusions must contain at most %d entries", len(cycleTaskExclusionReasons))
	}
	exclusions := append([]CycleExclusionCountV1(nil), input...)
	sort.SliceStable(exclusions, func(i, j int) bool { return exclusions[i].Reason < exclusions[j].Reason })
	for index, exclusion := range exclusions {
		if !exclusion.Reason.Valid() {
			return nil, fmt.Errorf("close_snapshot.exclusions names unknown reason %q", exclusion.Reason)
		}
		if index > 0 && exclusions[index-1].Reason == exclusion.Reason {
			return nil, fmt.Errorf("close_snapshot.exclusions repeats reason %q", exclusion.Reason)
		}
		if exclusion.Tasks < 0 || exclusion.Tasks > MaxCycleTaskFacts {
			return nil, fmt.Errorf("close_snapshot.exclusions %q count must be between 0 and %d", exclusion.Reason, MaxCycleTaskFacts)
		}
	}
	return exclusions, nil
}

func canonicalCycleRolloverResult(action CycleRevisionAction, input *CycleRolloverResultV1) (*CycleRolloverResultV1, error) {
	if action != CycleActionRolloverClose {
		if input != nil {
			return nil, fmt.Errorf("close_snapshot.rollover_result belongs only to a rollover-close revision")
		}
		return nil, nil
	}
	if input == nil {
		return nil, fmt.Errorf("a rollover-close revision requires close_snapshot.rollover_result")
	}
	result := *input
	if _, _, _, _, err := ParseCycleCoordinate(result.SuccessorCycle); err != nil {
		return nil, fmt.Errorf("close_snapshot.rollover_result.successor_cycle: %w", err)
	}
	if !lowerHexID(result.SuccessorEventID) {
		return nil, fmt.Errorf("close_snapshot.rollover_result.successor_event_id must be a lowercase event ID")
	}
	if !result.Policy.Valid() {
		return nil, fmt.Errorf("close_snapshot.rollover_result.policy is unknown")
	}
	if !cycleDigest(result.ManifestDigest) {
		return nil, fmt.Errorf("close_snapshot.rollover_result.manifest_digest must be a lowercase SHA-256 digest")
	}
	if len(result.MovedTaskIDs) > MaxCycleRolloverTasks {
		return nil, fmt.Errorf("close_snapshot.rollover_result.moved_task_ids must contain at most %d entries", MaxCycleRolloverTasks)
	}
	if len(result.MovedTaskIDs) == 0 {
		result.MovedTaskIDs = nil
	} else {
		moved := append([]string(nil), result.MovedTaskIDs...)
		sort.Strings(moved)
		for index, id := range moved {
			if !validIdentifier(id) {
				return nil, fmt.Errorf("close_snapshot.rollover_result.moved_task_ids contains an invalid task id")
			}
			if index > 0 && moved[index-1] == id {
				return nil, fmt.Errorf("close_snapshot.rollover_result.moved_task_ids repeats task %q", id)
			}
		}
		result.MovedTaskIDs = moved
	}
	if result.Policy == CycleRolloverNone && len(result.MovedTaskIDs) > 0 {
		return nil, fmt.Errorf("a rollover under policy none must move no tasks")
	}
	return &result, nil
}

// validateCycleAggregate proves an aggregate is complete, canonically ordered,
// and internally consistent. The totals must equal the sum of the buckets: two
// numbers that could disagree would let a signed velocity fact be true and
// false at once.
func validateCycleAggregate(name string, aggregate CycleScopeAggregateV1) error {
	categories := CycleStatusCategories()
	if len(aggregate.Categories) != len(categories) {
		return fmt.Errorf("%s.categories must carry all %d fixed status categories", name, len(categories))
	}
	var tasks, estimated int64
	var points int64
	for index, bucket := range aggregate.Categories {
		if bucket.Category != categories[index] {
			return fmt.Errorf("%s.categories must be in canonical order; %q is out of place", name, bucket.Category)
		}
		if bucket.Tasks < 0 || bucket.EstimatedTasks < 0 {
			return fmt.Errorf("%s.categories %q counts must not be negative", name, bucket.Category)
		}
		if bucket.EstimatedTasks > bucket.Tasks {
			return fmt.Errorf("%s.categories %q counts more estimated tasks than tasks", name, bucket.Category)
		}
		if bucket.Points < 0 || bucket.Points > MaxCyclePointTotal {
			return fmt.Errorf("%s.categories %q points must be between 0 and %d", name, bucket.Category, MaxCyclePointTotal)
		}
		tasks += int64(bucket.Tasks)
		estimated += int64(bucket.EstimatedTasks)
		points += bucket.Points
	}
	if int64(aggregate.Tasks) != tasks || int64(aggregate.EstimatedTasks) != estimated || aggregate.Points != points {
		return fmt.Errorf("%s totals do not equal the sum of its categories", name)
	}
	if aggregate.Points > MaxCyclePointTotal {
		return fmt.Errorf("%s.points must not exceed %d", name, MaxCyclePointTotal)
	}
	return nil
}

const cycleDateLayout = "2006-01-02"

// parseCycleDate reads a strict local calendar date. The round trip is what
// makes it strict: Go accepts one-digit months for a two-digit layout, and
// "2026-9-1" and "2026-09-01" would otherwise be two encodings of one day.
func parseCycleDate(value string) (time.Time, error) {
	parsed, err := time.ParseInLocation(cycleDateLayout, value, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("date must be a strict YYYY-MM-DD calendar date")
	}
	if parsed.Format(cycleDateLayout) != value {
		return time.Time{}, fmt.Errorf("date %q is not canonically formatted", value)
	}
	return parsed, nil
}

// cycleLocation resolves a canonical IANA zone name. "Local" is refused because
// it names the reader's machine rather than a place, so the same signed cycle
// would start at a different instant for every reader.
func cycleLocation(name string) (*time.Location, error) {
	if name == "" {
		return nil, fmt.Errorf("time_zone is required")
	}
	if name != strings.TrimSpace(name) {
		return nil, fmt.Errorf("time_zone must not carry surrounding whitespace")
	}
	if name == "Local" {
		return nil, fmt.Errorf("time_zone must name an IANA zone, not the reader's local zone")
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("time_zone %q is not a known IANA zone", name)
	}
	if location.String() != name {
		return nil, fmt.Errorf("time_zone %q is not canonically named", name)
	}
	return location, nil
}

// cycleIdentifier and cycleDisplayName reuse the team-policy rules; see
// MaxCycleIdentifierBytes for why.
func cycleIdentifier(value string) bool { return teamPolicyIdentifier(value) }

func cycleDisplayName(value string) bool {
	return len(value) <= MaxCycleNameBytes && teamPolicyDisplayName(value)
}

func cycleDescription(value string) bool {
	if len(value) > MaxCycleDescriptionBytes {
		return false
	}
	return value == strings.TrimSpace(value) && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "\x00\r")
}

func cycleDigest(value string) bool { return lowerHexID(value) }
