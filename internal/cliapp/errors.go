// Package cliapp contains CLI-neutral application orchestration shared by the
// native Manifest command and compatibility shells. It never owns a renderer
// or a process exit-code table.
package cliapp

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// ErrorKind is a renderer-neutral command outcome category.
type ErrorKind string

const (
	ErrorInternal       ErrorKind = "internal"
	ErrorUsage          ErrorKind = "usage"
	ErrorConflict       ErrorKind = "conflict"
	ErrorNotFound       ErrorKind = "not_found"
	ErrorTimeout        ErrorKind = "timeout"
	ErrorRejected       ErrorKind = "rejected"
	ErrorIncomplete     ErrorKind = "incomplete"
	ErrorHygiene        ErrorKind = "hygiene"
	ErrorIntegrity      ErrorKind = "integrity"
	ErrorNotImplemented ErrorKind = "not_implemented"
	ErrorCanceled       ErrorKind = "canceled"
)

// QueueEntryConflict identifies one queue entry that conflicted during a flush.
// Reason is the bounded, redacted per-entry rejection retained by the queue.
type QueueEntryConflict struct {
	EntryID string `json:"entry_id"`
	Reason  string `json:"reason"`
}

// OutcomeError attaches a stable category and safe remediation metadata to an
// error without choosing a CLI's numeric exit code or output schema.
type OutcomeError struct {
	Kind            ErrorKind
	Code            RefusalCode
	Remediation     string
	Ambiguous       bool
	RequestEventID  string
	ConflictDetails []QueueEntryConflict
	Err             error
}

func (e *OutcomeError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *OutcomeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Outcome creates a classified error. code is a stable renderer-facing token;
// it must not contain secrets or raw remote payloads.
func Outcome(kind ErrorKind, code RefusalCode, remediation string, err error) error {
	if err == nil {
		return nil
	}
	return &OutcomeError{Kind: kind, Code: RefusalCode(strings.TrimSpace(string(code))), Remediation: strings.TrimSpace(remediation), Err: err}
}

func Internal(code RefusalCode, err error) error {
	return Outcome(ErrorInternal, code, "", err)
}

func Usage(code RefusalCode, err error) error {
	return Outcome(ErrorUsage, code, "review the command's supported arguments with --help", err)
}

func Conflict(code RefusalCode, err error) error {
	return ConflictWithDetails(code, nil, err)
}

func ConflictWithDetails(code RefusalCode, details []QueueEntryConflict, err error) error {
	outcome, _ := Outcome(ErrorConflict, code, "refresh the task and retry against its current revision", err).(*OutcomeError)
	if outcome == nil {
		return nil
	}
	outcome.ConflictDetails = append([]QueueEntryConflict(nil), details...)
	return outcome
}

func NotFound(code RefusalCode, err error) error {
	return Outcome(ErrorNotFound, code, "verify the canonical ID or an exact display alias", err)
}

func Timeout(code RefusalCode, err error) error {
	return Outcome(ErrorTimeout, code, "retry or increase --timeout; the remote outcome may be ambiguous", err)
}

func Rejected(code RefusalCode, err error) error {
	return Outcome(ErrorRejected, code, "review the authoritative policy rejection", err)
}

func Incomplete(code RefusalCode, remediation string, err error) error {
	return Outcome(ErrorIncomplete, code, remediation, err)
}

func Hygiene(code RefusalCode, err error) error {
	return Outcome(ErrorHygiene, code, "resolve the reported hygiene findings", err)
}

func Integrity(code RefusalCode, err error) error {
	return Outcome(ErrorIntegrity, code, "repair or rebuild the Manifest index before retrying", err)
}

func NotImplemented(code RefusalCode, remediation string, err error) error {
	return Outcome(ErrorNotImplemented, code, remediation, err)
}

// Classify maps typed application errors and the existing stable Manifest
// evidence errors into a shared category. Native Manifest remains free to
// preserve its current numeric exits and renderer contracts.
func Classify(err error) ErrorKind {
	if err == nil {
		return ""
	}
	var outcome *OutcomeError
	if errors.As(err, &outcome) && outcome.Kind != "" {
		return outcome.Kind
	}
	if errors.Is(err, context.Canceled) {
		return ErrorCanceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrorTimeout
	}
	if errors.Is(err, indexstore.ErrInvalidQueryCursor) {
		return ErrorUsage
	}
	if errors.Is(err, indexstore.ErrRevisionNotFound) {
		return ErrorNotFound
	}
	if errors.Is(err, indexstore.ErrHistoryIncomplete) || errors.Is(err, indexstore.ErrRevisionUnavailable) ||
		errors.Is(err, indexstore.ErrSchemaTooNew) || errors.Is(err, indexstore.ErrSchemaMigrationRequired) ||
		errors.Is(err, indexstore.ErrSchemaChecksumMismatch) || errors.Is(err, indexstore.ErrSearchUnavailable) ||
		errors.Is(err, indexstore.ErrDuplicateScanLimit) || errors.Is(err, indexstore.ErrHygieneScanLimit) ||
		errors.Is(err, indexstore.ErrHierarchyDepthLimit) || errors.Is(err, indexstore.ErrHierarchyNodeLimit) ||
		nip34.IsQueryTruncated(err) || nip34.IsPartialFetch(err) ||
		// No relay proved the query, so nothing was established -- including,
		// during a coordinated mutation, whether the coordinator ever saw the
		// command. That is the same answer a read gives when its evidence is
		// unproven, and it is not an internal fault of this process
		// (nostrig-kzp).
		nip34.IsRelayUnreachable(err) {
		return ErrorIncomplete
	}
	if errors.Is(err, indexstore.ErrIntegrityViolation) || errors.Is(err, indexstore.ErrCorruptCanonicalJSON) || errors.Is(err, indexstore.ErrCorruptReplayBasis) {
		return ErrorIntegrity
	}

	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "unknown flag"), strings.Contains(message, "required"), strings.Contains(message, "invalid argument"):
		log.Printf("cliapp.Classify: substring-fallback classified %q as usage", message)
		return ErrorUsage
	case strings.Contains(message, "stale_revision"), strings.Contains(message, "already_claimed"),
		strings.Contains(message, "generation_stale"), strings.Contains(message, "hierarchy_stale"), strings.Contains(message, "projection_stale"):
		return ErrorConflict
	case strings.Contains(message, "not found"):
		log.Printf("cliapp.Classify: substring-fallback classified %q as not_found", message)
		return ErrorNotFound
	case strings.Contains(message, "incomplete"):
		log.Printf("cliapp.Classify: substring-fallback classified %q as incomplete", message)
		return ErrorIncomplete
	case strings.Contains(message, "deadline exceeded"), strings.Contains(message, "timed out"), strings.Contains(message, "timeout"):
		log.Printf("cliapp.Classify: substring-fallback classified %q as timeout", message)
		return ErrorTimeout
	default:
		return ErrorInternal
	}
}

// ErrorConflictDetails returns a defensive copy of per-entry queue conflict
// details carried by err. Non-conflict and aggregate-only errors return nil.
func ErrorConflictDetails(err error) []QueueEntryConflict {
	var outcome *OutcomeError
	if !errors.As(err, &outcome) || len(outcome.ConflictDetails) == 0 {
		return nil
	}
	return append([]QueueEntryConflict(nil), outcome.ConflictDetails...)
}

// ErrorMetadata returns a stable error code and optional remediation. Untyped
// errors receive their classified kind as the code.
func ErrorMetadata(err error) (kind ErrorKind, code, remediation string, ambiguous bool, requestEventID string) {
	kind = Classify(err)
	code = string(kind)
	var outcome *OutcomeError
	if errors.As(err, &outcome) {
		if outcome.Code != "" {
			code = string(outcome.Code)
		}
		return kind, code, outcome.Remediation, outcome.Ambiguous, outcome.RequestEventID
	}
	return kind, code, "", false, ""
}
