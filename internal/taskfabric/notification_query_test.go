package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubInboxAssembler struct {
	page    indexer.InboxPage
	request indexer.InboxRequest
	err     error
}

func (s *stubInboxAssembler) AssembleInbox(_ context.Context, request indexer.InboxRequest) (indexer.InboxPage, error) {
	s.request = request
	return s.page, s.err
}

type stubPolicyResolver struct{ resolved coordination.ResolvedPolicy }

func (s stubPolicyResolver) ResolveCurrent(context.Context, string) (coordination.ResolvedPolicy, error) {
	return s.resolved, nil
}

func (s stubPolicyResolver) ResolveRevision(context.Context, string, string) (coordination.ResolvedPolicy, error) {
	return s.resolved, nil
}

func (f *notificationFixture) queryHandler(state *stubNotificationState, inboxes *stubInboxAssembler) *Handler {
	return &Handler{
		NotificationState: state, Inboxes: inboxes,
		RepositoryPolicies: stubPolicyResolver{resolved: coordination.ResolvedPolicy{
			Repository: f.repository, PolicyCoordinate: f.policy, EventID: f.policyEvent,
		}},
	}
}

// A principal who has published nothing is still governed by something. The
// read renders the virtual default rather than reporting an absence, because
// "no preferences" would read as "no notifications" -- and the default is the
// opposite of that.
func TestNotifyPrefsGetRendersTheVirtualDefault(t *testing.T) {
	f := newNotificationFixture(t)
	handler := f.queryHandler(&stubNotificationState{}, &stubInboxAssembler{})

	raw, err := handler.dispatchNotificationPreferencesQuery(context.Background(),
		map[string]any{"repo_addr": f.repository}, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := raw.(NotificationPreferencesReadResult)
	if !ok || result.Schema != NotificationPreferencesReadSchema {
		t.Fatalf("result=%#v", raw)
	}
	if result.Found {
		t.Fatal("nothing was published, so nothing was found")
	}
	if result.Preferences == nil || !result.Preferences.Default {
		t.Fatalf("preferences=%#v", result.Preferences)
	}
	if !result.Preferences.Preferences.Enabled || len(result.Preferences.Preferences.Routes) != 1 {
		t.Fatalf("the default is not enabled-with-one-inbox-route: %#v", result.Preferences.Preferences)
	}
	if len(result.Preferences.Digest) != 64 {
		// The digest is what a rule revision pins, so it exists for the default
		// too -- otherwise "derived under the default" could not be checked.
		t.Fatalf("default digest = %q", result.Preferences.Digest)
	}
	if result.Preferences.EventID != "" {
		t.Fatal("the virtual default names no signed revision")
	}
}

// A published document is returned whole, with the evidence it rests on.
func TestNotifyPrefsGetReturnsThePublishedDocument(t *testing.T) {
	f := newNotificationFixture(t)
	state := &stubNotificationState{}
	payload := f.preferences("", func(p *protocol.NotificationPreferencesV1) {
		p.TaskSubscriptions = []string{"task-1"}
	})
	event := f.signPreferences(t, payload, f.ownerKey, f.at)
	f.projectPreferences(t, state, payload, event)
	handler := f.queryHandler(state, &stubInboxAssembler{})

	raw, err := handler.dispatchNotificationPreferencesQuery(context.Background(),
		map[string]any{"repo_addr": f.repository}, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	result := raw.(NotificationPreferencesReadResult)
	if !result.Found || result.Preferences == nil || result.Preferences.Default {
		t.Fatalf("result=%#v", result)
	}
	if result.Preferences.EventID != event.ID.Hex() {
		t.Fatalf("event id = %s", result.Preferences.EventID)
	}
	if len(result.Preferences.Preferences.TaskSubscriptions) != 1 {
		t.Fatal("the whole document did not travel")
	}
}

// Notification state is one person's own. Another owner is refused before any
// record is read: even the number of rows would disclose something.
func TestNotificationReadsRefuseAnotherOwner(t *testing.T) {
	f := newNotificationFixture(t)
	handler := f.queryHandler(&stubNotificationState{}, &stubInboxAssembler{})
	ctx := context.Background()
	params := map[string]any{"repo_addr": f.repository, "owner": f.device}

	if _, err := handler.dispatchNotificationPreferencesQuery(ctx, params, f.owner); err == nil {
		t.Fatal("one principal read another's preferences")
	}
	if _, err := handler.dispatchInboxQuery(ctx, params, f.owner, time.Now()); err == nil {
		t.Fatal("one principal read another's inbox")
	}
}

// Reading a named revision must not become a way around the owner rule.
func TestNotifyPrefsGetRefusesAnotherOwnersRevision(t *testing.T) {
	f := newNotificationFixture(t)
	state := &stubNotificationState{}
	other := f.preferences("", nil)
	other.Owner = f.device
	canonical, err := protocol.CanonicalNotificationPreferencesV1(other)
	if err != nil {
		t.Fatal(err)
	}
	event := f.signPreferences(t, canonical, f.deviceKey, f.at)
	record, err := indexstore.CanonicalNotificationPreferencesRecord(indexstore.NotificationPreferencesRecord{
		Key:                  indexstore.NotificationPreferencesKey{Repository: f.repository, Owner: f.device},
		ProjectionGeneration: "gen-1", Preferences: canonical, EventID: event.ID.Hex(),
		Author: f.device, CreatedAt: int64(event.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	state.revision, state.revisionFound = record, true
	handler := f.queryHandler(state, &stubInboxAssembler{})

	_, err = handler.dispatchNotificationPreferencesQuery(context.Background(),
		map[string]any{"repo_addr": f.repository, "event_id": event.ID.Hex()}, f.owner)
	if err == nil || !strings.Contains(err.Error(), "another principal") {
		t.Fatalf("err=%v", err)
	}
}

// The inbox read passes the caller's tolerances through unchanged and reports
// the instant it decided snooze expiry against.
func TestInboxListPassesTolerancesAndReportsItsInstant(t *testing.T) {
	f := newNotificationFixture(t)
	inboxes := &stubInboxAssembler{page: indexer.InboxPage{Complete: true}}
	handler := f.queryHandler(&stubNotificationState{}, inboxes)

	cursor := protocol.NotificationCursorV1{
		OccurredAt: 1_700_000_000, SourceEventID: strings.Repeat("a", 64),
		RuleRevision: strings.Repeat("b", 64), Channel: protocol.NotificationChannelInbox,
		IdempotencyKey: strings.Repeat("c", 64),
	}
	raw, err := handler.dispatchInboxQuery(context.Background(), map[string]any{
		"repo_addr": f.repository, "after_cursor": FormatInboxCursor(cursor),
		"evaluated_at": "1700000500", "include_read": "true", "limit": "5",
	}, f.owner, time.Unix(1_700_009_999, 0))
	if err != nil {
		t.Fatal(err)
	}
	result := raw.(InboxListResult)
	if result.Schema != InboxListSchema || result.Owner != f.owner {
		t.Fatalf("result=%#v", result)
	}
	if result.EvaluatedAt != 1_700_000_500 {
		t.Fatalf("evaluated_at = %d, want the pinned instant rather than the clock", result.EvaluatedAt)
	}
	if inboxes.request.Since == nil || *inboxes.request.Since != cursor {
		t.Fatalf("cursor did not round-trip: %#v", inboxes.request.Since)
	}
	if inboxes.request.Limit != 5 || inboxes.request.EvaluatedAt != 1_700_000_500 {
		t.Fatalf("request=%#v", inboxes.request)
	}
	// Unread is always admitted; include_read adds read. Nothing asked for
	// dismissed, so dismissed stays out.
	admitted := map[protocol.InboxPresentationV1]bool{}
	for _, presentation := range inboxes.request.Presentations {
		admitted[presentation] = true
	}
	if !admitted[protocol.InboxPresentationUnread] || !admitted[protocol.InboxPresentationRead] {
		t.Fatalf("presentations=%v", inboxes.request.Presentations)
	}
	if admitted[protocol.InboxPresentationDismissed] || admitted[protocol.InboxPresentationSnoozed] {
		t.Fatalf("presentations=%v", inboxes.request.Presentations)
	}
}

// A malformed cursor is refused rather than ignored. Silently starting from the
// beginning would re-deliver a prefix of somebody's inbox.
func TestInboxListRefusesAMalformedCursor(t *testing.T) {
	f := newNotificationFixture(t)
	handler := f.queryHandler(&stubNotificationState{}, &stubInboxAssembler{})
	for _, cursor := range []string{
		"nonsense", "1:2:3:4", "0:a:b:inbox:c",
		strings.Join([]string{"1700000000", strings.Repeat("a", 64), strings.Repeat("b", 64), "carrier-pigeon", strings.Repeat("c", 64)}, ":"),
	} {
		_, err := handler.dispatchInboxQuery(context.Background(),
			map[string]any{"repo_addr": f.repository, "after_cursor": cursor}, f.owner, time.Now())
		if err == nil {
			t.Fatalf("cursor %q was accepted", cursor)
		}
	}
}

// An inbox that rests on unsettled evidence refuses unless the caller said they
// would accept a qualified answer. A short inbox and a complete one look
// identical to a reader.
func TestInboxListRefusesIncompleteEvidenceUnlessAccepted(t *testing.T) {
	f := newNotificationFixture(t)
	inboxes := &stubInboxAssembler{page: indexer.InboxPage{
		Complete: false, Reasons: []indexstore.ReasonCode{indexstore.ReasonMissingParent},
	}}
	handler := f.queryHandler(&stubNotificationState{}, inboxes)
	ctx := context.Background()

	if _, err := handler.dispatchInboxQuery(ctx, map[string]any{"repo_addr": f.repository}, f.owner, time.Now()); err == nil {
		t.Fatal("an incomplete inbox was reported as an answer")
	}
	raw, err := handler.dispatchInboxQuery(ctx,
		map[string]any{"repo_addr": f.repository, "allow_incomplete": "true"}, f.owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	result := raw.(InboxListResult)
	if result.Complete || len(result.Reasons) != 1 {
		t.Fatalf("qualified result=%#v", result)
	}
}

// A nil reader refuses rather than reporting an empty inbox: "you have no
// notifications" and "this deployment does not index them" are different
// answers, and only one of them means you can stop looking.
func TestNotificationReadsRefuseWhenNothingIsIndexed(t *testing.T) {
	f := newNotificationFixture(t)
	handler := &Handler{}
	ctx := context.Background()
	if _, err := handler.dispatchNotificationPreferencesQuery(ctx, map[string]any{"repo_addr": f.repository}, f.owner); err == nil {
		t.Fatal("an unindexed deployment reported preferences")
	}
	if _, err := handler.dispatchInboxQuery(ctx, map[string]any{"repo_addr": f.repository}, f.owner, time.Now()); err == nil {
		t.Fatal("an unindexed deployment reported an inbox")
	}
}

// The cursor wire form round-trips exactly, which is what makes paging by
// echoing a returned cursor safe.
func TestInboxCursorRoundTrips(t *testing.T) {
	cursor := protocol.NotificationCursorV1{
		OccurredAt: 1_700_000_000, SourceEventID: strings.Repeat("a", 64),
		RuleRevision: strings.Repeat("b", 64), Channel: protocol.NotificationChannelEmail,
		IdempotencyKey: strings.Repeat("c", 64),
	}
	parsed, err := parseInboxCursorParam(FormatInboxCursor(cursor))
	if err != nil || parsed == nil || *parsed != cursor {
		t.Fatalf("parsed=%#v err=%v", parsed, err)
	}
	empty, err := parseInboxCursorParam("")
	if err != nil || empty != nil {
		t.Fatalf("an absent cursor is not an error: %#v %v", empty, err)
	}
}
