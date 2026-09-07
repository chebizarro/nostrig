package convergence

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/coder/websocket"
)

// A real store-and-forward Nostr relay, in process, over a real socket.
//
// The two-surface convergence proof needs something fakerelay deliberately is
// not. fakerelay answers every subscription with a script, which is exactly
// right for proving how a client treats a relay that drops, closes or goes
// silent -- and useless here, because this scenario's whole content is that one
// client's write becomes another client's read. That requires a relay that
// stores what it is given and forwards it to whoever is subscribed, including
// subscriptions opened before the write existed.
//
// It is deliberately NOT a general Nostr relay. It implements the subset
// NIP-01 defines and this scenario exercises -- EVENT/OK, REQ/EVENT/EOSE,
// CLOSE -- with real filter matching borrowed from the same Filter.Matches the
// production client uses, so a filter that would miss on a real relay misses
// here.
//
// # Reachability is per endpoint, and that is the point
//
// "Offline" in this scenario is not a flag inside a client. It is a socket that
// will not open. The relay therefore serves each participant on its own path
// and can refuse, and sever, one path while the others keep working. A client
// partitioned this way experiences precisely what a client on a train
// experiences: connect fails, publish fails, and nothing it believes about its
// own queue was decided by a test double.
type convergenceRelay struct {
	server *httptest.Server

	mu       sync.Mutex
	stored   []gonostr.Event
	seen     map[string]bool
	subs     map[*subscription]struct{}
	reach    map[string]bool
	conns    map[string][]*websocket.Conn
	accepted map[string]int
}

// subscription is one live REQ: where to write, under which id, for what.
type subscription struct {
	endpoint string
	id       string
	filters  []gonostr.Filter
	conn     *websocket.Conn
	writeMu  *sync.Mutex
}

// startConvergenceRelay serves the named endpoints for the lifetime of the test.
// Every endpoint starts reachable.
func startConvergenceRelay(t *testing.T, endpoints ...string) *convergenceRelay {
	t.Helper()
	relay := &convergenceRelay{
		seen:     map[string]bool{},
		subs:     map[*subscription]struct{}{},
		reach:    map[string]bool{},
		conns:    map[string][]*websocket.Conn{},
		accepted: map[string]int{},
	}
	mux := http.NewServeMux()
	for _, endpoint := range endpoints {
		relay.reach[endpoint] = true
		name := endpoint
		mux.HandleFunc("/"+name, func(writer http.ResponseWriter, request *http.Request) {
			relay.handle(name, writer, request)
		})
	}
	relay.server = httptest.NewServer(mux)
	t.Cleanup(relay.server.Close)
	return relay
}

// URL is the ws:// address one participant connects to.
func (r *convergenceRelay) URL(endpoint string) string {
	return "ws://" + strings.TrimPrefix(r.server.URL, "http://") + "/" + endpoint
}

// Partition makes one endpoint unreachable and severs whatever is already
// connected to it. New connections are refused before the WebSocket upgrade, so
// a client sees a transport failure rather than a relay that answers nothing --
// which are different facts and must stay different.
func (r *convergenceRelay) Partition(endpoint string) {
	r.mu.Lock()
	r.reach[endpoint] = false
	live := append([]*websocket.Conn(nil), r.conns[endpoint]...)
	r.conns[endpoint] = nil
	for sub := range r.subs {
		if sub.endpoint == endpoint {
			delete(r.subs, sub)
		}
	}
	r.mu.Unlock()
	for _, conn := range live {
		_ = conn.CloseNow()
	}
}

// Heal restores an endpoint.
func (r *convergenceRelay) Heal(endpoint string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reach[endpoint] = true
}

// Accepted is how many EVENT frames one endpoint has had accepted. It is the
// relay's own count of what a surface really put on the wire, which is the
// difference between a client that published and a client that said it did.
func (r *convergenceRelay) Accepted(endpoint string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accepted[endpoint]
}

// Stored returns every event the relay holds, oldest first.
func (r *convergenceRelay) Stored() []gonostr.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]gonostr.Event(nil), r.stored...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out
}

// Inject stores an event the test authored directly, as though a participant
// had published it. It is used for repository setup -- policy, workflow, the
// signed state a repository has before anybody goes offline -- so the scenario
// spends its assertions on the part it is about.
func (r *convergenceRelay) Inject(events ...gonostr.Event) {
	for _, event := range events {
		r.store("setup", event)
	}
}

func (r *convergenceRelay) reachable(endpoint string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reach[endpoint]
}

func (r *convergenceRelay) handle(endpoint string, writer http.ResponseWriter, request *http.Request) {
	if !r.reachable(endpoint) {
		http.Error(writer, "partitioned", http.StatusServiceUnavailable)
		return
	}
	conn, err := websocket.Accept(writer, request, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		OriginPatterns:     []string{"*"},
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 21)

	writeMu := &sync.Mutex{}
	r.mu.Lock()
	if !r.reach[endpoint] {
		r.mu.Unlock()
		return
	}
	r.conns[endpoint] = append(r.conns[endpoint], conn)
	r.mu.Unlock()
	defer r.dropConn(endpoint, conn)

	ctx := request.Context()
	for {
		_, data, readErr := conn.Read(ctx)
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
		switch label {
		case "EVENT":
			if !r.onEvent(ctx, endpoint, conn, writeMu, frame[1]) {
				return
			}
		case "REQ":
			if !r.onReq(ctx, endpoint, conn, writeMu, frame) {
				return
			}
		case "CLOSE":
			var id string
			if json.Unmarshal(frame[1], &id) == nil {
				r.closeSub(endpoint, id)
			}
		}
	}
}

func (r *convergenceRelay) dropConn(endpoint string, conn *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, candidate := range r.conns[endpoint] {
		if candidate == conn {
			r.conns[endpoint] = append(r.conns[endpoint][:index], r.conns[endpoint][index+1:]...)
			break
		}
	}
	for sub := range r.subs {
		if sub.conn == conn {
			delete(r.subs, sub)
		}
	}
}

func (r *convergenceRelay) closeSub(endpoint, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for sub := range r.subs {
		if sub.endpoint == endpoint && sub.id == id {
			delete(r.subs, sub)
		}
	}
}

// onEvent stores one publication, acknowledges it, and forwards it.
//
// The signature is verified before anything else. A relay that stored
// unverifiable events would let this scenario "converge" on bytes no principal
// ever signed, which is the one failure a convergence proof must not be able to
// report as success.
func (r *convergenceRelay) onEvent(ctx context.Context, endpoint string, conn *websocket.Conn, writeMu *sync.Mutex, raw json.RawMessage) bool {
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return writeFrame(ctx, conn, writeMu, []any{"NOTICE", "unparseable event"})
	}
	if !event.VerifySignature() {
		return writeFrame(ctx, conn, writeMu, []any{"OK", event.ID.Hex(), false, "invalid: signature does not verify"})
	}
	r.mu.Lock()
	r.accepted[endpoint]++
	r.mu.Unlock()
	r.store(endpoint, event)
	return writeFrame(ctx, conn, writeMu, []any{"OK", event.ID.Hex(), true, ""})
}

// store records an event once and forwards it to every matching live
// subscription whose endpoint is still reachable.
func (r *convergenceRelay) store(endpoint string, event gonostr.Event) {
	r.mu.Lock()
	id := event.ID.Hex()
	if r.seen[id] {
		r.mu.Unlock()
		return
	}
	r.seen[id] = true
	r.stored = append(r.stored, event)
	targets := []*subscription{}
	for sub := range r.subs {
		if !r.reach[sub.endpoint] {
			continue
		}
		for _, filter := range sub.filters {
			if filter.Matches(event) {
				targets = append(targets, sub)
				break
			}
		}
	}
	r.mu.Unlock()
	_ = endpoint
	for _, sub := range targets {
		_ = writeFrame(context.Background(), sub.conn, sub.writeMu, []any{"EVENT", sub.id, event})
	}
}

// onReq answers one subscription from the store and then keeps it live.
func (r *convergenceRelay) onReq(ctx context.Context, endpoint string, conn *websocket.Conn, writeMu *sync.Mutex, frame []json.RawMessage) bool {
	var id string
	if json.Unmarshal(frame[1], &id) != nil {
		return true
	}
	filters := make([]gonostr.Filter, 0, len(frame)-2)
	for _, raw := range frame[2:] {
		var filter gonostr.Filter
		if json.Unmarshal(raw, &filter) != nil {
			continue
		}
		filters = append(filters, filter)
	}
	if len(filters) == 0 {
		return true
	}

	r.mu.Lock()
	stored := append([]gonostr.Event(nil), r.stored...)
	sub := &subscription{endpoint: endpoint, id: id, filters: filters, conn: conn, writeMu: writeMu}
	r.subs[sub] = struct{}{}
	r.mu.Unlock()

	sort.SliceStable(stored, func(i, j int) bool { return stored[i].CreatedAt > stored[j].CreatedAt })
	sent := 0
	for _, event := range stored {
		matched := false
		for _, filter := range filters {
			if filter.Matches(event) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if !writeFrame(ctx, conn, writeMu, []any{"EVENT", id, event}) {
			return false
		}
		sent++
		if limit := filters[0].Limit; limit > 0 && sent >= limit {
			break
		}
	}
	return writeFrame(ctx, conn, writeMu, []any{"EOSE", id})
}

func writeFrame(ctx context.Context, conn *websocket.Conn, writeMu *sync.Mutex, payload []any) bool {
	data, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	writeMu.Lock()
	defer writeMu.Unlock()
	return conn.Write(writeCtx, websocket.MessageText, data) == nil
}
