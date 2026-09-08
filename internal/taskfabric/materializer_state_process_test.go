package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// nostrig-fc7r. relayMutationLock is a process-local sync.Mutex, so the
// question it raises is what defends a task when two coordinator processes
// share one repository. The answer is not the mutex: it is the compare-and-swap
// that JSONMaterializerStateRepository.Store performs on CheckpointID while
// holding flock(LOCK_EX) on the state file. That is the durable write site, and
// flock is a kernel lock on an inode rather than a lock in one Go heap, so the
// exclusion survives a process boundary.
//
// These tests prove that rather than assuming it, in separate OS processes. See
// docs/designs/coordinator-mutation-exclusion.md for the decision this pins.

const (
	materializerCASInputEnv   = "NOSTRIG_MATERIALIZER_CAS_INPUT"
	materializerCASReadyEnv   = "NOSTRIG_MATERIALIZER_CAS_READY"
	materializerCASReleaseEnv = "NOSTRIG_MATERIALIZER_CAS_RELEASE"
	materializerCASResultEnv  = "NOSTRIG_MATERIALIZER_CAS_RESULT"
)

type materializerCASProcessInput struct {
	StatePath string                  `json:"state_path"`
	Previous  string                  `json:"previous"`
	Next      StoredMaterializerState `json:"next"`
}

// TestMaterializerStateCASProcessHelper is a child-process entry point, not a
// test. It opens the shared state file, announces readiness, waits for the
// parent to release both children at once, and then attempts exactly one CAS.
func TestMaterializerStateCASProcessHelper(t *testing.T) {
	inputPath := strings.TrimSpace(os.Getenv(materializerCASInputEnv))
	if inputPath == "" {
		t.Skip("child-process entry point; the parent test sets " + materializerCASInputEnv)
	}
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	var input materializerCASProcessInput
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	// Opening happens before the barrier so that the race the parent releases
	// is the CAS itself and not the repository construction around it.
	repository, err := OpenJSONMaterializerStateRepository(input.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv(materializerCASReadyEnv), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := waitForMaterializerCASFile(os.Getenv(materializerCASReleaseEnv), 30*time.Second); err != nil {
		t.Fatal(err)
	}

	result := "stored"
	if err := repository.Store(context.Background(), input.Previous, input.Next); err != nil {
		var conflict *MaterializerStateConflictError
		if errors.As(err, &conflict) {
			result = "conflict"
		} else {
			result = "error: " + err.Error()
		}
	}
	if err := os.WriteFile(os.Getenv(materializerCASResultEnv), []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Two coordinator processes read the same task, observe the same base (no
// stored state), and each commit a different checkpoint for it. Exactly one may
// win. The loser must be told it lost with a typed MaterializerStateConflictError
// rather than silently overwriting the winner, because the executor turns that
// error into a reconciliation rather than an acknowledged mutation.
func TestMaterializerStateCASExcludesSecondCoordinatorProcess(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	states := []StoredMaterializerState{
		materializerCASState(t, signer, "Coordinator A edit"),
		materializerCASState(t, signer, "Coordinator B edit"),
	}
	if states[0].CheckpointID == states[1].CheckpointID {
		t.Fatal("the two coordinators must propose different checkpoints for this race to prove anything")
	}
	if states[0].Repository != states[1].Repository || states[0].TaskID != states[1].TaskID {
		t.Fatalf("both coordinators must address one task: %s/%s vs %s/%s",
			states[0].Repository, states[0].TaskID, states[1].Repository, states[1].TaskID)
	}

	dir := t.TempDir()
	statePath := filepath.Join(dir, "materializer-state.json")
	releasePath := filepath.Join(dir, "release")
	readyPaths := make([]string, len(states))
	resultPaths := make([]string, len(states))
	children := make([]*exec.Cmd, len(states))

	for i, state := range states {
		inputPath := filepath.Join(dir, fmt.Sprintf("input-%d.json", i))
		readyPaths[i] = filepath.Join(dir, fmt.Sprintf("ready-%d", i))
		resultPaths[i] = filepath.Join(dir, fmt.Sprintf("result-%d", i))
		// Both children cite the same base: neither has seen the other's write.
		encoded, err := json.Marshal(materializerCASProcessInput{StatePath: statePath, Previous: "", Next: state})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inputPath, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		child := exec.Command(os.Args[0], "-test.run=^TestMaterializerStateCASProcessHelper$")
		child.Env = append(os.Environ(),
			materializerCASInputEnv+"="+inputPath,
			materializerCASReadyEnv+"="+readyPaths[i],
			materializerCASReleaseEnv+"="+releasePath,
			materializerCASResultEnv+"="+resultPaths[i],
		)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		children[i] = child
	}

	for _, readyPath := range readyPaths {
		if err := waitForMaterializerCASFile(readyPath, 60*time.Second); err != nil {
			t.Fatalf("child never became ready: %v", err)
		}
	}
	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, child := range children {
		if err := child.Wait(); err != nil {
			body, _ := os.ReadFile(resultPaths[i])
			t.Fatalf("child %d failed: %v (result %q)", i, err, string(body))
		}
	}

	results := make([]string, len(states))
	stored, conflicts := 0, 0
	for i, resultPath := range resultPaths {
		body, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatal(err)
		}
		results[i] = string(body)
		switch results[i] {
		case "stored":
			stored++
		case "conflict":
			conflicts++
		default:
			t.Fatalf("child %d reported %q", i, results[i])
		}
	}
	if stored != 1 || conflicts != 1 {
		t.Fatalf("cross-process CAS admitted %d writers and refused %d: %q", stored, conflicts, results)
	}

	// The durable file must hold exactly the winner's checkpoint. A CAS that
	// reported one winner but left the loser's bytes on disk would be worse
	// than no CAS at all.
	winner := states[0]
	if results[1] == "stored" {
		winner = states[1]
	}
	repository, err := OpenJSONMaterializerStateRepository(statePath)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := repository.Load(context.Background(), winner.Repository, winner.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CheckpointID != winner.CheckpointID {
		t.Fatalf("durable checkpoint %q is not the winner's %q", loaded.CheckpointID, winner.CheckpointID)
	}
}

// The loser of the race must not be able to retry blindly. A second attempt
// citing the same stale base has to fail the same way, and it has to name the
// checkpoint that actually won so the caller can rebase onto it.
func TestMaterializerStateCASNamesTheWinningCheckpoint(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	winner := materializerCASState(t, signer, "Coordinator A edit")
	loser := materializerCASState(t, signer, "Coordinator B edit")

	repository, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.Store(context.Background(), "", winner); err != nil {
		t.Fatal(err)
	}
	err = repository.Store(context.Background(), "", loser)
	var conflict *MaterializerStateConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("stale base was admitted: %v", err)
	}
	if conflict.ActualCheckpointID != winner.CheckpointID || conflict.ExpectedCheckpointID != "" {
		t.Fatalf("conflict did not name the winning checkpoint: %#v", conflict)
	}
}

// materializerCASState builds one signed, durable checkpoint for the shared
// test task. Varying only the title keeps the coordinate identical while making
// the checkpoint genuinely different, which is the shape of two administrators
// editing one task from two coordinators.
func materializerCASState(t *testing.T, signer nip34.Signer, title string) StoredMaterializerState {
	t.Helper()
	issue := compilerTestIssue()
	issue.Title = title
	bundle, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: compilerIntent(issue),
		Config: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "a1-test"},
		Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	state, err := NewStoredMaterializerState(bundle.CheckpointEvent, bundle.ResultReplayBasis, allowA1Mutation(), bundle.CompatibilityEvent.ID.Hex(), "")
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func waitForMaterializerCASFile(path string, timeout time.Duration) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("barrier path is required")
	}
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", path)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
