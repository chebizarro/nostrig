package notificationworker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func slackTestAdapter(t *testing.T, doer webhookDoer) *SlackAdapter {
	t.Helper()
	secret := []byte(strings.Repeat("s", MinWebhookSecretBytes))
	adapter, err := newSlackAdapter(webhookTestConfig(secret), webhookDependencies{
		resolver: &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress}}},
		dialer:   &recordingWebhookDialer{err: errors.New("unused test dialer")},
		now:      func() time.Time { return time.Unix(1700000100, 0) },
		doer:     doer,
	})
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func slackTestMessage() AdapterMessage {
	message := webhookTestMessage()
	message.Channel = protocol.NotificationChannelSlack
	return message
}

func TestSlackAdapterRendersOnlyGenericRedactedFactsThroughWebhookPipeline(t *testing.T) {
	doer := &recordingWebhookDoer{status: 200}
	adapter := slackTestAdapter(t, doer)
	message := slackTestMessage()
	if err := adapter.Deliver(context.Background(), "ops/primary", message); err != nil {
		t.Fatal(err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("requests=%d", len(doer.requests))
	}
	request := doer.requests[0]
	if request.method != "POST" || request.header.Get("Content-Type") != "application/json" || request.header.Get(WebhookIdempotencyHeader) != message.IdempotencyKey {
		t.Fatalf("request=%#v", request)
	}
	secret := []byte(strings.Repeat("s", MinWebhookSecretBytes))
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "%s\n%d\n", WebhookSignatureFramingV1, int64(1700000100))
	_, _ = mac.Write(request.body)
	if got, want := request.header.Get(WebhookSignatureHeader), "v1="+hex.EncodeToString(mac.Sum(nil)); got != want {
		t.Fatalf("signature=%q want=%q", got, want)
	}
	var payload slackPayload
	if err := json.Unmarshal(request.body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Text != "Manifest notification "+message.SourcePrefix || len(payload.Blocks) != 3 {
		t.Fatalf("payload=%#v", payload)
	}
	body := string(request.body)
	for _, fact := range []string{message.IdempotencyKey, message.RecipientPrefix, string(message.Rule), string(message.Channel), message.SourcePrefix, "1700000000", "1"} {
		if !strings.Contains(body, fact) {
			t.Fatalf("Slack payload omitted generic fact %q: %s", fact, body)
		}
	}
	for _, forbidden := range []string{"ops/primary", "endpoint-secret", string(secret), "private title", "comment body"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("Slack payload disclosed %q: %s", forbidden, body)
		}
	}
}

func TestSlackNotificationFactDeliveryAcceptance(t *testing.T) {
	record := source(hex64(0x01), 100, 1)
	recipient := hex64(0xdd)
	input := incompleteInput(t, record)
	input.Source.Task.AssigneeAfter = recipient
	preferences := protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: record.Repository, Owner: recipient,
		Action: protocol.NotificationPreferenceActionSet, Policy: input.Policy.Coordinate, PolicyEventID: input.Policy.EventID, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{Channel: protocol.NotificationChannelSlack, TargetRef: "ops/primary", Enabled: true, Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}}},
	}
	input.Facts = notification.Facts{Complete: true, Recipients: []notification.RecipientFacts{{
		Principal: recipient, Preferences: &preferences, PreferenceEventID: hex64(0xee),
		SourceVisibility: notification.Visibility{Readable: true, Complete: true}, CurrentVisibility: notification.Visibility{Readable: true, Complete: true}, VisibilityRevision: hex64(0xff),
	}}}
	feed := newStubFeed("gen-1")
	feed.sources = []indexstore.NotificationSourceRecord{record}
	worker := &Worker{Feed: feed, Facts: stubFacts{inputs: map[string]notification.EvaluationInput{record.EventID: input}}, Submitter: &recordingSubmitter{}}
	result, err := worker.Run(context.Background(), RunRequest{Repository: record.Repository, WorkerIdentity: "slack-worker", Policy: input.Policy, Now: time.Unix(200, 0)})
	if err != nil || result.Candidates != 1 || result.Submitted != 1 || result.AdapterJobs != 1 || len(feed.jobs) != 1 {
		t.Fatalf("run=%#v jobs=%#v err=%v", result, feed.jobs, err)
	}
	if feed.jobs[0].Channel != protocol.NotificationChannelSlack || feed.jobs[0].TargetRef != "ops/primary" {
		t.Fatalf("job=%#v", feed.jobs[0])
	}
	doer := &recordingWebhookDoer{status: 503}
	registry, err := NewAdapterRegistry(slackTestAdapter(t, doer))
	if err != nil {
		t.Fatal(err)
	}
	delivered, dead, err := DrainAdapterJobs(context.Background(), feed, registry, feed.jobs, time.Unix(201, 0))
	if err != nil || delivered != 0 || dead != 0 || feed.jobs[0].State != indexstore.NotificationAdapterPending {
		t.Fatalf("first delivery delivered=%d dead=%d job=%#v err=%v", delivered, dead, feed.jobs[0], err)
	}
	doer.status = 200
	delivered, dead, err = DrainAdapterJobs(context.Background(), feed, registry, feed.jobs, time.Unix(feed.jobs[0].NextAttemptAt, 0))
	if err != nil || delivered != 1 || dead != 0 || feed.jobs[0].State != indexstore.NotificationAdapterDelivered {
		t.Fatalf("retry delivered=%d dead=%d job=%#v err=%v", delivered, dead, feed.jobs[0], err)
	}
	if len(doer.requests) != 2 {
		t.Fatalf("requests=%d", len(doer.requests))
	}
}

func TestSlackDeliveryRetriesThenDeadLettersHonestly(t *testing.T) {
	doer := &recordingWebhookDoer{status: 503}
	adapter := slackTestAdapter(t, doer)
	registry, err := NewAdapterRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	feed := newStubFeed("gen-1")
	current := indexstore.NotificationAdapterJob{
		Repository: "30617:" + hex64(0xaa) + ":manifest", ProjectionGeneration: "gen-1",
		Recipient: hex64(0xbb), IdempotencyKey: hex64(0xcc), Channel: protocol.NotificationChannelSlack,
		TargetRef: "ops/primary", Rule: protocol.NotificationRuleTaskAssigned, SourceEventID: hex64(0xdd),
		OccurredAt: 100, State: indexstore.NotificationAdapterPending, CreatedAt: 100, UpdatedAt: 100,
	}
	for attempt := 1; attempt <= MaxAdapterAttempts; attempt++ {
		delivered, dead, err := DrainAdapterJobs(context.Background(), feed, registry, []indexstore.NotificationAdapterJob{current}, time.Unix(int64(200+attempt), 0))
		if err != nil || delivered != 0 {
			t.Fatalf("attempt=%d delivered=%d dead=%d err=%v", attempt, delivered, dead, err)
		}
		current = feed.jobs[0]
		if attempt < MaxAdapterAttempts {
			if dead != 0 || current.State != indexstore.NotificationAdapterPending || current.NextAttemptAt <= int64(200+attempt) {
				t.Fatalf("retry attempt=%d job=%#v dead=%d", attempt, current, dead)
			}
			continue
		}
		if dead != 1 || current.State != indexstore.NotificationAdapterDead || current.LastError != "webhook returned retryable HTTP 503" {
			t.Fatalf("dead-letter job=%#v dead=%d", current, dead)
		}
	}
	if len(doer.requests) != MaxAdapterAttempts {
		t.Fatalf("requests=%d", len(doer.requests))
	}
}
