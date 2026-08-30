package dependency

import (
	"context"
	"time"
)

// ClaimState is the closed readiness-facing claim evidence vocabulary.
type ClaimState string

const (
	ClaimStateNone        ClaimState = "none"
	ClaimStateConfirmed   ClaimState = "confirmed"
	ClaimStateEventual    ClaimState = "eventual"
	ClaimStateUnavailable ClaimState = "unavailable"
)

func (s ClaimState) valid() bool {
	switch s {
	case ClaimStateNone, ClaimStateConfirmed, ClaimStateEventual, ClaimStateUnavailable:
		return true
	default:
		return false
	}
}

// TaskClaimState is immutable claim evidence resolved against one graph
// snapshot. Confirmed and eventual states are live only while at is strictly
// before ExpiresAt.
type TaskClaimState struct {
	TaskID        string     `json:"task_id"`
	State         ClaimState `json:"state"`
	Worker        string     `json:"worker,omitempty"`
	LeaseID       string     `json:"lease_id,omitempty"`
	ExpiresAt     time.Time  `json:"expires_at,omitempty"`
	ProofRevision string     `json:"proof_revision,omitempty"`
	Detail        string     `json:"detail,omitempty"`
}

// ClaimStateProvider projects coordination state for the exact snapshot and
// caller-supplied evaluation time. Implementations must not retain or mutate
// the snapshot value.
type ClaimStateProvider interface {
	ResolveClaims(context.Context, GraphSnapshot, time.Time) ([]TaskClaimState, error)
}

func (s TaskClaimState) activeAt(at time.Time) bool {
	return (s.State == ClaimStateConfirmed || s.State == ClaimStateEventual) &&
		!s.ExpiresAt.IsZero() && at.Before(s.ExpiresAt)
}
