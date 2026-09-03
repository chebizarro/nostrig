package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable notification read schemas.
const (
	NotificationPreferencesReadSchema = "manifest.notify-prefs-get.v1"
	InboxListSchema                   = "manifest.inbox-list.v1"
)

// InboxAssembler joins coalesced notifications with their owner's own state.
// It is an interface so a deployment that does not index notifications has
// nothing to attach, and a nil assembler refuses instead of reporting an empty
// inbox -- "you have no notifications" and "this deployment does not index
// them" are different answers.
type InboxAssembler interface {
	AssembleInbox(ctx context.Context, request indexer.InboxRequest) (indexer.InboxPage, error)
}

// IndexstoreInboxAssembler answers an inbox from the same index the indexer
// writes, through the same assembly the read side uses.
type IndexstoreInboxAssembler struct{ Store indexstore.Store }

func (a IndexstoreInboxAssembler) AssembleInbox(ctx context.Context, request indexer.InboxRequest) (indexer.InboxPage, error) {
	return indexer.AssembleInbox(ctx, a.Store, request)
}

// NotificationPreferencesView is the preference document that governs a
// principal, with the evidence it rests on.
//
// Default marks the virtual document that applies when nothing has been
// published. It is reported rather than hidden because "enabled by default" and
// "explicitly enabled" are different facts: the first can change when the
// contract's defaults change, the second cannot.
type NotificationPreferencesView struct {
	Repository string `json:"repository"`
	Owner      string `json:"owner"`
	Default    bool   `json:"default"`
	// Digest is the identity a derivation pins. It is present for the virtual
	// default too, which is what makes "derived under the default" checkable.
	Digest          string `json:"digest"`
	EventID         string `json:"event_id,omitempty"`
	PreviousEventID string `json:"previous_event_id,omitempty"`
	Author          string `json:"author,omitempty"`
	CreatedAt       int64  `json:"created_at,omitempty"`

	Generation   string                  `json:"generation,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
	// Preferences is the complete document. A relay-direct client needs the
	// routes and mutes themselves, not a rendering of them.
	Preferences protocol.NotificationPreferencesV1 `json:"preferences"`
}

// NotificationPreferencesReadResult is the stable result of one preference read.
type NotificationPreferencesReadResult struct {
	Schema      string                       `json:"schema"`
	Repository  string                       `json:"repository"`
	Owner       string                       `json:"owner"`
	Found       bool                         `json:"found"`
	Preferences *NotificationPreferencesView `json:"preferences,omitempty"`
}

// InboxEntryView is one notification with the state its owner has put it in.
type InboxEntryView struct {
	IdempotencyKey string                             `json:"idempotency_key"`
	Rule           protocol.NotificationRuleV1        `json:"rule"`
	Channel        protocol.NotificationChannelV1     `json:"channel"`
	SubjectType    protocol.NotificationSubjectTypeV1 `json:"subject_type"`
	Subject        string                             `json:"subject"`
	Team           string                             `json:"team,omitempty"`
	SourceType     protocol.NotificationSourceTypeV1  `json:"source_type"`
	SourceEventID  string                             `json:"source_event_id"`
	OccurredAt     int64                              `json:"occurred_at"`
	Presentation   protocol.InboxPresentationV1       `json:"presentation"`
	Cursor         protocol.NotificationCursorV1      `json:"cursor"`

	ReadAt       *int64 `json:"read_at,omitempty"`
	SnoozedUntil *int64 `json:"snoozed_until,omitempty"`
	DismissedAt  *int64 `json:"dismissed_at,omitempty"`
	// StateEventID is the owner's own signed revision for this notification,
	// and what a following mutation must name as its expected event.
	StateEventID string `json:"state_event_id,omitempty"`

	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}

// InboxListResult is the stable result of one inbox read.
type InboxListResult struct {
	Schema     string           `json:"schema"`
	Repository string           `json:"repository"`
	Owner      string           `json:"owner"`
	Entries    []InboxEntryView `json:"entries"`
	// EvaluatedAt is the instant snooze expiry was decided against. It travels
	// because the same inbox answers differently a second later, and a reader
	// that could not see which instant it got would have no way to compare two
	// answers.
	EvaluatedAt int64                          `json:"evaluated_at"`
	LastSeen    *protocol.NotificationCursorV1 `json:"last_seen,omitempty"`
	NextCursor  *protocol.NotificationCursorV1 `json:"next_cursor,omitempty"`
	Complete    bool                           `json:"complete"`
	Reasons     []indexstore.ReasonCode        `json:"reasons,omitempty"`
}

func (h *Handler) dispatchNotificationPreferencesQuery(ctx context.Context, params map[string]any, caller string) (any, error) {
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	if h == nil || h.NotificationState == nil {
		return nil, fmt.Errorf("notification preferences projection is unavailable")
	}
	owner, err := notificationOwnerParam(params, caller)
	if err != nil {
		return nil, err
	}
	allowIncomplete := boolParam(params, "allow_incomplete")

	if eventID := strings.TrimSpace(stringParam(params, "event_id")); eventID != "" {
		record, found, err := h.NotificationState.LoadNotificationPreferencesRevision(ctx, repository, eventID)
		if err != nil {
			return nil, err
		}
		result := NotificationPreferencesReadResult{
			Schema: NotificationPreferencesReadSchema, Repository: repository, Owner: owner, Found: found,
		}
		if !found {
			return result, nil
		}
		if record.Key.Owner != owner {
			// Naming an exact revision must not become a way to read somebody
			// else's preferences.
			return nil, fmt.Errorf("notification preferences revision %s belongs to another principal", eventID)
		}
		view := newNotificationPreferencesView(record)
		result.Preferences = &view
		if err := requireCompleteNotificationEvidence(view.Completeness, view.Reason, allowIncomplete); err != nil {
			return result, err
		}
		return result, nil
	}

	key := indexstore.NotificationPreferencesKey{Repository: repository, Owner: owner}
	record, found, err := h.NotificationState.LoadNotificationPreferences(ctx, key)
	if err != nil {
		return nil, err
	}
	result := NotificationPreferencesReadResult{
		Schema: NotificationPreferencesReadSchema, Repository: repository, Owner: owner, Found: found,
	}
	if found {
		view := newNotificationPreferencesView(record)
		result.Preferences = &view
		if err := requireCompleteNotificationEvidence(view.Completeness, view.Reason, allowIncomplete); err != nil {
			return result, err
		}
		return result, nil
	}

	// Nothing published. The virtual default is rendered rather than an empty
	// answer, because the default is what actually governs this principal --
	// reporting "no preferences" would read as "no notifications".
	policy, policyEventID, err := h.notificationPolicyPins(ctx, repository, params)
	if err != nil {
		return nil, err
	}
	effective, err := indexer.ResolveEffectiveNotificationPreferences(record, false, repository, owner, policy, policyEventID)
	if err != nil {
		return nil, err
	}
	result.Preferences = &NotificationPreferencesView{
		Repository: repository, Owner: owner, Default: true, Digest: effective.Digest,
		Completeness: indexstore.CompletenessComplete, Preferences: effective.Preferences,
	}
	return result, nil
}

func (h *Handler) dispatchInboxQuery(ctx context.Context, params map[string]any, caller string, now time.Time) (any, error) {
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	if h == nil || h.Inboxes == nil {
		return nil, fmt.Errorf("inbox projection is unavailable")
	}
	owner, err := notificationOwnerParam(params, caller)
	if err != nil {
		return nil, err
	}
	evaluatedAt := now.UTC().Unix()
	if raw := strings.TrimSpace(stringParam(params, "evaluated_at")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("evaluated_at must be a positive Unix second")
		}
		evaluatedAt = parsed
	}
	limit := 0
	if raw := strings.TrimSpace(stringParam(params, "limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			return nil, fmt.Errorf("limit must not be negative")
		}
		limit = parsed
	}
	after, err := parseInboxCursorParam(stringParam(params, "after_cursor"))
	if err != nil {
		return nil, err
	}

	// Absence is inclusion: a caller that names no filter gets the whole
	// stream. Dismissed items are excluded by default because dismissal is the
	// owner saying they are done with it, but they stay reachable, because a
	// caller holding a stale key has to be able to learn what happened to it.
	presentations := inboxPresentationFilter(params)

	page, err := h.Inboxes.AssembleInbox(ctx, indexer.InboxRequest{
		Repository: repository, Owner: owner, EvaluatedAt: evaluatedAt,
		Since: after, Presentations: presentations, Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	result := InboxListResult{
		Schema: InboxListSchema, Repository: repository, Owner: owner,
		Entries: make([]InboxEntryView, 0, len(page.Entries)), EvaluatedAt: evaluatedAt,
		LastSeen: page.LastSeen, NextCursor: page.Next, Complete: page.Complete, Reasons: page.Reasons,
	}
	for _, entry := range page.Entries {
		result.Entries = append(result.Entries, newInboxEntryView(entry))
	}
	if !page.Complete && !boolParam(params, "allow_incomplete") {
		// A short inbox and a complete one look identical to a reader. Refusing
		// unless the caller explicitly accepted a qualified answer is what keeps
		// "nothing new" from meaning "we could not tell".
		return result, fmt.Errorf("inbox evidence for %s is incomplete: %v", owner, page.Reasons)
	}
	return result, nil
}

// notificationOwnerParam resolves whose state is being read.
//
// Querying another principal is refused before any record is read, not after:
// an inbox is one person's own, and even the number of rows would disclose
// something about somebody else's work.
func notificationOwnerParam(params map[string]any, caller string) (string, error) {
	owner := strings.ToLower(strings.TrimSpace(stringParam(params, "owner")))
	caller = strings.ToLower(strings.TrimSpace(caller))
	if owner == "" {
		if caller == "" {
			return "", fmt.Errorf("owner is required")
		}
		return caller, nil
	}
	if caller != "" && owner != caller {
		return "", fmt.Errorf("notification state is readable only by its own owner")
	}
	return owner, nil
}

func (h *Handler) notificationPolicyPins(ctx context.Context, repository string, params map[string]any) (string, string, error) {
	policy := strings.TrimSpace(stringParam(params, "policy"))
	policyEventID := strings.TrimSpace(stringParam(params, "policy_event_id"))
	if policy != "" && policyEventID != "" {
		return policy, policyEventID, nil
	}
	if h.RepositoryPolicies == nil {
		return "", "", fmt.Errorf("the repository policy revision the default is pinned to is unavailable")
	}
	resolved, err := h.RepositoryPolicies.ResolveCurrent(ctx, repository)
	if err != nil {
		return "", "", err
	}
	if policy == "" {
		policy = resolved.PolicyCoordinate
	}
	if policyEventID == "" {
		policyEventID = resolved.EventID
	}
	return policy, policyEventID, nil
}

func inboxPresentationFilter(params map[string]any) []protocol.InboxPresentationV1 {
	includeRead := boolParam(params, "include_read")
	includeSnoozed := boolParam(params, "include_snoozed")
	includeDismissed := boolParam(params, "include_dismissed")
	if !includeRead && !includeSnoozed && !includeDismissed {
		return []protocol.InboxPresentationV1{protocol.InboxPresentationUnread}
	}
	out := []protocol.InboxPresentationV1{protocol.InboxPresentationUnread}
	if includeRead {
		out = append(out, protocol.InboxPresentationRead)
	}
	if includeSnoozed {
		out = append(out, protocol.InboxPresentationSnoozed)
	}
	if includeDismissed {
		out = append(out, protocol.InboxPresentationDismissed)
	}
	return out
}

// parseInboxCursorParam decodes the exclusive paging cursor.
//
// The wire form is the frozen tuple in order, colon-separated, so a cursor a
// caller round-trips is the same total order the store pages by. A malformed
// one is refused rather than ignored: silently starting from the beginning
// would re-deliver a prefix of somebody's inbox.
func parseInboxCursorParam(raw string) (*protocol.NotificationCursorV1, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ":")
	if len(parts) != 5 {
		return nil, fmt.Errorf("after_cursor must be occurred_at:source_event_id:rule_revision:channel:idempotency_key")
	}
	occurredAt, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("after_cursor occurred_at must be a Unix second")
	}
	cursor := protocol.NotificationCursorV1{
		OccurredAt: occurredAt, SourceEventID: parts[1], RuleRevision: parts[2],
		Channel: protocol.NotificationChannelV1(parts[3]), IdempotencyKey: parts[4],
	}
	if err := protocol.ValidateNotificationCursor(cursor); err != nil {
		return nil, fmt.Errorf("after_cursor: %w", err)
	}
	return &cursor, nil
}

// FormatInboxCursor renders a cursor in the wire form parseInboxCursorParam
// accepts, so a caller pages by echoing what it was given.
func FormatInboxCursor(cursor protocol.NotificationCursorV1) string {
	return strings.Join([]string{
		strconv.FormatInt(cursor.OccurredAt, 10), cursor.SourceEventID,
		cursor.RuleRevision, string(cursor.Channel), cursor.IdempotencyKey,
	}, ":")
}

func newNotificationPreferencesView(record indexstore.NotificationPreferencesRecord) NotificationPreferencesView {
	payload := record.Clone().Preferences
	digest, _ := protocol.NotificationPreferencesDigest(payload)
	return NotificationPreferencesView{
		Repository: record.Key.Repository, Owner: record.Key.Owner, Digest: digest,
		EventID: record.EventID, PreviousEventID: record.PreviousEventID, Author: record.Author,
		CreatedAt: record.CreatedAt, Generation: record.ProjectionGeneration,
		Completeness: record.Completeness, Reason: record.Reason, Preferences: payload,
	}
}

func newInboxEntryView(entry indexer.InboxEntry) InboxEntryView {
	delivery := entry.Item.Delivery
	view := InboxEntryView{
		IdempotencyKey: entry.Item.Key.IdempotencyKey, Rule: delivery.Rule, Channel: delivery.Channel,
		SubjectType: delivery.SubjectType, Subject: delivery.Subject, Team: delivery.Team,
		SourceType: delivery.SourceType, SourceEventID: delivery.SourceEventID,
		OccurredAt: entry.Item.OccurredAt, Presentation: entry.Presentation, Cursor: entry.Cursor,
		Completeness: entry.Item.Completeness, Reason: entry.Item.Reason,
	}
	if entry.State != nil {
		view.ReadAt = entry.State.State.ReadAt
		view.SnoozedUntil = entry.State.State.SnoozedUntil
		view.DismissedAt = entry.State.State.DismissedAt
		view.StateEventID = entry.State.EventID
		if entry.State.Completeness != indexstore.CompletenessComplete {
			view.Completeness, view.Reason = entry.State.Completeness, entry.State.Reason
		}
	}
	return view
}

func requireCompleteNotificationEvidence(completeness indexstore.Completeness, reason indexstore.ReasonCode, allowIncomplete bool) error {
	if allowIncomplete || completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("notification preferences evidence is %s: %s", completeness, reason)
}
