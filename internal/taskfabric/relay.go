package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/relaypolicy"
	"github.com/chebizarro/nostrig/internal/workflow"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type RepositoryAnnouncementResolver func(context.Context, *nip34.Client, []string, string) (*nip34.RepoAnnouncement, error)

type RelayLedger struct {
	Relays                  []string
	Signer                  nip34.Signer
	Client                  *nip34.Client
	Publisher               EventPublisher
	CanonicalAuthor         string
	SyncNIP34Status         bool
	ResolveRepoAnnouncement RepositoryAnnouncementResolver
	MaterializerState       MaterializerStateRepository
	MaterializerConfig      materializer.Config
	PolicyReferences        map[string]PolicyReference
	MigrationAuthorization  materializer.AuthorizationDecision
	DependencyValidator     *dependency.Validator
	// V3Authoritative refuses to prepare a mutation against a V2 base when the
	// task has no V3 checkpoint, rather than falling back to V2 state. It is set
	// only in v3-authoritative mode; every other mode leaves it false and reads
	// the V2 base exactly as before.
	V3Authoritative bool
	// Workflow enforces the repository's active workflow configuration before
	// anything is signed. A nil enforcer leaves every mutation exactly as it
	// was, which is what a repository that never adopted workflows gets.
	Workflow *WorkflowEnforcer
	// CycleAutoAssignment derives the cycle a task entering started joins. It is
	// nil until a deployment indexes cycles, and a nil hook assigns nothing.
	CycleAutoAssignment *cycle.AutoAssignmentHook
}

var relayMutationLocks sync.Map

func relayMutationLock(key string) *sync.Mutex {
	lock, _ := relayMutationLocks.LoadOrStore(key, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (l *RelayLedger) GetTask(ctx context.Context, id string) (*beadspb.Issue, error) {
	record, err := l.getTaskRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	if record == nil || record.Issue == nil {
		return nil, nil
	}
	return cloneIssue(record.Issue), nil
}

func (l *RelayLedger) DuplicateTaskState(ctx context.Context, repository, taskID string) (protocol.TaskStateV3, bool, error) {
	if l.MaterializerState == nil {
		return protocol.TaskStateV3{}, false, nil
	}
	repository = strings.TrimSpace(repository)
	taskID = strings.TrimPrefix(strings.TrimSpace(taskID), "task:")
	stored, err := l.MaterializerState.Load(ctx, repository, taskID)
	if errors.Is(err, ErrMaterializerStateNotFound) {
		return protocol.TaskStateV3{}, false, nil
	}
	if err != nil {
		return protocol.TaskStateV3{}, false, err
	}
	fold, err := stored.Restore()
	if err != nil {
		return protocol.TaskStateV3{}, false, err
	}
	checkpoint, err := fold.Snapshot()
	if err != nil {
		return protocol.TaskStateV3{}, false, err
	}
	return checkpoint.Task, true, nil
}

func (l *RelayLedger) getTaskRecord(ctx context.Context, id string) (*TaskRecord, error) {
	id = strings.TrimPrefix(strings.TrimSpace(id), "task:")
	if id == "" {
		return nil, fmt.Errorf("task id is required")
	}
	events, err := FetchTaskStateEvents(ctx, l.client(), SyncOptions{Relays: l.Relays, TaskIDs: []string{id}, Authors: []string{l.CanonicalAuthor}})
	if err != nil {
		return nil, err
	}
	export, err := ExportFromTaskStateEvents(events)
	if err != nil {
		return nil, err
	}
	var issue *beadspb.Issue
	for _, candidate := range export.Issues {
		if candidate.Id == id {
			issue = candidate
			break
		}
	}
	if issue == nil {
		return nil, nil
	}
	var latest *gonostr.Event
	author := strings.ToLower(strings.TrimSpace(l.CanonicalAuthor))
	for _, candidate := range events {
		if candidate == nil || candidate.Kind != gonostr.Kind(nip34.KindCanonicalState) || candidate.PubKey.Hex() != author {
			continue
		}
		d, _ := nip34.TagD(candidate)
		if d == "task:"+id && (latest == nil || eventAfter(candidate, latest)) {
			latest = candidate
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("canonical task %s has no state event", id)
	}
	// The interchange reader restates its own canonical-state annotation on
	// every document it returns, overwriting whatever the content carried
	// under the same names. That annotation is not task state: nostr.id is
	// the identity of the very event whose content would have to carry it, so
	// no projection of task state can reproduce it. A coordinator that read it
	// as task state carried it into V3, republished it as a stale
	// self-reference, destroyed any NIP-34 root reference the task actually
	// held, and then refused every later comment -- a comment compiles no
	// scalars, so a V2 field V3 cannot reproduce is a permanent shadow
	// mismatch. The authoritative document is the one the canonical event
	// carries.
	record := cloneIssue(issue)
	if err := restoreCanonicalTaskReferences(record, latest); err != nil {
		return nil, err
	}
	return &TaskRecord{Issue: record, EventID: latest.ID.Hex(), CreatedAt: nip34.EventTime(latest), event: latest}, nil
}

// restoreCanonicalTaskReferences replaces the reader's canonical-state
// annotation with the reconciliation metadata the canonical event's content
// actually carries. A task linked to a NIP-34 issue keeps that link; a task
// with no link carries no reconciliation metadata at all.
func restoreCanonicalTaskReferences(issue *beadspb.Issue, event *gonostr.Event) error {
	if issue == nil || event == nil {
		return fmt.Errorf("task and canonical state event are required")
	}
	content, err := nip34.ParseTaskStateEvent(event)
	if err != nil {
		return fmt.Errorf("parse canonical task state: %w", err)
	}
	authored := content.GetMetadata().GetCustom()
	for _, key := range beads.CanonicalStateAnnotationKeys {
		value := strings.TrimSpace(authored[key])
		if value == "" {
			if issue.GetMetadata().GetCustom() != nil {
				delete(issue.Metadata.Custom, key)
			}
			continue
		}
		if issue.Metadata == nil {
			issue.Metadata = &beadspb.Metadata{}
		}
		if issue.Metadata.Custom == nil {
			issue.Metadata.Custom = map[string]string{}
		}
		issue.Metadata.Custom[key] = value
	}
	if issue.GetMetadata() != nil && len(issue.Metadata.Custom) == 0 {
		issue.Metadata.Custom = nil
	}
	return nil
}

func (l *RelayLedger) MutateTask(ctx context.Context, id string, mutate TaskMutation) (*TaskRecord, error) {
	id = strings.TrimPrefix(strings.TrimSpace(id), "task:")
	if id == "" || mutate == nil {
		return nil, fmt.Errorf("task id and mutation are required")
	}
	lock := relayMutationLock(strings.ToLower(strings.TrimSpace(l.CanonicalAuthor)) + "|task|" + id)
	lock.Lock()
	defer lock.Unlock()

	current, err := l.getTaskRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	decision, err := mutate(cloneTaskRecord(current))
	if err != nil {
		return nil, err
	}
	normalizedDelta, err := normalizeTaskProtocolDelta(decision.ProtocolDelta)
	if err != nil {
		return nil, err
	}
	if normalizedDelta != nil {
		return nil, fmt.Errorf("protocol-native task mutation requires the dual-write preparation path")
	}
	if decision.Unchanged {
		return cloneTaskRecord(current), nil
	}
	now := nextTaskReplaceableTime(time.Now().UTC(), current)
	if decision.Delete {
		if current == nil || current.event == nil {
			return nil, nil
		}
		repoAddr := current.Issue.GetMetadata().GetCustom()["nip34.repo_addr"]
		tombstone, err := nip34.BuildTaskTombstone(current.event, repoAddr, l.CanonicalAuthor, now)
		if err != nil {
			return nil, err
		}
		ev, err := l.publishOne(ctx, tombstone)
		if err != nil {
			return nil, err
		}
		return &TaskRecord{EventID: eventID(ev), CreatedAt: now}, nil
	}
	if decision.Issue == nil || decision.Issue.Id != id {
		return nil, fmt.Errorf("task mutation returned invalid state")
	}
	state, err := nip34.BuildTaskStateEvent(decision.Issue, l.CanonicalAuthor, now)
	if err != nil {
		return nil, err
	}
	eventsToPublish := []*gonostr.Event{state}
	if l.SyncNIP34Status {
		if err := l.authorizeNIP34Writeback(ctx, decision.Issue); err != nil {
			return nil, err
		}
		if status := nip34.BuildNIP34IssueStatusEvent(decision.Issue, now); status != nil {
			eventsToPublish = append(eventsToPublish, status)
		}
	}
	ev, err := l.publishEvents(ctx, eventsToPublish)
	if err != nil {
		return nil, err
	}
	return &TaskRecord{Issue: cloneIssue(decision.Issue), EventID: eventID(ev), CreatedAt: now, event: ev}, nil
}

// PrepareCommentMutation plans one protocol-native comment operation against an
// exact stored checkpoint. It performs no publication or state write; the
// MutationExecutor owns the durable ordered bundle lifecycle.
func (l *RelayLedger) PrepareCommentMutation(ctx context.Context, request CommentMutationRequest) (*MutationBundle, error) {
	id := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if id == "" || strings.TrimSpace(request.BaseEventID) == "" {
		return nil, fmt.Errorf("task id and base event ID are required")
	}
	if l.MaterializerState == nil {
		return nil, fmt.Errorf("materializer state repository is required")
	}
	if strings.TrimSpace(l.MaterializerConfig.ProtocolVersion) == "" || strings.TrimSpace(l.MaterializerConfig.MaterializerVersion) == "" {
		return nil, fmt.Errorf("materializer protocol and implementation versions are required")
	}
	if l.Signer == nil {
		return nil, fmt.Errorf("signer is required")
	}
	lock := relayMutationLock(strings.ToLower(strings.TrimSpace(l.CanonicalAuthor)) + "|task|" + id)
	lock.Lock()
	defer lock.Unlock()

	current, err := l.getTaskRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Issue == nil {
		return nil, fmt.Errorf("task %s not found", id)
	}
	request.BaseEventID = strings.TrimSpace(request.BaseEventID)
	// The same compare-and-set every task mutation performs: a comment is
	// based on a task revision, and an index-backed client identifies that
	// revision by the compatibility revision rather than by an event ID it
	// never sees.
	if err := checkTaskBase(current, request.BaseEventID); err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	currentRepository := strings.TrimSpace(current.Issue.GetMetadata().GetCustom()["nip34.repo_addr"])
	if currentRepository == "" {
		currentRepository = strings.TrimSpace(current.Issue.Repository)
	}
	if repository == "" {
		repository = currentRepository
	}
	if currentRepository != "" && repository != currentRepository {
		return nil, fmt.Errorf("comment mutation repository differs from current task repository")
	}
	if repository == "" {
		return nil, fmt.Errorf("task repository is required")
	}
	stored, err := l.MaterializerState.Load(ctx, repository, id)
	if err != nil {
		if errors.Is(err, ErrMaterializerStateNotFound) {
			return nil, fmt.Errorf("comment mutation requires exact V3 materializer state")
		}
		return nil, err
	}
	if stored == nil || stored.CompatibilityEventID != current.EventID {
		return nil, fmt.Errorf("local materializer state is stale relative to compatibility event %s", current.EventID)
	}
	policy := request.Policy
	if strings.TrimSpace(policy.Coordinate) == "" {
		policy = l.PolicyReferences[repository]
	}
	if strings.TrimSpace(policy.Coordinate) == "" || strings.TrimSpace(policy.EventID) == "" {
		return nil, fmt.Errorf("policy reference is required for repository %s", repository)
	}
	var basis materializer.ReplayBasis
	if err := json.Unmarshal(stored.ReplayBasisJSON, &basis); err != nil {
		return nil, fmt.Errorf("decode exact replay basis: %w", err)
	}
	if replayBasisContainsImport(basis, request.Import) {
		return &MutationBundle{BundleID: stableMutationID("bundle", request.CommandID, repository, id), Repository: repository,
			ResourceKind: ResourceKindTask, ResourceID: id, TaskID: id, Unchanged: true,
			CompatibilityRevision: current.EventID, ResultIssue: cloneIssue(current.Issue)}, nil
	}
	fold, err := stored.Restore()
	if err != nil {
		return nil, err
	}
	currentCheckpoint, err := fold.Snapshot()
	if err != nil {
		return nil, err
	}
	expectedCount := int32(0)
	if currentCheckpoint.Task.CommentCount != nil {
		expectedCount = *currentCheckpoint.Task.CommentCount
	}
	switch request.Payload.Action {
	case protocol.CommentActionCreate:
		if request.Payload.Mode == protocol.CommentModeComment {
			expectedCount++
		}
	case protocol.CommentActionDelete:
		if target, ok := fold.Comment(request.Payload.CommentID); ok && !target.Deleted {
			expectedCount--
		}
	}
	at := nextTaskReplaceableTime(request.At, current)
	checkpointTime := time.Unix(int64(stored.CheckpointEvent.CreatedAt), 0).UTC()
	if at.Unix() <= checkpointTime.Unix() {
		at = time.Unix(checkpointTime.Unix()+1, 0).UTC()
	}
	request.Repository, request.TaskID, request.Policy, request.At = repository, id, policy, at
	authorization := cloneBundleAuthorization(l.MigrationAuthorization)
	capabilities := authorization.Capabilities[:0]
	for _, capability := range authorization.Capabilities {
		if capability != materializer.CapabilityCommentModeration {
			capabilities = append(capabilities, capability)
		}
	}
	if request.ModeratorOverride {
		capabilities = append(capabilities, materializer.CapabilityCommentModeration)
	}
	authorization.Capabilities = cleanAuthorityCapabilities(capabilities)
	bundle, err := PlanCommentMutation(ctx, CommentMutationPlanRequest{
		Mutation: request, Config: l.MaterializerConfig, Signer: l.Signer,
		Authorization: authorization, CurrentCheckpointEvent: &stored.CheckpointEvent,
		CurrentCheckpointAuthorization: stored.CheckpointAuthorization, ReplayBasis: &basis,
	})
	if err != nil {
		return nil, err
	}
	if err := assertCommentV2ShadowEquivalent(current.Issue, bundle, expectedCount); err != nil {
		return nil, err
	}
	return cloneMutationBundle(bundle), nil
}

// PrepareCommentMutationFromBundle advances a transient signed import plan
// without writing the planned task/checkpoint into canonical state. It is used
// only by beads/import-plan so a new task and its comments can be fully
// preflighted before the first durable mutation.
func (l *RelayLedger) PrepareCommentMutationFromBundle(ctx context.Context, request CommentMutationRequest, base *MutationBundle) (*MutationBundle, error) {
	if base == nil || base.CheckpointEvent == nil || base.CompatibilityEvent == nil || base.ResultIssue == nil {
		return nil, fmt.Errorf("planned comment base is incomplete")
	}
	id := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if id == "" || id != base.TaskID || strings.TrimSpace(request.BaseEventID) != base.CompatibilityEvent.ID.Hex() {
		return nil, &ConflictError{Resource: "task", Reason: "stale_import_plan", ExpectedEventID: request.BaseEventID, ActualEventID: base.CompatibilityEvent.ID.Hex()}
	}
	policy := request.Policy
	if strings.TrimSpace(policy.Coordinate) == "" {
		policy = l.PolicyReferences[base.Repository]
	}
	if strings.TrimSpace(policy.Coordinate) == "" || strings.TrimSpace(policy.EventID) == "" {
		return nil, fmt.Errorf("policy reference is required for repository %s", base.Repository)
	}
	at := request.At.UTC()
	checkpointTime := time.Unix(int64(base.CheckpointEvent.CreatedAt), 0).UTC()
	if at.Unix() <= checkpointTime.Unix() {
		at = time.Unix(checkpointTime.Unix()+1, 0).UTC()
	}
	request.Repository, request.TaskID, request.Policy, request.At = base.Repository, id, policy, at
	if replayBasisContainsImport(base.ResultReplayBasis, request.Import) {
		return &MutationBundle{BundleID: stableMutationID("bundle", request.CommandID, base.Repository, id), Repository: base.Repository,
			ResourceKind: ResourceKindTask, ResourceID: id, TaskID: id, Unchanged: true,
			CompatibilityRevision: base.CompatibilityEvent.ID.Hex(), ResultIssue: cloneIssue(base.ResultIssue)}, nil
	}
	authorization := cloneBundleAuthorization(l.MigrationAuthorization)
	bundle, err := PlanCommentMutation(ctx, CommentMutationPlanRequest{
		Mutation: request, Config: l.MaterializerConfig, Signer: l.Signer, Authorization: authorization,
		CurrentCheckpointEvent: base.CheckpointEvent, CurrentCheckpointAuthorization: authorization,
		ReplayBasis: &base.ResultReplayBasis,
	})
	if err != nil {
		return nil, err
	}
	expectedCount := int32(0)
	if base.ResultCheckpoint.Task.CommentCount != nil {
		expectedCount = *base.ResultCheckpoint.Task.CommentCount
	}
	if request.Payload.Action == protocol.CommentActionCreate && request.Payload.Mode == protocol.CommentModeComment {
		expectedCount++
	}
	if err := assertCommentV2ShadowEquivalent(base.ResultIssue, bundle, expectedCount); err != nil {
		return nil, err
	}
	return cloneMutationBundle(bundle), nil
}

func replayBasisContainsImport(basis materializer.ReplayBasis, metadata *protocol.ImportMetadata) bool {
	if metadata == nil {
		return false
	}
	for _, node := range basis.Nodes {
		candidate := node.Context.Operation.Import
		if candidate != nil && candidate.BatchID == metadata.BatchID && candidate.Source == metadata.Source && candidate.SourceID == metadata.SourceID {
			return true
		}
	}
	return false
}

func cleanAuthorityCapabilities(input []materializer.AuthorityCapability) []materializer.AuthorityCapability {
	seen := make(map[materializer.AuthorityCapability]struct{}, len(input))
	output := make([]materializer.AuthorityCapability, 0, len(input))
	for _, capability := range input {
		if _, ok := seen[capability]; ok {
			continue
		}
		seen[capability] = struct{}{}
		output = append(output, capability)
	}
	sort.Slice(output, func(i, j int) bool { return output[i] < output[j] })
	return output
}

// PrepareTaskMutation holds the existing task lock while deriving the legacy
// callback result and the complete signed V3/V2 publication plan. It performs no
// publication and no materializer-state write.
func (l *RelayLedger) PrepareTaskMutation(ctx context.Context, request TaskMutationRequest, mutate TaskMutation) (*MutationBundle, error) {
	id := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if id == "" || mutate == nil {
		return nil, fmt.Errorf("task id and mutation are required")
	}
	if l.MaterializerState == nil {
		return nil, fmt.Errorf("materializer state repository is required")
	}
	if strings.TrimSpace(l.MaterializerConfig.ProtocolVersion) == "" || strings.TrimSpace(l.MaterializerConfig.MaterializerVersion) == "" {
		return nil, fmt.Errorf("materializer protocol and implementation versions are required")
	}
	if l.Signer == nil {
		return nil, fmt.Errorf("signer is required")
	}
	lock := relayMutationLock(strings.ToLower(strings.TrimSpace(l.CanonicalAuthor)) + "|task|" + id)
	lock.Lock()
	defer lock.Unlock()
	return l.prepareTaskMutationLocked(ctx, request, mutate)
}

// PrepareTaskCompensation derives and signs a closed inverse plan while holding
// the same resource lock and exact-state CAS boundary used by ordinary task
// mutations. The caller supplies identities and a digest, never raw operations.
func (l *RelayLedger) PrepareTaskCompensation(ctx context.Context, request TaskCompensationRequest) (*MutationBundle, TaskCompensationAnalysis, error) {
	id := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if id == "" || strings.TrimSpace(request.Repository) == "" || strings.TrimSpace(request.OriginalBatchID) == "" || strings.TrimSpace(request.RevertBatchID) == "" {
		return nil, TaskCompensationAnalysis{}, fmt.Errorf("task and batch compensation identities are required")
	}
	if l.MaterializerState == nil || l.Signer == nil {
		return nil, TaskCompensationAnalysis{}, fmt.Errorf("materializer state repository and signer are required")
	}
	lock := relayMutationLock(strings.ToLower(strings.TrimSpace(l.CanonicalAuthor)) + "|task|" + id)
	lock.Lock()
	defer lock.Unlock()
	current, err := l.getTaskRecord(ctx, id)
	if err != nil {
		return nil, TaskCompensationAnalysis{}, err
	}
	if current == nil {
		return nil, TaskCompensationAnalysis{}, &ConflictError{Resource: "task:" + id, Reason: string(ReasonResourceMissing)}
	}
	if err := checkTaskBase(current, request.ExpectedBaseEventID); err != nil {
		return nil, TaskCompensationAnalysis{}, err
	}
	stored, err := l.MaterializerState.Load(ctx, request.Repository, id)
	if err != nil {
		return nil, TaskCompensationAnalysis{}, err
	}
	if stored == nil || len(stored.ReplayBasisJSON) == 0 {
		return nil, TaskCompensationAnalysis{}, &ConflictError{Resource: "task:" + id, Reason: string(ReasonMissingExactBasis)}
	}
	if stored.CompatibilityEventID != "" && current.EventID != stored.CompatibilityEventID {
		return nil, TaskCompensationAnalysis{}, &ConflictError{Resource: "task:" + id, Reason: string(ReasonStaleProjection), ExpectedEventID: stored.CompatibilityEventID, ActualEventID: current.EventID}
	}
	var basis materializer.ReplayBasis
	if err := json.Unmarshal(stored.ReplayBasisJSON, &basis); err != nil {
		return nil, TaskCompensationAnalysis{}, fmt.Errorf("decode exact compensation replay basis: %w", err)
	}
	policy := request.Policy
	if policy.Coordinate == "" {
		policy = l.PolicyReferences[request.Repository]
	}
	if policy.Coordinate == "" || policy.EventID == "" {
		return nil, TaskCompensationAnalysis{}, fmt.Errorf("policy reference is required for repository %s", request.Repository)
	}
	at := nextTaskReplaceableTime(request.At, current)
	checkpointTime := time.Unix(int64(stored.CheckpointEvent.CreatedAt), 0).UTC()
	if at.Unix() <= checkpointTime.Unix() {
		at = time.Unix(checkpointTime.Unix()+1, 0).UTC()
	}
	bundle, analysis, err := PlanTaskCompensation(ctx, TaskCompensationPlanRequest{
		CommandID: request.CommandID, Repository: request.Repository, TaskID: id,
		OriginalBatchID: request.OriginalBatchID, RevertBatchID: request.RevertBatchID,
		ExpectedPlanDigest: request.ExpectedPlanDigest, At: at, Policy: policy,
		Config: l.MaterializerConfig, Signer: l.Signer, Authorization: l.MigrationAuthorization,
		CurrentCheckpointEvent: &stored.CheckpointEvent, CurrentCheckpointAuthorization: stored.CheckpointAuthorization, ReplayBasis: basis,
	})
	if err != nil || bundle == nil || bundle.Unchanged {
		return bundle, analysis, err
	}
	for _, operation := range bundle.Operations {
		var body protocol.Operation
		if json.Unmarshal([]byte(operation.Event.Content), &body) == nil && body.Op == protocol.OpDeleteSoft && current.event != nil {
			tombstone, buildErr := nip34.BuildTaskTombstone(current.event, request.Repository, l.CanonicalAuthor, at)
			if buildErr != nil {
				return nil, analysis, buildErr
			}
			if signErr := l.Signer.SignEvent(ctx, tombstone); signErr != nil {
				return nil, analysis, fmt.Errorf("sign revert legacy delete tombstone: %w", signErr)
			}
			bundle.AuxiliaryEvents = append(bundle.AuxiliaryEvents, BundleEvent{Stage: BundleStageLegacyDelete, Ordinal: len(bundle.AuxiliaryEvents), Event: cloneBundleEvent(*tombstone)})
			break
		}
	}
	return cloneMutationBundle(bundle), analysis, nil
}

// prepareTaskMutationLocked derives one immutable plan while the caller holds
// the task's relay mutation lock. Linked mutations hold both task locks before
// entering this helper so neither validated base can change during planning.
func (l *RelayLedger) prepareTaskMutationLocked(ctx context.Context, request TaskMutationRequest, mutate TaskMutation) (*MutationBundle, error) {
	id := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	current, err := l.getTaskRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	if expected := strings.TrimSpace(request.ExpectedBaseEventID); expected != "" {
		actual := ""
		if current != nil {
			actual = current.EventID
		}
		if actual != expected {
			return nil, &ConflictError{Resource: "task:" + id, Reason: "stale_import_base", ExpectedEventID: expected, ActualEventID: actual}
		}
	}
	decision, err := mutate(cloneTaskRecord(current))
	if err != nil {
		return nil, err
	}
	decision.ProtocolDelta, err = normalizeTaskProtocolDelta(decision.ProtocolDelta)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" && current != nil && current.Issue != nil {
		repository = strings.TrimSpace(current.Issue.GetMetadata().GetCustom()["nip34.repo_addr"])
	}
	if repository == "" {
		return nil, fmt.Errorf("task repository is required")
	}
	policy := request.Policy
	if strings.TrimSpace(policy.Coordinate) == "" {
		policy = l.PolicyReferences[repository]
	}
	if strings.TrimSpace(policy.Coordinate) == "" || strings.TrimSpace(policy.EventID) == "" {
		return nil, fmt.Errorf("policy reference is required for repository %s", repository)
	}
	if decision.Unchanged && decision.ProtocolDelta == nil && (request.ExplicitDependencyDelta == nil || request.ExplicitDependencyDelta.Empty()) {
		// Preserve legacy no-op semantics exactly: retries keep the current V2
		// revision and do not manufacture a migration-only publication.
		return &MutationBundle{BundleID: stableMutationID("bundle", request.CommandID, repository, id), Repository: repository, TaskID: id, Unchanged: true}, nil
	}
	desired := cloneIssue(decision.Issue)
	if desired == nil && current != nil {
		desired = cloneIssue(current.Issue)
	}
	if decision.Delete {
		if current == nil || current.Issue == nil {
			return &MutationBundle{BundleID: stableMutationID("bundle", request.CommandID, repository, id), Repository: repository, TaskID: id, Unchanged: true}, nil
		}
		desired = cloneIssue(current.Issue)
	}
	if desired == nil || desired.Id != id {
		return nil, fmt.Errorf("task mutation returned invalid state")
	}
	if desired.Repository == "" {
		desired.Repository = repository
	}

	var stored *StoredMaterializerState
	stored, err = l.MaterializerState.Load(ctx, repository, id)
	if err != nil && !errors.Is(err, ErrMaterializerStateNotFound) {
		return nil, err
	}
	if errors.Is(err, ErrMaterializerStateNotFound) {
		stored = nil
	}
	if stored != nil && stored.CompatibilityEventID != "" && current != nil && current.EventID != stored.CompatibilityEventID {
		return nil, fmt.Errorf("local materializer state is stale relative to compatibility event %s", current.EventID)
	}
	// In v3-authoritative mode the V3 checkpoint is the sole read/write authority.
	// A task that exists in V2 but has no V3 checkpoint must be refused rather
	// than prepared against its V2 base -- otherwise a mutation would read and
	// rewrite V2 state the mode is meant to have retired. Fail-closed and typed so
	// a caller (and a later routing handler) can tell it apart from a not-found or
	// a generic failure. A genuine create (no V2 record either) has no base to
	// fall back to and is unaffected.
	if l.V3Authoritative && stored == nil && current != nil && current.Issue != nil {
		return nil, &V3AuthorityFallbackError{Resource: "task:" + id, Reason: "no_v3_checkpoint"}
	}
	var currentV3 protocol.TaskStateV3
	expectedFrontierDigest := ""
	if stored != nil {
		fold, restoreErr := stored.Restore()
		if restoreErr != nil {
			return nil, restoreErr
		}
		checkpoint, snapshotErr := fold.Snapshot()
		if snapshotErr != nil {
			return nil, snapshotErr
		}
		currentV3 = checkpoint.Task
		expectedFrontierDigest = checkpoint.FrontierDigest
	}
	// The optional strict-V3 base. base_event_id is normally the compatibility
	// revision, which is deliberately blind to V3-only state, so a caller that
	// writes a V3-only field has no working compare-and-set without this: two
	// writers holding the same compatibility revision would both be admitted
	// and the later would discard the earlier as a last-writer-wins register,
	// producing no conflict record because it causally descends from it.
	//
	// It is checked here rather than beside checkTaskBase because this is where
	// the coordinator's own current frontier is already in hand, and it is
	// still inside the task's relay mutation lock and ahead of every signature,
	// so a refusal publishes nothing. Absent the parameter nothing changes,
	// which is what keeps V2 clients working unmodified.
	//
	// A task with no checkpoint has no frontier to cite; a caller that cites
	// one anyway is refused rather than admitted, because the alternative is to
	// silently drop the only protection it asked for.
	if expected := strings.TrimSpace(request.ExpectedFrontierDigest); expected != "" && expected != expectedFrontierDigest {
		return nil, &ConflictError{
			Resource: "task:" + id, Reason: "stale_frontier",
			ExpectedEventID: expected, ActualEventID: expectedFrontierDigest,
		}
	}
	at := nextTaskReplaceableTime(request.At, current)
	if stored != nil {
		checkpointTime := time.Unix(int64(stored.CheckpointEvent.CreatedAt), 0).UTC()
		if at.Unix() <= checkpointTime.Unix() {
			at = time.Unix(checkpointTime.Unix()+1, 0).UTC()
		}
	}
	if stored == nil && current != nil && current.Issue != nil {
		alignLegacySeedCompatibility(desired)
	}
	alignRichLifecycleV2Projection(desired, decision.ProtocolDelta, at)
	// A document that arrived with edge provenance -- an import carries the
	// exporting repository's -- claims something the operation this
	// coordinator is about to sign will not record.
	alignDependencyCompatibilityProvenance(desired, currentV3.Dependencies, l.CanonicalAuthor, at)
	// The same is true of comments, which a task mutation cannot create at
	// all: the count and the bodies an imported document carries describe the
	// exporting repository's comment stream, not this one's.
	alignCommentCompatibilityProjection(desired, currentV3)
	legacyDelta, err := legacyDependencyDelta(request.CommandID, id, currentV3.Dependencies, desired.Dependencies)
	if err != nil {
		return nil, err
	}
	combinedDelta, err := mergeDependencyDeltas(id, request.CommandID, legacyDelta, request.ExplicitDependencyDelta)
	if err != nil {
		return nil, err
	}
	if request.ExplicitDependencyDelta != nil {
		desired, err = applyExplicitDependencyCompatibility(desired, currentV3.Dependencies, *request.ExplicitDependencyDelta, l.CanonicalAuthor, at)
		if err != nil {
			return nil, err
		}
		// Dependency operations do not mutate the V3 updated_at scalar. Keep the
		// compatibility document bound to that same protocol-native state.
		if current != nil && current.Issue != nil {
			desired.Updated = cloneIssue(current.Issue).Updated
		}
	}
	var validated *dependency.ValidatedDelta
	if !combinedDelta.Empty() {
		if l.DependencyValidator == nil {
			return nil, &ConflictError{Resource: "dependency", Reason: "dependency_policy_unresolved"}
		}
		proof, validateErr := l.DependencyValidator.ValidateMutation(ctx, dependency.MutationRequest{
			Repository: repository, SourceTaskID: id, CommandID: request.CommandID,
			ExpectedFrontierDigest: expectedFrontierDigest, Delta: combinedDelta,
		})
		if validateErr != nil {
			return nil, dependencyConflict(validateErr)
		}
		validated = &proof
	}
	// Workflow enforcement runs here, at the last point where the exact current
	// state, the complete requested batch, and the caller's proven authority are
	// all in hand and nothing has been signed yet. A refusal publishes nothing.
	outcome, enforcedDelta, err := l.enforceWorkflow(ctx, request, repository, policy, currentV3, desired, decision.ProtocolDelta, at)
	if err != nil {
		return nil, err
	}
	decision.ProtocolDelta = enforcedDelta
	intent := TaskMutationIntent{
		CommandID: request.CommandID, Repository: repository, Desired: desired,
		ProtocolDelta: cloneTaskProtocolDelta(decision.ProtocolDelta), Policy: policy, At: at,
		Delete: decision.Delete, DeleteReason: request.DeleteReason, Import: cloneImportMetadata(request.Import),
		Workflow: outcome.Coordinate, WorkflowEventID: outcome.EventID, GrantReference: request.GrantReference,
	}
	if validated != nil {
		intent.DependencyDelta = &validated.Delta
		intent.DependencySnapshotToken = validated.SnapshotToken
		intent.DependencyPolicyRevision = validated.PolicyRevision
	}
	if intent.Import == nil && stored == nil && current != nil {
		intent.Import = &protocol.ImportMetadata{BatchID: stableMutationID("legacy-import", request.CommandID, current.EventID), Source: "kind-30900", SourceID: current.EventID}
	}
	planRequest := TaskMutationPlanRequest{Intent: intent, Config: l.MaterializerConfig, Signer: l.Signer, Authorization: l.MigrationAuthorization}
	if stored != nil {
		var basis materializer.ReplayBasis
		if err := json.Unmarshal(stored.ReplayBasisJSON, &basis); err != nil {
			return nil, fmt.Errorf("decode exact replay basis: %w", err)
		}
		planRequest.Intent.ReplayBasis = &basis
		planRequest.CurrentCheckpointEvent = &stored.CheckpointEvent
		planRequest.CurrentCheckpointAuthorization = stored.CheckpointAuthorization
	}
	bundle, err := PlanTaskMutation(ctx, planRequest)
	if err != nil {
		return nil, err
	}
	if !decision.Delete {
		if err := assertV2ShadowEquivalent(desired, bundle); err != nil {
			return nil, err
		}
	} else if bundle.CompatibilityEvent != nil {
		if _, err := nip34.ParseTaskStateEvent(bundle.CompatibilityEvent); err != nil {
			return nil, fmt.Errorf("parse delete compatibility projection: %w", err)
		}
	}
	ordinal := 0
	if decision.Delete && current != nil && current.event != nil {
		tombstone, err := nip34.BuildTaskTombstone(current.event, repository, l.CanonicalAuthor, at)
		if err != nil {
			return nil, err
		}
		if err := l.Signer.SignEvent(ctx, tombstone); err != nil {
			return nil, fmt.Errorf("sign legacy delete tombstone: %w", err)
		}
		bundle.AuxiliaryEvents = append(bundle.AuxiliaryEvents, BundleEvent{Stage: BundleStageLegacyDelete, Ordinal: ordinal, Event: cloneBundleEvent(*tombstone)})
		ordinal++
	}
	if !decision.Delete && l.SyncNIP34Status && bundle.ResultIssue != nil {
		if err := l.authorizeNIP34Writeback(ctx, bundle.ResultIssue); err != nil {
			return nil, err
		}
		if status := nip34.BuildNIP34IssueStatusEvent(bundle.ResultIssue, at); status != nil {
			if err := l.Signer.SignEvent(ctx, status); err != nil {
				return nil, fmt.Errorf("sign NIP-34 status writeback: %w", err)
			}
			bundle.AuxiliaryEvents = append(bundle.AuxiliaryEvents, BundleEvent{Stage: BundleStageNIP34Writeback, Ordinal: ordinal, Event: cloneBundleEvent(*status)})
		}
	}
	return cloneMutationBundle(bundle), nil
}

func alignLegacySeedCompatibility(issue *beadspb.Issue) {
	if issue == nil {
		return
	}
	truncate := func(value **timestamppb.Timestamp) {
		if *value != nil {
			*value = timestamppb.New(time.Unix((*value).AsTime().Unix(), 0).UTC())
		}
	}
	for _, value := range []**timestamppb.Timestamp{
		&issue.Created, &issue.Updated, &issue.StartedAt, &issue.ClaimedAt,
		&issue.BlockedAt, &issue.ReviewedAt, &issue.ClosedAt,
	} {
		truncate(value)
	}
	for _, execution := range issue.ExecutionAttempts {
		if execution != nil {
			truncate(&execution.StartedAt)
			truncate(&execution.EndedAt)
		}
	}
	sort.SliceStable(issue.ExecutionAttempts, func(i, j int) bool {
		if issue.ExecutionAttempts[i] == nil {
			return false
		}
		if issue.ExecutionAttempts[j] == nil {
			return true
		}
		return issue.ExecutionAttempts[i].Id < issue.ExecutionAttempts[j].Id
	})
	for _, session := range issue.AgentSessions {
		if session != nil {
			truncate(&session.StartedAt)
			truncate(&session.EndedAt)
		}
	}
	sort.SliceStable(issue.AgentSessions, func(i, j int) bool {
		if issue.AgentSessions[i] == nil {
			return false
		}
		if issue.AgentSessions[j] == nil {
			return true
		}
		return issue.AgentSessions[i].Id < issue.AgentSessions[j].Id
	})
	for _, checkpoint := range issue.Checkpoints {
		if checkpoint != nil {
			truncate(&checkpoint.CreatedAt)
		}
	}
	sort.SliceStable(issue.Checkpoints, func(i, j int) bool {
		if issue.Checkpoints[i] == nil {
			return false
		}
		if issue.Checkpoints[j] == nil {
			return true
		}
		return issue.Checkpoints[i].Id < issue.Checkpoints[j].Id
	})
	sort.Strings(issue.Labels)
	issue.Labels = compactStrings(issue.Labels)
	sort.Strings(issue.Commits)
	issue.Commits = compactStrings(issue.Commits)
	sort.Strings(issue.PullRequests)
	issue.PullRequests = compactStrings(issue.PullRequests)
}

func compactStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	output := values[:0]
	for _, value := range values {
		if len(output) == 0 || output[len(output)-1] != value {
			output = append(output, value)
		}
	}
	return output
}

func alignRichLifecycleV2Projection(issue *beadspb.Issue, delta *TaskProtocolDelta, at time.Time) {
	if issue == nil || delta == nil || delta.Lifecycle == nil {
		return
	}
	lifecycle := delta.Lifecycle
	switch lifecycle.Action {
	case materializer.LifecycleActionSupersede, materializer.LifecycleActionDuplicateMerge:
		issue.Status = beadspb.Status_STATUS_CLOSED
		issue.ClosedAt = timestamppb.New(at)
		issue.CloseReason = lifecycle.Reason
	}
}

// PrepareQueueMutation returns one signed auxiliary-only plan. Queue state has
// no V3 materializer, but journal persistence still makes its exact signed
// replaceable event recoverable.
func (l *RelayLedger) PrepareQueueMutation(ctx context.Context, request QueueMutationRequest, mutate QueueMutation) (*MutationBundle, error) {
	repository, queue := strings.TrimSpace(request.Repository), queueName(request.Queue)
	if repository == "" || mutate == nil {
		return nil, fmt.Errorf("repo addr and queue mutation are required")
	}
	if l.Signer == nil {
		return nil, fmt.Errorf("signer is required")
	}
	lock := relayMutationLock(strings.ToLower(strings.TrimSpace(l.CanonicalAuthor)) + "|queue|" + repository + "|" + queue)
	lock.Lock()
	defer lock.Unlock()
	current, err := l.GetQueue(ctx, repository, queue)
	if err != nil {
		return nil, err
	}
	decision, err := mutate(cloneQueueRecord(current))
	if err != nil {
		return nil, err
	}
	bundle := &MutationBundle{BundleID: stableMutationID("bundle", request.CommandID, repository, "queue:"+queue), Repository: repository, TaskID: "queue:" + queue, Unchanged: decision.Unchanged}
	if decision.Unchanged {
		return bundle, nil
	}
	if decision.Queue == nil {
		return nil, fmt.Errorf("queue mutation returned invalid state")
	}
	reservations := make([]nip34.QueueReservation, 0, len(decision.Queue.Leases))
	for _, lease := range decision.Queue.Leases {
		reservations = append(reservations, nip34.QueueReservation{TaskID: lease.TaskID, Worker: lease.Worker, LeaseID: lease.LeaseID, ExpiresAt: lease.ExpiresAt})
	}
	at := nextQueueReplaceableTime(request.At, current)
	event := nip34.BuildQueueCollectionEventWithReservations(repository, queue, decision.Queue.TaskIDs, reservations, l.CanonicalAuthor, at)
	if err := l.Signer.SignEvent(ctx, event); err != nil {
		return nil, fmt.Errorf("sign queue projection: %w", err)
	}
	bundle.AuxiliaryEvents = []BundleEvent{{Stage: BundleStageQueueProjection, Ordinal: 0, Event: cloneBundleEvent(*event)}}
	return bundle, nil
}

// PrepareClaimMutation derives the task claim and optional queue reservation
// from one locked resource snapshot. Lock order is repository coordination,
// queue (when present), then selected task; callbacks never acquire locks.
func (l *RelayLedger) PrepareClaimMutation(ctx context.Context, request ClaimMutationRequest, mutate ClaimMutation) (*MutationBundle, error) {
	repository := strings.TrimSpace(request.Repository)
	queue := ""
	if strings.TrimSpace(request.Queue) != "" {
		queue = queueName(request.Queue)
	}
	taskID := strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:")
	if repository == "" || strings.TrimSpace(request.Worker) == "" || strings.TrimSpace(request.CommandEventID) == "" || mutate == nil {
		return nil, fmt.Errorf("claim repository, worker, command event ID, and mutation are required")
	}
	if request.At.IsZero() || request.RequestedDuration <= 0 {
		return nil, fmt.Errorf("claim timestamp and positive duration are required")
	}
	if queue == "" && taskID == "" {
		return nil, fmt.Errorf("direct claim task ID or claim-next queue is required")
	}
	if l.MaterializerState == nil {
		return nil, fmt.Errorf("materializer state repository is required")
	}
	if l.Signer == nil {
		return nil, fmt.Errorf("signer is required")
	}
	author := strings.ToLower(strings.TrimSpace(l.CanonicalAuthor))
	repositoryLock := relayMutationLock(author + "|coordination|" + repository)
	repositoryLock.Lock()
	defer repositoryLock.Unlock()

	var queueLock *sync.Mutex
	var currentQueue *QueueRecord
	if queue != "" {
		queueLock = relayMutationLock(author + "|queue|" + repository + "|" + queue)
		queueLock.Lock()
		defer queueLock.Unlock()
		var err error
		currentQueue, err = l.GetQueue(ctx, repository, queue)
		if err != nil {
			return nil, err
		}
		if currentQueue == nil {
			return nil, &ConflictError{Resource: "queue", Reason: "queue_not_found"}
		}
		planningQueue := cloneQueueRecord(currentQueue)
		planningQueue.Leases = activeQueueLeases(planningQueue, request.At)
		for _, lease := range planningQueue.Leases {
			if lease.Worker == request.Worker {
				taskID = lease.TaskID
				break
			}
		}
		if taskID == "" {
			available := availableQueueIDs(planningQueue, request.At)
			if len(available) == 0 {
				return nil, &ConflictError{Resource: "queue", Reason: "no_available_task"}
			}
			taskID = available[0]
		}
		currentQueue = planningQueue
	}

	taskLock := relayMutationLock(author + "|task|" + taskID)
	taskLock.Lock()
	defer taskLock.Unlock()
	currentTask, err := l.getTaskRecord(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if currentTask == nil || currentTask.Issue == nil {
		return nil, &ConflictError{Resource: "task", Reason: "task_not_found"}
	}
	taskRepository := strings.TrimSpace(currentTask.Issue.Repository)
	if taskRepository == "" {
		taskRepository = strings.TrimSpace(currentTask.Issue.GetMetadata().GetCustom()["nip34.repo_addr"])
	}
	if taskRepository != "" && taskRepository != repository {
		return nil, &ConflictError{Resource: "task", Reason: "repository_mismatch"}
	}
	stored, err := l.MaterializerState.Load(ctx, repository, taskID)
	if err != nil {
		if errors.Is(err, ErrMaterializerStateNotFound) {
			return nil, fmt.Errorf("exact local materializer state is required for claim planning")
		}
		return nil, err
	}
	fold, err := stored.Restore()
	if err != nil {
		return nil, err
	}
	checkpoint, err := fold.Snapshot()
	if err != nil {
		return nil, err
	}
	var basis materializer.ReplayBasis
	if err := json.Unmarshal(stored.ReplayBasisJSON, &basis); err != nil {
		return nil, fmt.Errorf("decode exact claim replay basis: %w", err)
	}
	grant, foundGrant, err := coordination.CurrentClaimGrant(basis, checkpoint.Task)
	if err != nil {
		return nil, err
	}
	requests, err := coordination.EventualRequestsFromReplay(basis, request.RequestedDuration)
	if err != nil {
		return nil, err
	}
	resources := ClaimResources{
		Queue: currentQueue, Task: currentTask, StoredState: stored,
		Frontier: append([]string(nil), checkpoint.Frontier...), EventualRequests: requests,
		PendingBundleID: stableMutationID("bundle", request.CommandEventID, repository, taskID),
	}
	if foundGrant {
		resources.ActiveGrant = &grant
	}
	result, err := mutate(cloneClaimResources(resources))
	if err != nil {
		return nil, err
	}
	if result.Bundle == nil || result.Bundle.Repository != repository || result.Bundle.TaskID != taskID || result.Bundle.BundleID != resources.PendingBundleID {
		return nil, fmt.Errorf("claim mutation returned an invalid bundle")
	}
	if queue == "" && result.Queue != nil {
		return nil, fmt.Errorf("direct claim mutation returned queue state")
	}
	if queue != "" {
		if result.Queue != nil {
			if err := validateClaimQueueCoupling(result.Bundle, result.Queue, taskID); err != nil {
				return nil, err
			}
			reservations := make([]nip34.QueueReservation, 0, len(result.Queue.Leases))
			for _, lease := range result.Queue.Leases {
				reservations = append(reservations, nip34.QueueReservation{TaskID: lease.TaskID, Worker: lease.Worker, LeaseID: lease.LeaseID, ExpiresAt: lease.ExpiresAt})
			}
			at := nextQueueReplaceableTime(request.At, currentQueue)
			event := nip34.BuildQueueCollectionEventWithReservations(repository, queue, result.Queue.TaskIDs, reservations, l.CanonicalAuthor, at)
			if err := l.Signer.SignEvent(ctx, event); err != nil {
				return nil, fmt.Errorf("sign atomic claim queue projection: %w", err)
			}
			result.Bundle.AuxiliaryEvents = append(result.Bundle.AuxiliaryEvents, BundleEvent{
				Stage: BundleStageQueueProjection, Ordinal: len(result.Bundle.AuxiliaryEvents), Event: cloneBundleEvent(*event),
			})
		}
	}
	return cloneMutationBundle(result.Bundle), nil
}

func validateClaimQueueCoupling(bundle *MutationBundle, queue *QueueRecord, taskID string) error {
	if bundle == nil || queue == nil {
		return fmt.Errorf("claim bundle and queue state are required")
	}
	var grant *materializer.ClaimGrantPayload
	var release *materializer.ClaimReleasePayload
	for index := range bundle.Operations {
		operation, err := protocol.ValidateOperationEvent(&bundle.Operations[index].Event)
		if err != nil {
			return err
		}
		switch operation.Op {
		case protocol.OpClaimGrant:
			var payload materializer.ClaimGrantPayload
			if err := json.Unmarshal(operation.Value, &payload); err != nil {
				return err
			}
			grant = &payload
		case protocol.OpClaimRelease:
			var payload materializer.ClaimReleasePayload
			if err := json.Unmarshal(operation.Value, &payload); err != nil {
				return err
			}
			release = &payload
		}
	}
	if grant != nil {
		matches := 0
		for _, lease := range queue.Leases {
			if lease.TaskID == taskID && lease.Worker == grant.Worker && lease.LeaseID == grant.LeaseID && lease.ExpiresAt.Unix() == grant.ExpiresAt {
				matches++
			}
		}
		if matches != 1 {
			return fmt.Errorf("claim grant and queue reservation must describe the same single lease")
		}
		return nil
	}
	if release != nil {
		for _, lease := range queue.Leases {
			if lease.TaskID == taskID && lease.LeaseID == release.LeaseID {
				return fmt.Errorf("released claim lease remains reserved in queue")
			}
		}
		return nil
	}
	return fmt.Errorf("queue mutation requires a claim grant or release")
}

func (l *RelayLedger) authorizeNIP34Writeback(ctx context.Context, issue *beadspb.Issue) error {
	if l == nil || issue == nil {
		return fmt.Errorf("relay ledger and task are required")
	}
	repoAddr := strings.TrimSpace(issue.GetMetadata().GetCustom()["nip34.repo_addr"])
	if repoAddr == "" || strings.TrimSpace(issue.GetMetadata().GetCustom()["nostr.id"]) == "" {
		return nil
	}
	resolve := l.ResolveRepoAnnouncement
	if resolve == nil {
		resolve = nip34.ResolveRepositoryAnnouncement
	}
	repo, err := resolve(ctx, l.client(), cleanStrings(l.Relays), repoAddr)
	if err != nil {
		return err
	}
	if !nip34.IsTrustedMaintainer(repo, l.CanonicalAuthor) {
		return fmt.Errorf("canonical author %s is not a trusted maintainer for %s", l.CanonicalAuthor, repoAddr)
	}
	return nil
}

func (l *RelayLedger) GetQueue(ctx context.Context, repoAddr, queue string) (*QueueRecord, error) {
	repoAddr = strings.TrimSpace(repoAddr)
	if repoAddr == "" {
		return nil, fmt.Errorf("repo addr is required")
	}
	queue = queueName(queue)
	relays := cleanStrings(l.Relays)
	if len(relays) == 0 {
		return nil, fmt.Errorf("at least one relay is required")
	}
	author, err := gonostr.PubKeyFromHex(strings.TrimSpace(l.CanonicalAuthor))
	if err != nil {
		return nil, fmt.Errorf("canonical author is required")
	}
	f := gonostr.Filter{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindNamedList)}, Authors: []gonostr.PubKey{author}, Tags: gonostr.TagMap{"d": []string{queueIdentifier(repoAddr, queue)}, "a": []string{repoAddr}}, Limit: 20}
	events, err := l.client().Fetch(ctx, relays, f)
	if err != nil {
		return nil, err
	}
	var latest *gonostr.Event
	expectedD := queueIdentifier(repoAddr, queue)
	canonicalAuthor := strings.ToLower(strings.TrimSpace(l.CanonicalAuthor))
	for _, ev := range events {
		if ev == nil || ev.PubKey.Hex() != canonicalAuthor {
			continue
		}
		d, _ := nip34.TagD(ev)
		schema, _ := nip34.TagFirst(ev, "schema")
		if d != expectedD || schema != "cascadia.task-collection.v1" || !hasMarkedTag(ev, "a", repoAddr, "nip34-repo") {
			return nil, fmt.Errorf("relay returned malformed queue state")
		}
		if latest == nil || eventAfter(ev, latest) {
			latest = ev
		}
	}
	if latest == nil {
		return nil, nil
	}
	record := &QueueRecord{EventID: latest.ID.Hex(), CreatedAt: nip34.EventTime(latest)}
	prefix := nip34.Address(nip34.KindCanonicalState, canonicalAuthor, "task:")
	for _, tag := range latest.Tags {
		switch {
		case len(tag) >= 2 && tag[0] == "a" && strings.HasPrefix(tag[1], prefix):
			id := strings.TrimPrefix(tag[1], prefix)
			if id == "" {
				return nil, fmt.Errorf("relay returned malformed queue task coordinate")
			}
			record.TaskIDs = append(record.TaskIDs, id)
		case len(tag) == 5 && tag[0] == "lease":
			expiresAt, err := time.Parse(time.RFC3339Nano, tag[3])
			if err != nil || tag[1] == "" || tag[2] == "" || tag[4] == "" {
				return nil, fmt.Errorf("relay returned malformed queue lease")
			}
			record.Leases = append(record.Leases, QueueLease{TaskID: tag[1], Worker: tag[2], ExpiresAt: expiresAt, LeaseID: tag[4]})
		}
	}
	return record, nil
}

func (l *RelayLedger) MutateQueue(ctx context.Context, repoAddr, queue string, mutate QueueMutation) (*QueueRecord, error) {
	repoAddr, queue = strings.TrimSpace(repoAddr), queueName(queue)
	if repoAddr == "" || mutate == nil {
		return nil, fmt.Errorf("repo addr and queue mutation are required")
	}
	lock := relayMutationLock(strings.ToLower(strings.TrimSpace(l.CanonicalAuthor)) + "|queue|" + repoAddr + "|" + queue)
	lock.Lock()
	defer lock.Unlock()

	current, err := l.GetQueue(ctx, repoAddr, queue)
	if err != nil {
		return nil, err
	}
	decision, err := mutate(cloneQueueRecord(current))
	if err != nil {
		return nil, err
	}
	if decision.Unchanged {
		return cloneQueueRecord(current), nil
	}
	if decision.Queue == nil {
		return nil, fmt.Errorf("queue mutation returned invalid state")
	}
	reservations := make([]nip34.QueueReservation, 0, len(decision.Queue.Leases))
	for _, lease := range decision.Queue.Leases {
		reservations = append(reservations, nip34.QueueReservation{TaskID: lease.TaskID, Worker: lease.Worker, LeaseID: lease.LeaseID, ExpiresAt: lease.ExpiresAt})
	}
	now := nextQueueReplaceableTime(time.Now().UTC(), current)
	ev := nip34.BuildQueueCollectionEventWithReservations(repoAddr, queue, decision.Queue.TaskIDs, reservations, l.CanonicalAuthor, now)
	published, err := l.publishOne(ctx, ev)
	if err != nil {
		return nil, err
	}
	out := cloneQueueRecord(decision.Queue)
	out.EventID, out.CreatedAt = eventID(published), now
	return out, nil
}

func nextTaskReplaceableTime(now time.Time, current *TaskRecord) time.Time {
	now = now.UTC()
	if current != nil && now.Unix() <= current.CreatedAt.Unix() {
		return time.Unix(current.CreatedAt.Unix()+1, 0).UTC()
	}
	return now
}

func nextQueueReplaceableTime(now time.Time, current *QueueRecord) time.Time {
	now = now.UTC()
	if current != nil && now.Unix() <= current.CreatedAt.Unix() {
		return time.Unix(current.CreatedAt.Unix()+1, 0).UTC()
	}
	return now
}

func (l *RelayLedger) publishOne(ctx context.Context, ev *gonostr.Event) (*gonostr.Event, error) {
	return l.publishEvents(ctx, []*gonostr.Event{ev})
}

func publishResultError(results []nip34.RelayPublishResult, err error) error {
	return nip34.PublishResultError(results, err)
}

func (l *RelayLedger) publishEvents(ctx context.Context, events []*gonostr.Event) (*gonostr.Event, error) {
	if l.Signer == nil {
		return nil, fmt.Errorf("signer is required")
	}
	publisher := l.Publisher
	if publisher == nil {
		publisher = nip34.NewPublisher()
	}
	results, err := publisher.Publish(ctx, cleanStrings(l.Relays), l.Signer, events)
	if err != nil {
		return nil, err
	}
	succeeded := false
	for _, r := range results {
		if r.OK {
			succeeded = true
			break
		}
	}
	if !succeeded && len(results) > 0 {
		return nil, fmt.Errorf("publish to all relays failed")
	}
	if len(events) == 0 {
		return nil, nil
	}
	return events[0], nil
}

// PublishApprovalState builds, signs, and publishes the kind-30900
// approval-state projection for one Tier-2 approval coordinate. The event is
// authored by the coordinator canonical author, exactly as task-state
// projections are; the approver's detached signature travels inside the content
// payload and is never the event pubkey. No new signer plumbing is introduced:
// this uses l.Signer under l.CanonicalAuthor.
func (l *RelayLedger) PublishApprovalState(ctx context.Context, approval nip34.ApprovalState) (*gonostr.Event, error) {
	if l == nil {
		return nil, fmt.Errorf("relay ledger is required")
	}
	if l.Signer == nil {
		return nil, fmt.Errorf("signer is required")
	}
	lock := relayMutationLock("approval|" + strings.TrimSpace(approval.Method) + "|" + strings.TrimSpace(approval.PathsHash))
	lock.Lock()
	defer lock.Unlock()
	event, err := nip34.BuildApprovalStateEvent(approval, l.CanonicalAuthor, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if err := l.Signer.SignEvent(ctx, event); err != nil {
		return nil, fmt.Errorf("sign approval state: %w", err)
	}
	return l.publishOne(ctx, event)
}

func (l *RelayLedger) client() *nip34.Client {
	if l != nil && l.Client != nil {
		return l.Client
	}
	return nip34.NewClient()
}

type serveSubscriber func(ctx context.Context, relays []string, filter gonostr.Filter) <-chan gonostr.RelayEvent

type serveBackfill func(ctx context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error)

type serveUnwrapper func(ctx context.Context, signer casnostr.Signer, outer *gonostr.Event) (*gonostr.Event, error)

type serveWrapper func(ctx context.Context, signer casnostr.Signer, recipientPubkey string, rumor *gonostr.Event) (*gonostr.Event, error)

type serveWrappedPublisher func(ctx context.Context, relays []string, outer *gonostr.Event) error

type serveErrorReporter func(stage string, err error, event *gonostr.Event)

type serveVerifier func(event *gonostr.Event) bool

const (
	DefaultSignerTimeout          = 12 * time.Second
	DefaultCommandProgressTimeout = 30 * time.Second
	startupRecoveryTimeout        = 2 * time.Minute
)

type ServeOptions struct {
	SignerTimeout          time.Duration
	CommandProgressTimeout time.Duration
	Relays                 []string
	RepoAddrs              []string
	Signer                 nip34.Signer
	PubKey                 string
	SyncNIP34Status        bool
	QualityProject         string
	QualityAuthors         []string
	ObservabilityAddr      string
	// ObservabilityAllowExternal acknowledges a non-loopback metrics endpoint.
	// It is an explicit opt-in rather than a default because the endpoint
	// describes a repository's operational shape to anyone who can reach it.
	ObservabilityAllowExternal bool
	OutboxCriticalThreshold    int
	Authorization              AuthorizationConfig
	Audit                      AuthzAuditSink
	Publication                nip34.ReliablePublisherOptions
	CommandJournalPath         string
	CommandRetention           time.Duration
	DualWrite                  DualWriteConfig
	RepositoryPolicyResolver   coordination.RepositoryPolicyResolver
	PolicyRelays               []string
	PolicyCacheDuration        time.Duration
	CoordinationClock          func() time.Time
	ClaimCoordinator           ClaimCoordinatorService
	DependencyValidator        *dependency.Validator
	// DependencyPolicyPaths are the strict per-repository dependency policy
	// documents this coordinator validates edge mutations against. A
	// coordinator with none refuses every dependency mutation as
	// dependency_policy_unresolved, which is correct -- an edge admitted
	// without a policy would have been admitted by no rule at all -- but it is
	// also the only configuration the binary could previously be given.
	DependencyPolicyPaths []string
	HierarchyIndexPath    string
	HierarchyStore        indexstore.Store
	WispSweeper           *WispSweeper
	// TeamPolicyIndexPath opens a SQLite index for signed-grant authorization
	// when TeamPolicyStore is not supplied directly.
	TeamPolicyIndexPath string
	// TeamPolicyStore is the index signed-grant authorization resolves from.
	// It defaults to the hierarchy store, which is the same projection the
	// indexer writes, so authorization and projection cannot diverge.
	TeamPolicyStore indexstore.Store
	// TeamPolicyResolver overrides the resolver built from TeamPolicyStore.
	TeamPolicyResolver SignedPermissionResolver
	// SignedGrantRepositories bounds which repositories signed mode serves.
	SignedGrantRepositories []string
	// TeamAuthMaxSkew narrows the security clock-skew window. It is clamped to
	// the frozen protocol maximum; a larger value cannot be configured.
	TeamAuthMaxSkew time.Duration

	subscribe         serveSubscriber
	backfill          serveBackfill
	ledger            Ledger
	quality           QualityLookup
	now               func() time.Time
	unwrap            serveUnwrapper
	wrap              serveWrapper
	publishWrapped    serveWrappedPublisher
	responsePublisher EventPublisher
	reportError       serveErrorReporter
	verify            serveVerifier
	relayConnected    func(string) bool
}

func Serve(ctx context.Context, opts ServeOptions) error {
	if opts.SignerTimeout < 0 || opts.CommandProgressTimeout < 0 {
		return fmt.Errorf("signer and command progress timeouts must not be negative")
	}
	if opts.SignerTimeout == 0 {
		opts.SignerTimeout = DefaultSignerTimeout
	}
	if opts.CommandProgressTimeout == 0 {
		opts.CommandProgressTimeout = DefaultCommandProgressTimeout
	}
	remote, remoteSigner := opts.Signer.(*nip34.NIP46Signer)
	if remoteSigner {
		if strings.TrimSpace(opts.CommandJournalPath) == "" {
			return fmt.Errorf("remote signer serving requires a durable command journal")
		}
		opts.Signer = remote.WithOperationTimeout(opts.SignerTimeout)
	}
	legacyRelays := cleanStrings(opts.Relays)
	requiredRelays := cleanStrings(opts.Publication.RequiredRelays)
	if len(requiredRelays) == 0 {
		requiredRelays = legacyRelays
	}
	mirrorRelays := cleanStrings(opts.Publication.MirrorRelays)
	relays := cleanStrings(append(append(append([]string(nil), legacyRelays...), requiredRelays...), mirrorRelays...))
	if len(requiredRelays) == 0 {
		return fmt.Errorf("at least one relay is required")
	}
	repoAddrs := cleanStrings(opts.RepoAddrs)
	if err := opts.DualWrite.Validate(repoAddrs, opts.Publication.OutboxPath, opts.CommandJournalPath); err != nil {
		return err
	}
	if len(repoAddrs) == 0 && serveProductionMode() {
		return fmt.Errorf("at least one repo addr is required in production serve mode")
	}
	if opts.Signer == nil {
		return fmt.Errorf("signer is required")
	}
	if err := opts.Authorization.Validate(); err != nil {
		return fmt.Errorf("invalid caller ACL: %w", err)
	}
	qualityAuthors := cleanStrings(opts.QualityAuthors)
	qualityProject := strings.TrimSpace(opts.QualityProject)
	if len(qualityAuthors) > 0 {
		if _, _, err := trustedQualityAuthors(qualityAuthors); err != nil {
			return err
		}
		if qualityProject == "" {
			return fmt.Errorf("trusted quality authors require a quality project")
		}
	}
	if opts.Authorization.ClosePolicy.RequireQuality && len(qualityAuthors) == 0 {
		return fmt.Errorf("close policy requires at least one trusted quality author")
	}
	pubkey := strings.ToLower(strings.TrimSpace(opts.PubKey))
	if provider, ok := opts.Signer.(nip34.PublicKeyProvider); ok {
		probe, cancelProbe := context.WithTimeout(ctx, opts.SignerTimeout)
		signerPubKey, err := provider.PublicKey(probe)
		cancelProbe()
		if err != nil {
			return err
		}
		signerPubKey = strings.ToLower(strings.TrimSpace(signerPubKey))
		if pubkey != "" && pubkey != signerPubKey {
			return fmt.Errorf("serve pubkey does not match signer pubkey")
		}
		pubkey = signerPubKey
	}
	if pubkey == "" {
		return fmt.Errorf("serve requires --pubkey when signer cannot provide one")
	}
	parsedPubKey, err := gonostr.PubKeyFromHex(pubkey)
	if err != nil {
		return fmt.Errorf("serve pubkey must be valid hex")
	}
	pubkey = parsedPubKey.Hex()
	contextSigner, err := contextVMSigner(opts.Signer)
	if err != nil {
		return err
	}
	logger := newServeLogger()
	observer := newServiceObserver(requiredRelays, opts.Publication.AckQuorum, opts.OutboxCriticalThreshold)
	observer.progressTimeout = opts.CommandProgressTimeout
	serveCtx, stopServe := context.WithCancel(ctx)
	ctx = serveCtx
	defer func() {
		stopServe()
		observer.wait()
	}()
	observer.startHeartbeat(ctx)
	observer.setCheck("signer_connected", true, "")
	if err := ValidateObservabilityListen(opts.ObservabilityAddr, opts.ObservabilityAllowExternal); err != nil {
		return err
	}
	stopObservability, err := startObservabilityHTTP(ctx, opts.ObservabilityAddr, observer, logger)
	if err != nil {
		return err
	}
	defer stopObservability()
	audit := opts.Audit
	if audit == nil {
		audit = NewJSONAuditSink(os.Stderr)
	}
	audit = observedAuditSink{next: audit, observer: observer}
	reportError := observer.errorReporter(logger)
	if opts.reportError != nil {
		reportError = func(stage string, err error, event *gonostr.Event) {
			observer.recordStage(stage)
			opts.reportError(stage, err, event)
		}
	}
	eventPublisher := EventPublisher(nip34.NewPublisher())
	var reliablePublisher *nip34.ReliablePublisher
	var outboxErrors <-chan error
	if strings.TrimSpace(opts.Publication.OutboxPath) != "" {
		publication := opts.Publication
		publication.RequiredRelays = requiredRelays
		publication.MirrorRelays = mirrorRelays
		reliablePublisher, err = nip34.NewReliablePublisher(publication)
		if err != nil {
			return fmt.Errorf("configure reliable relay publication: %w", err)
		}
		defer reliablePublisher.Close()
		eventPublisher = reliablePublisher
		errors := make(chan error, 1)
		outboxErrors = errors
		go func() {
			if err := reliablePublisher.Run(ctx); err != nil && ctx.Err() == nil {
				errors <- err
			}
		}()
	}
	eventPublisher = observedPublisher{next: eventPublisher, observer: observer}
	var materializerState MaterializerStateRepository
	if opts.DualWrite.engaged() {
		if reliablePublisher == nil {
			return fmt.Errorf("dual-write requires reliable ordered publication")
		}
		stateRepository, err := OpenJSONMaterializerStateRepository(opts.DualWrite.MaterializerStatePath)
		if err != nil {
			return fmt.Errorf("open materializer state: %w", err)
		}
		materializerState = stateRepository
	}
	hierarchyStore := opts.HierarchyStore
	if hierarchyStore == nil && strings.TrimSpace(opts.HierarchyIndexPath) != "" {
		hierarchyStore, err = sqlite.Open(ctx, strings.TrimSpace(opts.HierarchyIndexPath), sqlite.Options{})
		if err != nil {
			return fmt.Errorf("open hierarchy index: %w", err)
		}
		defer hierarchyStore.Close()
	}
	dependencyValidator := opts.DependencyValidator
	if dependencyValidator == nil && len(cleanStrings(opts.DependencyPolicyPaths)) != 0 {
		// The graph a mutation is validated against is the coordinator's own
		// indexed projection, the same one hierarchy validation reads. Without
		// it a policy could be loaded but never applied, so this fails at
		// startup rather than refusing every edge at run time.
		if hierarchyStore == nil {
			return fmt.Errorf("dependency policies require an indexed projection database")
		}
		provider, err := loadDependencyPolicies(opts.DependencyPolicyPaths, repoAddrs)
		if err != nil {
			return err
		}
		source := dependency.NewIndexStoreSource(hierarchyStore, provider)
		dependencyValidator = &dependency.Validator{Source: source, Policies: provider}
	}
	relayLedger := &RelayLedger{
		Relays: requiredRelays, Signer: opts.Signer, Publisher: eventPublisher, CanonicalAuthor: strings.ToLower(pubkey), SyncNIP34Status: opts.SyncNIP34Status,
		MaterializerState: materializerState, MaterializerConfig: opts.DualWrite.materializerConfig(), PolicyReferences: opts.DualWrite.PolicyReferences,
		MigrationAuthorization: opts.DualWrite.MigrationAuthorization,
		DependencyValidator:    dependencyValidator,
		V3Authoritative:        opts.DualWrite.v3Authoritative(),
	}
	var ledger Ledger = relayLedger
	if opts.ledger != nil {
		ledger = opts.ledger
	}
	var quality QualityLookup
	if len(qualityAuthors) > 0 {
		quality = &RelayQualitySource{Relays: requiredRelays, Project: qualityProject, Authors: qualityAuthors}
	}
	if opts.quality != nil {
		quality = opts.quality
	}
	handler := &Handler{Ledger: ledger, Quality: quality, RepoAddrs: repoAddrs, Recipient: pubkey, ACL: opts.Authorization.Callers, ClosePolicy: opts.Authorization.ClosePolicy, Audit: audit, DualWrite: &opts.DualWrite}
	handler.AuthorizationMode = opts.Authorization.ResolvedMode()
	handler.Overlay = opts.Authorization.Overlay
	handler.SignedRepositories = cleanStrings(opts.SignedGrantRepositories)
	if handler.AuthorizationMode == AuthorizationModeSignedGrants {
		teamPolicyStore := opts.TeamPolicyStore
		if teamPolicyStore == nil && strings.TrimSpace(opts.TeamPolicyIndexPath) != "" {
			teamPolicyStore, err = sqlite.OpenReadOnly(ctx, strings.TrimSpace(opts.TeamPolicyIndexPath), sqlite.Options{})
			if err != nil {
				return fmt.Errorf("open team policy index: %w", err)
			}
			defer teamPolicyStore.Close()
		}
		resolver, err := buildSignedPermissionResolver(opts, firstNonNilStore(teamPolicyStore, hierarchyStore))
		if err != nil {
			// Starting in signed mode without a resolver would leave every
			// request unresolved forever. Refusing at startup names the missing
			// configuration instead of degrading silently at runtime.
			return fmt.Errorf("signed-grant authorization: %w", err)
		}
		handler.SignedPermissions = resolver
		// Readiness reflects evidence, not configuration: a service configured
		// for signed grants but missing coverage must not report itself ready.
		observer.setAuthorizationReadiness(handler.AuthorizationReadiness(ctx))
	}
	if handler.AuthorizationMode != AuthorizationModeSignedGrants {
		observer.setAuthorizationReadiness(SignedAuthorizationReadiness{
			Mode: handler.AuthorizationMode, Ready: true, Repositories: []RepositoryEvidenceReadiness{},
		})
	}
	if hierarchyStore != nil {
		handler.Hierarchy = IndexStoreHierarchyCoordinator{Store: hierarchyStore}
		handler.EpicClose = IndexStoreEpicCloseService{Store: hierarchyStore}
		handler.FormulaMutations = &FormulaMutationPreparer{State: IndexstoreFormulaStateRepository{Store: hierarchyStore}}
		taskPreparer, _ := ledger.(PreparingLedger)
		moleculePreparer := &MoleculeMutationPreparer{
			State:          IndexstoreMoleculeStateRepository{Store: hierarchyStore},
			LifecycleState: IndexstoreMoleculeLifecycleStateRepository{Store: hierarchyStore}, Tasks: taskPreparer,
			Hierarchy: IndexStoreHierarchyCoordinator{Store: hierarchyStore}, DependencyValidator: dependencyValidator, Signer: opts.Signer,
			MaterializerConfig: opts.DualWrite.materializerConfig(), Authorization: opts.DualWrite.MigrationAuthorization,
		}
		handler.MoleculeMutations, handler.MoleculeLifecycle = moleculePreparer, moleculePreparer
		handler.GateMutations = &GateMutationPreparer{State: IndexstoreGateMutationStateRepository{Store: hierarchyStore}, Authorization: opts.DualWrite.MigrationAuthorization}
		handler.TeamPolicyMutations = &TeamPolicyMutationPreparer{State: IndexstoreTeamPolicyStateRepository{Store: hierarchyStore}}
		// Every read service comes from the shared composition, and the
		// preparers below take their compare-and-swap basis from exactly the
		// readers it returned. That is what keeps a get and the update that
		// follows it on one revision -- and what keeps the integration API,
		// which attaches the same composition, from answering reads differently
		// from this coordinator.
		indexed := AttachIndexedReadServices(handler, hierarchyStore)
		workflowState := indexed.Workflows
		handler.WorkflowMutations = &WorkflowConfigurationMutationPreparer{State: workflowState}
		templateState := indexed.Templates
		handler.TemplateMutations = &TemplateMutationPreparer{State: templateState}
		projectState := indexed.Projects
		handler.ProjectMutations = &ProjectMutationPreparer{State: projectState}
		customerState := indexed.Customers
		handler.CustomerMutations = &CustomerMutationPreparer{State: customerState}
		handler.ConversationMutations = &ConversationMutationPreparer{State: indexed.Conversations}
		handler.SLAPolicyMutations = &SLAPolicyMutationPreparer{State: indexed.SLAPolicies}
		handler.IdentityMutations = &IdentityMutationPreparer{State: indexed.Identities}
		handler.RoutingRulesMutations = &RoutingRulesMutationPreparer{State: indexed.RoutingRules}
		handler.ProjectMembership = &ProjectMembershipPreparer{State: projectState}
		handler.ProjectHealthMutations = &ProjectHealthMutationPreparer{
			Projects: projectState, Health: IndexstoreProjectHealthStateRepository{Store: hierarchyStore},
		}
		// One cycle reader serves both the read surface and the publication CAS,
		// so a list and the update that follows it cannot be taken against
		// different revisions.
		cycleState := indexed.Cycles
		handler.CycleMutations = &CycleMutationPreparer{State: cycleState}
		handler.CycleMembership = &CycleMembershipPreparer{
			State: cycleState, Tasks: IndexstoreCycleTaskReader{Store: hierarchyStore},
		}
		if resolver, ok := handler.CycleResolver.(*cycle.Resolver); ok && resolver != nil {
			relayLedger.CycleAutoAssignment = &cycle.AutoAssignmentHook{Cycles: resolver}
		}
		savedViewState := indexed.SavedViews
		handler.SavedViewMutations = &SavedViewMutationPreparer{State: savedViewState}
		handler.DashboardMutations = &DashboardMutationPreparer{State: indexed.Dashboards}
		handler.AppRegistrationMutations = &AppRegistrationMutationPreparer{State: indexed.AppRegistrations}
		handler.Apps = indexed.AppRegistrations
		viewIntentState := indexed.ViewIntents
		handler.ViewIntentMutations = &ViewUserIntentMutationPreparer{State: viewIntentState}
		// One notification reader serves the read surface and the publication
		// CAS, so an inbox list and the read mark that follows it cannot be
		// taken against different revisions. The inbox is assembled by the same
		// join the read side uses rather than a second one here.
		notificationState := indexed.NotificationState
		handler.NotificationStateMutations = &NotificationStateMutationPreparer{State: notificationState}
		handler.NotificationDeliveries = &NotificationDeliveryPreparer{State: notificationState}
		// One intake reader serves the read surface and the decision CAS, so a
		// show and the decision that follows it cannot be taken against
		// different revisions -- which matters more here than elsewhere,
		// because the frontier a triager was shown is the frontier their
		// decision has to extend.
		intakeState := indexed.Intakes
		handler.TriageMutations = &TriageMutationPreparer{Intakes: intakeState}
		cycleSnapshots := cycle.IndexstoreTaskSnapshotSource{Store: hierarchyStore}
		cycleTasks := IndexstoreCycleTaskReader{Store: hierarchyStore}
		handler.CycleClose = &CycleClosePreparer{State: cycleState, Snapshots: cycleSnapshots}
		handler.CycleRollover = &CycleRolloverPreparer{
			State: cycleState, Snapshots: cycleSnapshots, Tasks: taskPreparer, Members: cycleTasks,
		}
		// The virtual default preference document is pinned to a policy
		// revision, so the read needs the same resolver everything else
		// authorizes against rather than a revision of its own.
		handler.RepositoryPolicies = opts.RepositoryPolicyResolver
		// One resolver serves both the read surface and mutation enforcement, so
		// a check-transition answer and the mutation that follows it cannot be
		// taken against different configurations. It is the one the shared
		// composition attached.
		if resolver, ok := handler.WorkflowResolver.(*workflow.Resolver); ok && resolver != nil {
			if policies := opts.RepositoryPolicyResolver; policies != nil {
				relayLedger.Workflow = &WorkflowEnforcer{
					Configurations: resolver, Policies: IndexstoreWorkflowPolicyModes{Resolver: policies},
				}
				handler.WorkflowPolicies = IndexstoreWorkflowPolicyModes{Resolver: policies}
			}
			// A template-backed create is validated against the same resolver
			// the coordinator enforces with, so the answer a template gets and
			// the answer the mutation gets cannot come from different
			// configurations.
			handler.TemplateInstantiation = &TemplateInstantiator{
				Templates: handler.Templates, Workflows: resolver,
				Policies: handler.WorkflowPolicies,
				Scopes:   IndexstoreTemplateScopeResolver{Store: hierarchyStore},
			}
		}
	}
	coordinator := opts.ClaimCoordinator
	if coordinator == nil && !opts.DualWrite.publishes() {
		// Coordinated claiming derives every grant from V3 materializer state,
		// and only dual-write opens that repository (see
		// RelayLedger.PrepareClaimMutation). Recording the reason here turns a
		// later "not configured" refusal into a sentence that names the
		// setting an operator actually has to change.
		handler.CoordinationUnavailable = "coordinated claiming requires a publishing dual-write mode; set --mode=dual-write (or v3-authoritative) with a materializer-state path"
	}
	if coordinator == nil && opts.DualWrite.publishes() {
		claimLedger, ok := ledger.(ClaimPreparingLedger)
		if !ok {
			return fmt.Errorf("dual-write ledger does not support coordinated claim preparation")
		}
		resolver := opts.RepositoryPolicyResolver
		if resolver == nil {
			policyRelays := cleanStrings(opts.PolicyRelays)
			if len(policyRelays) == 0 {
				policyRelays = requiredRelays
			}
			resolver = coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{
				Relays: policyRelays, CurrentTTL: opts.PolicyCacheDuration, Now: opts.CoordinationClock,
			})
		}
		for _, repository := range repoAddrs {
			resolved, resolveErr := resolver.ResolveCurrent(ctx, repository)
			if resolveErr != nil {
				return fmt.Errorf("resolve coordination policy for %s: %w; without owner-signed policy evidence this service cannot coordinate claims", repository, resolveErr)
			}
			// Startup is the configuration boundary: refuse to run as a coordinator
			// for a repository whose policy does not name exactly one epoch
			// authority, so a second coordinator cannot be stood up for one epoch.
			if resolved.Policy.Coordination.Mode == protocol.CoordinationCoordinated {
				authority, epochErr := resolved.Policy.Coordination.EpochAuthority()
				if epochErr != nil {
					return fmt.Errorf("coordination policy for repository %s is not epoch-safe: %w", repository, epochErr)
				}
				if authority != pubkey {
					return fmt.Errorf("service signer is not the coordination authority for repository %s: policy names %s as the single epoch authority", repository, authority)
				}
			}
		}
		coordinator = NewClaimCoordinator(ClaimCoordinatorOptions{
			Ledger: claimLedger, Policy: resolver, Signer: opts.Signer, Config: opts.DualWrite.materializerConfig(), Clock: opts.CoordinationClock,
			ResolveWorker: func(_ context.Context, caller string) (string, error) {
				return handler.workerIdentity(caller), nil
			},
		})
	}
	handler.Coordinator = coordinator
	subscribe := opts.subscribe
	relayConnected := opts.relayConnected
	if subscribe == nil {
		pool := gonostr.NewPool()
		defer pool.Close("manifest serve complete")
		subscribe = func(ctx context.Context, relays []string, filter gonostr.Filter) <-chan gonostr.RelayEvent {
			return pool.SubscribeMany(ctx, relaypolicy.Allowed(relays), filter, gonostr.SubscriptionOptions{})
		}
		if relayConnected == nil {
			relayConnected = func(url string) bool {
				relay, ok := pool.Relays.Load(url)
				return ok && relay != nil && relay.IsConnected()
			}
		}
	}
	unwrap := opts.unwrap
	if unwrap == nil {
		unwrap = func(ctx context.Context, signer casnostr.Signer, outer *gonostr.Event) (*gonostr.Event, error) {
			return cascontextvm.UnwrapNIP59(ctx, signer, outer)
		}
	}
	wrap := opts.wrap
	if wrap == nil {
		wrap = func(ctx context.Context, signer casnostr.Signer, recipientPubkey string, rumor *gonostr.Event) (*gonostr.Event, error) {
			outer, _, err := cascontextvm.WrapEventNIP59(ctx, signer, recipientPubkey, rumor, cascontextvm.StoredGiftWrap)
			if err != nil {
				return nil, err
			}
			return outer, nil
		}
	}
	publishWrapped := opts.publishWrapped
	if publishWrapped == nil {
		publishWrapped = func(ctx context.Context, relayURLs []string, outer *gonostr.Event) error {
			if reliablePublisher != nil {
				_, err := reliablePublisher.PublishSigned(ctx, outer)
				return err
			}
			accepted, err := casnostr.Publish(ctx, relayURLs, *(*casnostr.Event)(outer))
			if err != nil {
				return err
			}
			if accepted == 0 {
				return fmt.Errorf("no relay accepted wrapped response")
			}
			return nil
		}
	}
	basePublishWrapped := publishWrapped
	publishWrapped = func(ctx context.Context, relayURLs []string, outer *gonostr.Event) error {
		started := time.Now()
		err := basePublishWrapped(ctx, relayURLs, outer)
		if err == nil {
			observer.recordPublished([]*gonostr.Event{outer}, time.Since(started))
		} else {
			observer.observePublishLatency(time.Since(started))
		}
		return err
	}
	responsePublisher := opts.responsePublisher
	if responsePublisher == nil {
		responsePublisher = eventPublisher
	} else {
		responsePublisher = observedPublisher{next: responsePublisher, observer: observer}
	}
	verify := opts.verify
	if verify == nil {
		verify = func(event *gonostr.Event) bool { return casnostr.VerifyEvent((*casnostr.Event)(event)) }
	}
	publishPlain := func(ctx context.Context, response *gonostr.Event) error {
		if reliablePublisher != nil {
			started := time.Now()
			_, err := reliablePublisher.PublishSigned(ctx, response)
			if err == nil {
				observer.recordPublished([]*gonostr.Event{response}, time.Since(started))
			} else {
				observer.observePublishLatency(time.Since(started))
			}
			return err
		}
		return publishResultError(responsePublisher.Publish(ctx, relays, opts.Signer, []*gonostr.Event{response}))
	}
	var journal *CommandJournal
	if path := strings.TrimSpace(opts.CommandJournalPath); path != "" {
		journal, err = OpenCommandJournal(path, opts.CommandRetention)
		if err != nil {
			return fmt.Errorf("open command journal: %w", err)
		}
	}
	var executor *MutationExecutor
	if opts.DualWrite.publishes() {
		if journal == nil {
			return fmt.Errorf("dual-write requires command journal")
		}
		if _, ok := ledger.(PreparingLedger); !ok {
			return fmt.Errorf("dual-write ledger does not support mutation preparation")
		}
		executor = &MutationExecutor{
			Journal: journal, Publisher: reliablePublisher, State: materializerState, Handler: handler,
			Config: opts.DualWrite.materializerConfig(), Authorization: opts.DualWrite.MigrationAuthorization, Now: opts.now,
			DependencyValidator: dependencyValidator,
		}
	}
	processor := &commandProcessor{
		journal: journal, handler: handler, executor: executor, shadow: opts.DualWrite.shadow(), signer: opts.Signer, contextSigner: contextSigner, relays: relays,
		unwrap: unwrap, wrap: wrap, publishWrapped: publishWrapped, publishPlain: publishPlain,
		reportError: reportError, verify: verify, now: opts.now,
		responseHook: observer.observeResponse, replayHook: observer.recordReplay, processHook: observer.recordProcessed, timeout: opts.SignerTimeout,
	}
	var ingress *responseDelivery
	ingressErrors := make(chan error, 1)
	if journal != nil && remoteSigner {
		processor.delivery = startResponseDelivery(ctx, processor, observer)
		ingress = startResponseDelivery(ctx, processor, observer)
		defer func() {
			stopServe()
			ingress.wg.Wait()
			processor.delivery.wg.Wait()
		}()
	}
	submitIncoming := func(event gonostr.Event, staged bool) error {
		var stage func() error
		if !staged {
			stage = func() error {
				_, err := journal.incomingEvents(&event, false)
				return err
			}
		}
		return ingress.submit(event.ID.Hex(), stage, func(ctx context.Context) bool {
			err := processor.Process(ctx, &event)
			if err == errUnwrapTimeout {
				return true
			}
			// A signer timeout is retryable, so keep the durable incoming event.
			// Every terminal outcome must release it: malformed historical wraps
			// are not commands and must not hold readiness red forever.
			if _, removeErr := journal.incomingEvents(&event, true); removeErr != nil {
				err = errors.Join(err, removeErr)
			}
			if err != nil && ctx.Err() == nil {
				select {
				case ingressErrors <- err:
				default:
				}
			}
			return false
		})
	}

	if executor != nil {
		executor.PhaseHook = processor.hook
	}
	wispSweeper := opts.WispSweeper
	if wispSweeper == nil && hierarchyStore != nil && executor != nil && handler.MoleculeLifecycle != nil {
		state := IndexstoreMoleculeLifecycleStateRepository{Store: hierarchyStore}
		wispSweeper = &WispSweeper{Store: hierarchyStore, Repositories: append([]string(nil), repoAddrs...), Now: opts.now}
		wispSweeper.Burner = &JournaledWispBurner{State: state, Preparer: handler.MoleculeLifecycle, Journal: journal,
			Processor: processor, Signer: opts.Signer, PolicyReferences: opts.DualWrite.PolicyReferences, Now: opts.now}
	}
	if wispSweeper != nil && len(wispSweeper.Repositories) == 0 {
		wispSweeper.Repositories = append([]string(nil), repoAddrs...)
	}
	var wispErrors <-chan error
	filter := gonostr.Filter{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindContextVMIntent), gonostr.Kind(cascadia.NIP59_GIFT_WRAP), gonostr.Kind(cascadia.NIP59_EPHEMERAL_GIFT_WRAP)}, Tags: gonostr.TagMap{"p": []string{pubkey}}}
	var storedCommands, ephemeralCommands, ephemeralWrapCommands <-chan gonostr.RelayEvent
	if journal != nil {
		startup, cancelStartup := context.WithTimeout(ctx, startupRecoveryTimeout)
		defer cancelStartup()
		if err := repairPendingCommands(startup, processor, journal); err != nil {
			return fmt.Errorf("repair pending commands: %w", err)
		}
		cursor, err := journal.GiftWrapCursor()
		if err != nil {
			return fmt.Errorf("load gift-wrap command cursor: %w", err)
		}
		// NIP-59 gift wraps (kind 1059) are regular stored events and can be
		// recovered from relay history. Plain ContextVM intents (kind 25910) are
		// ephemeral, so their recovery contract is client republish plus journal
		// idempotency rather than relay backfill.
		//
		// The cursor bounds how much history is re-scanned; it does not say
		// what has been handled. A gift wrap's created_at is randomized into
		// the past, so a command published after the newest wrap this
		// coordinator saw is routinely stamped hours before it. Asking the
		// relay for wraps since the cursor itself excluded every one of those
		// -- roughly half of all pending commands -- and each caller waited out
		// its timeout on a command that was never run. The scan is therefore
		// backed off by the randomization bound, and what has already been
		// handled is decided by the journal. See giftWrapTimestampWindow.
		storedFilter := gonostr.Filter{
			Kinds: []gonostr.Kind{gonostr.Kind(cascadia.NIP59_GIFT_WRAP)},
			Tags:  gonostr.TagMap{"p": []string{pubkey}},
			Since: giftWrapSince(cursor.CreatedAt),
		}
		backfill := opts.backfill
		if backfill == nil {
			client := nip34.NewClient()
			backfill = func(ctx context.Context, relayURLs []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
				return client.Fetch(ctx, relayURLs, filter)
			}
		}
		historical, err := backfill(startup, relays, storedFilter)
		if err != nil {
			return fmt.Errorf("backfill stored command journal: %w", err)
		}
		if ingress == nil {
			if err := processGiftWrapBackfill(startup, processor, journal, historical); err != nil {
				return fmt.Errorf("process stored command backfill: %w", err)
			}
		} else {
			incoming, err := journal.incomingEvents(nil, false)
			if err != nil {
				return err
			}
			recorded, err := journal.RecordedSourceEventIDs()
			if err != nil {
				return err
			}
			for _, ev := range historical {
				if err := startup.Err(); err != nil {
					return err
				}
				if ev == nil || ev.Kind != gonostr.Kind(cascadia.NIP59_GIFT_WRAP) || !verify(ev) {
					continue
				}
				id := ev.ID.Hex()
				if _, ok := recorded[id]; ok {
					continue
				}
				if _, ok := incoming[id]; !ok {
					if _, err := journal.incomingEvents(ev, false); err != nil {
						return err
					}
					incoming[id] = *ev
				}
				if err := journal.AdvanceCursor(ev); err != nil {
					return err
				}
			}
			for _, ev := range incoming {
				if err := submitIncoming(ev, true); err != nil {
					return err
				}
			}
		}
		cancelStartup()
		cursor, err = journal.GiftWrapCursor()
		if err != nil {
			return fmt.Errorf("reload gift-wrap command cursor: %w", err)
		}
		storedFilter.Since = giftWrapSince(cursor.CreatedAt)
		// This check covers the stored command transport only. Ephemeral
		// plaintext intents have no relay history to backfill.
		observer.setCheck("initial_backfill_complete", true, "")
		storedCommands = subscribe(ctx, relays, storedFilter)
		ephemeralCommands = subscribe(ctx, relays, gonostr.Filter{
			Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindContextVMIntent)},
			Tags:  gonostr.TagMap{"p": []string{pubkey}},
		})
		ephemeralWrapCommands = subscribe(ctx, relays, gonostr.Filter{
			Kinds: []gonostr.Kind{gonostr.Kind(cascadia.NIP59_EPHEMERAL_GIFT_WRAP)},
			Tags:  gonostr.TagMap{"p": []string{pubkey}},
		})
	} else {
		observer.setCheck("initial_backfill_complete", false, "command_journal_disabled")
		ephemeralCommands = subscribe(ctx, relays, filter)
	}
	// Resume every durable group before discovering new expiry work. An expired
	// run whose burn already reached the burning entity is recovered by the
	// journal rather than being rediscovered from the active-wisp query.
	if wispSweeper != nil {
		errors := make(chan error, 1)
		wispErrors = errors
		go func() {
			if err := wispSweeper.Run(ctx); err != nil && ctx.Err() == nil {
				errors <- err
			}
		}()
	}
	processRelayEvent := func(ie gonostr.RelayEvent) error {
		ev := ie.Event
		// Shutdown cancels whatever this service had in flight -- most often a
		// response publication still collecting relay acknowledgements. That
		// failure is the cancellation, so it is reported as the cancellation:
		// a coordinator that exits with "quorum not met" while it is being
		// stopped tells an operator to investigate its own shutdown.
		observer.addPending(1)
		defer observer.addPending(-1)
		var err error
		if ingress != nil {
			if !verify(&ev) {
				reportError("verify", fmt.Errorf("invalid event id or signature"), &ev)
				return nil
			}
			err = submitIncoming(ev, false)
		} else {
			err = processor.Process(ctx, &ev)
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if journal != nil {
			if err := journal.AdvanceCursor(&ev); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("advance command cursor: %w", err)
			}
		}
		return nil
	}
	// The relay-health document joins the durable paths: a breaker that cannot be
	// written is a breaker that resets on every restart, and that failure must
	// surface at startup rather than as an unexplained retry storm later.
	durablePaths := cleanStrings([]string{
		opts.Publication.OutboxPath, opts.CommandJournalPath,
		nip34.RelayHealthPathFor(opts.Publication.OutboxPath),
	})
	observer.startMonitor(ctx, contextSigner, relayConnected, durablePaths, reliablePublisher)
	logger.Info("manifest serve started", "required_relay_quorum", observer.requiredQuorum)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-outboxErrors:
			reportError("drain_outbox", err, nil)
			return fmt.Errorf("drain durable outbox: %w", err)
		case err := <-ingressErrors:
			return fmt.Errorf("process queued command: %w", err)
		case err := <-wispErrors:
			reportError("wisp_sweeper", err, nil)
			return fmt.Errorf("sweep expired wisps: %w", err)
		case ie, ok := <-storedCommands:
			if !ok {
				return fmt.Errorf("subscription closed")
			}
			if err := processRelayEvent(ie); err != nil {
				return err
			}
		case ie, ok := <-ephemeralCommands:
			if !ok {
				return fmt.Errorf("subscription closed")
			}
			if err := processRelayEvent(ie); err != nil {
				return err
			}
		case ie, ok := <-ephemeralWrapCommands:
			if !ok {
				return fmt.Errorf("subscription closed")
			}
			if err := processRelayEvent(ie); err != nil {
				return err
			}
		}
	}
}

func allowedMethod(ev *gonostr.Event) bool {
	method, _ := nip34.TagFirst(ev, "method")
	if method == "" {
		var req cascontextvm.Request
		_ = json.Unmarshal([]byte(ev.Content), &req)
		method = req.Method
	}
	return supportedMethod(method)
}

func validateIntentEvent(ev *gonostr.Event, recipient string, verify serveVerifier, sealed bool) error {
	if ev == nil || ev.Kind != gonostr.Kind(nip34.KindContextVMIntent) {
		return fmt.Errorf("expected ContextVM intent")
	}
	if sealed {
		if ev.ID == gonostr.ZeroID || ev.ID != ev.GetID() || ev.Sig != [64]byte{} {
			return fmt.Errorf("invalid sealed intent rumor")
		}
	} else if !verify(ev) {
		return fmt.Errorf("invalid intent id or signature")
	}
	recipients := nip34.TagAll(ev, "p")
	if len(recipients) != 1 || recipients[0] != strings.TrimSpace(recipient) {
		return fmt.Errorf("intent recipient mismatch")
	}
	schemas := nip34.TagAll(ev, "schema")
	if len(schemas) > 1 || (len(schemas) == 1 && schemas[0] != nip34.TaskIntentSchema) {
		return fmt.Errorf("invalid intent schema")
	}
	var req cascontextvm.Request
	if err := json.Unmarshal([]byte(ev.Content), &req); err != nil {
		return fmt.Errorf("decode intent: %w", err)
	}
	if !supportedMethod(req.Method) {
		return fmt.Errorf("unsupported method")
	}
	methods := nip34.TagAll(ev, "method")
	parts := strings.Split(req.Method, "/")
	domains, ops := nip34.TagAll(ev, "domain"), nip34.TagAll(ev, "op")
	if len(parts) != 2 {
		return fmt.Errorf("invalid intent method")
	}
	if len(methods)+len(domains)+len(ops) > 0 &&
		(len(methods) != 1 || methods[0] != req.Method || len(domains) != 1 || domains[0] != parts[0] || len(ops) != 1 || ops[0] != parts[1]) {
		return fmt.Errorf("intent method tags do not match content")
	}
	return nil
}

func eventAfter(a, b *gonostr.Event) bool {
	at, bt := nip34.EventTime(a), nip34.EventTime(b)
	if !at.Equal(bt) {
		return at.After(bt)
	}
	return a.ID.Hex() > b.ID.Hex()
}

func queueIdentifier(repoAddr, queue string) string {
	return "queue:" + strings.TrimSpace(repoAddr) + ":" + queueName(queue)
}

func hasMarkedTag(ev *gonostr.Event, name, value, marker string) bool {
	if ev == nil {
		return false
	}
	for _, tag := range ev.Tags {
		if len(tag) >= 4 && tag[0] == name && tag[1] == value && tag[3] == marker {
			return true
		}
	}
	return false
}

func contextVMSigner(s nip34.Signer) (casnostr.Signer, error) {
	keyer, ok := s.(casnostr.Signer)
	if !ok {
		return nil, fmt.Errorf("signer does not support ContextVM NIP-59 encryption")
	}
	return keyer, nil
}

func serveProductionMode() bool {
	env := strings.ToLower(strings.TrimSpace(envutil.Get(envutil.ManifestEnvName)))
	return env == "production" || env == "prod"
}
