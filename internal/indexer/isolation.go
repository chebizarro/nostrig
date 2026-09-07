package indexer

import (
	"errors"
	"fmt"
	"runtime/debug"
)

// ErrRepositoryFoldFailure reports a fold that failed in a way confined to one
// repository.
//
// It exists because a coordinator serves many repositories out of one process
// and one index. Before this, an unexpected panic anywhere in a fold -- a nil
// map in a reducer, an index out of range on a malformed payload that got past
// validation, a bug in one entity family -- unwound past every repository
// boundary and killed the process. One repository's bad event was therefore an
// outage for every tenant on the host, which is the strongest coupling a
// multi-tenant service can have and the least visible.
var ErrRepositoryFoldFailure = errors.New("repository fold failed")

// FoldPanicError is a recovered fold panic, attributed to the repository whose
// work caused it.
//
// The stack is retained because a contained panic is still a defect: containing
// it must make the process survivable, not make the bug invisible. A caller
// that logs this gets the same diagnostic a crash would have produced.
type FoldPanicError struct {
	Repository string
	Value      any
	Stack      []byte
}

func (e *FoldPanicError) Error() string {
	return fmt.Sprintf("%s: repository %s panicked during its fold: %v",
		ErrRepositoryFoldFailure, e.Repository, e.Value)
}

func (e *FoldPanicError) Unwrap() error { return ErrRepositoryFoldFailure }

// containFold runs one repository's fold with its panics converted into errors
// attributed to that repository.
//
// It is deliberately narrow. It does NOT recover panics from the store, from
// another repository's goroutine, or from anywhere outside the fold it wraps;
// it recovers exactly the work whose blast radius should be one tenant. And it
// never turns a panic into a success: the caller receives an error, the
// repository's round is released by the deferred unlock it already had, and the
// projection it was building stays in its staging generation for inspection
// rather than being activated.
//
// Runtime conditions that are genuinely process-wide -- an out-of-memory kill,
// a stack exhaustion, a fatal runtime error -- are not recoverable in Go and are
// not claimed to be. What this contains is the class that is: a bug in fold code
// reached by one repository's events.
func containFold(repository string, fold func() error) error {
	return containFoldAttributed(func() string { return repository }, fold)
}

// containFoldAttributed is containFold for callers whose repository is not known
// cheaply up front.
//
// The attribution function runs ONLY inside the recover branch. Ingest would
// otherwise have to decode every event twice -- once to name the tenant for a
// panic that will not happen, and once to actually fold it -- which is a real
// cost on the hottest path in the system paid for an error case that is
// essentially never taken.
func containFoldAttributed(attribute func() string, fold func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			repository := "(undetermined)"
			if attribute != nil {
				if named := attribute(); named != "" {
					repository = named
				}
			}
			err = &FoldPanicError{Repository: repository, Value: recovered, Stack: debug.Stack()}
		}
	}()
	return fold()
}

// IsRepositoryFoldFailure reports whether err is a contained per-repository
// fold failure. A caller serving several repositories uses it to decide that
// this repository is degraded while the others are not.
func IsRepositoryFoldFailure(err error) bool {
	return errors.Is(err, ErrRepositoryFoldFailure)
}
