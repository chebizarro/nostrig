package materializer

import "fmt"

// RejectionCode is a stable machine-readable failure category.
type RejectionCode string

const (
	CodeInvalidEvent            RejectionCode = "invalid_event"
	CodeWrongMaterializerScope  RejectionCode = "wrong_materializer_scope"
	CodeCoordinateMismatch      RejectionCode = "coordinate_mismatch"
	CodeEventIDCollision        RejectionCode = "event_id_collision"
	CodeAuthorizationUnresolved RejectionCode = "authorization_unresolved"
	CodeAuthorizationDenied     RejectionCode = "authorization_denied"
	CodeAuthorityMissing        RejectionCode = "authority_missing"
	CodeMissingSeedProvenance   RejectionCode = "missing_seed_provenance"
	CodeInvalidCausalReference  RejectionCode = "invalid_causal_reference"
	CodeParentRejected          RejectionCode = "parent_rejected"
	CodeInvalidField            RejectionCode = "invalid_field"
	CodeInvalidValue            RejectionCode = "invalid_value"
	CodeIllegalTransition       RejectionCode = "illegal_transition"
	CodeProtocolLimit           RejectionCode = "protocol_limit"
)

// Rejection describes why an event did not affect state.
type Rejection struct {
	Code      RejectionCode `json:"code"`
	Message   string        `json:"message"`
	Retryable bool          `json:"retryable"`
}

// Error is returned by constructor and snapshot operations. Apply failures are
// reported as Rejection values instead.
type Error struct {
	Code    RejectionCode
	Message string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("materializer %s: %s", e.Code, e.Message)
}

func reject(code RejectionCode, retryable bool, format string, args ...any) Rejection {
	return Rejection{Code: code, Message: fmt.Sprintf(format, args...), Retryable: retryable}
}

func cloneRejection(in *Rejection) *Rejection {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}
