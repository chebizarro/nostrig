package graphql

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/history"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Long is the 64-bit integer scalar. GraphQL's Int is 32-bit and cannot hold a
// Nostr timestamp.
type Long int64

func (Long) ImplementsGraphQLType(name string) bool { return name == "Long" }

func (l *Long) UnmarshalGraphQL(input interface{}) error {
	switch typed := input.(type) {
	case int32:
		*l = Long(typed)
	case int64:
		*l = Long(typed)
	case float64:
		if typed != float64(int64(typed)) {
			return fmt.Errorf("Long must be an integer")
		}
		*l = Long(int64(typed))
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return fmt.Errorf("Long must be an integer")
		}
		*l = Long(parsed)
	case string:
		var parsed int64
		if _, err := fmt.Sscan(strings.TrimSpace(typed), &parsed); err != nil {
			return fmt.Errorf("Long must be an integer")
		}
		*l = Long(parsed)
	default:
		return fmt.Errorf("Long must be an integer")
	}
	return nil
}

func (l Long) MarshalJSON() ([]byte, error) { return json.Marshal(int64(l)) }

// JSON is a landed read service's own validated result value.
//
// It is never raw storage bytes. Everything placed in a JSON field has already
// been decoded and checked by the service that owns it -- a task checkpoint
// through the indexer's decoder, a saved view through its canonical validator --
// so an integration reading one of these is reading the same value a
// relay-direct client would rebuild, not this index's private representation.
type JSON struct {
	Raw json.RawMessage
}

func (JSON) ImplementsGraphQLType(name string) bool { return name == "JSON" }

func (j *JSON) UnmarshalGraphQL(input interface{}) error {
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("JSON value is not encodable")
	}
	j.Raw = body
	return nil
}

func (j JSON) MarshalJSON() ([]byte, error) {
	if len(j.Raw) == 0 {
		return []byte("null"), nil
	}
	return j.Raw, nil
}

func newJSON(value any) (JSON, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return JSON{}, classify(err)
	}
	return JSON{Raw: body}, nil
}

// TaskV1 is one projected task as the API renders it.
type TaskV1 struct {
	ID                       string
	Repository               string
	Title                    string
	Status                   string
	StatusCategory           string
	Assignee                 string
	IssueType                string
	ParentID                 string
	DisplayAlias             string
	Priority                 *int32
	Labels                   []string
	ProjectionRevision       string
	CompatibilityRevision    string
	MaterializerCompleteness string
	State                    JSON
}

// taskFromRecord renders one projection row.
//
// Both the flattened predicates and the task state come from the store's own
// canonical derivations. Nothing here unmarshals a projection row directly: a
// second decoder would be a second opinion about what a checkpoint says.
func taskFromRecord(record indexstore.TaskRecord) (TaskV1, error) {
	document, err := indexstore.BuildTaskQueryDocument(record)
	if err != nil {
		return TaskV1{}, classify(err)
	}
	state, err := indexer.DecodeTaskState(record)
	if err != nil {
		return TaskV1{}, classify(err)
	}
	encoded, err := newJSON(state)
	if err != nil {
		return TaskV1{}, err
	}
	return TaskV1{
		ID: record.Key.TaskID, Repository: record.Key.Repository,
		Title: document.Title, Status: document.Status, StatusCategory: string(document.StatusCategory),
		Assignee: document.Assignee, IssueType: document.IssueType, ParentID: document.ParentID,
		DisplayAlias: document.DisplayAlias, Priority: document.Priority,
		Labels: nonNilStrings(document.Labels), ProjectionRevision: record.ProjectionRevision,
		CompatibilityRevision:    compatibilityRevisionOf(record),
		MaterializerCompleteness: string(record.MaterializerCompleteness),
		State:                    encoded,
	}, nil
}

// taskFromState renders a task the traversal already decoded and validated.
func taskFromState(key indexstore.TaskKey, state protocol.TaskStateV3, projectionRevision, compatibilityRevision string) (TaskV1, error) {
	encoded, err := newJSON(state)
	if err != nil {
		return TaskV1{}, err
	}
	displayAlias := ""
	if state.Metadata != nil {
		displayAlias = strings.TrimSpace(state.Metadata[protocol.DisplayAliasMetadataKey])
	}
	parent := strings.TrimSpace(state.ParentID)
	if parent == "" {
		parent = strings.TrimSpace(state.Epic)
	}
	return TaskV1{
		ID: key.TaskID, Repository: key.Repository, Title: state.Title,
		Status: strings.ToLower(strings.TrimSpace(state.Status)), StatusCategory: string(state.StatusCategory),
		Assignee: state.Assignee, IssueType: state.IssueType, ParentID: parent,
		DisplayAlias: displayAlias, Priority: state.Priority,
		Labels:             nonNilStrings(indexstore.SortedUniqueStrings(state.Labels)),
		ProjectionRevision: projectionRevision, CompatibilityRevision: compatibilityRevision,
		State: encoded,
	}, nil
}

func compatibilityRevisionOf(record indexstore.TaskRecord) string {
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
		return ""
	}
	return strings.TrimSpace(checkpoint.CompatibilityRevision)
}

// CommentV1 is one projected comment.
type CommentV1 struct {
	ID        string
	Mode      string
	ParentID  string
	Author    string
	CreatedAt Long
	Body      string
	Deleted   bool
	Revisions int32
}

func commentsFrom(projections []indexstore.CommentProjection, limit int) []CommentV1 {
	comments := make([]CommentV1, 0, len(projections))
	for _, projection := range projections {
		if limit > 0 && len(comments) >= limit {
			break
		}
		current := projection.Current
		comments = append(comments, CommentV1{
			ID: current.ID, Mode: string(current.Mode), ParentID: current.ParentID,
			Author: current.Creator, CreatedAt: Long(current.CreatedAt), Body: current.Body,
			Deleted: current.Deleted, Revisions: int32(len(projection.Revisions)),
		})
	}
	return comments
}

// ConflictV1 is one recorded materializer conflict.
type ConflictV1 struct {
	Kind          string
	Field         string
	ElementID     string
	WinnerEventID string
	LoserEventID  string
}

func conflictsFrom(records []indexstore.ConflictRecord) []ConflictV1 {
	conflicts := make([]ConflictV1, 0, len(records))
	for _, record := range records {
		conflicts = append(conflicts, ConflictV1{
			Kind: string(record.Kind), Field: record.Field, ElementID: record.ElementID,
			WinnerEventID: record.WinnerEventID, LoserEventID: record.LoserEventID,
		})
	}
	return conflicts
}

// DependencyEdgeV1 is one dependency edge.
type DependencyEdgeV1 struct {
	EdgeID        string
	SourceTaskID  string
	TargetTaskID  string
	Type          string
	Direction     string
	Depth         int32
	TargetPresent bool
}

func projectedDependencies(records []indexstore.DependencyRecord) []DependencyEdgeV1 {
	edges := make([]DependencyEdgeV1, 0, len(records))
	for _, record := range records {
		edges = append(edges, DependencyEdgeV1{
			EdgeID: record.EdgeID, SourceTaskID: record.Source.TaskID,
			TargetTaskID: strings.TrimSpace(record.TargetTaskID), Type: record.Type,
			Direction: string(indexer.DependencyOutbound), Depth: 1, TargetPresent: true,
		})
	}
	return edges
}

func traversedDependencies(records []indexer.DependencyEdge) []DependencyEdgeV1 {
	edges := make([]DependencyEdgeV1, 0, len(records))
	for _, record := range records {
		edges = append(edges, DependencyEdgeV1{
			EdgeID: record.EdgeID, SourceTaskID: record.SourceTaskID, TargetTaskID: record.TargetTaskID,
			Type: record.Type, Direction: string(record.Direction), Depth: int32(record.Depth),
			TargetPresent: record.TargetPresent,
		})
	}
	return edges
}

// TaskAuditSummaryV1 is the compact audit-corpus summary a task read carries.
type TaskAuditSummaryV1 struct {
	Total             int32
	Allowed           int32
	Denied            int32
	Unresolved        int32
	Applied           int32
	Pending           int32
	Rejected          int32
	LatestEventID     string
	LatestOccurredAt  Long
	LatestDisposition string
}

func auditSummaryFrom(summary indexer.TaskHistorySummary) TaskAuditSummaryV1 {
	return TaskAuditSummaryV1{
		Total: int32(summary.Total), Allowed: int32(summary.Allowed), Denied: int32(summary.Denied),
		Unresolved: int32(summary.Unresolved), Applied: int32(summary.Applied),
		Pending: int32(summary.Pending), Rejected: int32(summary.Rejected),
		LatestEventID: summary.LatestEventID, LatestOccurredAt: Long(summary.LatestOccurredAt),
		LatestDisposition: string(summary.LatestDisposition),
	}
}

// TaskDetailV1 is one task with the child rows the same snapshot proved.
type TaskDetailV1 struct {
	Task         TaskV1
	Frontier     []string
	Dependencies []DependencyEdgeV1
	Conflicts    []ConflictV1
	Comments     []CommentV1
	Audit        TaskAuditSummaryV1
}

// TaskResultV1 is the answer to one task read.
type TaskResultV1 struct {
	Evidence IndexEvidenceV1
	Found    bool
	Task     *TaskDetailV1
}

// TaskPageV1 is one cursor-paged task listing.
type TaskPageV1 struct {
	Evidence   IndexEvidenceV1
	Tasks      []TaskV1
	NextCursor string
}

// CommentPageV1 is one bounded comment listing.
type CommentPageV1 struct {
	Evidence IndexEvidenceV1
	Comments []CommentV1
}

// SearchHitV1 is one lexical search hit.
type SearchHitV1 struct {
	Task          TaskV1
	Score         Long
	MatchedFields []string
	Snippet       string
}

// SearchPageV1 is one cursor-paged lexical search.
type SearchPageV1 struct {
	Evidence   IndexEvidenceV1
	Terms      []string
	Hits       []SearchHitV1
	NextCursor string
}

// RevisionEvidenceV1 is the history service's own revision qualification.
type RevisionEvidenceV1 struct {
	GenerationID       string
	ProjectionRevision string
	EventID            string
	Frontier           []string
	FrontierDigest     string
	StateDigest        string
	Completeness       string
	ProvenanceBoundary string
	Exact              bool
}

func revisionEvidenceFrom(evidence history.RevisionEvidence) RevisionEvidenceV1 {
	return RevisionEvidenceV1{
		GenerationID: evidence.GenerationID, ProjectionRevision: evidence.ProjectionRevision,
		EventID: evidence.EventID, Frontier: nonNilStrings(evidence.Frontier),
		FrontierDigest: evidence.FrontierDigest, StateDigest: evidence.StateDigest,
		Completeness: string(evidence.Completeness), ProvenanceBoundary: evidence.ProvenanceBoundary,
		Exact: evidence.Exact,
	}
}

// HistoryEntryV1 is one audit timeline entry.
type HistoryEntryV1 struct {
	EventID       string
	Actor         string
	OccurredAt    Long
	Domain        string
	Operation     string
	Authorization string
	Disposition   string
	Reason        string
	Effect        string
	Frontier      []string
	StateDigest   string
	Record        JSON
}

// TaskHistoryPageV1 is one cursor-paged timeline.
type TaskHistoryPageV1 struct {
	Evidence         IndexEvidenceV1
	RevisionEvidence RevisionEvidenceV1
	Entries          []HistoryEntryV1
	NextCursor       string
}

// TaskConflictPageV1 is one task's recorded conflicts.
type TaskConflictPageV1 struct {
	Evidence  IndexEvidenceV1
	Conflicts []ConflictV1
}

// TaskGraphNodeV1 is one reached task in a dependency traversal.
type TaskGraphNodeV1 struct {
	Depth int32
	Task  TaskV1
}

// TaskGraphProofV1 binds the whole traversed scope, not one page.
type TaskGraphProofV1 struct {
	Repository       string
	GenerationID     string
	RootTaskID       string
	Direction        string
	MaxDepth         int32
	ScannedTasks     int32
	ScanTruncated    bool
	NodeCount        int32
	EdgeCount        int32
	DeepestReached   int32
	DepthLimited     bool
	MissingTargetIDs []string
	CyclicTaskIDs    []string
	Completeness     string
	QueryDigest      string
	GraphDigest      string
}

func graphProofFrom(proof indexer.DependencyGraphProof) TaskGraphProofV1 {
	return TaskGraphProofV1{
		Repository: proof.Repository, GenerationID: proof.GenerationID, RootTaskID: proof.RootTaskID,
		Direction: string(proof.Direction), MaxDepth: int32(proof.MaxDepth),
		ScannedTasks: int32(proof.ScannedTasks), ScanTruncated: proof.ScanTruncated,
		NodeCount: int32(proof.NodeCount), EdgeCount: int32(proof.EdgeCount),
		DeepestReached: int32(proof.DeepestReached), DepthLimited: proof.DepthLimited,
		MissingTargetIDs: nonNilStrings(proof.MissingTargetIDs), CyclicTaskIDs: nonNilStrings(proof.CyclicTaskIDs),
		Completeness: string(proof.Completeness), QueryDigest: proof.QueryDigest, GraphDigest: proof.GraphDigest,
	}
}

// TaskGraphPageV1 is one page of a bounded dependency traversal.
type TaskGraphPageV1 struct {
	Evidence   IndexEvidenceV1
	Root       TaskV1
	Nodes      []TaskGraphNodeV1
	Edges      []DependencyEdgeV1
	Proof      TaskGraphProofV1
	NextCursor string
}

// ProjectV1 is one projected project, initiative, or milestone.
type ProjectV1 struct {
	Coordinate   string
	ID           string
	Variant      string
	Repository   string
	Team         string
	EventID      string
	Author       string
	CreatedAt    Long
	Name         string
	Owner        string
	Lead         string
	Status       string
	Health       string
	Priority     int32
	Parent       string
	Archived     bool
	Completeness string
	Reason       string
	Record       JSON
}

func projectFrom(view taskfabric.ProjectView) (ProjectV1, error) {
	record, err := newJSON(view)
	if err != nil {
		return ProjectV1{}, err
	}
	return ProjectV1{
		Coordinate: view.Coordinate, ID: view.ID, Variant: string(view.Variant),
		Repository: view.Repository, Team: view.Team, EventID: view.EventID,
		Author: view.Author, CreatedAt: Long(view.CreatedAt), Name: view.Name,
		Owner: view.Owner, Lead: view.Lead, Status: string(view.Status), Health: string(view.Health),
		Priority: view.Priority, Parent: view.Parent, Archived: view.Archived,
		Completeness: string(view.Completeness), Reason: string(view.Reason), Record: record,
	}, nil
}

// ProjectResultV1 is one project read.
type ProjectResultV1 struct {
	Evidence IndexEvidenceV1
	Found    bool
	Project  *ProjectV1
}

// ProjectPageV1 is one bounded project listing.
type ProjectPageV1 struct {
	Evidence IndexEvidenceV1
	Projects []ProjectV1
}

// CycleV1 is one projected cycle.
type CycleV1 struct {
	Coordinate   string
	ID           string
	Repository   string
	Team         string
	Scope        string
	EventID      string
	Author       string
	CreatedAt    Long
	Name         string
	Sequence     int32
	TimeZone     string
	StartDate    string
	EndDate      string
	DurationDays int32
	Phase        string
	Closed       bool
	Completeness string
	Reason       string
	ChainReason  string
	Record       JSON
}

func cycleFrom(view taskfabric.CycleView) (CycleV1, error) {
	record, err := newJSON(view)
	if err != nil {
		return CycleV1{}, err
	}
	return CycleV1{
		Coordinate: view.Coordinate, ID: view.ID, Repository: view.Repository, Team: view.Team,
		Scope: view.Scope, EventID: view.EventID, Author: view.Author, CreatedAt: Long(view.CreatedAt),
		Name: view.Name, Sequence: int32(view.Sequence), TimeZone: view.TimeZone,
		StartDate: view.StartDate, EndDate: view.EndDate, DurationDays: int32(view.DurationDays),
		Phase: string(view.Phase), Closed: view.Closed, Completeness: string(view.Completeness),
		Reason: string(view.Reason), ChainReason: string(view.ChainReason), Record: record,
	}, nil
}

// CycleResultV1 is one cycle read.
type CycleResultV1 struct {
	Evidence    IndexEvidenceV1
	Found       bool
	EvaluatedAt Long
	Cycle       *CycleV1
}

// CyclePageV1 is one bounded cycle listing.
type CyclePageV1 struct {
	Evidence    IndexEvidenceV1
	EvaluatedAt Long
	Cycles      []CycleV1
}

// SavedViewV1 is one projected saved view.
type SavedViewV1 struct {
	Coordinate   string
	ID           string
	Repository   string
	Scope        string
	Team         string
	Visibility   string
	Owner        string
	Name         string
	Description  string
	TimeZone     string
	Action       string
	Deleted      bool
	EventID      string
	Author       string
	CreatedAt    Long
	Completeness string
	Reason       string
	Record       JSON
}

func savedViewFrom(view taskfabric.SavedViewView) (SavedViewV1, error) {
	record, err := newJSON(view)
	if err != nil {
		return SavedViewV1{}, err
	}
	return SavedViewV1{
		Coordinate: view.Coordinate, ID: view.ID, Repository: view.Repository,
		Scope: string(view.Scope), Team: view.Team, Visibility: string(view.Visibility),
		Owner: view.Owner, Name: view.Name, Description: view.Description, TimeZone: view.TimeZone,
		Action: string(view.Action), Deleted: view.Deleted, EventID: view.EventID,
		Author: view.Author, CreatedAt: Long(view.CreatedAt),
		Completeness: string(view.Completeness), Reason: string(view.Reason), Record: record,
	}, nil
}

// ViewResultV1 is one saved-view read.
type ViewResultV1 struct {
	Evidence IndexEvidenceV1
	Found    bool
	View     *SavedViewV1
}

// ViewPageV1 is one bounded saved-view listing.
type ViewPageV1 struct {
	Evidence IndexEvidenceV1
	Views    []SavedViewV1
}

// ViewRunMatchV1 is one task a saved-view run matched.
type ViewRunMatchV1 struct {
	TaskID        string
	Score         Long
	MatchedFields []string
	Snippet       string
	GroupKeys     []string
}

// ViewRunV1 is one saved-view evaluation with the digests that make two runs
// comparable across processes and implementations.
type ViewRunV1 struct {
	Evidence          IndexEvidenceV1
	Coordinate        string
	ViewEventID       string
	Generation        string
	EvaluatedAt       Long
	TimeZone          string
	Path              string
	Capability        string
	Complete          bool
	IncompleteReasons []string
	TaskCount         int32
	CandidateCount    int32
	MatchCount        int32
	UnknownCount      int32
	Truncated         bool
	Matches           []ViewRunMatchV1
	ViewDigest        string
	InputDigest       string
	ResultDigest      string
	Record            JSON
}

func viewRunFrom(result taskfabric.SavedViewRunResult, evidence IndexEvidenceV1) (ViewRunV1, error) {
	record, err := newJSON(result)
	if err != nil {
		return ViewRunV1{}, err
	}
	run := ViewRunV1{
		Evidence: evidence, Coordinate: result.Coordinate, ViewEventID: result.ViewEventID,
		Generation: result.Generation, EvaluatedAt: Long(result.EvaluatedAt), TimeZone: result.TimeZone,
		Path: string(result.Path), Capability: result.Capability, Complete: result.Complete,
		IncompleteReasons: nonNilStrings(result.IncompleteReasons),
		TaskCount:         int32(result.TaskCount), CandidateCount: int32(result.CandidateCount),
		MatchCount: int32(result.MatchCount), UnknownCount: int32(result.UnknownCount),
		Truncated: result.Truncated, Matches: make([]ViewRunMatchV1, 0, len(result.Matches)),
		ViewDigest: result.ViewDigest, InputDigest: result.InputDigest, ResultDigest: result.ResultDigest,
		Record: record,
	}
	for _, match := range result.Matches {
		run.Matches = append(run.Matches, ViewRunMatchV1{
			TaskID: match.TaskID, Score: Long(match.Score),
			MatchedFields: nonNilStrings(match.MatchedFields), Snippet: match.Snippet,
			GroupKeys: nonNilStrings(match.GroupKeys),
		})
	}
	return run, nil
}

// IntakeV1 is one projected intake request and its triage state.
type IntakeV1 struct {
	Coordinate             string
	Repository             string
	Submitter              string
	IntakeID               string
	HasRequest             bool
	CurrentEventID         string
	SubmittedAt            Long
	Title                  string
	Source                 string
	State                  string
	Disposition            string
	LinkedTask             string
	ObservedFrontierDigest string
	Completeness           string
	Reason                 string
	Record                 JSON
}

func intakeFrom(view taskfabric.IntakeView) (IntakeV1, error) {
	record, err := newJSON(view)
	if err != nil {
		return IntakeV1{}, err
	}
	return IntakeV1{
		Coordinate: view.Coordinate, Repository: view.Repository, Submitter: view.Submitter,
		IntakeID: view.IntakeID, HasRequest: view.HasRequest, CurrentEventID: view.CurrentEventID,
		SubmittedAt: Long(view.SubmittedAt), Title: view.Title, Source: view.Source,
		State: view.State, Disposition: view.Disposition, LinkedTask: view.LinkedTask,
		ObservedFrontierDigest: view.ObservedFrontierDigest,
		Completeness:           string(view.Completeness), Reason: string(view.Reason), Record: record,
	}, nil
}

// IntakeResultV1 is one intake read.
type IntakeResultV1 struct {
	Evidence  IndexEvidenceV1
	Authority string
	Found     bool
	Intake    *IntakeV1
}

// IntakePageV1 is one bounded intake listing.
type IntakePageV1 struct {
	Evidence  IndexEvidenceV1
	Authority string
	Intakes   []IntakeV1
}

// ------------------------------------------------------- notification reads
//
// The notification:read profile's two methods are one principal's OWN state.
// Every type below therefore names the owner it answered for: an inbox page
// that did not say whose inbox it is would be a page a caller could mistake for
// somebody else's.

// InboxEntryV1 is one coalesced notification with the state its owner put it in.
type InboxEntryV1 struct {
	IdempotencyKey string
	Rule           string
	Channel        string
	SubjectType    string
	Subject        string
	Team           string
	SourceType     string
	SourceEventID  string
	OccurredAt     Long
	Presentation   string
	// Cursor is rendered in the exact wire form the coordinator parses back, so
	// a caller pages by echoing what it was given rather than by reassembling a
	// tuple this API would then have to agree with.
	Cursor       string
	ReadAt       *Long
	SnoozedUntil *Long
	DismissedAt  *Long
	// StateEventID is the owner's own signed revision for this notification, and
	// what a following inbox mutation must name as its expected event.
	StateEventID string
	Completeness string
	Reason       string
}

func inboxEntryFrom(view taskfabric.InboxEntryView) InboxEntryV1 {
	entry := InboxEntryV1{
		IdempotencyKey: view.IdempotencyKey, Rule: string(view.Rule), Channel: string(view.Channel),
		SubjectType: string(view.SubjectType), Subject: view.Subject, Team: view.Team,
		SourceType: string(view.SourceType), SourceEventID: view.SourceEventID,
		OccurredAt: Long(view.OccurredAt), Presentation: string(view.Presentation),
		Cursor: taskfabric.FormatInboxCursor(view.Cursor), StateEventID: view.StateEventID,
		Completeness: string(view.Completeness), Reason: string(view.Reason),
	}
	entry.ReadAt = optionalLong(view.ReadAt)
	entry.SnoozedUntil = optionalLong(view.SnoozedUntil)
	entry.DismissedAt = optionalLong(view.DismissedAt)
	return entry
}

// InboxPageV1 is one bounded page of one principal's inbox.
type InboxPageV1 struct {
	Evidence IndexEvidenceV1
	Owner    string
	// EvaluatedAt is the instant snooze expiry was decided against. It travels
	// because the same inbox answers differently a second later.
	EvaluatedAt Long
	Entries     []InboxEntryV1
	LastSeen    string
	NextCursor  string
	// Complete is the landed service's own qualification of the page. It is
	// reported rather than folded into evidence: a short inbox and a complete one
	// look identical to a reader that cannot see it.
	Complete bool
	Reasons  []string
}

// NotificationPreferencesV1 is the preference document that governs a principal.
//
// Default marks the virtual document that applies when nothing has been
// published. It is reported rather than hidden because "enabled by default" and
// "explicitly enabled" are different facts: the first changes when the
// contract's defaults change, the second cannot.
type NotificationPreferencesV1 struct {
	Repository      string
	Owner           string
	Default         bool
	Digest          string
	EventID         string
	PreviousEventID string
	Author          string
	CreatedAt       Long
	Generation      string
	Completeness    string
	Reason          string
	// Preferences is the complete document. A client needs the routes and mutes
	// themselves, not a rendering of them.
	Preferences JSON
}

func notificationPreferencesFrom(view taskfabric.NotificationPreferencesView) (NotificationPreferencesV1, error) {
	preferences, err := newJSON(view.Preferences)
	if err != nil {
		return NotificationPreferencesV1{}, err
	}
	return NotificationPreferencesV1{
		Repository: view.Repository, Owner: view.Owner, Default: view.Default, Digest: view.Digest,
		EventID: view.EventID, PreviousEventID: view.PreviousEventID, Author: view.Author,
		CreatedAt: Long(view.CreatedAt), Generation: view.Generation,
		Completeness: string(view.Completeness), Reason: string(view.Reason), Preferences: preferences,
	}, nil
}

// NotificationPreferencesResultV1 is one preference read.
type NotificationPreferencesResultV1 struct {
	Evidence    IndexEvidenceV1
	Owner       string
	Found       bool
	Preferences *NotificationPreferencesV1
}

// ------------------------------------------------------------ project reads

// ProjectHealthUpdateV1 is one retained project-health update.
type ProjectHealthUpdateV1 struct {
	EventID        string
	Project        string
	ProjectEventID string
	Author         string
	RecordedAt     Long
	Health         string
	Narrative      string
	Parents        []string
	Disposition    string
	Completeness   string
	Reason         string
}

func projectHealthUpdateFrom(view taskfabric.ProjectHealthUpdateView) ProjectHealthUpdateV1 {
	return ProjectHealthUpdateV1{
		EventID: view.EventID, Project: view.Project, ProjectEventID: view.ProjectEventID,
		Author: view.Author, RecordedAt: Long(view.RecordedAt), Health: string(view.Health),
		Narrative: view.Narrative, Parents: nonNilStrings(view.Parents),
		Disposition: string(view.Disposition), Completeness: string(view.Completeness),
		Reason: string(view.Reason),
	}
}

// ProjectHealthPageV1 is one project's retained health stream and the fold over
// it. The fold travels because the newest update is not necessarily the winner:
// a stream with missing causal parents has no authoritative one.
type ProjectHealthPageV1 struct {
	Evidence IndexEvidenceV1
	Project  string
	Updates  []ProjectHealthUpdateV1
	Fold     JSON
}

// ProjectGraphProofV1 is the evidence one project-graph answer rests on.
type ProjectGraphProofV1 struct {
	Generation   string
	NodeCount    int32
	TaskCount    int32
	MaximumDepth int32
	Completeness string
	Reason       string
	// Authoritative is true only when the graph, its health folds, and the relay
	// coverage the membership rests on are all settled.
	Authoritative bool
}

func projectGraphProofFrom(proof project.GraphProof) ProjectGraphProofV1 {
	return ProjectGraphProofV1{
		Generation: proof.Generation, NodeCount: int32(proof.NodeCount),
		TaskCount: int32(proof.TaskCount), MaximumDepth: int32(proof.MaximumDepth),
		Completeness: string(proof.Completeness), Reason: string(proof.Reason),
		Authoritative: proof.Authoritative,
	}
}

// ProjectGraphGapV1 is one open gap in the project graph.
type ProjectGraphGapV1 struct {
	Kind       string
	Coordinate string
	Reference  string
	Reason     string
	Detail     string
}

func projectGraphGapsFrom(gaps []project.GraphGap) []ProjectGraphGapV1 {
	out := make([]ProjectGraphGapV1, 0, len(gaps))
	for _, gap := range gaps {
		out = append(out, ProjectGraphGapV1{
			Kind: string(gap.Kind), Coordinate: gap.Coordinate, Reference: gap.Reference,
			Reason: string(gap.Reason), Detail: gap.Detail,
		})
	}
	return out
}

// TaskRollupV1 counts the tasks one project's policy includes.
type TaskRollupV1 struct {
	TotalCount     int32
	TriageCount    int32
	BacklogCount   int32
	UnstartedCount int32
	StartedCount   int32
	CompletedCount int32
	CanceledCount  int32
	DeletedCount   int32
	ArchivedCount  int32
	// ActionableDenominator excludes deleted, archived, and canceled tasks: none
	// of them is work anyone can still do, so counting them would make a project
	// look less finished the more work it abandoned.
	ActionableDenominator int32
	CompletedNumerator    int32
	ProgressPpm           int32
}

// SubprojectRollupV1 counts the projects beneath a root under its policy.
type SubprojectRollupV1 struct {
	TotalCount            int32
	DirectCount           int32
	BacklogCount          int32
	UnstartedCount        int32
	StartedCount          int32
	CompletedCount        int32
	CanceledCount         int32
	ArchivedCount         int32
	ActionableDenominator int32
	CompletedNumerator    int32
	ProgressPpm           int32
}

// ProjectRollupPolicyV1 is the signed policy a rollup was computed under.
//
// It travels with the numbers because the numbers are only comparable against
// it: two projects with different subproject policies are not counting the same
// thing, and a reader that could not see which policy applied would have no way
// to know that.
type ProjectRollupPolicyV1 struct {
	IncludeTasks bool
	// Subprojects is one of none, direct, or recursive.
	Subprojects                string
	IncludeArchivedSubprojects bool
}

// ProjectRollupDetailV1 is one project's computed progress.
//
// Task and subproject progress are reported separately and never combined: a
// single blended percentage would count the same finished work twice -- once as
// a completed task and once inside a completed subproject -- and no reader could
// unpick which.
type ProjectRollupDetailV1 struct {
	Repository       string
	Coordinate       string
	Policy           ProjectRollupPolicyV1
	Tasks            TaskRollupV1
	Subprojects      SubprojectRollupV1
	IncludedTaskIds  []string
	IncludedProjects []string
	Proof            ProjectGraphProofV1
	Gaps             []ProjectGraphGapV1
}

func projectRollupDetailFrom(result project.RollupResult) ProjectRollupDetailV1 {
	return ProjectRollupDetailV1{
		Repository: result.Repository, Coordinate: result.Coordinate,
		Policy: ProjectRollupPolicyV1{
			IncludeTasks: result.Policy.IncludeTasks, Subprojects: string(result.Policy.Subprojects),
			IncludeArchivedSubprojects: result.Policy.IncludeArchivedSubprojects,
		},
		Tasks: TaskRollupV1{
			TotalCount: int32(result.Tasks.TotalCount), TriageCount: int32(result.Tasks.TriageCount),
			BacklogCount: int32(result.Tasks.BacklogCount), UnstartedCount: int32(result.Tasks.UnstartedCount),
			StartedCount: int32(result.Tasks.StartedCount), CompletedCount: int32(result.Tasks.CompletedCount),
			CanceledCount: int32(result.Tasks.CanceledCount), DeletedCount: int32(result.Tasks.DeletedCount),
			ArchivedCount:         int32(result.Tasks.ArchivedCount),
			ActionableDenominator: int32(result.Tasks.ActionableDenominator),
			CompletedNumerator:    int32(result.Tasks.CompletedNumerator),
			ProgressPpm:           result.Tasks.ProgressPPM,
		},
		Subprojects: SubprojectRollupV1{
			TotalCount: int32(result.Subprojects.TotalCount), DirectCount: int32(result.Subprojects.DirectCount),
			BacklogCount: int32(result.Subprojects.BacklogCount), UnstartedCount: int32(result.Subprojects.UnstartedCount),
			StartedCount: int32(result.Subprojects.StartedCount), CompletedCount: int32(result.Subprojects.CompletedCount),
			CanceledCount: int32(result.Subprojects.CanceledCount), ArchivedCount: int32(result.Subprojects.ArchivedCount),
			ActionableDenominator: int32(result.Subprojects.ActionableDenominator),
			CompletedNumerator:    int32(result.Subprojects.CompletedNumerator),
			ProgressPpm:           result.Subprojects.ProgressPPM,
		},
		IncludedTaskIds: nonNilStrings(result.IncludedTaskIDs), IncludedProjects: nonNilStrings(result.IncludedProjects),
		Proof: projectGraphProofFrom(result.Proof), Gaps: projectGraphGapsFrom(result.Gaps),
	}
}

// ProjectRollupV1 is one project/rollup answer.
type ProjectRollupV1 struct {
	Evidence IndexEvidenceV1
	Rollup   ProjectRollupDetailV1
}

// RoadmapEntryV1 is one ordered roadmap row.
type RoadmapEntryV1 struct {
	// Scope is the team a project is planned under, or its repository.
	Scope        string
	Coordinate   string
	Variant      string
	Name         string
	Status       string
	Health       string
	Priority     int32
	RoadmapRank  Long
	Parent       string
	Archived     bool
	Completeness string
	Reason       string
	// TaskProgressPpm is meaningful only when the query asked for rollups; the
	// rollup itself is null otherwise rather than zero-valued, so "not asked for"
	// and "nothing done" stay distinguishable.
	TaskProgressPpm int32
	Rollup          *ProjectRollupDetailV1
}

// RoadmapV1 is one deterministically ordered roadmap.
//
// The order is (scope, roadmapRank, coordinate). Rank collisions are legal --
// ranks are chosen by callers, not allocated -- so the coordinate is the final
// tiebreak, which makes two readers of one generation agree with no allocator.
type RoadmapV1 struct {
	Evidence   IndexEvidenceV1
	Repository string
	Entries    []RoadmapEntryV1
	Proof      ProjectGraphProofV1
	Gaps       []ProjectGraphGapV1
}

func roadmapFrom(result project.RoadmapResult, evidence IndexEvidenceV1) RoadmapV1 {
	page := RoadmapV1{
		Evidence: evidence, Repository: result.Repository,
		Entries: make([]RoadmapEntryV1, 0, len(result.Entries)),
		Proof:   projectGraphProofFrom(result.Proof), Gaps: projectGraphGapsFrom(result.Gaps),
	}
	for _, entry := range result.Entries {
		row := RoadmapEntryV1{
			Scope: entry.Scope, Coordinate: entry.Coordinate, Variant: string(entry.Variant),
			Name: entry.Name, Status: string(entry.Status), Health: string(entry.Health),
			Priority: entry.Priority, RoadmapRank: Long(entry.RoadmapRank), Parent: entry.Parent,
			Archived: entry.Archived, Completeness: string(entry.Completeness),
			Reason: string(entry.Reason), TaskProgressPpm: entry.TaskProgressPPM,
		}
		if entry.Rollup != nil {
			rollup := projectRollupDetailFrom(*entry.Rollup)
			row.Rollup = &rollup
		}
		page.Entries = append(page.Entries, row)
	}
	return page
}

// optionalLong keeps an absent timestamp absent. Collapsing a nil to zero would
// report "never read" and "read at the epoch" as the same fact.
func optionalLong(value *int64) *Long {
	if value == nil {
		return nil
	}
	converted := Long(*value)
	return &converted
}

// nonNilStrings keeps every list field a non-null array on the wire. A GraphQL
// null where a list is declared non-null is an error rather than an empty
// answer, and "no labels" is an empty list.
func nonNilStrings[T ~string](input []T) []string {
	out := make([]string, 0, len(input))
	for _, value := range input {
		out = append(out, string(value))
	}
	return out
}

// MutationAuthorizationV1 is the authority one mutation was admitted under.
//
// Both identities travel: the root principal the grant chain resolved to, and
// the delegated key that presented it when one did. An audit that could name
// only one of them could not distinguish a principal acting for themselves from
// a device key acting for them.
type MutationAuthorizationV1 struct {
	RootPrincipal  string
	DelegatedKey   string
	GrantID        string
	Role           string
	PolicyRevision string
	Generation     string
}

// SigningInstructionsV1 tells a client exactly what to do with a prepared
// command. It is returned rather than documented separately so a client cannot
// be reading one contract while the service implements another.
type SigningInstructionsV1 struct {
	Scheme string
	Kind   int32
	Notes  []string
}

// PreparedMutationV1 is one unsigned command and the binding that makes its
// later submission verifiable.
type PreparedMutationV1 struct {
	Method     string
	Repository string
	Recipient  string
	// UnsignedEvent is the exact rumor to sign: no identifier, no public key,
	// and no signature, because this service produces none of the three.
	UnsignedEvent       JSON
	UnsignedEventDigest string
	PreparationToken    string
	ExpiresAt           Long
	SigningInstructions SigningInstructionsV1
	Authorization       MutationAuthorizationV1
}

// RelayPublicationV1 is one relay's answer to one publication.
type RelayPublicationV1 struct {
	Relay string
	OK    bool
	Error string
}

// SubmittedMutationV1 is the outcome of forwarding a client-signed command.
type SubmittedMutationV1 struct {
	Method           string
	Repository       string
	PublishedEventID string
	CorrelationID    string
	Accepted         int32
	// Partial reports that some relay refused. The event identifier is
	// unchanged so a caller retries the same signed artifact rather than
	// minting a second mutation somebody would have to triage.
	Partial       bool
	Relays        []RelayPublicationV1
	Authorization MutationAuthorizationV1
}

// DelegatedMutationV1 is the outcome of a broker-signed command.
type DelegatedMutationV1 struct {
	Method           string
	Repository       string
	RequestEventID   string
	PublishedEventID string
	CorrelationID    string
	Acknowledged     bool
	// Ambiguous reports that a relay may hold the command even though no
	// acknowledgement arrived. It is never collapsed into a failure.
	Ambiguous       bool
	SignerName      string
	SignerPublicKey string
	Result          JSON
	Error           string
	ErrorCode       int32
	Authorization   MutationAuthorizationV1
}
