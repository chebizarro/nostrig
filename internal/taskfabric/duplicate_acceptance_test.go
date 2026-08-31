package taskfabric

import (
	"errors"
	"sync"
	"testing"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestDuplicateMutationConcurrentBaseAndIdempotencyAcceptance(t *testing.T) {
	const repository = "30617:owner:repo"
	base := testID(1).Hex()
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{
		"source": {Id: "source", Title: "source", Status: beadspb.Status_STATUS_OPEN, Repository: repository},
	}, taskEventIDs: map[string]string{"source": base}, nextEvent: 1}

	type outcome struct {
		target string
		err    error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for _, target := range []string{"target-a", "target-b"} {
		target := target
		go func() {
			ready.Done()
			<-start
			_, err := ledger.MutateTask(t.Context(), "source", func(current *TaskRecord) (TaskMutationResult, error) {
				if current == nil || current.Issue == nil {
					return TaskMutationResult{}, errors.New("source missing")
				}
				if err := checkTaskBase(current, base); err != nil {
					return TaskMutationResult{}, err
				}
				return TaskMutationResult{Issue: cloneIssue(current.Issue), ProtocolDelta: &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{
					Action: TaskLifecycleActionDuplicate, RelatedTaskID: target,
				}}}, nil
			})
			outcomes <- outcome{target: target, err: err}
		}()
	}
	ready.Wait()
	close(start)

	var winner string
	conflicts := 0
	for range 2 {
		result := <-outcomes
		if result.err == nil {
			winner = result.target
			continue
		}
		var conflict *ConflictError
		if !errors.As(result.err, &conflict) || conflict.Reason != "stale_revision" {
			t.Fatalf("losing mutation err=%v", result.err)
		}
		conflicts++
	}
	if winner == "" || conflicts != 1 {
		t.Fatalf("winner=%q conflicts=%d", winner, conflicts)
	}

	retry := richCompilerIntent()
	retry.Current.DuplicateOf = winner
	retry.ProtocolDelta = &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{Action: TaskLifecycleActionDuplicate, RelatedTaskID: winner}}
	operations, err := CompileTaskMutation(retry)
	if err != nil || len(operations) != 0 {
		t.Fatalf("same-target retry operations=%#v err=%v", operations, err)
	}
	retry.ProtocolDelta.Lifecycle.RelatedTaskID = "different-target"
	_, err = CompileTaskMutation(retry)
	var retarget *ConflictError
	if !errors.As(err, &retarget) || retarget.Reason != "duplicate_target_conflict" {
		t.Fatalf("retarget err=%v conflict=%#v", err, retarget)
	}

	merge := richCompilerIntent()
	merge.ProtocolDelta = &TaskProtocolDelta{Lifecycle: &TaskLifecycleMutation{Action: materializer.LifecycleActionDuplicateMerge,
		Status: "duplicate", StatusCategory: protocol.StatusCanceled, RelatedTaskID: winner}}
	operations, err = CompileTaskMutation(merge)
	if err != nil || len(operations) != 1 || operations[0].Op != protocol.OpLifecycleTransition {
		t.Fatalf("merge operations=%#v err=%v", operations, err)
	}
}
