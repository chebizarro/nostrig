package formula

import (
	"errors"
	"fmt"
)

const (
	CodeDecode           = "formula_decode"
	CodeUnknownField     = "formula_unknown_field"
	CodeLimitExceeded    = "formula_limit_exceeded"
	CodeCompositionCycle = "formula_composition_cycle"
	CodeRevisionMismatch = "formula_revision_mismatch"
	CodeVariableMissing  = "variable_missing"
	CodeVariableType     = "variable_type_mismatch"
	CodeSubstitution     = "substitution_invalid"
	CodeProtoDigest      = "proto_digest_mismatch"
	CodeDependencyCycle  = "formula_dependency_cycle"
	CodePathEscape       = "formula_path_escape"
)

// Error is a stable, sanitized compiler failure. Detail never includes variable
// values; callers may safely expose it in CLI validation reports.
type Error struct {
	Code   string `json:"code"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
	Err    error  `json:"-"`
}

func (e *Error) Error() string {
	if e.Path == "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code + " at " + e.Path + ": " + e.Detail
}

func (e *Error) Unwrap() error { return e.Err }

func domainError(code, path, format string, values ...any) error {
	return &Error{Code: code, Path: path, Detail: fmt.Sprintf(format, values...)}
}

func wrapError(code, path, detail string, err error) error {
	if err == nil {
		return nil
	}
	var existing *Error
	if errors.As(err, &existing) {
		return err
	}
	return &Error{Code: code, Path: path, Detail: detail, Err: err}
}

func ErrorCode(err error) string {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Code
	}
	return CodeDecode
}
