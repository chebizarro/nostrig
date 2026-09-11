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
	// The drop is synchronized as far as a relay can synchronize it: it happens
	// only after the REQ has been read. That is NOT the same as the client
	// having finished subscribing, and the difference is the whole hazard here.
	// CloseNow aborts the connection, and it can land inside the client's own
	// still-returning write of that REQ -- so the relay has provably received a
	// subscription the client believes it never sent. The next subscription on a
	// pooled connection has the same shape for a different reason: the pool
	// learns the socket died asynchronously.
	//
	// A test must therefore never assert "connect failed" versus "stream died"
	// as separate outcomes of this behaviour, because which one a run produces
	// is scheduling. It can assert that neither is mistaken for an ANSWER, and
	// it can assert that both read as "reached, then lost" -- which they do,
	// because internal/nostr classifies a post-connection failure by the fact
	// that a connection existed rather than by which call noticed it die
	// (nostrig-totc). Adding a pause here narrows that race without closing it
	// and must not be mistaken for a fix.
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
	// RefusePublishReason makes every published EVENT answer OK:false with this
	// reason. Empty accepts. It exists so "the relay said no" can be told apart
	// from "the relay was not there", which are different facts about a write.
	RefusePublishReason string
	// AuthChallengeCount is how many REQs per connection get a CLOSED
	// auth-required challenge before the relay answers normally.
	AuthChallengeCount int
}

// Relay is a running in-process relay.
type Relay struct {
	server       *httptest.Server
	script       Script
	requests     atomic.Int64
	publications atomic.Int64
	mu           sync.Mutex
	live         []*websocket.Conn
	killed       bool
	authCounts   map[*websocket.Conn]int
	authEvents   []gonostr.Event
}

// Start runs a relay for the lifetime of the test.
func Start(t testing.TB, script Script) *Relay {
	t.Helper()
	relay := &Relay{script: script, authCounts: make(map[*websocket.Conn]int)}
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

// Kill severs every live connection and stops accepting new ones.
//
// It exists because Close is not a kill. httptest.Server.Close stops the
// listener and waits for outstanding HTTP requests, but a WebSocket connection
// has been hijacked out of net/http's bookkeeping, so an already-connected
// client keeps talking to a handler goroutine on a server that is notionally
// shut down. A test that "killed" a relay that way was still being answered by
// it, which is the opposite of the fact it meant to establish.
func (r *Relay) Kill() {
	r.mu.Lock()
	r.killed = true
	live := append([]*websocket.Conn(nil), r.live...)
	r.live = nil
	r.mu.Unlock()
	for _, connection := range live {
		_ = connection.CloseNow()
	}
	r.server.Close()
}

func (r *Relay) track(connection *websocket.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.killed {
		return false
	}
	r.live = append(r.live, connection)
	return true
}

func (r *Relay) untrack(connection *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, candidate := range r.live {
		if candidate == connection {
			r.live = append(r.live[:index], r.live[index+1:]...)
			return
		}
	}
}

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
	if !r.track(connection) {
		// Killed between accept and here: answer nothing.
		return
	}
	defer r.untrack(connection)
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
		if json.Unmarshal(frame[0], &label) != nil {
			continue
		}
		if label == "AUTH" {
			// Accept AUTH frames and acknowledge with OK: the pool's relay.Auth()
			// sends an AUTH envelope and waits for an OK callback keyed by event ID.
			var authEvent gonostr.Event
			_ = json.Unmarshal(frame[1], &authEvent)
			r.mu.Lock()
			r.authEvents = append(r.authEvents, authEvent)
			r.mu.Unlock()
			payload, err := json.Marshal([]any{"OK", authEvent.ID.Hex(), true, ""})
			if err != nil {
				return
			}
			if connection.Write(ctx, websocket.MessageText, payload) != nil {
				return
			}
			continue
		}
		if label == "EVENT" {
			// A published EVENT is acknowledged so a publish path can be tested
			// over a real socket. Without this a relay silently swallowed every
			// publication, which made "the write landed on a relay" impossible to
			// assert against anything but a stubbed transport.
			if !r.acknowledge(ctx, connection, frame[1]) {
				return
			}
			continue
		}
		if label != "REQ" {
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

// acknowledge replies to one published EVENT.
//
// Publications are accepted unless the script refuses them. A refusal is a real
// NIP-01 OK:false with a machine-readable prefix, which is a different fact from
// an unreachable relay and has to be assertable as such.
func (r *Relay) acknowledge(ctx context.Context, connection *websocket.Conn, raw json.RawMessage) bool {
	var event struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return true
	}
	r.publications.Add(1)
	r.mu.Lock()
	reason := r.script.RefusePublishReason
	r.mu.Unlock()
	accepted := reason == ""
	if !accepted && !strings.Contains(reason, ":") {
		reason = "invalid: " + reason
	}
	payload, err := json.Marshal([]any{"OK", event.ID, accepted, reason})
	if err != nil {
		return false
	}
	return connection.Write(ctx, websocket.MessageText, payload) == nil
}

// Publications is how many EVENT frames this relay has been sent.
func (r *Relay) Publications() int { return int(r.publications.Load()) }

// AuthEvents returns the kind-22242 AUTH events the relay has received.
func (r *Relay) AuthEvents() []gonostr.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]gonostr.Event(nil), r.authEvents...)
}

// answer plays the script for one subscription and reports whether the
// connection should stay open.
func (r *Relay) answer(ctx context.Context, connection *websocket.Conn, subscriptionID string) bool {
	r.mu.Lock()
	script := r.script
	if script.AuthChallengeCount > 0 && r.authCounts[connection] < script.AuthChallengeCount {
		r.authCounts[connection]++
		r.mu.Unlock()
		// NIP-42: send AUTH challenge first so the vendored relay's r.challenge is populated,
		// then send CLOSED auth-required so the pool knows auth is needed.
		authPayload, err := json.Marshal([]any{"AUTH", "test challenge " + subscriptionID})
		if err != nil {
			return false
		}
		if connection.Write(ctx, websocket.MessageText, authPayload) != nil {
			return false
		}
		reason := "auth-required: challenge " + subscriptionID
		payload, err := json.Marshal([]any{"CLOSED", subscriptionID, reason})
		if err != nil {
			return false
		}
		return connection.Write(ctx, websocket.MessageText, payload) == nil
	}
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
