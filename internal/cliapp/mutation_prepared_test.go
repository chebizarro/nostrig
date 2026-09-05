package cliapp

import (
	"context"
	"errors"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

type preparedWaiterStub struct{ waitErr error }

func (w *preparedWaiterStub) Wait() (*taskfabric.ContextVMResponse, error) { return nil, w.waitErr }
func (w *preparedWaiterStub) Close()                                       {}

func preparedFixture(t *testing.T) (*Runtime, nip34.Signer, MutationRequest, PreparedMutation) {
	t.Helper()
	signer, err := nip34.NewPrivateKeySigner("0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := signer.PublicKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request := MutationRequest{CLIOperation: OpTaskClose, Params: map[string]any{"task_id": "t1"}, Recipient: recipient, Relays: []string{"wss://relay.invalid"}, Timeout: time.Second}
	event, err := BuildMutationCommand(request.CLIOperation, request.Recipient, request.Params, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(Dependencies{})
	prepared, err := runtime.PrepareSignedMutationTransport(context.Background(), request, event, signer)
	if err != nil {
		t.Fatal(err)
	}
	return runtime, signer, request, prepared
}

func TestPreparedMutationOwnsExactDefensiveBytes(t *testing.T) {
	_, _, _, prepared := preparedFixture(t)
	inner, wrap := prepared.InnerEventJSON(), prepared.GiftWrapEventJSON()
	inner[0], wrap[0] = 'x', 'x'
	if prepared.InnerEventJSON()[0] == 'x' || prepared.GiftWrapEventJSON()[0] == 'x' {
		t.Fatal("prepared artifact exposed mutable backing bytes")
	}
	restored, err := RestorePreparedMutation(prepared.InnerEventJSON(), prepared.GiftWrapEventJSON(), prepared.RequestEventID(), prepared.PublishedEventID(), prepared.Recipient(), prepared.CorrelationID())
	if err != nil {
		t.Fatal(err)
	}
	if string(restored.InnerEventJSON()) != string(prepared.InnerEventJSON()) || string(restored.GiftWrapEventJSON()) != string(prepared.GiftWrapEventJSON()) {
		t.Fatal("restart changed exact signed bytes")
	}
}

func TestExistingMutationPathSnapshotsEnvironmentRelaysBeforePreparation(t *testing.T) {
	runtime, signer, request, _ := preparedFixture(t)
	request.Relays = nil
	request.NoWait = true
	t.Setenv("NOSTR_RELAYS", "wss://first.invalid")
	event, err := BuildMutationCommand(request.CLIOperation, request.Recipient, request.Params, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	oldWrap, oldPublish := wrapEventNIP59, publishPreparedMutation
	defer func() { wrapEventNIP59, publishPreparedMutation = oldWrap, oldPublish }()
	wrapEventNIP59 = func(ctx context.Context, signer casnostr.Signer, recipient string, event *gonostr.Event) (*casnostr.Event, *casnostr.Event, error) {
		outer, inner, err := oldWrap(ctx, signer, recipient, event)
		if err == nil {
			t.Setenv("NOSTR_RELAYS", "wss://second.invalid")
		}
		return outer, inner, err
	}
	publishPreparedMutation = func(_ context.Context, relays []string, _ casnostr.Event) (int, error) {
		if len(relays) != 1 || relays[0] != "wss://first.invalid" {
			t.Fatalf("relays changed during preparation: %v", relays)
		}
		return 1, nil
	}
	if _, err := runtime.ExecuteMutationWithResolvedSigner(context.Background(), request, event, signer); err != nil {
		t.Fatal(err)
	}
}

func TestExecutePreparedMutationWaiterBeforePublishAndAmbiguity(t *testing.T) {
	runtime, signer, request, prepared := preparedFixture(t)
	oldWaiter, oldPublish := prepareMutationWaiter, publishPreparedMutation
	defer func() { prepareMutationWaiter, publishPreparedMutation = oldWaiter, oldPublish }()
	waiterPrepared := false
	prepareMutationWaiter = func(context.Context, []string, *gonostr.Event, string, time.Duration, casnostr.Signer) (preparedMutationWaiter, error) {
		waiterPrepared = true
		return &preparedWaiterStub{}, nil
	}
	publishPreparedMutation = func(context.Context, []string, casnostr.Event) (int, error) {
		if !waiterPrepared {
			t.Fatal("publication happened before response waiter preparation")
		}
		return 1, errors.New("partial relay failure")
	}
	result, err := runtime.ExecutePreparedMutation(context.Background(), request, prepared, signer)
	if err == nil {
		t.Fatal("partial publication error was lost")
	}
	if !result.Ambiguous {
		t.Fatal("partial publication must remain ambiguous")
	}
	if result.RequestEventID != prepared.RequestEventID() || result.PublishedEventID != prepared.PublishedEventID() {
		t.Fatal("prepared identifiers changed during execution")
	}
}
