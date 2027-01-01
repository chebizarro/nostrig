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

	"github.com/chebizarro/nostrig/internal/relaypolicy"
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
	health        *PoolHealth
	signer        Signer
}

// WithHealth attaches a per-relay state machine.
//
// The health machine changes two things and nothing else: a relay whose breaker
// is open is not attempted, and every attempt that is made is recorded. It never
// changes what a proven query means, never turns an unproven query into a proven
// one, and never removes a relay from the pool -- a withheld attempt is reported
// as an unproven relay with reason circuit_open, which is the same coverage gap
// a refused connection would have produced.
func (c *Client) WithHealth(health *PoolHealth) *Client {
	if c == nil {
		return nil
	}
	c.health = health
	return c
}

// Health returns the attached state machine, if any.
func (c *Client) Health() *PoolHealth {
	if c == nil {
		return nil
	}
	return c.health
}

// WithSigner attaches a workspace signer for NIP-42 AUTH. When set, the
// vendored pool's AuthRequiredHandler is wired to sign kind-22242 auth
// challenges with this key so subscriptions survive an auth-required CLOSED.
// A nil signer leaves the handler unset – the pool will close the
// subscription with the original reason rather than hanging.
func (c *Client) WithSigner(signer Signer) *Client {
	if c == nil {
		return nil
	}
	c.signer = signer
	if c.pool != nil && signer != nil {
		c.pool.AuthRequiredHandler = AuthHandlerFromSigner(signer)
	}
	return c
}

// RelayQueryOutcome is one relay's contribution to one fan-out.
//
// It exists because FetchMany's aggregate answer -- events, and an error only
// when no relay proved anything -- cannot express the case the pool is for: two
// relays asked, one proved the filter, one was never reached. That is a usable
// result and an open coverage gap at the same time, and a caller that cannot see
// the second half will record complete coverage it does not have.
type RelayQueryOutcome struct {
	Relay string `json:"relay"`
	// Proven is an end-of-stored-events acknowledgement for every filter this
	// relay was asked. Nothing else sets it.
	Proven bool              `json:"proven"`
	Stage  RelayFailureStage `json:"stage,omitempty"`
	Reason RelayReason       `json:"reason"`
	// EventCount is what this relay contributed before dedup across the pool.
	EventCount int    `json:"event_count"`
	Attempted  bool   `json:"attempted"`
	Detail     string `json:"detail,omitempty"`
}

// FetchEvidence is the per-relay coverage aggregate for one fan-out.
type FetchEvidence struct {
	Relays  []RelayQueryOutcome `json:"relays"`
	Filters int                 `json:"filters"`
	// ProvenRelays is how many relays proved every filter they were asked.
	ProvenRelays int `json:"proven_relays"`
	// EventCount is the deduplicated union actually returned.
	EventCount int `json:"event_count"`
}

// Complete reports whether every relay in the pool proved every filter. It is
// deliberately strict: a pool answer is complete only when the pool answered.
func (e FetchEvidence) Complete() bool {
	if len(e.Relays) == 0 {
		return false
	}
	for _, outcome := range e.Relays {
		if !outcome.Proven {
			return false
		}
	}
	return true
}

// UnprovenRelays lists the relays that did not prove every filter, in order.
func (e FetchEvidence) UnprovenRelays() []string {
	unproven := make([]string, 0, len(e.Relays))
	for _, outcome := range e.Relays {
		if !outcome.Proven {
			unproven = append(unproven, outcome.Relay)
		}
	}
	return unproven
}

// reasonForStage maps a failure stage to the health vocabulary. Every stage is
// mapped; the default exists for a stage a future change adds without updating
// this switch, and a rule test asserts the mapping is total.
func reasonForStage(stage RelayFailureStage) RelayReason {
	switch stage {
	case RelayStageConnect:
		return RelayReasonConnectRefused
	case RelayStageSubscribe:
		return RelayReasonSubscribeRefused
	case RelayStageStream:
		return RelayReasonStreamLost
	case RelayStageClosed:
		return RelayReasonClosedByRelay
	default:
		return RelayReasonStreamLost
	}
}

// NewClient creates a new nostr client using a Pool.
func NewClient() *Client {
	pool := gonostr.NewPool()
	return &Client{
		pool:         pool,
		queryTimeout: 30 * time.Second,
		subscribeMany: func(ctx context.Context, relays []string, filter gonostr.Filter, opts gonostr.SubscriptionOptions) <-chan gonostr.RelayEvent {
			return pool.SubscribeMany(ctx, relaypolicy.Allowed(relays), filter, opts)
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
//
// The boundary between those two facts is CONNECT, not SUBSCRIBE. Reaching the
// subscribe stage means ensureRelay already returned a live connection, so the
// TCP and WebSocket handshakes completed and this client demonstrably reached
// the relay. A REQ that then fails to write is a connection that died under it,
// which is the same fact as a stream that died -- see NeverConnected.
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

// NeverConnected reports whether every relay failed without this client ever
// reaching it, which is the difference between an outage and a connection that
// died partway through.
//
// Only RelayStageConnect counts. Subscribe used to count too, and that was
// wrong in a way that only showed up under load (nostrig-totc): a subscribe
// failure happens AFTER ensureRelay handed back a live connection, so the relay
// was reached by definition. Writing the REQ onto a socket the peer is
// simultaneously tearing down fails there, and reporting "never reached" for a
// relay we completed a WebSocket handshake with tells an operator something
// false about their own network.
//
// It also made the classification a coin flip. A relay that drops the stream
// the instant it has read a REQ puts the client's write and the peer's close in
// a race with no ordering between them: the write returning first is a stream
// failure, the close landing first is a subscribe failure, and the same outage
// was reported two different ways depending on scheduling. Both are now the one
// fact they always were -- we got there, and then we lost it.
func (e *RelayUnreachableError) NeverConnected() bool {
	if e == nil || len(e.Failures) == 0 {
		return false
	}
	for _, failure := range e.Failures {
		if failure.Stage != RelayStageConnect {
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
// A live subscription reaches the same dependency window fetchFromRelay
// documents, and reaches it more often: a stored query is quiescent by the time
// it returns, while a live subscription can be cancelled at any instant,
// including one at which the connection reader is dispatching. Callers cannot
// avoid that and should not try. The window is closed by the vendored fork in
// third_party/fiatjaf.com/nostr rather than by anything at this seam, which is
// why it is worth knowing that the fork is load-bearing here too
// (nostrig-jzr; docs/designs/gonostr-subscription-race.md).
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
			return c.pool.SubscribeMany(ctx, relaypolicy.Allowed(relays), filter, opts)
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
	events, _, err := c.FetchManyWithEvidence(ctx, relays, filters)
	return events, err
}

// FetchManyWithEvidence is FetchMany with the per-relay outcomes retained.
//
// The aggregate result and the coverage evidence are two different answers and
// both are returned. "One relay proved this and the other was never reached" is
// a usable set of events and an open gap at the same time; collapsing it to
// either half is how a workspace ends up recording completeness it never had.
func (c *Client) FetchManyWithEvidence(ctx context.Context, relays []string, filters []gonostr.Filter) ([]*gonostr.Event, FetchEvidence, error) {
	if ctx == nil {
		return nil, FetchEvidence{}, fmt.Errorf("context is nil")
	}
	if c == nil || (c.pool == nil && c.fetchRelay == nil) {
		return nil, FetchEvidence{}, fmt.Errorf("nostr client is not initialized")
	}
	if len(relays) == 0 {
		return nil, FetchEvidence{}, fmt.Errorf("no relays provided")
	}
	if len(filters) == 0 {
		return nil, FetchEvidence{}, fmt.Errorf("no filters provided")
	}
	targets := distinctRelays(relays)
	c.health.Track(targets...)

	tracks := make([]relayTrack, len(targets))
	admitted := make([]int, 0, len(targets))
	withheld := make([]*RelayQueryFailure, 0, len(targets))
	for index, relay := range targets {
		allowed, status := c.health.Admit(relay)
		if !allowed {
			// A withheld attempt is reported as an unproven relay, never omitted.
			// Omitting it would shrink the pool the caller thinks it queried and
			// turn a breaker into invisible completeness.
			tracks[index].reason = RelayReasonCircuitOpen
			tracks[index].detail = status.Detail
			tracks[index].stage = RelayStageConnect
			withheld = append(withheld, &RelayQueryFailure{
				Relay: relay, Stage: RelayStageConnect,
				Cause: fmt.Errorf("relay breaker open until %s", status.RetryAfter.UTC().Format(time.RFC3339Nano)),
			})
			continue
		}
		tracks[index].attempted = true
		admitted = append(admitted, index)
	}

	seen := make(map[string]struct{}, 1024)
	out := make([]*gonostr.Event, 0, 256)
	evidence := func() FetchEvidence { return buildFetchEvidence(targets, tracks, len(filters), len(out)) }

	if len(admitted) == 0 {
		return out, evidence(), &RelayUnreachableError{Relays: targets, Failures: withheld, EventCount: 0}
	}

	// Bound the whole query: a relay that accepts a connection and then never
	// acknowledges end of stored events must not hang a caller forever.
	timeout := c.queryTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	fetch := c.fetchRelay
	if fetch == nil {
		fetch = c.fetchFromRelay
	}
	for _, filter := range filters {
		events := make([][]gonostr.Event, len(targets))
		errs := make([]error, len(targets))
		var wait sync.WaitGroup
		wait.Add(len(admitted))
		for _, index := range admitted {
			go func(index int, relay string) {
				defer wait.Done()
				events[index], errs[index] = fetch(queryCtx, relay, filter)
			}(index, targets[index])
		}
		wait.Wait()

		proven := 0
		failures := append([]*RelayQueryFailure(nil), withheld...)
		for _, index := range admitted {
			relay := targets[index]
			tracks[index].asked++
			tracks[index].events += len(events[index])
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
				tracks[index].proven++
				c.health.Observe(relay, OutcomeProven, RelayReasonProven, "")
				continue
			}
			failure := asRelayQueryFailure(relay, errs[index])
			failures = append(failures, failure)
			// The first failure is the one reported: later filters against an
			// already-broken relay describe the same outage, and overwriting would
			// report the last symptom rather than the cause.
			if tracks[index].reason == "" {
				tracks[index].stage = failure.Stage
				tracks[index].reason = observedReason(errs[index], failure.Stage)
				tracks[index].detail = failure.Cause.Error()
			}
			c.health.Observe(relay, observedOutcome(errs[index]), observedReason(errs[index], failure.Stage), failure.Cause.Error())
		}
		if proven != 0 {
			continue
		}
		if ctx.Err() != nil {
			return out, evidence(), ctx.Err()
		}
		if err := queryCtx.Err(); err != nil {
			return out, evidence(), &PartialFetchError{Cause: err, EventCount: len(out)}
		}
		return out, evidence(), &RelayUnreachableError{Relays: targets, Failures: failures, EventCount: len(out)}
	}

	if ctx.Err() != nil {
		return out, evidence(), ctx.Err()
	}
	if err := queryCtx.Err(); err != nil {
		return out, evidence(), &PartialFetchError{Cause: err, EventCount: len(out)}
	}
	return out, evidence(), nil
}

// relayTrack accumulates one relay's evidence across every filter in a fan-out.
type relayTrack struct {
	attempted bool
	asked     int
	proven    int
	events    int
	stage     RelayFailureStage
	reason    RelayReason
	detail    string
}

func buildFetchEvidence(targets []string, tracks []relayTrack, filterCount, eventCount int) FetchEvidence {
	evidence := FetchEvidence{Relays: make([]RelayQueryOutcome, 0, len(targets)), Filters: filterCount, EventCount: eventCount}
	for index, relay := range targets {
		track := tracks[index]
		// Proven means this relay proved every filter the fan-out asked it. A
		// relay that proved three of four filters has not proven the query.
		proven := track.attempted && track.asked == filterCount && track.proven == filterCount
		reason := track.reason
		if proven {
			reason = RelayReasonProven
		}
		if reason == "" {
			// Attempted, no failure recorded, but the fan-out stopped before this
			// relay was asked every filter.
			reason = RelayReasonNeverObserved
		}
		outcome := RelayQueryOutcome{
			Relay: relay, Proven: proven, Stage: track.stage, Reason: reason,
			EventCount: track.events, Attempted: track.attempted, Detail: track.detail,
		}
		if proven {
			evidence.ProvenRelays++
		}
		evidence.Relays = append(evidence.Relays, outcome)
	}
	return evidence
}

// observedOutcome classifies a relay error for the health machine. A truncation
// is a partial answer, not a failure: the relay answered, within a bound it
// stated, and treating that as an outage would trip breakers on relays that are
// working exactly as configured.
func observedOutcome(err error) RelayOutcome {
	if IsQueryTruncated(err) {
		return OutcomePartial
	}
	return OutcomeFailed
}

func observedReason(err error, stage RelayFailureStage) RelayReason {
	if IsQueryTruncated(err) {
		return RelayReasonTruncated
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return RelayReasonTimeout
	}
	return reasonForStage(stage)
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
// reader. In stock upstream the sender holds nothing -- the lock the closer
// takes is taken by no sender -- so a send that passed the check before the
// close lands on a closed channel: a data race, and in principle a panic this
// process could not recover from, because the send happens in a goroutine the
// dependency owns (nostrig-jzr).
//
// Nothing at this seam can close that window; the teardown is unconditional and
// the cancel is not optional. It is closed one level down instead, by the
// vendored fork in third_party/fiatjaf.com/nostr, which makes `dispatchEvent`
// take the same `sub.mu` the closer already holds. See
// docs/designs/gonostr-subscription-race.md for the mechanism, the evidence,
// and the criteria for dropping the fork.
//
// Two things follow for anyone editing here. The exposure was always bounded to
// abnormal termination -- `dispatchEose` waits on the stored dispatch group
// before signalling, so the healthy path (read to end of stored events, then
// return) has no dispatch in flight when this cancel fires -- and that is still
// the only path that ever reached it. And
// TestFetchKeepsThePartialDeliveryOfAStreamThatDied, which reaches it
// deterministically, now runs *in* the race build as the fork's canary: if the
// replace directive is dropped or the patch is lost, it reports a data race and
// `make check` goes red. Do not silence it by re-adding a build tag.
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
	authed := false
	for {
		select {
		case <-ctx.Done():
			return events, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageStream, Cause: ctx.Err()}
		case <-subscription.EndOfStoredEvents:
			return events, nil
		case reason := <-subscription.ClosedReason:
			if strings.HasPrefix(reason, "auth-required:") && c.signer != nil && !authed {
				authErr := relay.Auth(ctx, func(authCtx context.Context, ev *gonostr.Event) error {
					return c.signer.SignEvent(authCtx, ev)
				})
				if authErr != nil {
					return events, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageClosed, Cause: fmt.Errorf("auth failed: %w", authErr)}
				}
				authed = true
				var subErr error
				subscription, subErr = relay.Subscribe(subscriptionCtx, filter, gonostr.SubscriptionOptions{MaxWaitForEOSE: time.Duration(math.MaxInt64)})
				if subErr != nil {
					return events, &RelayQueryFailure{Relay: relayURL, Stage: RelayStageSubscribe, Cause: subErr}
				}
				continue
			}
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
		relay, err := ensureRelay(c.pool, relayURL)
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
