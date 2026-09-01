package cliapp

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestClassifyTypedOutcomesWinOverHeuristics(t *testing.T) {
	// The message would classify as not-found by substring, but the explicit
	// category must win so callers can rely on typed outcomes.
	err := Conflict("stale", errors.New("task not found in the working set"))
	if got := Classify(err); got != ErrorConflict {
		t.Fatalf("Classify = %q, want conflict", got)
	}
}

func TestClassifyEvidenceErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want ErrorKind
	}{
		{"canceled", context.Canceled, ErrorCanceled},
		{"deadline", context.DeadlineExceeded, ErrorTimeout},
		{"cursor", indexstore.ErrInvalidQueryCursor, ErrorUsage},
		{"revision missing", indexstore.ErrRevisionNotFound, ErrorNotFound},
		{"history incomplete", indexstore.ErrHistoryIncomplete, ErrorIncomplete},
		{"schema too new", indexstore.ErrSchemaTooNew, ErrorIncomplete},
		{"integrity", indexstore.ErrIntegrityViolation, ErrorIntegrity},
		{"wrapped incomplete", fmt.Errorf("read timeline: %w", indexstore.ErrRevisionUnavailable), ErrorIncomplete},
		{"unknown", errors.New("something else"), ErrorInternal},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := Classify(testCase.err); got != testCase.want {
				t.Fatalf("Classify = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestClassifyNilIsEmpty(t *testing.T) {
	if got := Classify(nil); got != "" {
		t.Fatalf("Classify(nil) = %q, want empty", got)
	}
}

func TestErrorMetadataExposesStableCodeAndRemediation(t *testing.T) {
	err := NotImplemented("not_implemented", "use manifest molecule pour", errors.New("mol bond has no backend"))
	kind, code, remediation, ambiguous, requestEventID := ErrorMetadata(err)
	if kind != ErrorNotImplemented {
		t.Errorf("kind = %q", kind)
	}
	if code != "not_implemented" {
		t.Errorf("code = %q", code)
	}
	if remediation != "use manifest molecule pour" {
		t.Errorf("remediation = %q", remediation)
	}
	if ambiguous || requestEventID != "" {
		t.Errorf("unexpected ambiguity metadata: %v %q", ambiguous, requestEventID)
	}
}

func TestErrorMetadataFallsBackToClassifiedKind(t *testing.T) {
	_, code, remediation, _, _ := ErrorMetadata(errors.New("boom"))
	if code != string(ErrorInternal) {
		t.Errorf("code = %q, want %q", code, ErrorInternal)
	}
	if remediation != "" {
		t.Errorf("remediation = %q, want empty", remediation)
	}
}

func TestOutcomeUnwrapsToTheOriginalError(t *testing.T) {
	sentinel := errors.New("root cause")
	err := Rejected("policy", fmt.Errorf("mutation refused: %w", sentinel))
	if !errors.Is(err, sentinel) {
		t.Fatal("outcome must preserve the wrapped cause")
	}
	if Outcome(ErrorUsage, "x", "y", nil) != nil {
		t.Fatal("Outcome(nil) must be nil")
	}
}
