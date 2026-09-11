package indexer

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestNostrSubscriptionConstituentClosureTerminatesFilterSet(t *testing.T) {
	request := SubscribeRequest{
		Relay: "wss://relay.example", Repository: "30617:owner:repo", ScanGeneration: "scan-1",
		Query: FilterSet{Stream: indexstore.RelayStreamOperations, Digest: "filter-set", Filters: []gonostr.Filter{
			{Kinds: []gonostr.Kind{1}}, {Kinds: []gonostr.Kind{2}}, {Kinds: []gonostr.Kind{3}},
		}},
	}
	start := func() (*nostrSubscription, []chan gonostr.RelayEvent, context.Context) {
		ctx, cancel := context.WithCancel(context.Background())
		inputs := []chan gonostr.RelayEvent{make(chan gonostr.RelayEvent), make(chan gonostr.RelayEvent), make(chan gonostr.RelayEvent)}
		readers := make([]<-chan gonostr.RelayEvent, len(inputs))
		for i := range inputs {
			readers[i] = inputs[i]
		}
		sub := &nostrSubscription{events: make(chan SourceEnvelope, 4), done: make(chan RelaySessionResult, 1), cancel: cancel}
		go sub.run(ctx, request, readers)
		return sub, inputs, ctx
	}

	first, inputs, firstCtx := start()
	close(inputs[1])
	select {
	case terminal := <-first.Done():
		if terminal.FailedFilterIndex == nil || *terminal.FailedFilterIndex != 1 || terminal.FailedFilter == nil || terminal.FailedFilter.Kinds[0] != 2 {
			t.Fatalf("terminal did not name failed filter: %#v", terminal)
		}
		if terminal.Reason != indexstore.ReasonSubscriptionLost || terminal.Err == nil || !strings.Contains(terminal.Err.Error(), "filter 1") {
			t.Fatalf("terminal reason=%q err=%v", terminal.Reason, terminal.Err)
		}
	case <-time.After(time.Second):
		t.Fatal("logical FilterSet did not terminate when one constituent closed")
	}
	select {
	case <-firstCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("constituent closure did not cancel sibling subscriptions")
	}

	// A supervisor-style consumer can install the complete FilterSet again.
	replacement, replacementInputs, _ := start()
	replacementInputs[2] <- gonostr.RelayEvent{Event: gonostr.Event{Kind: 3}}
	select {
	case envelope := <-replacement.Events():
		if envelope.Event == nil || envelope.Event.Kind != 3 {
			t.Fatalf("replacement subscription delivered %#v", envelope)
		}
	case <-time.After(time.Second):
		t.Fatal("replacement subscription did not become live")
	}
	_ = replacement.Close()
	<-replacement.Done()
}
