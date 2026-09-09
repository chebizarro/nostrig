package notificationworker

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func TestSlackAdapterAllowsOmittedSigningSecret(t *testing.T) {
	doer := &recordingWebhookDoer{status: 204}
	adapter, err := newSlackAdapter(webhookTestConfig(nil), webhookDependencies{
		resolver: &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress}}},
		dialer:   &recordingWebhookDialer{err: errors.New("unused test dialer")},
		now:      func() time.Time { return time.Time{} },
		doer:     doer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Deliver(context.Background(), "ops/primary", slackTestMessage()); err != nil {
		t.Fatal(err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("requests=%d", len(doer.requests))
	}
	request := doer.requests[0]
	if request.header.Get(WebhookSignatureHeader) != "" || request.header.Get(WebhookTimestampHeader) != "" {
		t.Fatalf("unsigned Slack request carried signing headers: %v", request.header)
	}
}
