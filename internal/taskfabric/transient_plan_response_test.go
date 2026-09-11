package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// A plan method writes no canonical state, so it is answered outside the
// journal. That is exactly why its answer matters: the caller is blocked on it
// and has no other way to learn the outcome. These tests pin that every
// terminal outcome of a plan command publishes a structured response, and that
// a publication failure is reported rather than dropped.

func importPlanCommand(t *testing.T, recipient string, id byte) *gonostr.Event {
	t.Helper()
	command, err := nip34.BuildContextVMCommand("beads/import-plan", recipient, map[string]any{
		"repo_addr": "30617:owner:repo", "resource": BeadsImportResourceTask,
		"command_id": strings.Repeat("a", 64), "generation_token": "generation-1",
		"at": time.Unix(10, 0).UTC().Format(time.RFC3339), "policy": "policy", "policy_event_id": strings.Repeat("c", 64),
		"import":  protocol.ImportMetadata{BatchID: "imp-" + strings.Repeat("b", 64), Source: "beads.v1.0.3", SourceID: "issue/x"},
		"desired": map[string]any{"id": "task-1", "title": "imported"},
	}, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	command.ID, command.PubKey = testID(id), testPubKey(1)
	return command
}

func responseError(t *testing.T, content string) (string, int) {
	t.Helper()
	var body struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(content), &body); err != nil {
		t.Fatalf("response is not a JSON-RPC envelope: %v (%s)", err, content)
	}
	if body.Error == nil {
		t.Fatalf("response carries no structured error: %s", content)
	}
	return body.Error.Message, body.Error.Code
}

// A plan the handler refuses outright used to be logged and dropped. The caller
// then waited out its whole timeout and reported a definitive rejection as an
// ambiguous outcome whose documented remediation, retry, could never help.
func TestRefusedTransientPlanPublishesStructuredErrorResponse(t *testing.T) {
	recipient := testPubKey(9).Hex()
	capture := &responseCapture{}
	var stages []string
	handler := testHandler(nil)
	handler.Recipient = recipient
	processor := &commandProcessor{
		handler: handler, signer: testServeSigner{}, relays: []string{"wss://relay.example"},
		publishPlain: capture.publish,
		reportError:  func(stage string, _ error, _ *gonostr.Event) { stages = append(stages, stage) },
		verify:       func(*gonostr.Event) bool { return true },
		now:          func() time.Time { return time.Unix(20, 0).UTC() },
	}
	command := importPlanCommand(t, recipient, 40)

	if err := processor.processCommand(context.Background(), command, command, false); err != nil {
		t.Fatalf("a refused plan must not fail the serve loop: %v", err)
	}
	if len(capture.events) != 1 {
		t.Fatalf("published %d responses, want exactly one refusal", len(capture.events))
	}
	message, code := responseError(t, capture.events[0].Content)
	if !strings.Contains(message, "handler ledger is nil") || code != cascontextvm.InternalErrorCode {
		t.Fatalf("refusal reason was not reported to the caller: code=%d message=%q", code, message)
	}
	if _, ok := MatchContextVMResponse(command, capture.events[0]); !ok {
		t.Fatalf("refusal does not correlate to the command that caused it: %#v", capture.events[0])
	}
	if len(stages) != 1 || stages[0] != "handle_transient_intent" {
		t.Fatalf("refusal was not reported to the operator: %#v", stages)
	}
}

// A dropped plan response leaves the caller in the same ambiguity, so the
// publication failure must reach the error reporter and the serve loop.
func TestTransientPlanPublicationFailureIsReported(t *testing.T) {
	recipient := testPubKey(9).Hex()
	capture := &responseCapture{failNext: 1}
	var stages []string
	handler := testHandler(nil)
	handler.Recipient = recipient
	processor := &commandProcessor{
		handler: handler, signer: testServeSigner{}, relays: []string{"wss://relay.example"},
		publishPlain: capture.publish,
		reportError:  func(stage string, _ error, _ *gonostr.Event) { stages = append(stages, stage) },
		verify:       func(*gonostr.Event) bool { return true },
		now:          func() time.Time { return time.Unix(20, 0).UTC() },
	}

	err := processor.processCommand(context.Background(), importPlanCommand(t, recipient, 41), importPlanCommand(t, recipient, 41), false)
	if err == nil || !strings.Contains(err.Error(), "publish ContextVM response") {
		t.Fatalf("a dropped plan response was not propagated: %v", err)
	}
	if len(stages) != 2 || stages[1] != "publish_response" {
		t.Fatalf("dropped plan response was not reported: %#v", stages)
	}
}

// The same guarantee through Serve, which is where a real caller reaches it.
func TestServeAnswersRefusedImportPlanWithStructuredError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recipient := fmt.Sprintf("%064x", 1)
	command := importPlanCommand(t, recipient, 42)
	events := make(chan gonostr.RelayEvent, 1)
	events <- gonostr.RelayEvent{Event: *command}
	published := &capturingPublisher{}
	published.after = cancel

	err := Serve(ctx, ServeOptions{
		Relays: []string{"wss://relay.example"}, RepoAddrs: []string{"30617:owner:repo"},
		Signer: testServeSigner{}, PubKey: recipient, Authorization: testAuthorization(),
		verify: func(*gonostr.Event) bool { return true },
		subscribe: func(context.Context, []string, gonostr.Filter) <-chan gonostr.RelayEvent {
			return events
		},
		responsePublisher: published,
		reportError:       func(string, error, *gonostr.Event) {},
	})
	if !errors.Is(err, context.Canceled) && err != nil && err.Error() != "subscription closed" {
		t.Fatalf("serve ended unexpectedly: %v", err)
	}
	responses := published.events()
	if len(responses) != 1 {
		t.Fatalf("serve published %d responses to a refused import plan, want one", len(responses))
	}
	message, _ := responseError(t, responses[0].Content)
	if strings.TrimSpace(message) == "" {
		t.Fatalf("refused import plan answered without a reason: %s", responses[0].Content)
	}
	if _, ok := MatchContextVMResponse(command, responses[0]); !ok {
		t.Fatalf("refusal does not correlate to the import plan: %#v", responses[0])
	}
}

type capturingPublisher struct {
	mu        sync.Mutex
	published []*gonostr.Event
	after     func()
}

func (p *capturingPublisher) Publish(_ context.Context, _ []string, _ nip34.Signer, events []*gonostr.Event) ([]nip34.RelayPublishResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, event := range events {
		clone := cloneNostrEvent(*event)
		p.published = append(p.published, &clone)
	}
	if p.after != nil {
		p.after()
	}
	return nil, nil
}

func (p *capturingPublisher) events() []*gonostr.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*gonostr.Event(nil), p.published...)
}

// A coordinator that is being stopped must not report the work its own
// cancellation aborted as a serve failure: an operator reading "quorum not
// met" from a shutdown would investigate the relays instead of the shutdown.
func TestServeReportsShutdownRatherThanWorkItsCancellationAborted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recipient := fmt.Sprintf("%064x", 1)
	command := importPlanCommand(t, recipient, 43)
	events := make(chan gonostr.RelayEvent, 1)
	events <- gonostr.RelayEvent{Event: *command}

	err := Serve(ctx, ServeOptions{
		Relays: []string{"wss://relay.example"}, RepoAddrs: []string{"30617:owner:repo"},
		Signer: testServeSigner{}, PubKey: recipient, Authorization: testAuthorization(),
		verify: func(*gonostr.Event) bool { return true },
		subscribe: func(context.Context, []string, gonostr.Filter) <-chan gonostr.RelayEvent {
			return events
		},
		responsePublisher: cancelingPublisher{cancel: cancel, err: errors.New("relay acknowledgement quorum not met")},
		reportError:       func(string, error, *gonostr.Event) {},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("serve reported %v, want the cancellation that aborted the publication", err)
	}
}

type cancelingPublisher struct {
	cancel func()
	err    error
}

func (p cancelingPublisher) Publish(context.Context, []string, nip34.Signer, []*gonostr.Event) ([]nip34.RelayPublishResult, error) {
	p.cancel()
	return nil, p.err
}
