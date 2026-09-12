package nostr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
)

// ApprovalState is the canonical payload of a kind-30900 approval-state
// projection. It mirrors schemas/control-plane/approval-state.cue
// (cascadia.approval-state.v1).
//
// Approver and ApprovalSignature carry the detached Tier-2 approval. The event
// that publishes this payload is authored by the coordinator canonical author,
// never by the approver: the outer event pubkey authenticates the coordinator,
// and the detached signature inside this payload is the sole evidence of
// approval authority.
type ApprovalState struct {
	Method            string            `json:"method"`
	PathsHash         string            `json:"paths_hash"`
	Expiry            string            `json:"expiry"`
	Decision          string            `json:"decision"`
	Approver          string            `json:"approver"`
	ApprovalSignature string            `json:"approval_signature"`
	IssuedAt          string            `json:"issued_at"`
	Reason            string            `json:"reason,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
}

// BuildApprovalStateEvent builds the kind-30900 approval-state projection for
// one Tier-2 approval coordinate at d="approval:<method>:<paths-hash>". It does
// not sign: exactly as BuildTaskStateEvent does, the caller's signer signs the
// returned event under canonicalAuthor.
func BuildApprovalStateEvent(approval ApprovalState, canonicalAuthor string, now time.Time) (*gonostr.Event, error) {
	canonicalAuthor, err := canonicalPubKey(canonicalAuthor)
	if err != nil {
		return nil, err
	}
	approval, err = normalizeApprovalState(approval)
	if err != nil {
		return nil, err
	}
	content, err := json.Marshal(approval)
	if err != nil {
		return nil, fmt.Errorf("encode approval state: %w", err)
	}
	tags := gonostr.Tags{
		{"d", approvalStateD(approval.Method, approval.PathsHash)},
		{"domain", "approval"},
		{"schema", ApprovalStateSchemaV1},
		{"method", approval.Method},
		{"approver", approval.Approver},
		{"decision", approval.Decision},
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return &gonostr.Event{
		Kind:      gonostr.Kind(KindCanonicalState),
		CreatedAt: gonostr.Timestamp(now.Unix()),
		Tags:      tags,
		Content:   string(content),
	}, nil
}

// ParseApprovalStateEvent parses a kind-30900 approval-state projection. It
// requires the mirror tags (method, approver, decision) to agree with the
// content payload and rejects any d tag that is not the exact
// "approval:<method>:<paths-hash>" coordinate.
//
// The parsed Approver is the sole source of approver identity. The outer event
// pubkey is never read as the approver, so an event whose outer pubkey is the
// approver's is parsed identically to one whose outer pubkey is the coordinator's.
func ParseApprovalStateEvent(ev *gonostr.Event) (*ApprovalState, error) {
	if ev == nil {
		return nil, fmt.Errorf("event is nil")
	}
	if ev.Kind != KindCanonicalState {
		return nil, fmt.Errorf("unexpected kind %d", ev.Kind)
	}
	d, err := exactlyOneTag(ev, "d")
	if err != nil || !strings.HasPrefix(d, "approval:") || strings.TrimPrefix(d, "approval:") == "" {
		return nil, fmt.Errorf("approval state requires exactly one d=approval:<method>:<paths-hash>")
	}
	if schema, err := exactlyOneTag(ev, "schema"); err != nil || schema != ApprovalStateSchemaV1 {
		return nil, fmt.Errorf("unsupported approval state schema")
	}
	if domain, err := exactlyOneTag(ev, "domain"); err != nil || domain != "approval" {
		return nil, fmt.Errorf("approval state requires domain=approval")
	}
	var approval ApprovalState
	dec := json.NewDecoder(bytes.NewBufferString(ev.Content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&approval); err != nil {
		return nil, fmt.Errorf("decode approval state: %w", err)
	}
	if err := ensureDecoderEOF(dec); err != nil {
		return nil, err
	}
	approval, err = normalizeApprovalState(approval)
	if err != nil {
		return nil, err
	}
	if d != approvalStateD(approval.Method, approval.PathsHash) {
		return nil, fmt.Errorf("approval content coordinate does not match d tag")
	}
	if err := requireOptionalTagAgreement(ev, "method", approval.Method); err != nil {
		return nil, err
	}
	if err := requireOptionalTagAgreement(ev, "approver", approval.Approver); err != nil {
		return nil, err
	}
	if err := requireOptionalTagAgreement(ev, "decision", approval.Decision); err != nil {
		return nil, err
	}
	return &approval, nil
}

func approvalStateD(method, pathsHash string) string {
	return "approval:" + method + ":" + pathsHash
}

func normalizeApprovalState(approval ApprovalState) (ApprovalState, error) {
	approval.Method = strings.TrimSpace(approval.Method)
	approval.PathsHash = strings.ToLower(strings.TrimSpace(approval.PathsHash))
	approval.Expiry = strings.TrimSpace(approval.Expiry)
	approval.Decision = strings.ToLower(strings.TrimSpace(approval.Decision))
	approval.Approver = strings.ToLower(strings.TrimSpace(approval.Approver))
	approval.ApprovalSignature = strings.TrimSpace(approval.ApprovalSignature)
	approval.IssuedAt = strings.TrimSpace(approval.IssuedAt)
	approval.Reason = strings.TrimSpace(approval.Reason)
	switch {
	case approval.Method == "":
		return approval, fmt.Errorf("approval method is required")
	case strings.Contains(approval.Method, ":"):
		return approval, fmt.Errorf("approval method must not contain ':'")
	case approval.PathsHash == "":
		return approval, fmt.Errorf("approval paths_hash is required")
	case approval.Expiry == "":
		return approval, fmt.Errorf("approval expiry is required")
	case approval.Decision != "approved" && approval.Decision != "rejected":
		return approval, fmt.Errorf("approval decision must be approved or rejected")
	case approval.Approver == "":
		return approval, fmt.Errorf("approval approver is required")
	case approval.ApprovalSignature == "":
		return approval, fmt.Errorf("approval approval_signature is required")
	case approval.IssuedAt == "":
		return approval, fmt.Errorf("approval issued_at is required")
	}
	if _, err := gonostr.PubKeyFromHex(approval.Approver); err != nil {
		return approval, fmt.Errorf("approval approver must be a valid pubkey")
	}
	return approval, nil
}
