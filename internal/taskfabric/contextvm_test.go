package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

func TestMatchContextVMResponseByEventTag(t *testing.T) {
	cmd, err := nip34.BuildClaimDispatch("task-1", "agent-a", "recipient", time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	cmd.ID = testID(4)
	respEvent := &gonostr.Event{Kind: nip34.KindContextVMIntent, Tags: gonostr.Tags{{"e", cmd.ID.Hex()}}, Content: `{"jsonrpc":"2.0","id":"` + jsonRPCID(cmd.Content) + `","result":{"ok":true}}`}
	resp, ok := MatchContextVMResponse(cmd, respEvent)
	if !ok {
		t.Fatal("response did not match")
	}
	if resp.Result == nil || !strings.Contains(string(*resp.Result), "ok") {
		t.Fatalf("unexpected response: %#v", resp)
	}
}

type responseWaitSource struct {
	subscriptions []chan gonostr.RelayEvent
	fetchCalls    int
}

func (s *responseWaitSource) FetchMany(context.Context, []string, []gonostr.Filter) ([]*gonostr.Event, error) {
	s.fetchCalls++
	return nil, nil
}

func (s *responseWaitSource) Subscribe(_ context.Context, _ []string, _ gonostr.Filter) (<-chan gonostr.RelayEvent, error) {
	ch := make(chan gonostr.RelayEvent, 4)
	s.subscriptions = append(s.subscriptions, ch)
	return ch, nil
}

func TestPreparedResponseWaiterObservesFastResponseAndRejectsWrongAuthor(t *testing.T) {
	command, err := nip34.BuildClaimDispatch("task-1", "agent-a", fmt.Sprintf("%064x", 9), time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Sign(gonostr.Generate()); err != nil {
		t.Fatal(err)
	}
	serverKey := gonostr.Generate()
	serverProbe := &gonostr.Event{Kind: nip34.KindContextVMIntent, CreatedAt: gonostr.Timestamp(2), Content: "probe"}
	if err := serverProbe.Sign(serverKey); err != nil {
		t.Fatal(err)
	}
	source := &responseWaitSource{}
	waiter, err := prepareContextVMResponseWaitWithSource(context.Background(), []string{"wss://relay.example"}, command, serverProbe.PubKey.Hex(), time.Second, nil, source)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	if len(source.subscriptions) == 0 || source.fetchCalls != 1 {
		t.Fatalf("waiter was not subscribed and preflighted before publish: subscriptions=%d fetches=%d", len(source.subscriptions), source.fetchCalls)
	}

	wrong := signedResponseEvent(t, command, gonostr.Generate(), "wrong")
	right := signedResponseEvent(t, command, serverKey, "right")
	source.subscriptions[0] <- gonostr.RelayEvent{Event: *wrong}
	source.subscriptions[0] <- gonostr.RelayEvent{Event: *right}
	response, err := waiter.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if response.Result == nil || !strings.Contains(string(*response.Result), "right") {
		t.Fatalf("wrong-author response was accepted or right response lost: %#v", response)
	}
}

func TestWrappedResponseWaiterDecryptsCorrelatesAndSurvivesSubscriptionClosure(t *testing.T) {
	clientKey := gonostr.Generate()
	serverKey := gonostr.Generate()
	clientSigner, err := nip34.NewPrivateKeySigner(clientKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	serverSigner, err := nip34.NewPrivateKeySigner(serverKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	command, err := nip34.BuildClaimDispatch("task-1", "agent-a", serverKey.Public().Hex(), time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := clientSigner.SignEvent(context.Background(), command); err != nil {
		t.Fatal(err)
	}
	source := &responseWaitSource{}
	waiter, err := prepareContextVMResponseWaitWithSource(
		context.Background(), []string{"wss://relay.example"}, command,
		serverKey.Public().Hex(), time.Second, clientSigner, source,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	if len(source.subscriptions) != 1 {
		t.Fatalf("wrapped waiter subscriptions=%d want=1", len(source.subscriptions))
	}

	response := signedResponseEvent(t, command, serverKey, "wrapped")
	var body any
	if err := json.Unmarshal([]byte(response.Content), &body); err != nil {
		t.Fatal(err)
	}
	outer, _, err := cascontextvm.WrapPayloadNIP59(context.Background(), serverSigner, clientKey.Public().Hex(), body, cascontextvm.StoredGiftWrap)
	if err != nil {
		t.Fatal(err)
	}
	source.subscriptions[0] <- gonostr.RelayEvent{Event: *outer}
	got, err := waiter.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if got.Result == nil || !strings.Contains(string(*got.Result), "wrapped") {
		t.Fatalf("wrapped response not recovered: %#v", got)
	}

	// One correlation subscription ending must not terminate the merged
	// plaintext waiter while its other filters remain live.
	plainSource := &responseWaitSource{}
	plainWaiter, err := prepareContextVMResponseWaitWithSource(
		context.Background(), []string{"wss://relay.example"}, command,
		serverKey.Public().Hex(), time.Second, nil, plainSource,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer plainWaiter.Close()
	close(plainSource.subscriptions[0])
	plainSource.subscriptions[1] <- gonostr.RelayEvent{Event: *response}
	if _, err := plainWaiter.Wait(); err != nil {
		t.Fatalf("remaining live correlation subscription was discarded: %v", err)
	}
}

func signedResponseEvent(t *testing.T, command *gonostr.Event, key gonostr.SecretKey, marker string) *gonostr.Event {
	t.Helper()
	event := &gonostr.Event{
		Kind: nip34.KindContextVMIntent, CreatedAt: gonostr.Timestamp(2),
		Tags:    gonostr.Tags{{"e", command.ID.Hex()}},
		Content: `{"jsonrpc":"2.0","id":"` + jsonRPCID(command.Content) + `","result":{"marker":"` + marker + `"}}`,
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestMatchContextVMResponseRejectsUncorrelated(t *testing.T) {
	cmd, err := nip34.BuildClaimDispatch("task-1", "agent-a", "recipient", time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	cmd.ID = testID(4)
	respEvent := &gonostr.Event{Kind: nip34.KindContextVMIntent, Tags: gonostr.Tags{{"e", "other"}}, Content: `{"jsonrpc":"2.0","id":"other","result":{"ok":true}}`}
	if _, ok := MatchContextVMResponse(cmd, respEvent); ok {
		t.Fatal("uncorrelated response matched")
	}
}

func TestMatchContextVMResponsePreservesStructuredError(t *testing.T) {
	cmd, err := nip34.BuildClaimDispatch("task-1", "agent-a", "recipient", time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	cmd.ID = testID(4)
	respEvent := &gonostr.Event{
		Kind: nip34.KindContextVMIntent, Tags: gonostr.Tags{{"e", cmd.ID.Hex()}},
		Content: `{"jsonrpc":"2.0","id":"` + jsonRPCID(cmd.Content) + `","error":{"code":-32009,"message":"task conflict","data":{"reason":"stale_revision"}}}`,
	}
	response, ok := MatchContextVMResponse(cmd, respEvent)
	if !ok || response.ErrorCode != ConflictErrorCode || response.Error != "task conflict" || !strings.Contains(string(response.ErrorData), "stale_revision") {
		t.Fatalf("structured error lost: %#v", response)
	}
}

// relayFilteringSource applies `since` the way a relay does: to the event's own
// created_at. A source that ignored it, as the earlier fake did, cannot see the
// defect this test exists for.
type relayFilteringSource struct {
	stored        []*gonostr.Event
	subscriptions []chan gonostr.RelayEvent
	since         gonostr.Timestamp
}

func (s *relayFilteringSource) FetchMany(_ context.Context, _ []string, filters []gonostr.Filter) ([]*gonostr.Event, error) {
	if len(filters) > 0 {
		s.since = filters[0].Since
	}
	matched := make([]*gonostr.Event, 0, len(s.stored))
	for _, event := range s.stored {
		if event.CreatedAt >= s.since {
			matched = append(matched, event)
		}
	}
	return matched, nil
}

func (s *relayFilteringSource) Subscribe(_ context.Context, _ []string, filter gonostr.Filter) (<-chan gonostr.RelayEvent, error) {
	s.since = filter.Since
	ch := make(chan gonostr.RelayEvent, 4)
	s.subscriptions = append(s.subscriptions, ch)
	return ch, nil
}

// NIP-59 requires a sender to randomize the gift wrap's created_at into the
// past, so a wrapped response is stamped *before* the command it answers. A
// waiter that asked a relay for responses since its own command therefore
// received nothing, waited out its whole timeout, and reported a coordinator's
// definitive rejection as an ambiguous timeout.
func TestWrappedResponseWaiterAcceptsGiftWrapStampedBeforeItsCommand(t *testing.T) {
	clientKey := gonostr.Generate()
	serverKey := gonostr.Generate()
	clientSigner, err := nip34.NewPrivateKeySigner(clientKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	serverSigner, err := nip34.NewPrivateKeySigner(serverKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	command, err := nip34.BuildClaimDispatch("task-1", "agent-a", serverKey.Public().Hex(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := clientSigner.SignEvent(context.Background(), command); err != nil {
		t.Fatal(err)
	}

	response := signedResponseEvent(t, command, serverKey, "refused")
	var body any
	if err := json.Unmarshal([]byte(response.Content), &body); err != nil {
		t.Fatal(err)
	}
	outer, _, err := cascontextvm.WrapPayloadNIP59(context.Background(), serverSigner, clientKey.Public().Hex(), body, cascontextvm.StoredGiftWrap)
	if err != nil {
		t.Fatal(err)
	}
	if outer.CreatedAt > command.CreatedAt {
		t.Fatalf("this wrap was not randomized into the past, so the test proves nothing: wrap=%d command=%d", outer.CreatedAt, command.CreatedAt)
	}

	source := &relayFilteringSource{stored: []*gonostr.Event{outer}}
	waiter, err := prepareContextVMResponseWaitWithSource(
		context.Background(), []string{"wss://relay.example"}, command,
		serverKey.Public().Hex(), time.Second, clientSigner, source,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()

	// The window must cover the randomization bound of the wrap implementation
	// (up to ten hours in the past), not merely this one sample.
	if latest := command.CreatedAt - gonostr.Timestamp((10 * time.Hour).Seconds()); source.since > latest {
		t.Fatalf("response filter since=%d excludes legitimately randomized wraps at or after %d", source.since, latest)
	}
	got, err := waiter.Wait()
	if err != nil {
		t.Fatalf("a response stamped before its command was never observed: %v", err)
	}
	if got.Result == nil || !strings.Contains(string(*got.Result), "refused") {
		t.Fatalf("wrong response recovered: %#v", got)
	}
}

func TestGiftWrapResponseSinceNeverUnderflowsTheEpoch(t *testing.T) {
	if since := giftWrapResponseSince(gonostr.Timestamp(60)); since != 0 {
		t.Fatalf("since=%d for a command near the epoch, want 0", since)
	}
	command := gonostr.Timestamp(time.Now().Unix())
	if since := giftWrapResponseSince(command); since >= command || command-since != gonostr.Timestamp((24*time.Hour).Seconds()) {
		t.Fatalf("since=%d does not back the command timestamp %d off by the gift-wrap window", since, command)
	}
}
