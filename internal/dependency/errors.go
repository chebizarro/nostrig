package dependency

import (
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

var (
	ErrGraphIncomplete  = errors.New("dependency graph is incomplete")
	ErrSnapshotChanged  = errors.New("dependency graph snapshot changed")
	ErrPolicyUnresolved = errors.New("dependency policy is unresolved")
	ErrPolicyChanged    = errors.New("dependency policy changed")
	ErrFrontierMismatch = errors.New("dependency graph task frontier does not match materializer checkpoint")
)

// IncompleteGraphError preserves the completeness evidence that made mutation
// validation fail closed.
type IncompleteGraphError struct {
	Completeness indexstore.Completeness
	Reason       indexstore.ReasonCode
}

func (e *IncompleteGraphError) Error() string {
	return fmt.Sprintf("%v: %s (%s)", ErrGraphIncomplete, e.Completeness, e.Reason)
}
func (e *IncompleteGraphError) Unwrap() error { return ErrGraphIncomplete }

// SnapshotChangedError identifies both sides of a failed optimistic graph read.
type SnapshotChangedError struct {
	Expected string
	Actual   string
}

func (e *SnapshotChangedError) Error() string {
	return fmt.Sprintf("%v: expected %s, found %s", ErrSnapshotChanged, e.Expected, e.Actual)
}
func (e *SnapshotChangedError) Unwrap() error { return ErrSnapshotChanged }

// FrontierMismatchError binds a stale graph to the task checkpoint used by the
// dual-write planner.
type FrontierMismatchError struct {
	TaskID   string
	Expected string
	Actual   string
}

func (e *FrontierMismatchError) Error() string {
	return fmt.Sprintf("%v for task %s: expected %s, found %s", ErrFrontierMismatch, e.TaskID, e.Expected, e.Actual)
}
func (e *FrontierMismatchError) Unwrap() error { return ErrFrontierMismatch }

// CycleError is returned for the first deterministic forbidden cycle closed by
// a sorted addition. Path is the complete cycle, including the repeated start.
type CycleError struct {
	EdgeID   string   `json:"edge_id"`
	Relation Relation `json:"relation"`
	Path     []string `json:"path"`
}

func (e *CycleError) Error() string {
	return fmt.Sprintf("dependency edge %s (%s) closes cycle %v", e.EdgeID, e.Relation, e.Path)
}
