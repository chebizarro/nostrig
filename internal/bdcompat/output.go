package bdcompat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/chebizarro/nostrig/internal/cliapp"
)

// Compatibility output schemas. These are Manifest's own bd-shaped envelopes.
// Manifest deliberately does not claim wire or byte compatibility with bd
// internals, so the schema identifiers are namespaced to Manifest.
const (
	ResultSchema = "manifest.bd.command.v1"
	ErrorSchema  = "manifest.bd.error.v1"
)

// Frozen bd exit codes. Native Manifest keeps its own separate table.
const (
	// ExitSuccess is a completely rendered successful result.
	ExitSuccess = 0
	// ExitInternal covers internal, integrity, and output failures.
	ExitInternal = 1
	// ExitUsage is a usage error or an invalid compatibility value.
	ExitUsage = 2
	// ExitConflict covers conflict, ambiguity, and stale revision.
	ExitConflict = 3
	// ExitNotFound means the identifier resolved to nothing.
	ExitNotFound = 4
	// ExitTimeout means the outcome may be ambiguous remotely.
	ExitTimeout = 5
	// ExitRejected is an authoritative policy or remote rejection.
	ExitRejected = 6
	// ExitIncomplete means the evidence is incomplete or the projection is
	// unrepresentable in the Beads presentation.
	ExitIncomplete = 7
	// ExitHygiene is an authoritative hygiene failure; the report is still
	// emitted on stdout first.
	ExitHygiene = 8
	// ExitNotImplemented is a recognized command with no landed backend.
	ExitNotImplemented = 9
	// ExitCanceled is signal cancellation.
	ExitCanceled = 130
)

func knownExitCode(code int) bool {
	switch code {
	case ExitSuccess, ExitInternal, ExitUsage, ExitConflict, ExitNotFound, ExitTimeout,
		ExitRejected, ExitIncomplete, ExitHygiene, ExitNotImplemented, ExitCanceled:
		return true
	default:
		return false
	}
}

// ResultEnvelope is the single object emitted on stdout by a successful finite
// command in --json mode.
type ResultEnvelope struct {
	Schema   string   `json:"schema"`
	Command  string   `json:"command"`
	Data     any      `json:"data"`
	Warnings []string `json:"warnings,omitempty"`
}

// ErrorDetail carries a stable code plus safe remediation metadata. It never
// contains secrets or raw remote payloads.
type ErrorDetail struct {
	Code            string                      `json:"code"`
	Message         string                      `json:"message"`
	Remediation     string                      `json:"remediation"`
	Ambiguous       bool                        `json:"ambiguous"`
	RequestEventID  string                      `json:"request_event_id"`
	ConflictDetails []cliapp.QueueEntryConflict `json:"conflict_details,omitempty"`
}

// ErrorEnvelope is the single object emitted on stderr when a command fails.
// stdout stays empty.
type ErrorEnvelope struct {
	Schema  string      `json:"schema"`
	Command string      `json:"command"`
	Error   ErrorDetail `json:"error"`
}

// CommandError binds a failure to the bd command path that produced it so the
// renderer can name the command without threading it through every service.
type CommandError struct {
	Command string
	Err     error
}

func (e *CommandError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *CommandError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// WithCommand annotates err with a bd command path, preserving any existing
// inner annotation.
func WithCommand(command string, err error) error {
	if err == nil {
		return nil
	}
	var existing *CommandError
	if errors.As(err, &existing) {
		return err
	}
	return &CommandError{Command: strings.TrimSpace(command), Err: err}
}

// CommandOf returns the annotated command path, or fallback.
func CommandOf(err error, fallback string) string {
	var annotated *CommandError
	if errors.As(err, &annotated) && annotated.Command != "" {
		return annotated.Command
	}
	return fallback
}

// ExitCode maps a shared application outcome onto the frozen bd exit table.
func ExitCode(err error) int {
	if err == nil {
		return ExitSuccess
	}
	switch cliapp.Classify(err) {
	case cliapp.ErrorUsage:
		return ExitUsage
	case cliapp.ErrorConflict:
		return ExitConflict
	case cliapp.ErrorNotFound:
		return ExitNotFound
	case cliapp.ErrorTimeout:
		return ExitTimeout
	case cliapp.ErrorRejected:
		return ExitRejected
	case cliapp.ErrorIncomplete:
		return ExitIncomplete
	case cliapp.ErrorHygiene:
		return ExitHygiene
	case cliapp.ErrorNotImplemented:
		return ExitNotImplemented
	case cliapp.ErrorCanceled:
		return ExitCanceled
	case cliapp.ErrorIntegrity:
		return ExitInternal
	default:
		return ExitInternal
	}
}

// NewErrorEnvelope builds the stable error object for err.
func NewErrorEnvelope(command string, err error) ErrorEnvelope {
	_, code, remediation, ambiguous, requestEventID := cliapp.ErrorMetadata(err)
	message := ""
	if err != nil {
		message = err.Error()
	}
	return ErrorEnvelope{
		Schema:  ErrorSchema,
		Command: CommandOf(err, command),
		Error: ErrorDetail{
			Code:            code,
			Message:         message,
			Remediation:     remediation,
			Ambiguous:       ambiguous,
			RequestEventID:  requestEventID,
			ConflictDetails: cliapp.ErrorConflictDetails(err),
		},
	}
}

// RenderError writes exactly one diagnostic to stderr and never touches stdout.
// In JSON mode it is one ErrorEnvelope object; otherwise it is a single
// human-readable line plus an optional remediation line.
func RenderError(stderr io.Writer, jsonMode bool, command string, err error) error {
	if err == nil || stderr == nil {
		return nil
	}
	if jsonMode {
		encoder := json.NewEncoder(stderr)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(NewErrorEnvelope(command, err))
	}
	_, _, remediation, _, _ := cliapp.ErrorMetadata(err)
	if _, writeErr := fmt.Fprintf(stderr, "bd: %s\n", err.Error()); writeErr != nil {
		return writeErr
	}
	if strings.TrimSpace(remediation) == "" {
		return nil
	}
	_, writeErr := fmt.Fprintf(stderr, "bd: remediation: %s\n", remediation)
	return writeErr
}

// RenderResult commits one fully rendered success payload to stdout. It marshals
// first so a marshalling failure cannot leave partial output behind.
func RenderResult(ctx context.Context, stdout io.Writer, envelope ResultEnvelope) error {
	if stdout == nil {
		return fmt.Errorf("stdout writer is required")
	}
	if envelope.Schema == "" {
		envelope.Schema = ResultSchema
	}
	transaction := cliapp.NewOutputTransaction(0, "")
	defer transaction.Close()

	encoder := json.NewEncoder(transaction)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(envelope); err != nil {
		return cliapp.Outcome(cliapp.ErrorInternal, "render_failed", "", fmt.Errorf("render bd result: %w", err))
	}
	return transaction.CommitTo(ctx, stdout)
}

// NotImplementedError builds the deterministic failure for a cataloged stub.
func NotImplementedError(spec CommandSpec) error {
	return WithCommand(spec.Name(), cliapp.NotImplemented(
		"not_implemented",
		spec.StubRemediation,
		errors.New(spec.StubDiagnostic),
	))
}

// UsageError builds a bd usage failure with a stable code.
func UsageError(command string, code cliapp.RefusalCode, err error) error {
	return WithCommand(command, cliapp.Usage(code, err))
}
