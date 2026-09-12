package taskfabric

import (
	"context"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type approvalStateTestSigner struct{ pubkey gonostr.PubKey }

func (s approvalStateTestSigner) SignEvent(_ context.Context, ev *gonostr.Event) error {
	ev.PubKey = s.pubkey
	return nil
}

type approvalStateCapturePublisher struct{ events []*gonostr.Event }

func (p *approvalStateCapturePublisher) Publish(_ context.Context, _ []string, _ nip34.Signer, events []*gonostr.Event) ([]nip34.RelayPublishResult, error) {
	p.events = append(p.events, events...)
	return nil, nil
}

// TestPublishApprovalStateIsAuthoredByCanonicalAuthor pins the arbiter-authored
// posture: the published 30900 projection carries the coordinator canonical
// author as its outer pubkey, while the approver's identity lives only in the
// content payload. Authorization never reads the outer key as the approver.
func TestPublishApprovalStateIsAuthoredByCanonicalAuthor(t *testing.T) {
	owner, approver := gonostr.Generate(), gonostr.Generate()
	publisher := &approvalStateCapturePublisher{}
	ledger := &RelayLedger{
		Relays:          []string{"wss://relay.example"},
		CanonicalAuthor: owner.Public().Hex(),
		Signer:          approvalStateTestSigner{pubkey: owner.Public()},
		Publisher:       publisher,
	}
	event, err := ledger.PublishApprovalState(context.Background(), nip34.ApprovalState{
		Method:            "maintenance/rotate",
		PathsHash:         strings.Repeat("ab", 32),
		Expiry:            "2030-01-01T00:00:00Z",
		Decision:          "approved",
		Approver:          approver.Public().Hex(),
		ApprovalSignature: strings.Repeat("cd", 64),
		IssuedAt:          "2026-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if event == nil || len(publisher.events) != 1 {
		t.Fatalf("published=%d event=%v", len(publisher.events), event)
	}
	if event.PubKey.Hex() != owner.Public().Hex() {
		t.Fatalf("outer pubkey=%s, want canonical author %s", event.PubKey.Hex(), owner.Public().Hex())
	}
	parsed, err := nip34.ParseApprovalStateEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Approver != approver.Public().Hex() {
		t.Fatalf("parsed approver=%s, want payload approver %s", parsed.Approver, approver.Public().Hex())
	}
	if parsed.Approver == event.PubKey.Hex() {
		t.Fatalf("authorization read outer pubkey as approver")
	}
}
