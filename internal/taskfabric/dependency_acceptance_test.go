package taskfabric

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type acceptanceDependencySource struct {
	snapshot dependency.GraphSnapshot
}

func (s acceptanceDependencySource) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return s.snapshot, nil
}

type acceptanceDependencyPolicy struct {
	policy dependency.Policy
}

func (p acceptanceDependencyPolicy) ResolveDependencyPolicy(context.Context, string) (dependency.Policy, error) {
	return p.policy, nil
}

type validatingPreparingLedger struct {
	*memoryLedger
	validator       *dependency.Validator
	preparedBundles int
}

func (l *validatingPreparingLedger) PrepareTaskMutation(ctx context.Context, request TaskMutationRequest, mutate TaskMutation) (*MutationBundle, error) {
	if _, err := mutate(nil); err != nil {
		return nil, err
	}
	if request.ExplicitDependencyDelta == nil {
		return nil, fmt.Errorf("expected explicit dependency delta")
	}
	if _, err := l.validator.ValidateMutation(ctx, dependency.MutationRequest{
		Repository: request.Repository, SourceTaskID: request.TaskID, CommandID: request.CommandID,
		Delta: *request.ExplicitDependencyDelta,
	}); err != nil {
		return nil, dependencyConflict(err)
	}
	l.preparedBundles++
	return &MutationBundle{BundleID: "unexpected", Repository: request.Repository, TaskID: request.TaskID}, nil
}

func (l *validatingPreparingLedger) PrepareQueueMutation(context.Context, QueueMutationRequest, QueueMutation) (*MutationBundle, error) {
	return nil, fmt.Errorf("unexpected queue mutation")
}

type countingOrderedPublisher struct{ calls int }

func (p *countingOrderedPublisher) EnqueueSignedBundle(context.Context, nip34.SignedPublicationBundle) (*nip34.BundleReport, error) {
	p.calls++
	return nil, fmt.Errorf("unexpected publication")
}
func (p *countingOrderedPublisher) AdvanceBundle(context.Context, string) (*nip34.BundleReport, error) {
	p.calls++
	return nil, fmt.Errorf("unexpected publication")
}
func (p *countingOrderedPublisher) BundleStatus(string) (*nip34.BundleReport, error) {
	p.calls++
	return nil, fmt.Errorf("unexpected publication")
}
func (p *countingOrderedPublisher) ReleaseBundle(string) error {
	p.calls++
	return fmt.Errorf("unexpected publication")
}

type unusedMaterializerState struct{}

func (unusedMaterializerState) Load(context.Context, string, string) (*StoredMaterializerState, error) {
	return nil, ErrMaterializerStateNotFound
}
func (unusedMaterializerState) Store(context.Context, string, StoredMaterializerState) error {
	return fmt.Errorf("unexpected materializer state write")
}

func TestDualWritePrepareRejectsDependencyCycleBeforeBundleOrPublication(t *testing.T) {
	repository := "30617:" + testPubKey(2).Hex() + ":repo"
	now := time.Now().UTC().Truncate(time.Second)
	policy := dependency.CompatibilityPolicyV1(repository)
	validator := &dependency.Validator{
		Source: acceptanceDependencySource{snapshot: dependency.GraphSnapshot{
			Repository: repository, GenerationID: "generation-1", SnapshotToken: "snapshot-1",
			Completeness: indexstore.CompletenessComplete, PolicyRevision: policy.Revision,
			Tasks: []dependency.GraphTask{{TaskID: "b", FrontierDigest: "frontier-b", Completeness: indexstore.CompletenessComplete}},
			Edges: []dependency.GraphEdge{{
				SourceTaskID: "b", Relation: dependency.RelationBlocks, TargetKind: dependency.TargetLocalTask,
				Dependency: protocol.TaskDependency{EdgeID: "b-to-a", Source: "b", Target: "a", Type: string(dependency.RelationBlocks)},
			}},
		}},
		Policies: acceptanceDependencyPolicy{policy: policy},
	}
	ledger := &validatingPreparingLedger{
		memoryLedger: &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}},
		validator:    validator,
	}
	handler := testHandler(ledger)
	handler.DualWrite = &DualWriteConfig{
		Mode: ModeDualWrite,
		PolicyReferences: map[string]PolicyReference{
			repository: {Coordinate: "30078:owner:dependency-policy", EventID: "policy-event"},
		},
	}
	command := buildJournalCommand(t, "task/create", map[string]any{
		"task_id": "a", "title": "cycle", "repo_addr": repository,
		"add_edges": []map[string]any{{"edge_id": "a-to-b", "target": "b", "type": "blocks"}},
	}, now, 201)
	journal := openTestJournal(t, filepath.Join(t.TempDir(), "commands.json"), time.Hour)
	record, created, err := journal.Begin(command, command, false, now)
	if err != nil || !created {
		t.Fatalf("begin command: created=%v err=%v", created, err)
	}
	publisher := &countingOrderedPublisher{}
	executor := &MutationExecutor{
		Journal: journal, Publisher: publisher, State: unusedMaterializerState{}, Handler: handler,
		Now: func() time.Time { return now }, DependencyValidator: validator,
	}
	returned, response, err := executor.Run(context.Background(), record)
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Resource != "dependency" || conflict.Reason != "dependency_cycle" || conflict.EdgeID != "a-to-b" {
		t.Fatalf("expected structured dependency cycle conflict, got returned=%#v response=%#v err=%v", returned, response, err)
	}
	if len(conflict.Path) != 3 || conflict.Path[0] != "a" || conflict.Path[1] != "b" || conflict.Path[2] != "a" {
		t.Fatalf("unexpected deterministic cycle path: %#v", conflict.Path)
	}
	if returned == nil || returned.Phase != CommandReceived || returned.MutationBundle != nil {
		t.Fatalf("cycle advanced journaled command: %#v", returned)
	}
	if ledger.preparedBundles != 0 || publisher.calls != 0 {
		t.Fatalf("cycle crossed prepare boundary: bundles=%d publisher_calls=%d", ledger.preparedBundles, publisher.calls)
	}
	persisted, duplicate, err := journal.Begin(command, command, false, now.Add(time.Second))
	if err != nil || duplicate || persisted.Phase != CommandReceived || persisted.MutationBundle != nil {
		t.Fatalf("cycle persisted a publication-capable bundle: duplicate=%v record=%#v err=%v", duplicate, persisted, err)
	}
}
