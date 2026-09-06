package history

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const defaultRelayDiffMaxEvents = 100_000

type RelayDiffRequest struct {
	Repository      string                     `json:"repository"`
	TaskID          string                     `json:"task_id"`
	Streams         []indexer.RepositoryStream `json:"streams"`
	UpperBound      time.Time                  `json:"upper_bound"`
	MaxEvents       int                        `json:"max_events,omitempty"`
	AllowIncomplete bool                       `json:"allow_incomplete,omitempty"`
}

type RelayDiffEvidence struct {
	Scans                []indexer.ScanResult       `json:"scans"`
	LocalCoverage        indexer.RepositoryCoverage `json:"local_coverage"`
	RelayCoverage        indexer.RepositoryCoverage `json:"relay_coverage"`
	UnknownAuthorization []string                   `json:"unknown_authorization"`
	Authoritative        bool                       `json:"authoritative"`
}

type relayLocalSnapshot struct {
	generation     string
	task           indexstore.TaskRecord
	coverage       indexer.RepositoryCoverage
	authorizations map[string]indexer.AuthorizationResult
}

// DiffActiveWithRelay compares the local active task to a separately indexed,
// bounded relay view. The receiver's Store is never passed to a writer.
func (s Service) DiffActiveWithRelay(ctx context.Context, request RelayDiffRequest, source indexer.RelaySource) (TaskDiff, RelayDiffEvidence, error) {
	request, streams, comparisonID, err := normalizeRelayDiffRequest(request, source)
	if err != nil {
		return TaskDiff{}, RelayDiffEvidence{}, err
	}
	// The budget is spent before any work: before the local snapshot is loaded,
	// before a transient index is opened, and before a single relay is queried.
	// A whole-corpus relay comparison is the most expensive read this system
	// offers, and a refusal here leaves nothing to unwind.
	if s.Budget != nil {
		if _, err := s.Budget.Check(ctx, request.Repository, protocol.AbuseOpIndexRebuild); err != nil {
			return TaskDiff{}, RelayDiffEvidence{}, err
		}
	}
	key := indexstore.TaskKey{Repository: request.Repository, TaskID: request.TaskID}
	local, err := s.loadRelayLocalSnapshot(ctx, key)
	if err != nil {
		return TaskDiff{}, RelayDiffEvidence{}, err
	}
	evidence := RelayDiffEvidence{Scans: []indexer.ScanResult{}, LocalCoverage: local.coverage,
		RelayCoverage: indexer.RepositoryCoverage{Repository: request.Repository, State: indexstore.CompletenessStale}, UnknownAuthorization: []string{}}

	authorizer := newFrozenRelayAuthorizer(local.authorizations)
	transientStore, err := indexsqlite.Open(ctx, ":memory:", indexsqlite.Options{})
	if err != nil {
		return TaskDiff{}, evidence, err
	}
	defer transientStore.Close()
	transient, err := indexer.New(transientStore, authorizer, source, indexer.Options{
		MaxBackfillEvents: request.MaxEvents,
		Materializer:      materializer.Config{ProtocolVersion: local.task.ProtocolVersion, MaterializerVersion: local.task.MaterializerVersion},
	})
	if err != nil {
		return TaskDiff{}, evidence, err
	}
	rebuild, rebuildErr := transient.RebuildRepository(ctx, request.Repository, indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory, Streams: streams})
	evidence.Scans = append([]indexer.ScanResult(nil), rebuild.Scans...)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return TaskDiff{}, evidence, ctxErr
	}
	if !rebuild.Activated {
		if rebuildErr == nil {
			rebuildErr = fmt.Errorf("relay comparison rebuild did not activate")
		}
		return TaskDiff{}, evidence, rebuildErr
	}
	relayTask, found, err := transient.Task(ctx, key)
	if err != nil {
		return TaskDiff{}, evidence, err
	}
	evidence.RelayCoverage, err = transient.Coverage(ctx, request.Repository)
	if err != nil {
		return TaskDiff{}, evidence, err
	}
	evidence.UnknownAuthorization = authorizer.UnknownIDs()
	if !found {
		incomplete := fmt.Errorf("%w: relay view has no task %s", indexstore.ErrHistoryIncomplete, request.TaskID)
		if rebuildErr != nil {
			incomplete = fmt.Errorf("%w: %v", incomplete, rebuildErr)
		}
		return TaskDiff{}, evidence, incomplete
	}

	localRevision, err := taskRevisionFromProjection(local.task, local.generation)
	if err != nil {
		return TaskDiff{}, evidence, err
	}
	relayRevision, err := taskRevisionFromProjection(relayTask, "relay-"+comparisonID)
	if err != nil {
		return TaskDiff{}, evidence, err
	}
	diffs, err := diffRevisions(localRevision, relayRevision)
	if err != nil {
		return TaskDiff{}, evidence, err
	}
	result := TaskDiff{Key: key, From: localRevision, To: relayRevision, Diffs: diffs}
	evidence.Authoritative = relayComparisonAuthoritative(local, relayTask, evidence)
	if !evidence.Authoritative && !request.AllowIncomplete {
		reason := "relay comparison evidence is incomplete"
		if rebuildErr != nil {
			reason = rebuildErr.Error()
		}
		return result, evidence, fmt.Errorf("%w: %s", indexstore.ErrHistoryIncomplete, reason)
	}
	return result, evidence, nil
}

func normalizeRelayDiffRequest(request RelayDiffRequest, source indexer.RelaySource) (RelayDiffRequest, []indexer.RepositoryStream, string, error) {
	request.Repository = strings.TrimSpace(request.Repository)
	request.TaskID = strings.TrimSpace(request.TaskID)
	if source == nil {
		return request, nil, "", fmt.Errorf("relay source is required")
	}
	if request.Repository == "" || request.TaskID == "" {
		return request, nil, "", fmt.Errorf("repository and task ID are required")
	}
	if request.UpperBound.IsZero() {
		return request, nil, "", fmt.Errorf("relay comparison upper bound is required")
	}
	if len(request.Streams) == 0 {
		return request, nil, "", fmt.Errorf("at least one operation or checkpoint stream is required")
	}
	if request.MaxEvents <= 0 {
		request.MaxEvents = defaultRelayDiffMaxEvents
	}
	upper := request.UpperBound.UTC().Unix()
	streams := make([]indexer.RepositoryStream, len(request.Streams))
	identity := strings.Builder{}
	fmt.Fprintf(&identity, "%s\n%s\n%d\n%d", request.Repository, request.TaskID, upper, request.MaxEvents)
	for i, stream := range request.Streams {
		if stream.Repository == "" {
			stream.Repository = request.Repository
		}
		if stream.Repository != request.Repository {
			return request, nil, "", fmt.Errorf("relay stream repository %s does not match %s", stream.Repository, request.Repository)
		}
		if stream.Query.Stream != indexstore.RelayStreamOperations && stream.Query.Stream != indexstore.RelayStreamCheckpoints {
			return request, nil, "", fmt.Errorf("relay comparison does not accept stream %q", stream.Query.Stream)
		}
		if stream.LowerBound > upper {
			return request, nil, "", fmt.Errorf("relay stream lower bound exceeds comparison upper bound")
		}
		stream.UpperBound = upper
		stream.ScanGeneration = fmt.Sprintf("relay-diff-%s-%d", indexstore.DigestBytes([]byte(fmt.Sprintf("%s\n%s\n%s\n%d", stream.Relay, stream.Query.Stream, stream.Query.Digest, upper)))[:16], i)
		streams[i] = stream
		fmt.Fprintf(&identity, "\n%s\n%s\n%s\n%d", stream.Relay, stream.Query.Stream, stream.Query.Digest, stream.LowerBound)
	}
	return request, streams, indexstore.DigestBytes([]byte(identity.String()))[:16], nil
}

func (s Service) loadRelayLocalSnapshot(ctx context.Context, key indexstore.TaskKey) (relayLocalSnapshot, error) {
	if s.Store == nil {
		return relayLocalSnapshot{}, fmt.Errorf("history store is nil")
	}
	output := relayLocalSnapshot{authorizations: make(map[string]indexer.AuthorizationResult)}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, key.Repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, key.Repository)
		}
		task, found, err := tx.Task(ctx, key, generation)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, key.TaskID)
		}
		canonical, err := canonicalRelayTask(task)
		if err != nil {
			return err
		}
		commentRows, err := tx.ListComments(ctx, key, generation, indexstore.CommentQuery{IncludeDeleted: true})
		if err != nil {
			return err
		}
		commentChildren := indexstore.TaskRecord{Key: key}
		for _, projection := range commentRows {
			commentChildren.Comments = append(commentChildren.Comments, projection.Current)
			commentChildren.CommentRevisions = append(commentChildren.CommentRevisions, projection.Revisions...)
		}
		canonicalChildren, err := indexstore.CanonicalTaskRecord(commentChildren)
		if err != nil {
			return fmt.Errorf("%w: canonicalize local comment rows: %v", indexstore.ErrIntegrityViolation, err)
		}
		if canonicalChildren.CommentsDigest != canonical.CommentsDigest || canonicalChildren.CommentRevisionsDigest != canonical.CommentRevisionsDigest {
			return fmt.Errorf("%w: local comment rows disagree with task projection", indexstore.ErrIntegrityViolation)
		}
		records, err := tx.Coverage(ctx, key.Repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, key.Repository)
		if err != nil {
			return err
		}
		state, reason := indexstore.AggregateCoverage(records, gaps)
		inputs, err := tx.ListTaskAuditInputs(ctx, key, generation)
		if err != nil {
			return err
		}
		for _, input := range inputs {
			if input.Authorization != nil {
				output.authorizations[input.Event.EventID] = relayAuthorizationResult(*input.Authorization)
			}
		}
		candidates, err := tx.ListCheckpointCandidates(ctx, key)
		if err != nil {
			return err
		}
		for _, candidate := range candidates {
			evidence, err := tx.AuthorizationEvidence(ctx, candidate.EventID)
			if err != nil {
				return err
			}
			effective, ok, err := effectiveAuthorization(evidence)
			if err != nil {
				return err
			}
			if ok {
				output.authorizations[candidate.EventID] = relayAuthorizationResult(effective)
			}
		}
		output.generation, output.task = generation, canonical
		output.coverage = indexer.RepositoryCoverage{Repository: key.Repository, State: state, Reason: reason,
			Records: append([]indexstore.Coverage(nil), records...), OpenGaps: append([]indexstore.CoverageGap(nil), gaps...)}
		return nil
	})
	if err != nil {
		return relayLocalSnapshot{}, err
	}
	return output, nil
}

func canonicalRelayTask(task indexstore.TaskRecord) (indexstore.TaskRecord, error) {
	canonical, err := indexstore.CanonicalTaskRecord(task)
	if err != nil {
		return indexstore.TaskRecord{}, fmt.Errorf("%w: canonicalize local task: %v", indexstore.ErrIntegrityViolation, err)
	}
	if canonical.SnapshotDigest != task.SnapshotDigest || canonical.ReplayBasisDigest != task.ReplayBasisDigest ||
		canonical.FrontierDigest != task.FrontierDigest || canonical.ConflictsDigest != task.ConflictsDigest ||
		canonical.DependenciesDigest != task.DependenciesDigest || canonical.PendingDigest != task.PendingDigest ||
		canonical.CommentsDigest != task.CommentsDigest || canonical.CommentRevisionsDigest != task.CommentRevisionsDigest ||
		canonical.QueryDigest != task.QueryDigest || canonical.ProjectionRevision != task.ProjectionRevision ||
		!bytes.Equal(canonical.CheckpointJSON, task.CheckpointJSON) ||
		!equivalentRelayReplayBasisJSON(canonical.ReplayBasisJSON, task.ReplayBasisJSON) {
		return indexstore.TaskRecord{}, fmt.Errorf("%w: local task projection digest mismatch", indexstore.ErrIntegrityViolation)
	}
	return canonical, nil
}

func equivalentRelayReplayBasisJSON(canonical, stored []byte) bool {
	if len(canonical) != 0 {
		return bytes.Equal(canonical, stored)
	}
	trimmed := bytes.TrimSpace(stored)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func effectiveAuthorization(records []indexstore.AuthorizationEvidence) (indexstore.AuthorizationEvidence, bool, error) {
	var output indexstore.AuthorizationEvidence
	found := false
	for _, record := range records {
		if !record.Effective {
			continue
		}
		if found {
			return indexstore.AuthorizationEvidence{}, false, fmt.Errorf("%w: multiple effective authorization decisions for %s", indexstore.ErrIntegrityViolation, record.EventID)
		}
		output, found = record, true
	}
	return output, found, nil
}

func relayAuthorizationResult(record indexstore.AuthorizationEvidence) indexer.AuthorizationResult {
	return indexer.AuthorizationResult{Resolution: record.Resolution, Decision: record.Decision,
		CapabilityReference: record.CapabilityReference, PolicyRevision: record.PolicyRevision, Reason: record.Reason}
}

func taskRevisionFromProjection(task indexstore.TaskRecord, generation string) (TaskRevision, error) {
	canonical, err := canonicalRelayTask(task)
	if err != nil {
		return TaskRevision{}, err
	}
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(canonical.CheckpointJSON, &checkpoint); err != nil {
		return TaskRevision{}, fmt.Errorf("%w: decode task checkpoint: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	if checkpoint.Schema != protocol.SchemaTaskCheckpointV3 || checkpoint.Repository != canonical.Key.Repository || checkpoint.Task.ID != canonical.Key.TaskID {
		return TaskRevision{}, fmt.Errorf("%w: task checkpoint identity mismatch", indexstore.ErrIntegrityViolation)
	}
	comments := make([]materializer.CommentRecord, 0, len(canonical.Comments))
	for _, record := range canonical.Comments {
		var comment materializer.CommentRecord
		if err := json.Unmarshal(record.CanonicalJSON, &comment); err != nil {
			return TaskRevision{}, fmt.Errorf("%w: decode comment %s: %v", indexstore.ErrCorruptCanonicalJSON, record.ID, err)
		}
		comments = append(comments, comment)
	}
	conflicts := make([]materializer.Conflict, 0, len(canonical.Conflicts))
	for _, record := range canonical.Conflicts {
		var conflict materializer.Conflict
		if err := json.Unmarshal(record.CanonicalJSON, &conflict); err != nil {
			return TaskRevision{}, fmt.Errorf("%w: decode conflict: %v", indexstore.ErrCorruptCanonicalJSON, err)
		}
		conflicts = append(conflicts, conflict)
	}
	document, err := revisionDocumentFromParts(checkpoint.Task, comments, conflicts)
	if err != nil {
		return TaskRevision{}, err
	}
	digest, err := documentDigest(document)
	if err != nil {
		return TaskRevision{}, err
	}
	exact := canonical.MaterializerCompleteness == indexstore.CompletenessComplete && !canonical.MissingSeedProvenance
	evidence := RevisionEvidence{GenerationID: generation, ProjectionRevision: canonical.ProjectionRevision,
		Frontier: append([]string(nil), canonical.Frontier...), FrontierDigest: canonical.FrontierDigest,
		StateDigest: digest, Completeness: canonical.MaterializerCompleteness, Exact: exact}
	if !exact {
		evidence.ProvenanceBoundary = "active_projection"
	}
	return TaskRevision{Selector: RevisionSelector{Kind: RevisionActive}, State: checkpoint.Task, Comments: comments, Conflicts: conflicts, Evidence: evidence}, nil
}

func relayComparisonAuthoritative(local relayLocalSnapshot, relayTask indexstore.TaskRecord, evidence RelayDiffEvidence) bool {
	return local.coverage.State == indexstore.CompletenessComplete &&
		local.task.MaterializerCompleteness == indexstore.CompletenessComplete && !local.task.MissingSeedProvenance && local.task.PendingCount == 0 &&
		evidence.RelayCoverage.State == indexstore.CompletenessComplete &&
		relayTask.MaterializerCompleteness == indexstore.CompletenessComplete && !relayTask.MissingSeedProvenance && relayTask.PendingCount == 0 &&
		len(evidence.UnknownAuthorization) == 0
}

type frozenRelayAuthorizer struct {
	mu        sync.Mutex
	decisions map[string]indexer.AuthorizationResult
	unknown   map[string]struct{}
}

func newFrozenRelayAuthorizer(decisions map[string]indexer.AuthorizationResult) *frozenRelayAuthorizer {
	copyDecisions := make(map[string]indexer.AuthorizationResult, len(decisions))
	for id, decision := range decisions {
		copyDecisions[id] = decision
	}
	return &frozenRelayAuthorizer{decisions: copyDecisions, unknown: make(map[string]struct{})}
}

func (a *frozenRelayAuthorizer) lookup(event indexer.AuthorizedEvent) indexer.AuthorizationResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	if decision, ok := a.decisions[event.EventID]; ok {
		return decision
	}
	a.unknown[event.EventID] = struct{}{}
	reason := "event authorization is absent from the frozen local evidence"
	return indexer.AuthorizationResult{Resolution: indexstore.AuthorizationUnresolved,
		Decision: materializer.AuthorizationDecision{Outcome: materializer.AuthorizationUnresolved, Reason: reason}, Reason: reason}
}

func (a *frozenRelayAuthorizer) DecideOperation(_ context.Context, event indexer.AuthorizedEvent, _ protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.lookup(event), nil
}

func (a *frozenRelayAuthorizer) DecideCheckpoint(_ context.Context, event indexer.AuthorizedEvent, _ protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.lookup(event), nil
}

func (a *frozenRelayAuthorizer) DecideMemoryOperation(_ context.Context, event indexer.AuthorizedEvent, _ protocol.MemoryAppendPayload) (indexer.AuthorizationResult, error) {
	return a.lookup(event), nil
}

func (a *frozenRelayAuthorizer) DecideMemorySnapshot(_ context.Context, event indexer.AuthorizedEvent, _ protocol.MemorySnapshotV1) (indexer.AuthorizationResult, error) {
	return a.lookup(event), nil
}

func (a *frozenRelayAuthorizer) UnknownIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	output := make([]string, 0, len(a.unknown))
	for id := range a.unknown {
		output = append(output, id)
	}
	sort.Strings(output)
	return output
}

var _ indexer.Authorizer = (*frozenRelayAuthorizer)(nil)
var _ indexer.MemoryAuthorizer = (*frozenRelayAuthorizer)(nil)
