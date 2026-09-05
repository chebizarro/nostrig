package nostr

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
)

// relayFetchFunc queries exactly one relay and either proves the returned
// result set complete or reports why it could not.
type relayFetchFunc func(ctx context.Context, relay string, filter gonostr.Filter) ([]gonostr.Event, error)
type subscribeManyFunc func(ctx context.Context, relays []string, filter gonostr.Filter, opts gonostr.SubscriptionOptions) <-chan gonostr.RelayEvent

// Client wraps a go-nostr Pool and provides higher-level fetch helpers.
type Client struct {
	pool          *gonostr.Pool
	fetchRelay    relayFetchFunc
	subscribeMany subscribeManyFunc
	queryTimeout  time.Duration
}

// NewClient creates a new nostr client using a Pool.
func NewClient() *Client {
	pool := gonostr.NewPool()
	return &Client{
		pool:         pool,
		queryTimeout: 30 * time.Second,
		subscribeMany: func(ctx context.Context, relays []string, filter gonostr.Filter, opts gonostr.SubscriptionOptions) <-chan gonostr.RelayEvent {
			return pool.SubscribeMany(ctx, relays, filter, opts)
		},
	}
}

// Fetch queries relays for events matching a single filter.
func (c *Client) Fetch(ctx context.Context, relays []string, f gonostr.Filter) ([]*gonostr.Event, error) {
	return c.FetchMany(ctx, relays, []gonostr.Filter{f})
}

// PartialFetchError reports that a fetch ended before full completion and the
// returned events may be incomplete.
type PartialFetchError struct {
	Cause      error
	EventCount int
}

func (e *PartialFetchError) Error() string {
	if e == nil {
		return ""
	}
	if e.EventCount > 0 {
		return fmt.Sprintf("nostr fetch incomplete after %d event(s): %v", e.EventCount, e.Cause)
	}
	return fmt.Sprintf("nostr fetch incomplete: %v", e.Cause)
}

func (e *PartialFetchError) Unwrap() error { return e.Cause }

func IsPartialFetch(err error) bool {
	var target *PartialFetchError
	return errors.As(err, &target)
}

// RelayFailureStage names how far a query got before it stopped being
// provable. The distinction is evidence: a relay that was never reached said
// nothing at all, while a relay that dropped a live stream said part of
// something.
type RelayFailureStage string

const (
	RelayStageConnect   RelayFailureStage = "connect"
	RelayStageSubscribe RelayFailureStage = "subscribe"
	RelayStageStream    RelayFailureStage = "stream"
	RelayStageClosed    RelayFailureStage = "closed"
)

// RelayQueryFailure reports that one relay did not prove a query. A query is
// proven only by an end-of-stored-events acknowledgement: until a relay sends
// one, an empty result is an absence of evidence, not evidence of absence.
type RelayQueryFailure struct {
	Relay string
	Stage RelayFailureStage
	Cause error
}

func (e *RelayQueryFailure) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("relay %s did not prove the query (%s): %v", e.Relay, e.Stage, e.Cause)
}

func (e *RelayQueryFailure) Unwrap() error { return e.Cause }

// RelayUnreachableError reports that no relay in a query proved its result set.
// Callers must not treat the returned events as a complete selected result set:
// the query established nothing about what the relays hold.
type RelayUnreachableError struct {
	Relays     []string
	Failures   []*RelayQueryFailure
	EventCount int
}

func (e *RelayUnreachableError) Error() string {
	if e == nil {
		return ""
	}
	details := make([]string, 0, len(e.Failures))
	for _, failure := range e.Failures {
		details = append(details, failure.Error())
	}
	return fmt.Sprintf("no relay proved the query (%d relay(s), %d event(s) received): %s",
		len(e.Relays), e.EventCount, strings.Join(details, "; "))
}

// Unwrap exposes the per-relay failures to errors.Is and errors.As.
func (e *RelayUnreachableError) Unwrap() []error {
	if e == nil {
		return nil
	}
	causes := make([]error, 0, len(e.Failures))
	for _, failure := range e.Failures {
		causes = append(causes, failure)
	}
	return causes
}

// NeverConnected reports whether every relay failed before a subscription was
// ever established, which is the difference between an outage and a stream that
// died partway through.
func (e *RelayUnreachableError) NeverConnected() bool {
	if e == nil || len(e.Failures) == 0 {
		return false
	}
	for _, failure := range e.Failures {
		if failure.Stage != RelayStageConnect && failure.Stage != RelayStageSubscribe {
			return false
		}
	}
	return true
}

// IsRelayUnreachable reports whether err means no relay proved the query.
func IsRelayUnreachable(err error) bool {
	var target *RelayUnreachableError
	return errors.As(err, &target)
}

// PaginationOptions controls complete relay traversal. Zero values select safe
// defaults. Limit on a caller filter is treated as a legacy page-size hint, not
// as a total-result limit.
type PaginationOptions struct {
	PageSize  int
	MaxPages  int
	MaxEvents int
}

const (
	DefaultQueryPageSize  = 500
	DefaultQueryMaxPages  = 1000
	DefaultQueryMaxEvents = 100000
)

// QueryTruncationReason identifies why a query could not prove completeness.
type QueryTruncationReason string

const (
	TruncatedByPageLimit          QueryTruncationReason = "page_limit"
	TruncatedByEventLimit         QueryTruncationReason = "event_limit"
	TruncatedAtTimestampBoundary  QueryTruncationReason = "timestamp_boundary"
	TruncatedByLegacyFetcherLimit QueryTruncationReason = "legacy_fetcher_limit"
)

// QueryTruncatedError reports an explicitly incomplete result. Callers must not
// persist or project the returned events as a complete selected result set.
type QueryTruncatedError struct {
	Reason      QueryTruncationReason
	Relay       string
	FilterIndex int
	PageSize    int
	Pages       int
	EventCount  int
	Cursor      gonostr.Timestamp
}

func (e *QueryTruncatedError) Error() string {
	if e == nil {
		return ""
	}
	where := ""
	if e.Relay != "" {
		where = fmt.Sprintf(" from %s", e.Relay)
	}
	cursor := ""
	if e.Cursor != 0 {
		cursor = fmt.Sprintf(" at created_at=%d", e.Cursor)
	}
	return fmt.Sprintf("nostr query truncated%s%s: reason=%s filter=%d pages=%d events=%d page_size=%d",
		where, cursor, e.Reason, e.FilterIndex, e.Pages, e.EventCount, e.PageSize)
}

// IsQueryTruncated reports whether err indicates an explicit safety-bound or
// timestamp-cursor truncation.
func IsQueryTruncated(err error) bool {
	var target *QueryTruncatedError
	return errors.As(err, &target)
}

func normalizePagination(opts PaginationOptions, legacyPageSize int) (PaginationOptions, error) {
	if opts.PageSize < 0 || opts.MaxPages < 0 || opts.MaxEvents < 0 {
		return PaginationOptions{}, fmt.Errorf("pagination bounds cannot be negative")
	}
	if opts.PageSize == 0 {
		opts.PageSize = legacyPageSize
	}
	if opts.PageSize <= 0 {
		opts.PageSize = DefaultQueryPageSize
	}
	if opts.MaxPages == 0 {
		opts.MaxPages = DefaultQueryMaxPages
	}
	if opts.MaxEvents == 0 {
		opts.MaxEvents = DefaultQueryMaxEvents
	}
	return opts, nil
}

// FetchManyPaginated queries every relay/filter stream until each selected
// result set is proven complete. Relays are traversed independently so one
// relay's page saturation cannot be hidden by cross-relay deduplication.
//
// Nostr timestamp cursors are inclusive and second-resolution. After a full
// page, this method queries the oldest timestamp exactly. It advances to the
// preceding second only when that boundary query returns fewer than PageSize.
// A saturated one-second boundary is therefore an explicit truncation error,
// never a silent omission.
func (c *Client) FetchManyPaginated(ctx context.Context, relays []string, filters []gonostr.Filter, opts PaginationOptions) ([]*gonostr.Event, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	if c == nil || c.pool == nil {
		return nil, fmt.Errorf("nostr client is not initialized")
	}
	if len(relays) == 0 {
		return nil, fmt.Errorf("no relays provided")
	}
	if len(filters) == 0 {
		return nil, fmt.Errorf("no filters provided")
	}

	seen := make(map[string]struct{}, 1024)
	out := make([]*gonostr.Event, 0, 256)
	addEvents := func(events []*gonostr.Event, p PaginationOptions, relay string, filterIndex, pages int, cursor gonostr.Timestamp) error {
		for _, ev := range events {
			if ev == nil || ev.ID == gonostr.ZeroID {
				continue
			}
			id := ev.ID.Hex()
			if _, ok := seen[id]; ok {
				continue
			}
			if len(seen) >= p.MaxEvents {
				return &QueryTruncatedError{
					Reason: TruncatedByEventLimit, Relay: relay, FilterIndex: filterIndex,
					PageSize: p.PageSize, Pages: pages, EventCount: len(seen), Cursor: cursor,
				}
			}
			seen[id] = struct{}{}
			evCopy := *ev
			out = append(out, &evCopy)
		}
		return nil
	}

	for filterIndex, original := range filters {
		pagination, err := normalizePagination(opts, original.Limit)
		if err != nil {
			return out, err
		}
		base := original.Clone()
		base.Limit = pagination.PageSize

		targets := distinctRelays(relays)
		proven := 0
		failures := make([]*RelayQueryFailure, 0, len(targets))
		for _, relay := range targets {
			cursor := base.Until
			pages := 0
			unproven := false
			fetchPage := func(filter gonostr.Filter) ([]*gonostr.Event, error) {
				if pages >= pagination.MaxPages {
					return nil, &QueryTruncatedError{
						Reason: TruncatedByPageLimit, Relay: relay, FilterIndex: filterIndex,
						PageSize: pagination.PageSize, Pages: pages, EventCount: len(seen), Cursor: cursor,
					}
				}
				pages++
				return c.Fetch(ctx, []string{relay}, filter)
			}

			for {
				pageFilter := base.Clone()
				pageFilter.Limit = pagination.PageSize
				pageFilter.Until = cursor
				page, err := fetchPage(pageFilter)
				if err != nil {
					if unreachable := unprovenRelay(err); unreachable != nil {
						failures, unproven = append(failures, unreachable.Failures...), true
						break
					}
					return out, err
				}
				if err := addEvents(page, pagination, relay, filterIndex, pages, cursor); err != nil {
					return out, err
				}
				if len(page) < pagination.PageSize {
					break
				}

				oldest := page[0].CreatedAt
				for _, ev := range page[1:] {
					if ev != nil && ev.CreatedAt < oldest {
						oldest = ev.CreatedAt
					}
				}

				// Prove that every event at the inclusive boundary fits in one
				// page before skipping to the preceding second.
				boundary := base.Clone()
				boundary.Limit = pagination.PageSize
				boundary.Since = oldest
				boundary.Until = oldest
				cursor = oldest
				boundaryEvents, err := fetchPage(boundary)
				if err != nil {
					if unreachable := unprovenRelay(err); unreachable != nil {
						failures, unproven = append(failures, unreachable.Failures...), true
						break
					}
					return out, err
				}
				if err := addEvents(boundaryEvents, pagination, relay, filterIndex, pages, cursor); err != nil {
					return out, err
				}
				if len(boundaryEvents) >= pagination.PageSize {
					return out, &QueryTruncatedError{
						Reason: TruncatedAtTimestampBoundary, Relay: relay, FilterIndex: filterIndex,
						PageSize: pagination.PageSize, Pages: pages, EventCount: len(seen), Cursor: oldest,
					}
				}

				if oldest == 0 || (base.Since != 0 && oldest <= base.Since) {
					break
				}
				cursor = oldest - 1
			}
			if !unproven {
				proven++
			}
		}
		// The same rule the single-shot fetch applies: a filter is answered only
		// if some relay proved it. Otherwise the traversal established nothing,
		// and an empty page must not be read as an empty history.
		if proven == 0 {
			return out, &RelayUnreachableError{Relays: targets, Failures: failures, EventCount: len(out)}
		}
	}
	return out, nil
}

// unprovenRelay reports the liveness failure behind err, or nil when err says
// something else: an explicit truncation, a cancellation, a deadline.
func unprovenRelay(err error) *RelayUnreachableError {
	var unreachable *RelayUnreachableError
	if errors.As(err, &unreachable) {
		return unreachable
	}
	return nil
}

// Subscribe starts a live subscription using the same relay/filter semantics as
// Fetch. The caller owns cancellation through ctx.
// Subscribe opens a live subscription across relays.
//
// A live subscription carries the same dependency constraint fetchFromRelay
// documents, and carries it further: a stored query is quiescent by the time it
// returns, while a live subscription can be cancelled at any instant, including
// one at which the connection reader is dispatching. Callers cannot avoid that
// and should not try; it is stated here so the next reader knows the window is
// the dependency's and not this seam's (nostrig-jzr).
func (c *Client) Subscribe(ctx context.Context, relays []string, filter gonostr.Filter) (<-chan gonostr.RelayEvent, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	if c == nil || (c.pool == nil && c.subscribeMany == nil) {
		return nil, fmt.Errorf("nostr client is not initialized")
	}
	if len(relays) == 0 {
		return nil, fmt.Errorf("no relays provided")
	}
	subscribe := c.subscribeMany
	if subscribe == nil {
		subscribe = func(ctx context.Context, relays []string, filter gonostr.Filter, opts gonostr.SubscriptionOptions) <-chan gonostr.RelayEvent {
			return c.pool.SubscribeMany(ctx, relays, filter, opts)
		}
	}
	ch := subscribe(ctx, relays, filter, gonostr.SubscriptionOptions{})
	if ch == nil {
		return nil, fmt.Errorf("failed to create subscription")
	}
	return ch, nil
}

// SubscribeEach delivers validated-by-caller subscription events through a
// callback and stops on callback failure or context cancellation.
func (c *Client) SubscribeEach(ctx context.Context, relays []string, filter gonostr.Filter, callback func(*gonostr.Event) error) error {
	if callback == nil {
		return fmt.Errorf("subscription callback is required")
	}
	events, err := c.Subscribe(ctx, relays, filter)
	if err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case relayEvent, ok := <-events:
			if !ok {
				return nil
			}
			event := relayEvent.Event
			if err := callback(&event); err != nil {
				return err
			}
		}
	}
}

// FetchMany queries relays for events matching multiple filters.
//
// It deduplicates events by ID across relays and filters.
// If the caller context is cancelled, it returns any collected events plus
// ctx.Err(). If the internal deadline expires first, it returns any collected
// events plus a PartialFetchError so callers can reject incomplete projections.
//
// A result set counts as answered only when at least one relay proved it by
// acknowledging end of stored events. A relay that could not be reached, or
// whose stream died before that acknowledgement, contributes no proof; when no
// relay in the request proved a filter, the collected events are returned with
// a RelayUnreachableError rather than as a complete empty result. An outage
// therefore reads as "nothing was established", never as "there is nothing".
func (c *Client) FetchMany(ctx context.Context, relays []string, filters []gonostr.Filter) ([]*gonostr.Event, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	if c == nil || (c.pool == nil && c.fetchRelay == nil) {
		return nil, fmt.Errorf("nostr client is not initialized")
	}
	if len(relays) == 0 {
		return nil, fmt.Errorf("no relays provided")
	}
	if len(filters) == 0 {
		return nil, fmt.Errorf("no filters provided")
	}
	targets := distinctRelays(relays)

	// Bound the whole query: a relay that accepts a connection and then never
	// acknowledges end of stored events must not hang a caller forever.
	timeout := c.queryTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	seen := make(map[string]struct{}, 1024)
	out := make([]*gonostr.Event, 0, 256)

	fetch := c.fetchRelay
	if fetch == nil {
		fetch = c.fetchFromRelay
	}
	for _, filter := range filters {
		events := make([][]gonostr.Event, len(targets))
		errs := make([]error, len(targets))
		var wait sync.WaitGroup
		wait.Add(len(targets))
		for index, relay := range targets {
			go func(index int, relay string) {
				defer wait.Done()
				events[index], errs[index] = fetch(queryCtx, relay, filter)
			}(index, relay)
		}
		wait.Wait()

		proven := 0
		failures := make([]*RelayQueryFailure, 0, len(targets))
		for index, relay := range targets {
			for _, event := range events[index] {
				if event.ID == gonostr.ZeroID {
					continue
				}
				id := event.ID.Hex()
				if _, exists := seen[id]; exists {
					continue
				}
				seen[id] = struct{}{}
				eventCopy := event
				out = append(out, &eventCopy)
			}
			if errs[index] == nil {
				proven++
				continue
			}
			failures = append(failures, asRelayQueryFailure(relay, errs[index]))
		}
		if proven != 0 {
			continue
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if err := queryCtx.Err(); err != nil {
			return out, &PartialFetchError{Cause: err, EventCount: len(out)}
		}
		return out, &RelayUnreachableError{Relays: targets, Failures: failures, EventCount: len(out)}
	}

	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if err := queryCtx.Err(); err != nil {
		return out, &PartialFetchError{Cause: err, EventCount: len(out)}
	}
	return out, nil
}

// fetchFromRelay queries one relay and returns its events only once the relay
// has acknowledged end of stored events. Every other termination -- a refused
// connection, a CLOSED, a stream that ended early -- is reported as a failure,
// because none of them establishes what the relay holds.
// fetchFromRelay runs one relay's half of a query.
//
// Cancelling the subscription is what releases it, and cancelling is also what
// starts the dependency's teardown: fiatjaf.com/nostr closes `sub.Events` from
// a goroutine that waits on the subscription context, while `dispatchEvent`
// checks an atomic and then sends on that same channel from the connection
// reader, holding nothing. The lock the closer takes is taken by no sender, so
// a send that passed the check before the close lands on a closed channel.
// That is a data race the detector reports, and in principle a panic this
// process could not recover from, because the send happens in a goroutine the
// dependency owns (nostrig-jzr; still present in upstream HEAD).
//
// Nothing here can close the window: the teardown is unconditional and the
// cancel is not optional. What is in our hands is the shape of the exposure,
// and it is bounded to abnormal termination: `dispatchEose` waits on the stored
// dispatch group before signalling, so the healthy path -- read to end of
// stored events, then return -- has no dispatch in flight when this cancel
// fires. The window opens when a stream dies, a relay CLOSEs, or a deadline
// expires mid-delivery, which are the paths that already return an error.
//
// TestFetchKeepsThePartialDeliveryOfAStreamThatDied reaches it deterministically
// and is therefore excluded from the race build; the classification it asserts
// is proved under -race by TestFetchReportsAStreamThatDiesBeforeEndOfStoredEvents.
// Neither the exclusion nor this comment should be removed before the
// dependency synchronizes its close with its senders.
func (c *Client) fetchFromRelay(ctx context.Context, relayURL string, filter gonostr.Filter) ([]gonostr.Event, error) {
	relay, err := c.ensureRelay(ctx, relayURL)
	if err != nil {
		return nil, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageConnect, Cause: err}
	}
	subscriptionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The fabricated end-of-stored-events go-nostr dispatches after a timeout is
	// disabled deliberately: it is indistinguishable from a relay that answered,
	// which is exactly the confusion this method exists to remove. The caller's
	// deadline bounds the wait instead.
	subscription, err := relay.Subscribe(subscriptionCtx, filter, gonostr.SubscriptionOptions{MaxWaitForEOSE: time.Duration(math.MaxInt64)})
	if err != nil {
		return nil, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageSubscribe, Cause: err}
	}
	events := make([]gonostr.Event, 0, 64)
	for {
		select {
		case <-ctx.Done():
			return events, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageStream, Cause: ctx.Err()}
		case <-subscription.EndOfStoredEvents:
			return events, nil
		case reason := <-subscription.ClosedReason:
			return events, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageClosed, Cause: fmt.Errorf("relay closed the subscription: %s", reason)}
		case event, more := <-subscription.Events:
			if !more {
				return events, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageStream, Cause: errors.New("subscription ended before end of stored events")}
			}
			events = append(events, event)
		}
	}
}

// ensureRelay connects through the pool without letting a stalled dial outlive
// the caller's deadline.
func (c *Client) ensureRelay(ctx context.Context, relayURL string) (*gonostr.Relay, error) {
	if c.pool == nil {
		return nil, fmt.Errorf("nostr client is not initialized")
	}
	type connection struct {
		relay *gonostr.Relay
		err   error
	}
	done := make(chan connection, 1)
	go func() {
		relay, err := c.pool.EnsureRelay(relayURL)
		done <- connection{relay: relay, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		if result.err != nil {
			return nil, result.err
		}
		if result.relay == nil {
			return nil, fmt.Errorf("relay %s produced no connection", relayURL)
		}
		return result.relay, nil
	}
}

func asRelayQueryFailure(relay string, err error) *RelayQueryFailure {
	var failure *RelayQueryFailure
	if errors.As(err, &failure) {
		return failure
	}
	return &RelayQueryFailure{Relay: relay, Stage: RelayStageStream, Cause: err}
}

// distinctRelays normalizes and deduplicates a relay list while preserving the
// caller's order, so one URL written twice cannot count as two proofs.
func distinctRelays(relays []string) []string {
	seen := make(map[string]struct{}, len(relays))
	out := make([]string, 0, len(relays))
	for _, relay := range relays {
		normalized := gonostr.NormalizeURL(relay)
		if normalized == "" {
			normalized = strings.TrimSpace(relay)
		}
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	return out
}
