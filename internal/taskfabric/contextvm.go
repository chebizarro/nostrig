package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type ContextVMResponse struct {
	Event     *gonostr.Event   `json:"event,omitempty"`
	ID        string           `json:"id,omitempty"`
	Result    *json.RawMessage `json:"result,omitempty"`
	Error     string           `json:"error,omitempty"`
	ErrorCode int              `json:"error_code,omitempty"`
	ErrorData json.RawMessage  `json:"error_data,omitempty"`
}

// giftWrapTimestampWindow is how far before its real instant a NIP-59 gift
// wrap may claim to have been created.
//
// NIP-59 requires a sender to randomize the seal and gift-wrap created_at into
// the past so the envelope cannot be correlated by timing; the wrap this
// service builds is stamped up to ten hours earlier. An outer gift-wrap
// timestamp is therefore not a sequence, and a relay's `since` applies to
// exactly that randomized value.
//
// Both directions of the wrapped transport are affected, and both have been
// operator-hostile in the same way:
//
//   - responses: a waiter that asked for responses since its own command was
//     told there were none, waited out its whole timeout, and reported a
//     definitive rejection as an ambiguous timeout;
//   - commands: a restarted coordinator that resumed from the newest outer
//     timestamp it had seen excluded every pending command whose wrap happened
//     to be randomized earlier -- roughly half of them -- and each of those
//     callers waited out its timeout on a command that was never run.
//
// The window is the randomization bound plus margin. It is not a freshness
// policy and it is not an ordering: it only bounds how much history is scanned.
// Correlation is proved by the decrypted rumor's e/correlation tags, and
// exactly-once command execution is proved by the journal's identity of record.
const giftWrapTimestampWindow = 24 * time.Hour

// giftWrapSince backs a timestamp off by that window, without underflowing the
// Unix epoch. Every `since` applied to a gift-wrap filter must pass through it.
func giftWrapSince(observed gonostr.Timestamp) gonostr.Timestamp {
	if backoff := gonostr.Timestamp(giftWrapTimestampWindow / time.Second); observed > backoff {
		return observed - backoff
	}
	return 0
}

type ContextVMResponseSubscription interface {
	Events() <-chan gonostr.RelayEvent
	Ready() <-chan struct{}
}

type ContextVMResponseSource interface {
	FetchMany(ctx context.Context, relays []string, filters []gonostr.Filter) ([]*gonostr.Event, error)
	Subscribe(ctx context.Context, relays []string, filter gonostr.Filter) (ContextVMResponseSubscription, error)
}

type clientContextVMResponseSource struct{ client *nip34.Client }

type clientContextVMResponseSubscription struct {
	events <-chan gonostr.RelayEvent
	ready  <-chan struct{}
}

func (s clientContextVMResponseSource) FetchMany(ctx context.Context, relays []string, filters []gonostr.Filter) ([]*gonostr.Event, error) {
	return s.client.FetchMany(ctx, relays, filters)
}

func (s clientContextVMResponseSource) Subscribe(ctx context.Context, relays []string, filter gonostr.Filter) (ContextVMResponseSubscription, error) {
	events, err := s.client.Subscribe(ctx, relays, filter)
	if err != nil {
		return nil, err
	}
	// Client.Subscribe returns after SubscribeMany has launched its per-relay
	// goroutines. The pool exposes no acknowledgement that their REQ reached the
	// wire, so this is deliberately a best-effort startup boundary.
	ready := make(chan struct{})
	close(ready)
	return &clientContextVMResponseSubscription{events: events, ready: ready}, nil
}

func (s *clientContextVMResponseSubscription) Events() <-chan gonostr.RelayEvent { return s.events }
func (s *clientContextVMResponseSubscription) Ready() <-chan struct{}            { return s.ready }

// ContextVMResponseWaiter owns subscribe-before-publish response observation.
// PrepareContextVMResponseWait must be called before publishing the command.
type ContextVMResponseWaiter struct {
	ctx            context.Context
	cancel         context.CancelFunc
	source         ContextVMResponseSource
	relays         []string
	filters        []gonostr.Filter
	command        *gonostr.Event
	expectedAuthor string
	unwrapSigner   casnostr.Signer
	preflight      []*gonostr.Event
	live           <-chan gonostr.RelayEvent
	closed         <-chan struct{}
	once           sync.Once
}

// PrepareContextVMResponseWait subscribes to every correlation filter before
// publication, performs a bounded EOSE preflight, and pins the expected server
// author. Wait then reconciles stored responses with the live subscriptions.
func PrepareContextVMResponseWait(ctx context.Context, relays []string, command *gonostr.Event, expectedAuthor string, timeout time.Duration) (*ContextVMResponseWaiter, error) {
	return prepareContextVMResponseWaitWithSource(ctx, relays, command, expectedAuthor, timeout, nil, clientContextVMResponseSource{client: nip34.NewClient()})
}

// PrepareWrappedContextVMResponseWait observes NIP-59 responses addressed to
// signer, decrypts them, and then applies the same author and request
// correlation checks as the plaintext waiter.
func PrepareWrappedContextVMResponseWait(ctx context.Context, relays []string, command *gonostr.Event, expectedAuthor string, timeout time.Duration, signer casnostr.Signer) (*ContextVMResponseWaiter, error) {
	if signer == nil {
		return nil, fmt.Errorf("ContextVM unwrap signer is nil")
	}
	return prepareContextVMResponseWaitWithSource(ctx, relays, command, expectedAuthor, timeout, signer, clientContextVMResponseSource{client: nip34.NewClient()})
}

func prepareContextVMResponseWaitWithSource(ctx context.Context, relays []string, command *gonostr.Event, expectedAuthor string, timeout time.Duration, unwrapSigner casnostr.Signer, source ContextVMResponseSource) (*ContextVMResponseWaiter, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is nil")
	}
	if command == nil || command.ID == gonostr.ZeroID {
		return nil, fmt.Errorf("signed command event with id is required")
	}
	relays = cleanStrings(relays)
	if len(relays) == 0 {
		return nil, fmt.Errorf("at least one relay is required")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	expectedAuthor = strings.ToLower(strings.TrimSpace(expectedAuthor))
	var expectedKey gonostr.PubKey
	if expectedAuthor != "" {
		var err error
		expectedKey, err = gonostr.PubKeyFromHex(expectedAuthor)
		if err != nil {
			return nil, fmt.Errorf("invalid expected ContextVM responder pubkey: %w", err)
		}
		expectedAuthor = expectedKey.Hex()
	}

	if source == nil {
		return nil, fmt.Errorf("ContextVM response source is nil")
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	filters := responseFilters(command, command.CreatedAt)
	if unwrapSigner != nil {
		pubkey, err := unwrapSigner.GetPublicKey(waitCtx)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("get ContextVM response recipient pubkey: %w", err)
		}
		// Not command.CreatedAt: the responder must randomize the gift wrap's
		// created_at into the past, so its response is stamped before the
		// command that caused it. See giftWrapTimestampWindow.
		filters = []gonostr.Filter{{
			Kinds: []gonostr.Kind{gonostr.Kind(cascadia.NIP59_GIFT_WRAP), gonostr.Kind(cascadia.NIP59_EPHEMERAL_GIFT_WRAP)},
			Tags:  gonostr.TagMap{"p": []string{pubkey.Hex()}},
			Since: giftWrapSince(command.CreatedAt),
		}}
	}
	if expectedAuthor != "" && unwrapSigner == nil {
		for i := range filters {
			filters[i].Authors = []gonostr.PubKey{expectedKey}
		}
	}
	subscriptions := make([]<-chan gonostr.RelayEvent, 0, len(filters))
	readiness := make([]<-chan struct{}, 0, len(filters))
	for _, filter := range filters {
		subscription, err := source.Subscribe(waitCtx, relays, filter)
		if err != nil {
			cancel()
			return nil, err
		}
		if subscription == nil || subscription.Events() == nil || subscription.Ready() == nil {
			cancel()
			return nil, fmt.Errorf("ContextVM response subscription is incomplete")
		}
		subscriptions = append(subscriptions, subscription.Events())
		readiness = append(readiness, subscription.Ready())
	}
	live, closed := mergeContextVMResponseSubscriptions(waitCtx, subscriptions...)
	for _, ready := range readiness {
		select {
		case <-ready:
		case <-waitCtx.Done():
			cancel()
			return nil, fmt.Errorf("prepare ContextVM response subscription: %w", waitCtx.Err())
		}
	}
	// FetchMany is EOSE-proven. Together with Wait's post-publication reconcile,
	// this closes the startup window for stored responses. Ephemeral responses
	// still have a residual window because the pool exposes no live-REQ wire ack.
	preflight, err := source.FetchMany(waitCtx, relays, filters)
	if err != nil && !nip34.IsPartialFetch(err) {
		cancel()
		return nil, err
	}
	if waitCtx.Err() != nil {
		cancel()
		return nil, fmt.Errorf("prepare ContextVM response wait: %w", waitCtx.Err())
	}
	return &ContextVMResponseWaiter{
		ctx: waitCtx, cancel: cancel, source: source, relays: append([]string(nil), relays...), filters: filters,
		command: command, expectedAuthor: expectedAuthor, unwrapSigner: unwrapSigner, preflight: preflight, live: live, closed: closed,
	}, nil
}

func (w *ContextVMResponseWaiter) Close() {
	if w == nil {
		return
	}
	w.once.Do(func() {
		if w.cancel != nil {
			w.cancel()
		}
	})
}

func (w *ContextVMResponseWaiter) Wait() (*ContextVMResponse, error) {
	if w == nil || w.ctx == nil || w.source == nil || w.command == nil {
		return nil, fmt.Errorf("ContextVM response waiter is not initialized")
	}
	defer w.Close()
	for _, event := range w.preflight {
		if response, ok := w.match(event); ok {
			return response, nil
		}
	}
	type fetchResult struct {
		events []*gonostr.Event
		err    error
	}
	reconciled := make(chan fetchResult, 1)
	go func() {
		events, err := w.source.FetchMany(w.ctx, w.relays, w.filters)
		reconciled <- fetchResult{events: events, err: err}
	}()
	live, closed := w.live, w.closed
	for {
		select {
		case <-w.ctx.Done():
			return nil, fmt.Errorf("wait for ContextVM response: %w", w.ctx.Err())
		case <-closed:
			closed = nil
			live = nil
			if reconciled == nil {
				return nil, fmt.Errorf("subscription closed before ContextVM response")
			}
		case result := <-reconciled:
			reconciled = nil
			for _, event := range result.events {
				if response, ok := w.match(event); ok {
					return response, nil
				}
			}
			if result.err != nil && !nip34.IsPartialFetch(result.err) {
				return nil, result.err
			}
			if live == nil {
				return nil, fmt.Errorf("subscription closed before ContextVM response")
			}
		case relayEvent, ok := <-live:
			if !ok {
				live = nil
				if reconciled == nil {
					return nil, fmt.Errorf("subscription closed before ContextVM response")
				}
				continue
			}
			event := relayEvent.Event
			if response, ok := w.match(&event); ok {
				return response, nil
			}
		}
	}
}

// isContextVMGiftWrap reports whether a kind is a ContextVM NIP-59 transport
// kind (stored 1059 or ephemeral 21059). The wrap/unwrap crypto itself lives in
// cascadia-go's contextvm package (WrapEventNIP59/UnwrapNIP59); this is only the
// cheap kind predicate used to route events before decryption is attempted.
func isContextVMGiftWrap(kind gonostr.Kind) bool {
	return kind == gonostr.Kind(cascadia.NIP59_GIFT_WRAP) || kind == gonostr.Kind(cascadia.NIP59_EPHEMERAL_GIFT_WRAP)
}

func (w *ContextVMResponseWaiter) match(candidate *gonostr.Event) (*ContextVMResponse, bool) {
	if candidate == nil {
		return nil, false
	}
	if w.unwrapSigner != nil {
		if !casnostr.VerifyEvent((*casnostr.Event)(candidate)) || !isContextVMGiftWrap(candidate.Kind) {
			return nil, false
		}
		inner, err := cascontextvm.UnwrapNIP59(w.ctx, w.unwrapSigner, candidate)
		if err != nil {
			return nil, false
		}
		candidate = inner
		if w.expectedAuthor != "" && candidate.PubKey.Hex() != w.expectedAuthor {
			return nil, false
		}
		return MatchContextVMResponse(w.command, candidate)
	}
	return matchAuthenticatedContextVMResponse(w.command, candidate, w.expectedAuthor)
}

func WaitForContextVMResponseFrom(ctx context.Context, relays []string, command *gonostr.Event, expectedAuthor string, timeout time.Duration) (*ContextVMResponse, error) {
	waiter, err := PrepareContextVMResponseWait(ctx, relays, command, expectedAuthor, timeout)
	if err != nil {
		return nil, err
	}
	return waiter.Wait()
}

func WaitForContextVMResponse(ctx context.Context, relays []string, command *gonostr.Event, timeout time.Duration) (*ContextVMResponse, error) {
	return WaitForContextVMResponseFrom(ctx, relays, command, "", timeout)
}

func matchAuthenticatedContextVMResponse(command, candidate *gonostr.Event, expectedAuthor string) (*ContextVMResponse, bool) {
	if candidate == nil || !casnostr.VerifyEvent((*casnostr.Event)(candidate)) {
		return nil, false
	}
	if expectedAuthor != "" && candidate.PubKey.Hex() != expectedAuthor {
		return nil, false
	}
	return MatchContextVMResponse(command, candidate)
}

func mergeContextVMResponseSubscriptions(ctx context.Context, inputs ...<-chan gonostr.RelayEvent) (<-chan gonostr.RelayEvent, <-chan struct{}) {
	out := make(chan gonostr.RelayEvent, 64)
	closed := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(len(inputs))
	for _, input := range inputs {
		go func(ch <-chan gonostr.RelayEvent) {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case event, ok := <-ch:
					if !ok {
						return
					}
					select {
					case out <- event:
					case <-ctx.Done():
						return
					}
				}
			}
		}(input)
	}
	go func() {
		wg.Wait()
		close(out)
		close(closed)
	}()
	return out, closed
}

func MatchContextVMResponse(command, candidate *gonostr.Event) (*ContextVMResponse, bool) {
	if command == nil || candidate == nil || candidate.Kind != nip34.KindContextVMIntent {
		return nil, false
	}
	cmdRPCID := jsonRPCID(command.Content)
	if !hasCorrelation(command, candidate, cmdRPCID) {
		return nil, false
	}
	var body struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(candidate.Content), &body); err != nil {
		return nil, false
	}
	if len(body.Result) == 0 && (len(body.Error) == 0 || string(body.Error) == "null") {
		return nil, false
	}
	resp := &ContextVMResponse{Event: candidate, ID: rawIDString(body.ID)}
	if len(body.Result) > 0 {
		result := append(json.RawMessage(nil), body.Result...)
		resp.Result = &result
	}
	if len(body.Error) > 0 && string(body.Error) != "null" {
		var structured struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body.Error, &structured); err == nil && structured.Message != "" {
			resp.Error, resp.ErrorCode = structured.Message, structured.Code
			resp.ErrorData = append(json.RawMessage(nil), structured.Data...)
		} else if err := json.Unmarshal(body.Error, &resp.Error); err != nil {
			resp.Error = string(body.Error)
		}
	}
	return resp, true
}

func responseFilters(command *gonostr.Event, since gonostr.Timestamp) []gonostr.Filter {
	filters := []gonostr.Filter{{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindContextVMIntent)}, Tags: gonostr.TagMap{"e": []string{command.ID.Hex()}}, Since: since}}
	if id := jsonRPCID(command.Content); id != "" {
		filters = append(filters, gonostr.Filter{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindContextVMIntent)}, Tags: gonostr.TagMap{"correlation": []string{id}}, Since: since})
		filters = append(filters, gonostr.Filter{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindContextVMIntent)}, Tags: gonostr.TagMap{"request": []string{id}}, Since: since})
	}
	return filters
}

func hasCorrelation(command, candidate *gonostr.Event, cmdRPCID string) bool {
	if command.ID != gonostr.ZeroID {
		for _, e := range nip34.TagAll(candidate, "e") {
			if e == command.ID.Hex() {
				return true
			}
		}
	}
	if cmdRPCID != "" {
		for _, tag := range []string{"correlation", "request"} {
			for _, v := range nip34.TagAll(candidate, tag) {
				if v == cmdRPCID {
					return true
				}
			}
		}
		if jsonRPCID(candidate.Content) == cmdRPCID {
			return true
		}
	}
	return false
}

func jsonRPCID(content string) string {
	var body struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal([]byte(content), &body); err != nil {
		return ""
	}
	return rawIDString(body.ID)
}

func rawIDString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return fmt.Sprintf("%.0f", n)
	}
	return strings.TrimSpace(string(raw))
}
