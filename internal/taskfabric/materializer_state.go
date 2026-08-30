package taskfabric

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/durable"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const materializerStateVersion = 1

var ErrMaterializerStateNotFound = errors.New("materializer state not found")

// MaterializerStateConflictError reports a stale compare-and-swap store.
type MaterializerStateConflictError struct {
	ExpectedCheckpointID string
	ActualCheckpointID   string
}

func (e *MaterializerStateConflictError) Error() string {
	return fmt.Sprintf("materializer state checkpoint changed: expected %q, actual %q", e.ExpectedCheckpointID, e.ActualCheckpointID)
}

// StoredMaterializerState is the exact local checkpoint/replay-basis pair used
// to continue the frozen materializer without bounded-incomplete semantics.
type StoredMaterializerState struct {
	Repository              string                             `json:"repository"`
	TaskID                  string                             `json:"task_id"`
	CheckpointID            string                             `json:"checkpoint_id"`
	CheckpointEvent         gonostr.Event                      `json:"checkpoint_event"`
	CheckpointJSON          []byte                             `json:"checkpoint_json"`
	ReplayBasisJSON         []byte                             `json:"replay_basis_json"`
	CheckpointAuthorization materializer.AuthorizationDecision `json:"checkpoint_authorization"`
	CompatibilityEventID    string                             `json:"compatibility_event_id,omitempty"`
	SourceLegacyRevision    string                             `json:"source_legacy_revision,omitempty"`
}

// NewStoredMaterializerState constructs and validates an exact durable pair.
func NewStoredMaterializerState(checkpointEvent *gonostr.Event, basis materializer.ReplayBasis, authorization materializer.AuthorizationDecision, compatibilityEventID, sourceLegacyRevision string) (StoredMaterializerState, error) {
	if checkpointEvent == nil {
		return StoredMaterializerState{}, fmt.Errorf("checkpoint event is required")
	}
	checkpoint, err := protocol.ValidateTaskCheckpointEvent(checkpointEvent)
	if err != nil {
		return StoredMaterializerState{}, fmt.Errorf("validate checkpoint event: %w", err)
	}
	basisJSON, err := json.Marshal(basis)
	if err != nil {
		return StoredMaterializerState{}, fmt.Errorf("encode replay basis: %w", err)
	}
	state := StoredMaterializerState{
		Repository: checkpoint.Repository, TaskID: checkpoint.Task.ID,
		CheckpointID: checkpointEvent.ID.Hex(), CheckpointEvent: cloneBundleEvent(*checkpointEvent),
		CheckpointJSON:  append([]byte(nil), checkpointEvent.Content...),
		ReplayBasisJSON: basisJSON, CheckpointAuthorization: cloneBundleAuthorization(authorization),
		CompatibilityEventID: compatibilityEventID, SourceLegacyRevision: sourceLegacyRevision,
	}
	if _, err := state.Restore(); err != nil {
		return StoredMaterializerState{}, err
	}
	return state, nil
}

// Restore validates the exact stored bytes and reconstructs the paired task.
func (s StoredMaterializerState) Restore() (*materializer.TaskMaterializer, error) {
	if s.Repository == "" || s.TaskID == "" || s.CheckpointID == "" {
		return nil, fmt.Errorf("stored materializer coordinate and checkpoint ID are required")
	}
	if s.CheckpointEvent.ID.Hex() != s.CheckpointID {
		return nil, fmt.Errorf("stored checkpoint ID does not match event")
	}
	if !bytes.Equal(s.CheckpointJSON, []byte(s.CheckpointEvent.Content)) {
		return nil, fmt.Errorf("stored checkpoint JSON does not match event content")
	}
	if !casnostr.VerifyEvent((*casnostr.Event)(&s.CheckpointEvent)) {
		return nil, fmt.Errorf("stored checkpoint has invalid event ID or signature")
	}
	checkpoint, err := protocol.ValidateTaskCheckpointEvent(&s.CheckpointEvent)
	if err != nil {
		return nil, fmt.Errorf("validate stored checkpoint: %w", err)
	}
	if checkpoint.Repository != s.Repository || checkpoint.Task.ID != s.TaskID {
		return nil, fmt.Errorf("stored checkpoint coordinate does not match key")
	}
	var basis materializer.ReplayBasis
	if len(s.ReplayBasisJSON) == 0 {
		return nil, fmt.Errorf("exact replay basis is required")
	}
	if err := json.Unmarshal(s.ReplayBasisJSON, &basis); err != nil {
		return nil, fmt.Errorf("decode replay basis: %w", err)
	}
	config := materializer.Config{ProtocolVersion: checkpoint.ProtocolVersion, MaterializerVersion: checkpoint.MaterializerVersion}
	return materializer.RestoreTask(config, &s.CheckpointEvent, &basis, s.CheckpointAuthorization)
}

// MaterializerStateRepository is the taskfabric-local exact state boundary.
type MaterializerStateRepository interface {
	Load(ctx context.Context, repository, taskID string) (*StoredMaterializerState, error)
	Store(ctx context.Context, previousCheckpointID string, next StoredMaterializerState) error
}

type materializerStateDisk struct {
	Version int                       `json:"version"`
	States  []StoredMaterializerState `json:"states"`
}

// JSONMaterializerStateRepository persists exact state with process and sibling
// flock serialization plus atomic fsync/rename writes.
type JSONMaterializerStateRepository struct {
	mu   sync.Mutex
	file durable.JSONFile[materializerStateDisk]
}

func OpenJSONMaterializerStateRepository(path string) (*JSONMaterializerStateRepository, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("materializer state path is required")
	}
	repository := &JSONMaterializerStateRepository{file: durable.JSONFile[materializerStateDisk]{
		Path: path,
		New: func() materializerStateDisk {
			return materializerStateDisk{Version: materializerStateVersion, States: []StoredMaterializerState{}}
		},
	}}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	unlock, err := repository.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := repository.loadLocked()
	if err != nil {
		return nil, err
	}
	if err := repository.file.Store(disk); err != nil {
		return nil, err
	}
	return repository, nil
}

func (r *JSONMaterializerStateRepository) Load(ctx context.Context, repository, taskID string) (*StoredMaterializerState, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	unlock, err := r.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := r.loadLocked()
	if err != nil {
		return nil, err
	}
	for _, state := range disk.States {
		if state.Repository == repository && state.TaskID == taskID {
			copy := cloneStoredMaterializerState(state)
			if _, err := copy.Restore(); err != nil {
				return nil, err
			}
			return &copy, nil
		}
	}
	return nil, ErrMaterializerStateNotFound
}

func (r *JSONMaterializerStateRepository) Store(ctx context.Context, previousCheckpointID string, next StoredMaterializerState) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	if _, err := next.Restore(); err != nil {
		return fmt.Errorf("validate next materializer state: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	unlock, err := r.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := r.loadLocked()
	if err != nil {
		return err
	}
	index := -1
	actual := ""
	for i := range disk.States {
		if disk.States[i].Repository == next.Repository && disk.States[i].TaskID == next.TaskID {
			index, actual = i, disk.States[i].CheckpointID
			break
		}
	}
	if actual != previousCheckpointID {
		return &MaterializerStateConflictError{ExpectedCheckpointID: previousCheckpointID, ActualCheckpointID: actual}
	}
	stored := cloneStoredMaterializerState(next)
	if index < 0 {
		disk.States = append(disk.States, stored)
	} else {
		disk.States[index] = stored
	}
	sort.Slice(disk.States, func(i, j int) bool {
		if disk.States[i].Repository != disk.States[j].Repository {
			return disk.States[i].Repository < disk.States[j].Repository
		}
		return disk.States[i].TaskID < disk.States[j].TaskID
	})
	return r.file.Store(disk)
}

func (r *JSONMaterializerStateRepository) loadLocked() (materializerStateDisk, error) {
	disk, err := r.file.Load()
	if err != nil {
		return materializerStateDisk{}, err
	}
	if disk.Version == 0 {
		disk.Version = materializerStateVersion
	}
	if disk.Version != materializerStateVersion {
		return materializerStateDisk{}, fmt.Errorf("unsupported materializer state version %d", disk.Version)
	}
	if disk.States == nil {
		disk.States = []StoredMaterializerState{}
	}
	return disk, nil
}

func (r *JSONMaterializerStateRepository) lockFile() (func(), error) {
	dir := filepath.Dir(r.file.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create materializer state lock directory: %w", err)
	}
	file, err := os.OpenFile(r.file.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open materializer state lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock materializer state: %w", err)
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); _ = file.Close() }, nil
}

func cloneStoredMaterializerState(input StoredMaterializerState) StoredMaterializerState {
	input.CheckpointEvent = cloneBundleEvent(input.CheckpointEvent)
	input.CheckpointJSON = append([]byte(nil), input.CheckpointJSON...)
	input.ReplayBasisJSON = append([]byte(nil), input.ReplayBasisJSON...)
	input.CheckpointAuthorization = cloneBundleAuthorization(input.CheckpointAuthorization)
	return input
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("context is required")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}
