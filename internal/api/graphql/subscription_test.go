package graphql

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const generationDocument = `subscription($repository: String!) {
  indexGeneration(repository: $repository) {
    kind repository cursor generationId inputSetDigest recovery terminal
    evidence { repository generationId inputSetDigest authoritative }
  }
}`

// streamRecorder is a concurrency-safe response recorder.
//
// httptest.ResponseRecorder is not: a streaming test reads the body while the
// handler is still writing it, and a test double that raced would report a race
// in the double rather than a defect in the product.
type streamRecorder struct {
	mu     sync.Mutex
	header http.Header
	body   strings.Builder
	code   int
}

func newStreamRecorder() *streamRecorder {
	return &streamRecorder{header: http.Header{}, code: http.StatusOK}
}

func (r *streamRecorder) Header() http.Header { return r.header }

func (r *streamRecorder) Write(payload []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.Write(payload)
}

func (r *streamRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.code = code
}

func (r *streamRecorder) Flush() {}

func (r *streamRecorder) Body() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

func (r *streamRecorder) Code() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.code
}

// streamRecord is one framed SSE record as a client would parse it.
type streamRecord struct {
	id    string
	event string
	data  map[string]any
}

func (r streamRecord) record(t *testing.T) map[string]any {
	t.Helper()
	data, ok := r.data["data"].(map[string]any)
	if !ok {
		t.Fatalf("record carries no data: %v", r.data)
	}
	value, ok := data["indexGeneration"].(map[string]any)
	if !ok {
		t.Fatalf("record carries no indexGeneration: %v", data)
	}
	return value
}

// subscribe opens one authenticated stream and reads until want records have
// arrived or the deadline passes.
func (f *fixture) subscribe(t *testing.T, lastEventID string, want int) []streamRecord {
	t.Helper()
	target := "/graphql?" + url.Values{
		"query":     {generationDocument},
		"variables": {fmt.Sprintf(`{"repository":%q}`, f.repository)},
	}.Encode()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", f.signAuthEvent(t, fixtureReaderKey, http.MethodGet, target, nil))
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request = request.WithContext(ctx)

	recorder := newStreamRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.server.Handler().ServeHTTP(recorder, request)
	}()

	deadline := time.After(5 * time.Second)
	for {
		records := parseStream(t, recorder.Body())
		if len(records) >= want {
			cancel()
			<-done
			return records
		}
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("stream produced %d of %d records: %s", len(records), want, recorder.Body())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func parseStream(t *testing.T, body string) []streamRecord {
	t.Helper()
	records := make([]streamRecord, 0, 4)
	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	current := streamRecord{}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			current.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			current.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			payload := strings.TrimPrefix(line, "data: ")
			decoded := map[string]any{}
			if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
				// A partially written record is not yet a record.
				return records
			}
			current.data = decoded
		case line == "":
			if current.data != nil {
				records = append(records, current)
			}
			current = streamRecord{}
		}
	}
	return records
}

// A stream with no cursor opens on the current generation and says so.
func TestGenerationStreamOpensOnCurrent(t *testing.T) {
	f := newFixture(t, false)
	records := f.subscribe(t, "", 1)
	if records[0].event != GenerationCurrent {
		t.Fatalf("first record = %q, want current", records[0].event)
	}
	record := records[0].record(t)
	if record["generationId"].(string) != f.generation {
		t.Fatalf("record generation = %v", record["generationId"])
	}
	if records[0].id == "" || records[0].id != record["cursor"].(string) {
		t.Fatal("the stream framing does not carry the resumable cursor")
	}
	if record["recovery"].(bool) {
		t.Fatal("an opening record claimed recovery")
	}
}

// A cursor that still names the active generation is confirmed, and confirming
// is not recovery.
func TestGenerationStreamConfirmsAFreshCursor(t *testing.T) {
	f := newFixture(t, false)
	opening := f.subscribe(t, "", 1)
	resumed := f.subscribe(t, opening[0].id, 1)
	if resumed[0].event != GenerationCurrent {
		t.Fatalf("a fresh cursor produced %q", resumed[0].event)
	}
	if resumed[0].record(t)["recovery"].(bool) {
		t.Fatal("a fresh cursor was reported as needing recovery")
	}
}

// The rule the whole stream exists for: a client whose cursor is stale is told
// so **before** it is told anything current. A current record first would give
// it a moment in which its stale data looked confirmed.
func TestStaleCursorRecoversBeforeReportingCurrent(t *testing.T) {
	f := newFixture(t, false)
	opening := f.subscribe(t, "", 1)
	staleCursor := opening[0].id

	f.activateGeneration("generation-b")
	records := f.subscribe(t, staleCursor, 2)
	if records[0].event != GenerationRecoveryRequired {
		t.Fatalf("first record after a stale cursor = %q, want %q", records[0].event, GenerationRecoveryRequired)
	}
	if !records[0].record(t)["recovery"].(bool) {
		t.Fatal("the recovery record did not mark itself as recovery")
	}
	if records[1].event != GenerationCurrent {
		t.Fatalf("second record = %q, want current", records[1].event)
	}
	current := records[1].record(t)
	if current["generationId"].(string) != "generation-b" {
		t.Fatalf("the current record reports generation %v", current["generationId"])
	}
	// The recovery record already names the generation to refetch at, so a
	// client does not have to wait for the current record to act.
	if records[0].record(t)["generationId"].(string) != "generation-b" {
		t.Fatal("the recovery record does not name the generation to refetch at")
	}
	if records[1].id == staleCursor {
		t.Fatal("the stream reissued the stale cursor")
	}
}

// A generation that advances while a client is connected is the same event as a
// stale cursor, and is reported the same way: nothing here replayed what
// changed, so the client is told to refetch rather than told it is up to date.
func TestGenerationAdvanceDuringAStreamRecoversBeforeCurrent(t *testing.T) {
	f := newFixture(t, false)
	f.server.deps.Subscriptions = SubscriptionConfig{PollInterval: 10 * time.Millisecond}.withDefaults()

	target := "/graphql?" + url.Values{
		"query":     {generationDocument},
		"variables": {fmt.Sprintf(`{"repository":%q}`, f.repository)},
	}.Encode()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", f.signAuthEvent(t, fixtureReaderKey, http.MethodGet, target, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request = request.WithContext(ctx)

	recorder := newStreamRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.server.Handler().ServeHTTP(recorder, request)
	}()

	waitFor := func(count int) []streamRecord {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			if records := parseStream(t, recorder.Body()); len(records) >= count {
				return records
			}
			select {
			case <-deadline:
				t.Fatalf("stream stalled below %d records: %s", count, recorder.Body())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitFor(1)
	f.activateGeneration("generation-c")
	records := waitFor(3)
	cancel()
	<-done

	if records[1].event != GenerationRecoveryRequired || records[2].event != GenerationCurrent {
		t.Fatalf("an advance produced %q then %q", records[1].event, records[2].event)
	}
	if records[2].record(t)["generationId"].(string) != "generation-c" {
		t.Fatalf("the current record reports %v", records[2].record(t)["generationId"])
	}
}

// A cursor this service cannot authenticate is a position it cannot honour, so
// the stream closes without reporting current state. Answering would tell a
// client its tampered position had been accepted.
func TestTamperedAndForeignCursorsCloseWithoutReportingCurrent(t *testing.T) {
	f := newFixture(t, false)
	opening := f.subscribe(t, "", 1)
	valid := opening[0].id
	if len(valid) < 8 {
		t.Fatalf("the opening record carried no usable cursor: %q", valid)
	}

	foreign, err := f.secrets.encodeGenerationCursor(GenerationCursorV1{
		Version: GenerationCursorVersion, Repository: "30617:" + fixtureOwner + ":other",
		GenerationID: f.generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, cursor := range map[string]string{
		"tampered":         valid[:len(valid)-4] + "AAAA",
		"malformed":        "not-a-cursor",
		"other repository": foreign,
	} {
		t.Run(name, func(t *testing.T) {
			records := f.subscribe(t, cursor, 1)
			if records[0].event != GenerationRecoveryRequired {
				t.Fatalf("an unusable cursor produced %q", records[0].event)
			}
			if !records[0].record(t)["terminal"].(bool) {
				t.Fatal("an unusable cursor did not terminate the stream")
			}
			if records[0].record(t)["cursor"].(string) != "" {
				t.Fatal("an unusable cursor was answered with a resumable position")
			}
			for _, following := range records[1:] {
				if following.event == GenerationCurrent {
					t.Fatal("an unusable cursor was followed by a current record")
				}
			}
		})
	}
}

// A repository with no readable generation is unavailable and carries no
// cursor: inventing one would let a client resume from a position that never
// existed.
func TestUnindexedRepositoryStreamsUnavailableWithoutACursor(t *testing.T) {
	f := newFixture(t, false)
	other := "30617:" + fixtureOwner + ":unindexed"
	target := "/graphql?" + url.Values{
		"query":     {generationDocument},
		"variables": {fmt.Sprintf(`{"repository":%q}`, other)},
	}.Encode()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", f.signAuthEvent(t, fixtureReaderKey, http.MethodGet, target, nil))
	ctx, cancel := context.WithCancel(context.Background())
	request = request.WithContext(ctx)
	recorder := newStreamRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.server.Handler().ServeHTTP(recorder, request)
	}()
	deadline := time.After(5 * time.Second)
	for {
		records := parseStream(t, recorder.Body())
		if len(records) >= 1 {
			cancel()
			<-done
			if records[0].event != GenerationUnavailable {
				t.Fatalf("an unindexed repository produced %q", records[0].event)
			}
			if records[0].id != "" || records[0].record(t)["cursor"].(string) != "" {
				t.Fatal("an unavailable record carried a resumable cursor")
			}
			return
		}
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("no record arrived: %s", recorder.Body())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// The stream is authenticated exactly as a query is, and is refused without a
// credential or without negotiating the event-stream transport.
func TestSubscriptionTransportIsAuthenticatedAndNegotiated(t *testing.T) {
	f := newFixture(t, false)
	target := "/graphql?query=" + url.QueryEscape(generationDocument)

	anonymous := httptest.NewRequest(http.MethodGet, target, nil)
	anonymous.Header.Set("Accept", "text/event-stream")
	recorder := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(recorder, anonymous)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("an unauthenticated stream returned %d, want 401", recorder.Code)
	}

	// A GET that does not negotiate the stream is not a query channel: a query
	// in a URL is a query in a proxy log.
	plain := httptest.NewRequest(http.MethodGet, target, nil)
	plain.Header.Set("Authorization", f.signAuthEvent(t, fixtureReaderKey, http.MethodGet, target, nil))
	recorder = httptest.NewRecorder()
	f.server.Handler().ServeHTTP(recorder, plain)
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("a non-streaming GET returned %d, want 405", recorder.Code)
	}
}

// Concurrent streams are bounded, and the bound refuses rather than queues: a
// queued connection is one an operator cannot see is failing.
func TestConcurrentStreamsAreBounded(t *testing.T) {
	limiter := newStreamLimiter(1)
	if !limiter.acquire() {
		t.Fatal("the first stream was refused")
	}
	if limiter.acquire() {
		t.Fatal("a stream beyond the limit was admitted")
	}
	limiter.release()
	if !limiter.acquire() {
		t.Fatal("a released slot was not reusable")
	}
}

// A subscription document sent over the query transport is refused: it would
// otherwise resolve once and report a single observation as though it were a
// stream.
func TestSubscriptionsAreNotServedOverTheQueryTransport(t *testing.T) {
	f := newFixture(t, false)
	codes := f.execErrors(t, generationDocument, map[string]any{"repository": f.repository})
	if len(codes) == 0 {
		t.Fatal("a subscription was served over the query transport")
	}
}
