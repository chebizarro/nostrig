package manifest

import (
	"fmt"
	"strings"
	"time"
)

// Stable API error codes, as the published v1 contract states them. A client
// matches on these rather than on message text.
const (
	CodeBadUserInput            = "BAD_USER_INPUT"
	CodeNotFound                = "NOT_FOUND"
	CodeUnauthenticated         = "UNAUTHENTICATED"
	CodeForbidden               = "FORBIDDEN"
	CodeIncompleteAuthorization = "INCOMPLETE_AUTHORIZATION"
	CodeIncompleteEvidence      = "INCOMPLETE_EVIDENCE"
	CodeStaleIndexSnapshot      = "STALE_INDEX_SNAPSHOT"
	CodeIntegrityViolation      = "INTEGRITY_VIOLATION"
	CodeQueryCostExceeded       = "QUERY_COST_EXCEEDED"
	CodeRateLimited             = "RATE_LIMITED"
	CodeUnavailable             = "UNAVAILABLE"
	CodeConflict                = "CONFLICT"
	CodeCanceled                = "CANCELED"
	CodeInternal                = "INTERNAL"
)

// APIError is one classified refusal from the service.
type APIError struct {
	Code        string
	Message     string
	Remediation string
	Path        []string
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// RateLimitError is a RATE_LIMITED refusal with its retry hint attached.
//
// RetryAfter is read structurally from the response's retry_after_seconds
// extension, the same way the code is read -- never parsed out of the human
// message, whose wording is therefore free to change without breaking any
// client's backoff.
//
// This SDK deliberately does NOT retry automatically. Two reasons, and both are
// about honesty:
//
//   - A silent retry hides latency. A call that took four seconds because it was
//     refused and retried twice looks, to the caller, like a call that took four
//     seconds -- and the caller then tunes timeouts against a number that has
//     nothing to do with the service.
//   - A silent retry amplifies overload. A rate limit is the service saying it
//     has less capacity than the caller wants; answering that by sending the
//     same request again, from every client at once, is precisely the behaviour
//     that turns a busy service into an unavailable one.
//
// The retry decision belongs to the caller, who alone knows whether this work is
// worth waiting for. RetryAfter is what the service said to wait.
type RateLimitError struct {
	APIError
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	if e == nil {
		return ""
	}
	return e.APIError.Error()
}

func (e *RateLimitError) Unwrap() error { return &e.APIError }

// ScopeError is a client-side refusal: the requested method is not admitted by
// the installation this client presents.
//
// It is raised BEFORE the request is sent. The message is byte-identical to the
// coordinator's own refusal, so a caller reads one wording whether the refusal
// came from here or from the wire -- and so this package cannot drift into
// explaining the rule differently from the authority that enforces it.
type ScopeError struct {
	Method   string
	Profiles []ScopeProfile
	Admitted []string
}

func (e *ScopeError) Error() string {
	if e == nil {
		return ""
	}
	return ScopeExceededMessage(e.Profiles, e.Method, e.Admitted)
}

// UnservedMethodError is a method the installation admits and this API exposes
// no field for.
//
// It is a distinct error from ScopeError on purpose: "your installation does not
// allow this" and "this surface does not offer this" are different problems with
// different fixes, and collapsing them would send an integrator to widen a scope
// profile that was never the obstacle.
type UnservedMethodError struct {
	Method string
}

func (e *UnservedMethodError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("method %s is admitted by this installation but the v1 GraphQL API exposes no field for it", e.Method)
}

// parseRetryAfterSeconds reads the retry hint out of the coordinator's exact
// rate-limit wording, "rate-limited, retry after Ns". A message this client
// cannot parse yields a zero duration rather than a guess.
//
// TEMPORARY compatibility shim. The backoff now travels structurally in the
// retry_after_seconds extension (nostrig-hlvo / 7db5bf5); classify reads that
// first and only falls back here when it is absent, i.e. against a server that
// predates the extension. REMOVE this function and its caller once no such
// server can be deployed against this SDK -- the prose parse is then dead and
// RateLimitedMessage's wording stops being a load-bearing machine API. Tracked
// by nostrig-idfs.
func parseRetryAfterSeconds(message string) time.Duration {
	const marker = "retry after "
	index := strings.Index(message, marker)
	if index < 0 {
		return 0
	}
	rest := message[index+len(marker):]
	end := strings.IndexByte(rest, 's')
	if end <= 0 {
		return 0
	}
	seconds := 0
	for _, r := range rest[:end] {
		if r < '0' || r > '9' {
			return 0
		}
		seconds = seconds*10 + int(r-'0')
	}
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

