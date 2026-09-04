// Package fakerelay serves an in-process Nostr relay whose termination
// behaviour is chosen by the test.
//
// It exists to separate two situations a client must never confuse: a relay
// that answered a query and had nothing to send, and a relay that never
// answered at all. Only a real socket can express that difference, because the
// difference is made of connection lifecycle, not of message content.
package fakerelay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"
)

// Behavior is how the relay terminates each subscription it is asked for.
type Behavior string

const (
	// BehaviorComplete answers with the scripted events and then an
	// end-of-stored-events acknowledgement: the query is proven.
	BehaviorComplete Behavior = "complete"
	// BehaviorDropBeforeEOSE sends the scripted events and then severs the
	// connection without acknowledging anything.
	//
	// The drop is already synchronized as far as a relay can synchronize it: it
	// happens only after the REQ has been read, so the subscription it kills was
	// provably established. What it cannot control is what a client does with
	// the *next* subscription: a pool learns that a cached connection died
	// asynchronously, so a caller that opens several subscriptions in a row may
	// write one onto a socket that is already gone and classify that as never
	// having connected. Both are true statements about what happened, and a
	// test that needs one exact classification must either open a single
	// subscription against a fresh client or assert the withheld-coverage
	// guarantee rather than the label. Making this behaviour wait longer does
	// not fix that; it only makes the race rarer.
	BehaviorDropBeforeEOSE Behavior = "drop_before_eose"
	// BehaviorClosed answers with a CLOSED message instead of an
	// acknowledgement.
	BehaviorClosed Behavior = "closed"
	// BehaviorSilent accepts the subscription and then says nothing at all.
	BehaviorSilent Behavior = "silent"
)

// Script is what the relay does with every subscription it receives.
type Script struct {
	// Events are delivered, in order, before the termination behaviour.
	Events []gonostr.Event
	// Behavior selects the termination. The zero value proves the query.
	Behavior Behavior
	// CloseReason is the CLOSED text used by BehaviorClosed.
	CloseReason string
	// PauseBeforeTermination separates the last scripted event from the
	// termination, so a test that asserts on partially delivered events is
	// asserting on delivery rather than on a race with the teardown.
	PauseBeforeTermination time.Duration
}

// Relay is a running in-process relay.
type Relay struct {
	server   *httptest.Server
	script   Script
	requests atomic.Int64
	mu       sync.Mutex
}

// Start runs a relay for the lifetime of the test.
func Start(t testing.TB, script Script) *Relay {
	t.Helper()
	relay := &Relay{script: script}
	relay.server = httptest.NewServer(http.HandlerFunc(relay.handle))
	t.Cleanup(relay.server.Close)
	return relay
}

// URL is the ws:// address clients connect to.
func (r *Relay) URL() string {
	return "ws://" + strings.TrimPrefix(r.server.URL, "http://")
}

// Requests is how many subscriptions the relay has been asked for.
func (r *Relay) Requests() int { return int(r.requests.Load()) }

// Close stops the relay early; Start already registers cleanup.
func (r *Relay) Close() { r.server.Close() }

// Recover changes the termination behaviour every later subscription gets.
//
// It exists because a subscription gap is recorded against the relay it was
// opened on. Proving that a client recovers a gap therefore requires the same
// relay to answer properly afterwards — which is what a client reconnecting to
// a relay that had dropped it actually looks like. Starting a second relay
// would prove something weaker and different: that another relay is complete,
// while the first relay's gap stays open forever.
func (r *Relay) Recover(behavior Behavior) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.script.Behavior = behavior
}

func (r *Relay) handle(writer http.ResponseWriter, request *http.Request) {
	connection, err := websocket.Accept(writer, request, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer connection.CloseNow()
	ctx := request.Context()
	for {
		_, data, readErr := connection.Read(ctx)
		if readErr != nil {
			return
		}
		var frame []json.RawMessage
		if json.Unmarshal(data, &frame) != nil || len(frame) < 2 {
			continue
		}
		var label string
		if json.Unmarshal(frame[0], &label) != nil || label != "REQ" {
			continue
		}
		var subscriptionID string
		if json.Unmarshal(frame[1], &subscriptionID) != nil {
			continue
		}
		r.requests.Add(1)
		if !r.answer(ctx, connection, subscriptionID) {
			return
		}
	}
}

// answer plays the script for one subscription and reports whether the
// connection should stay open.
func (r *Relay) answer(ctx context.Context, connection *websocket.Conn, subscriptionID string) bool {
	r.mu.Lock()
	script := r.script
	r.mu.Unlock()

	for _, event := range script.Events {
		payload, err := json.Marshal([]any{"EVENT", subscriptionID, event})
		if err != nil {
			return false
		}
		if connection.Write(ctx, websocket.MessageText, payload) != nil {
			return false
		}
	}

	if script.PauseBeforeTermination > 0 {
		select {
		case <-time.After(script.PauseBeforeTermination):
		case <-ctx.Done():
			return false
		}
	}

	switch script.Behavior {
	case BehaviorDropBeforeEOSE:
		// Not a graceful close: a dropped connection is the failure being
		// modelled, and a clean close would be a different story.
		_ = connection.CloseNow()
		return false
	case BehaviorSilent:
		return true
	case BehaviorClosed:
		reason := script.CloseReason
		if reason == "" {
			reason = "error: relay refused the query"
		}
		payload, err := json.Marshal([]any{"CLOSED", subscriptionID, reason})
		if err != nil {
			return false
		}
		return connection.Write(ctx, websocket.MessageText, payload) == nil
	default:
		payload, err := json.Marshal([]any{"EOSE", subscriptionID})
		if err != nil {
			return false
		}
		return connection.Write(ctx, websocket.MessageText, payload) == nil
	}
}

// SignedEvent builds an event the go-nostr client will accept: a relay's
// events are verified on arrival, so a test event must be genuinely signed.
func SignedEvent(t testing.TB, secret gonostr.SecretKey, event gonostr.Event) gonostr.Event {
	t.Helper()
	if event.CreatedAt == 0 {
		event.CreatedAt = gonostr.Now()
	}
	if event.Tags == nil {
		event.Tags = gonostr.Tags{}
	}
	if err := event.Sign(secret); err != nil {
		t.Fatalf("sign event: %v", err)
	}
	return event
}

// ClosedPortURL is a relay address on the reserved port nothing listens on.
func ClosedPortURL() string { return "ws://127.0.0.1:1" }
