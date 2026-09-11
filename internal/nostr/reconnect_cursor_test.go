package nostr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"

	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// reconnectCursorRelay drops its first established subscription, then answers
// the replacement REQ from events stored while the connection was down.
type reconnectCursorRelay struct {
	server      *httptest.Server
	dropped     chan struct{}
	reconnected chan gonostr.Filter
	release     chan struct{}
	closeOnce   sync.Once

	mu       sync.Mutex
	requests int
	events   []gonostr.Event
}

func startReconnectCursorRelay(t *testing.T) *reconnectCursorRelay {
	t.Helper()
	relay := &reconnectCursorRelay{
		dropped:     make(chan struct{}),
		reconnected: make(chan gonostr.Filter, 1),
		release:     make(chan struct{}),
	}
	relay.server = httptest.NewServer(http.HandlerFunc(relay.handle))
	t.Cleanup(relay.close)
	return relay
}

func (r *reconnectCursorRelay) url() string {
	return "ws://" + strings.TrimPrefix(r.server.URL, "http://")
}

// publish models another writer storing an event while this client's socket is
// down. The next REQ sees the event only when its filter still covers it.
func (r *reconnectCursorRelay) publish(event gonostr.Event) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

func (r *reconnectCursorRelay) close() {
	r.closeOnce.Do(func() {
		close(r.release)
		r.server.Close()
	})
}

func (r *reconnectCursorRelay) handle(writer http.ResponseWriter, request *http.Request) {
	connection, err := websocket.Accept(writer, request, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer connection.CloseNow()

	_, data, err := connection.Read(request.Context())
	if err != nil {
		return
	}
	var frame []json.RawMessage
	if json.Unmarshal(data, &frame) != nil || len(frame) < 3 {
		return
	}
	var label, subscriptionID string
	var filter gonostr.Filter
	if json.Unmarshal(frame[0], &label) != nil || label != "REQ" ||
		json.Unmarshal(frame[1], &subscriptionID) != nil || json.Unmarshal(frame[2], &filter) != nil {
		return
	}

	r.mu.Lock()
	r.requests++
	requestNumber := r.requests
	events := append([]gonostr.Event(nil), r.events...)
	r.mu.Unlock()

	if requestNumber == 1 {
		// EOSE proves the REQ was fully established before the abrupt socket loss;
		// the pause avoids turning this into a connect/write scheduling test.
		if !writeReconnectFrame(request.Context(), connection, []any{"EOSE", subscriptionID}) {
			return
		}
		time.Sleep(250 * time.Millisecond)
		_ = connection.CloseNow()
		close(r.dropped)
		return
	}

	if requestNumber == 2 {
		r.reconnected <- filter
	}
	for _, event := range events {
		if filter.Matches(event) && !writeReconnectFrame(request.Context(), connection, []any{"EVENT", subscriptionID, event}) {
			return
		}
	}
	if !writeReconnectFrame(request.Context(), connection, []any{"EOSE", subscriptionID}) {
		return
	}

	select {
	case <-r.release:
	case <-request.Context().Done():
	}
}

func writeReconnectFrame(ctx context.Context, connection *websocket.Conn, frame []any) bool {
	payload, err := json.Marshal(frame)
	if err != nil {
		return false
	}
	return connection.Write(ctx, websocket.MessageText, payload) == nil
}

func TestSubscribeReconnectPreservesInclusiveSinceCursor(t *testing.T) {
	createdAt := gonostr.Timestamp(time.Now().Add(-time.Minute).Unix())
	event := fakerelay.SignedEvent(t, gonostr.Generate(), gonostr.Event{
		Kind:      gonostr.KindTextNote,
		CreatedAt: createdAt,
		Content:   "published during the connection gap",
	})
	relay := startReconnectCursorRelay(t)
	client := NewClient()
	t.Cleanup(func() { client.pool.Close("reconnect cursor test complete") })

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	originalSince := createdAt - 60
	events, err := client.Subscribe(ctx, []string{relay.url()}, gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.KindTextNote},
		Since: originalSince,
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	select {
	case <-relay.dropped:
	case <-ctx.Done():
		t.Fatalf("first subscription was not dropped: %v", ctx.Err())
	}
	// This is the outage window: the first socket is dead and subMany is in its
	// three-second reconnect delay. The event timestamp is deliberately older
	// than this publication instant, as NIP-59 gift wraps commonly are.
	relay.publish(event)

	select {
	case filter := <-relay.reconnected:
		if filter.Since != originalSince {
			t.Fatalf("reconnect since=%d, want original inclusive cursor %d; backdated outage event %d is excluded", filter.Since, originalSince, event.CreatedAt)
		}
	case <-ctx.Done():
		t.Fatalf("replacement REQ was not received: %v", ctx.Err())
	}

	select {
	case received := <-events:
		if received.Event.ID != event.ID {
			t.Fatalf("received event %s, want outage event %s", received.Event.ID, event.ID)
		}
	case <-ctx.Done():
		t.Fatalf("outage event was not delivered after reconnect: %v", ctx.Err())
	}
}
