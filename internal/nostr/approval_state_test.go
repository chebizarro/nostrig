package nostr

import (
	"fmt"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

func approvalStateFixture() ApprovalState {
	return ApprovalState{
		Method:            "maintenance/rotate",
		PathsHash:         strings.Repeat("ab", 32),
		Expiry:            "2030-01-01T00:00:00Z",
		Decision:          "approved",
		Approver:          fmt.Sprintf("%064x", 2),
		ApprovalSignature: strings.Repeat("cd", 64),
		IssuedAt:          "2026-01-01T00:00:00Z",
		Reason:            "operator sign-off",
		Metadata:          map[string]string{"ticket": "fp-xtc"},
	}
}

func TestApprovalStateRoundTrip(t *testing.T) {
	now := time.Unix(1234, 0).UTC()
	author := fmt.Sprintf("%064x", 1)
	approval := approvalStateFixture()
	ev, err := BuildApprovalStateEvent(approval, author, now)
	if err != nil {
		t.Fatal(err)
	}
	pk, _ := gonostr.PubKeyFromHex(author)
	ev.PubKey = pk
	if ev.Kind != KindCanonicalState {
		t.Fatalf("kind=%d", ev.Kind)
	}
	if d, ok := TagD(ev); !ok || d != "approval:"+approval.Method+":"+approval.PathsHash {
		t.Fatalf("d tag=%q ok=%v", d, ok)
	}
	if schema, _ := TagFirst(ev, "schema"); schema != ApprovalStateSchemaV1 {
		t.Fatalf("schema=%q", schema)
	}
	if domain, _ := TagFirst(ev, "domain"); domain != "approval" {
		t.Fatalf("domain=%q", domain)
	}
	got, err := ParseApprovalStateEvent(ev)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != approval.Method || got.PathsHash != approval.PathsHash || got.Decision != approval.Decision {
		t.Fatalf("round trip mismatch: %#v", got)
	}
	if got.Approver != approval.Approver || got.ApprovalSignature != approval.ApprovalSignature {
		t.Fatalf("approval payload lost: %#v", got)
	}
	if got.Reason != approval.Reason || got.Metadata["ticket"] != "fp-xtc" {
		t.Fatalf("optional payload lost: %#v", got)
	}
}

func TestApprovalStateRejectsContentTagDisagreement(t *testing.T) {
	now := time.Unix(1234, 0).UTC()
	author := fmt.Sprintf("%064x", 1)
	pk, _ := gonostr.PubKeyFromHex(author)
	for _, name := range []string{"method", "approver", "decision"} {
		t.Run(name, func(t *testing.T) {
			ev, err := BuildApprovalStateEvent(approvalStateFixture(), author, now)
			if err != nil {
				t.Fatal(err)
			}
			ev.PubKey = pk
			for i := range ev.Tags {
				if len(ev.Tags[i]) >= 2 && ev.Tags[i][0] == name {
					ev.Tags[i][1] = "tampered"
				}
			}
			if _, err := ParseApprovalStateEvent(ev); err == nil {
				t.Fatalf("expected %s tag disagreement rejection", name)
			}
		})
	}
}

func TestApprovalStateRejectsWrongDTagPrefix(t *testing.T) {
	now := time.Unix(1234, 0).UTC()
	author := fmt.Sprintf("%064x", 1)
	pk, _ := gonostr.PubKeyFromHex(author)
	approval := approvalStateFixture()
	cases := map[string]string{
		"task prefix":         "task:maintenance",
		"non approval prefix": "approvals:" + approval.Method + ":" + approval.PathsHash,
		"wrong coordinate":    "approval:maintenance/other:" + approval.PathsHash,
		"missing coordinate":  "approval:" + approval.Method,
	}
	for name, d := range cases {
		t.Run(name, func(t *testing.T) {
			ev, err := BuildApprovalStateEvent(approval, author, now)
			if err != nil {
				t.Fatal(err)
			}
			ev.PubKey = pk
			for i := range ev.Tags {
				if len(ev.Tags[i]) >= 2 && ev.Tags[i][0] == "d" {
					ev.Tags[i][1] = d
				}
			}
			if _, err := ParseApprovalStateEvent(ev); err == nil {
				t.Fatalf("expected d=%q rejection", d)
			}
		})
	}
}

func TestApprovalStateApproverComesFromPayloadNotOuterPubkey(t *testing.T) {
	now := time.Unix(1234, 0).UTC()
	author := fmt.Sprintf("%064x", 1)
	approver := approvalStateFixture().Approver
	unrelated := fmt.Sprintf("%064x", 9)
	for _, outer := range []string{author, approver, unrelated} {
		t.Run(outer, func(t *testing.T) {
			ev, err := BuildApprovalStateEvent(approvalStateFixture(), author, now)
			if err != nil {
				t.Fatal(err)
			}
			pk, _ := gonostr.PubKeyFromHex(outer)
			ev.PubKey = pk
			got, err := ParseApprovalStateEvent(ev)
			if err != nil {
				t.Fatal(err)
			}
			if got.Approver != approver {
				t.Fatalf("approver=%q, want payload approver %q (outer=%q)", got.Approver, approver, outer)
			}
		})
	}
}
