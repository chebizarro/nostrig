// Package graphql is the Manifest Collaboration API: a schema-first GraphQL
// facade over the landed read services, for third-party integrations only.
//
// It is not a domain layer. Every field delegates to a service that already
// owns the semantics, the visibility rule, and the completeness evidence for
// what it answers; this package translates arguments, enforces request bounds,
// and renders results. Nothing in the Manifest web client may depend on it: the
// web client is a Nostr peer, and every capability here is also reachable by a
// relay-direct client reading the same signed events.
package graphql

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Stable API error codes. They are the contract an integration matches on, so
// they are deliberately a closed vocabulary rather than the message text of
// whichever landed service refused.
const (
	// CodeBadUserInput is a malformed document, variable, argument, cursor, or
	// filter. Nothing was read.
	CodeBadUserInput = "BAD_USER_INPUT"
	// CodeNotFound covers both a nonexistent object and one the caller may not
	// see. The two are deliberately indistinguishable: telling a caller that an
	// object exists but is not theirs is itself the disclosure the visibility
	// rules exist to prevent.
	CodeNotFound = "NOT_FOUND"
	// CodeUnauthenticated is a missing or invalid request identity.
	CodeUnauthenticated = "UNAUTHENTICATED"
	// CodeForbidden is a current, resolved grant that does not admit the
	// requested method. It is never returned for an object the caller may not
	// see; that is CodeNotFound.
	CodeForbidden = "FORBIDDEN"
	// CodeIncompleteAuthorization is unresolved or incomplete grant evidence.
	// It is a fail-closed refusal, never a denial and never a fallback.
	CodeIncompleteAuthorization = "INCOMPLETE_AUTHORIZATION"
	// CodeIncompleteEvidence is a projection that cannot prove it is complete.
	// Pass allowIncomplete to receive the qualified answer instead.
	CodeIncompleteEvidence = "INCOMPLETE_EVIDENCE"
	// CodeStaleIndexSnapshot is an active generation that changed while the
	// result was being read. The data is discarded rather than returned mixed.
	CodeStaleIndexSnapshot = "STALE_INDEX_SNAPSHOT"
	// CodeIntegrityViolation is a projection that disagrees with itself.
	CodeIntegrityViolation = "INTEGRITY_VIOLATION"
	// CodeQueryCostExceeded is a request whose declared work exceeds the
	// per-request budget.
	CodeQueryCostExceeded = "QUERY_COST_EXCEEDED"
	// CodeRateLimited is an installation that has spent its request budget. It
	// is deliberately distinct from CodeForbidden: the grant admits this
	// request and will admit it again shortly, so a client should retry rather
	// than re-authorize.
	CodeRateLimited = "RATE_LIMITED"
	// CodeUnavailable is a dependency this deployment does not have, or a
	// repository with no active generation.
	CodeUnavailable = "UNAVAILABLE"
	// CodeConflict is an optimistic-concurrency refusal.
	CodeConflict = "CONFLICT"
	// CodeCanceled is a request the caller abandoned or that timed out.
	CodeCanceled = "CANCELED"
	// CodeInternal is a fault in this service.
	CodeInternal = "INTERNAL"
)

// Error is one classified API failure. It implements the extension interface
// graphql-go looks for, so the stable code travels in the response extensions
// rather than being parsed out of a message.
type Error struct {
	Code            string
	Message         string
	Remediation     string
	// RetryAfter is the interval a RATE_LIMITED refusal tells the caller to
	// wait. It is emitted as the retry_after_seconds extension so a client reads
	// the backoff structurally, the same way it reads the code, rather than
	// parsing it out of the human message.
	RetryAfter      time.Duration
	ConflictDetails []cliapp.QueueEntryConflict
	err             error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// Extensions is the graphql-go hook that puts the stable code on the wire.
func (e *Error) Extensions() map[string]interface{} {
	if e == nil {
		return nil
	}
	extensions := map[string]interface{}{"code": e.Code}
	if e.Remediation != "" {
		extensions["remediation"] = e.Remediation
	}
	if len(e.ConflictDetails) > 0 {
		extensions["conflict_details"] = e.ConflictDetails
	}
	if e.RetryAfter > 0 {
		extensions["retry_after_seconds"] = retryAfterSeconds(e.RetryAfter)
	}
	return extensions
}

func apiError(code, message string) *Error {
	return &Error{Code: code, Message: message}
}

func wrapError(code string, err error) *Error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Message: err.Error(), err: err}
}

// classify maps a landed service error onto the stable API vocabulary.
//
// It reads the shared cliapp classification first, so this facade cannot invent
// a second opinion about what an error means, and then narrows the few cases
// where HTTP has a more specific answer than a CLI does.
func classify(err error) *Error {
	if err == nil {
		return nil
	}
	var already *Error
	if errors.As(err, &already) {
		return already
	}
	switch {
	case errors.Is(err, context.Canceled):
		return wrapError(CodeCanceled, err)
	case errors.Is(err, context.DeadlineExceeded):
		return wrapError(CodeCanceled, err)
	case errors.Is(err, taskfabric.ErrProjectedReadUnsupported):
		return wrapError(CodeBadUserInput, err)
	case errors.Is(err, indexstore.ErrInvalidQueryCursor):
		return wrapError(CodeBadUserInput, err)
	case errors.Is(err, indexstore.ErrRevisionNotFound), errors.Is(err, indexstore.ErrAmbiguousAlias):
		return wrapError(CodeNotFound, err)
	case errors.Is(err, indexstore.ErrGenerationChanged):
		return wrapError(CodeStaleIndexSnapshot, err)
	}
	kind, code, remediation, _, _ := cliapp.ErrorMetadata(err)
	mapped := &Error{Message: err.Error(), Remediation: remediation, ConflictDetails: cliapp.ErrorConflictDetails(err), err: err}
	switch kind {
	case cliapp.ErrorUsage:
		mapped.Code = CodeBadUserInput
	case cliapp.ErrorNotFound:
		mapped.Code = CodeNotFound
	case cliapp.ErrorIncomplete:
		mapped.Code = CodeIncompleteEvidence
	case cliapp.ErrorIntegrity:
		mapped.Code = CodeIntegrityViolation
	case cliapp.ErrorConflict:
		mapped.Code = CodeConflict
	case cliapp.ErrorTimeout, cliapp.ErrorCanceled:
		mapped.Code = CodeCanceled
	case cliapp.ErrorRejected:
		mapped.Code = CodeForbidden
	case cliapp.ErrorNotImplemented:
		mapped.Code = CodeUnavailable
	default:
		mapped.Code = CodeInternal
	}
	// A refusal a dispatcher writes as "... is unavailable" is a missing
	// deployment dependency, not a fault in this process. Reporting it as
	// INTERNAL would send an operator looking for a bug in the wrong place.
	if mapped.Code == CodeInternal && strings.Contains(strings.ToLower(err.Error()), "is unavailable") {
		mapped.Code = CodeUnavailable
	}
	if mapped.Code == CodeInternal && code != "" && code != string(cliapp.ErrorInternal) {
		mapped.Remediation = remediation
	}
	return mapped
}

func badInput(format string, args ...any) *Error {
	return apiError(CodeBadUserInput, fmt.Sprintf(format, args...))
}
