package graphql

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// post runs one authenticated GraphQL request through the real HTTP transport,
// signed exactly as a third-party client would sign it.
func (m *mutationFixture) post(t *testing.T, document string, variables map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(Request{Query: document, Variables: variables})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", m.signAuthEvent(t, fixtureReaderKey, http.MethodPost, "/graphql", body))
	recorder := httptest.NewRecorder()
	m.server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("request returned %d: %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Data   map[string]any `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Errors) != 0 {
		t.Fatalf("request failed: %v", response.Errors)
	}
	return response.Data
}

// applyMutationAsCoordinator models what the coordinator does with a published
// command: it authorizes it, applies it, and rebuilds the projection.
//
// This service does none of that and must not: it published a signed artifact
// and its job ended there. What it can observe afterwards is a new generation
// containing the result, which is exactly what the stream reports.
func (m *mutationFixture) applyMutationAsCoordinator(t *testing.T, generation, taskID, title string) {
	t.Helper()
	m.activateGeneration(generation)
	state := protocol.TaskStateV3{
		ID: taskID, Repository: m.repository, Title: title,
		Status: "todo", StatusCategory: protocol.StatusUnstarted,
	}
	m.writeTaskStates(t, generation, state)
}

// The end-to-end acceptance for this workstream.
//
// One third-party integration, over the real HTTP transport, authenticates with
// NIP-98, reads through the query surface, has a command prepared, signs it
// itself, submits the signed bytes, and then learns from the subscription that
// the projection has advanced -- recovery first, current second -- and refetches
// to find its own change. Nothing in the sequence required this service to hold
// a key, and nothing in it is unavailable to a relay-direct client.
func TestIntegrationQueryPrepareSubmitThenObserveTheGenerationAdvance(t *testing.T) {
	m := newMutationFixture(t)
	m.server.deps.Subscriptions = SubscriptionConfig{PollInterval: 10 * time.Millisecond}.withDefaults()

	// 1. An authenticated read of the current projection.
	before := m.post(t, `query($repository: String!) {
  tasks(repository: $repository, limit: 100) { evidence { generationId authoritative } tasks { id } }
}`, map[string]any{"repository": m.repository})
	page := before["tasks"].(map[string]any)
	if page["evidence"].(map[string]any)["generationId"].(string) != m.generation {
		t.Fatalf("the read was answered from %v", page["evidence"])
	}
	for _, task := range page["tasks"].([]any) {
		if task.(map[string]any)["id"].(string) == "task-9" {
			t.Fatal("the corpus already contains the task this test creates")
		}
	}

	// 2. A subscription opened before the mutation, so the advance is observed
	// rather than inferred from a later poll.
	target := "/graphql?" + url.Values{
		"query":     {generationDocument},
		"variables": {fmt.Sprintf(`{"repository":%q}`, m.repository)},
	}.Encode()
	streamRequest := httptest.NewRequest(http.MethodGet, target, nil)
	streamRequest.Header.Set("Accept", "text/event-stream")
	streamRequest.Header.Set("Authorization", m.signAuthEvent(t, fixtureReaderKey, http.MethodGet, target, nil))
	streamCtx, cancelStream := context.WithCancel(context.Background())
	streamRequest = streamRequest.WithContext(streamCtx)
	recorder := newStreamRecorder()
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		m.server.Handler().ServeHTTP(recorder, streamRequest)
	}()
	waitForRecords := func(count int) []streamRecord {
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
	opening := waitForRecords(1)
	if opening[0].event != GenerationCurrent {
		t.Fatalf("the stream opened with %q", opening[0].event)
	}
	openingCursor := opening[0].id

	// 3. A command is prepared. The service returns an unsigned rumor and
	// publishes nothing.
	prepared := m.post(t, prepareDocument, map[string]any{
		"repository": m.repository, "method": "task/create", "params": taskCreateParams(),
	})["prepareMutation"].(map[string]any)
	if m.publisher.count() != 0 {
		t.Fatal("preparing a command reached a relay")
	}

	// 4. The client signs it. The service never sees a key.
	signed := signPrepared(t, prepared, fixtureReaderKey)

	// 5. The signed bytes are forwarded unchanged.
	submitted := m.post(t, submitDocument, map[string]any{
		"repository": m.repository, "token": prepared["preparationToken"].(string),
		"event": jsonValue(t, signed),
	})["submitSignedMutation"].(map[string]any)
	if submitted["publishedEventId"].(string) != signed.ID.Hex() {
		t.Fatalf("the published event is not the caller's own: %v", submitted["publishedEventId"])
	}
	if m.publisher.count() != 1 {
		t.Fatalf("the publisher was reached %d times", m.publisher.count())
	}
	published := m.publisher.published[0]
	if published.PubKey != signed.PubKey || published.Sig != signed.Sig {
		t.Fatal("the submitted command was altered or re-signed")
	}
	if published.PubKey != (gonostr.PubKey{}) && strings.EqualFold(published.PubKey.Hex(), m.recipient) {
		t.Fatal("the published command was signed by this service's own identity")
	}

	// 6. The coordinator applies it and the projection advances.
	m.applyMutationAsCoordinator(t, "generation-applied", "task-9", "from an integration")

	// 7. The stream reports recovery before current, and the current record
	// names the generation the client must refetch at.
	records := waitForRecords(3)
	cancelStream()
	<-streamDone
	if records[1].event != GenerationRecoveryRequired {
		t.Fatalf("the advance was announced as %q, want recovery first", records[1].event)
	}
	if records[2].event != GenerationCurrent {
		t.Fatalf("the advance's second record was %q, want current", records[2].event)
	}
	advanced := records[2].record(t)
	if advanced["generationId"].(string) != "generation-applied" {
		t.Fatalf("the current record names generation %v", advanced["generationId"])
	}
	if records[2].id == openingCursor {
		t.Fatal("the stream reissued the pre-advance cursor")
	}

	// 8. The refetch at the reported generation carries the new state. This is
	// the whole contract of the stream: it never claims to have delivered the
	// change, only that there is one to fetch.
	after := m.post(t, `query($repository: String!) {
  tasks(repository: $repository, limit: 100) { evidence { generationId } tasks { id title } }
}`, map[string]any{"repository": m.repository})
	refetched := after["tasks"].(map[string]any)
	if refetched["evidence"].(map[string]any)["generationId"].(string) != "generation-applied" {
		t.Fatalf("the refetch was answered from %v", refetched["evidence"])
	}
	found := false
	for _, task := range refetched["tasks"].([]any) {
		row := task.(map[string]any)
		if row["id"].(string) == "task-9" {
			found = true
			if row["title"].(string) != "from an integration" {
				t.Fatalf("the refetched task carries title %v", row["title"])
			}
		}
	}
	if !found {
		t.Fatal("the refetch at the reported generation does not contain the integration's own change")
	}

	// 9. Resuming with the pre-advance cursor recovers rather than confirming,
	// so a client that was disconnected during the advance reaches the same
	// answer as one that stayed connected.
	resumed := m.subscribe(t, openingCursor, 2)
	if resumed[0].event != GenerationRecoveryRequired || resumed[1].event != GenerationCurrent {
		t.Fatalf("resuming a stale cursor produced %q then %q", resumed[0].event, resumed[1].event)
	}
	if resumed[1].record(t)["generationId"].(string) != "generation-applied" {
		t.Fatal("the resumed stream did not report the advanced generation")
	}
}
