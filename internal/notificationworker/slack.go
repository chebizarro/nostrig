package notificationworker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// SlackAdapter delivers the same redacted facts as WebhookAdapter using a
// Slack incoming-webhook Block Kit payload. The incoming-webhook URL and
// signing secret remain local WebhookTargetConfig values addressed only by an
// opaque target reference in signed notification preferences.
type SlackAdapter struct {
	webhook *WebhookAdapter
}

// NewSlackAdapter constructs a Slack adapter over the hardened webhook egress
// pipeline, including exact HTTPS allowlisting, address validation, pinned-IP
// dialing, request signing, redirect refusal, and sanitized error handling.
func NewSlackAdapter(config WebhookAdapterConfig) (*SlackAdapter, error) {
	return newSlackAdapter(config, webhookDependencies{
		resolver: net.DefaultResolver,
		dialer:   &net.Dialer{Timeout: DefaultWebhookRequestTimeout, KeepAlive: -1},
		now:      time.Now,
	})
}

func newSlackAdapter(config WebhookAdapterConfig, deps webhookDependencies) (*SlackAdapter, error) {
	webhook, err := newWebhookAdapterForChannel(config, deps, protocol.NotificationChannelSlack, renderSlackPayload)
	if err != nil {
		return nil, err
	}
	return &SlackAdapter{webhook: webhook}, nil
}

func (a *SlackAdapter) Channel() protocol.NotificationChannelV1 {
	return protocol.NotificationChannelSlack
}

// validateAtBoot defers to the wrapped webhook adapter: a Slack adapter with no
// underlying webhook, or one whose webhook can never post, is clearly-broken and
// refused at boot rather than at the first delivery attempt.
func (a *SlackAdapter) validateAtBoot() error {
	if a == nil || a.webhook == nil {
		return errors.New("slack adapter is not configured")
	}
	return a.webhook.validateAtBoot()
}

func (a *SlackAdapter) Deliver(ctx context.Context, targetRef string, message AdapterMessage) error {
	if a == nil || a.webhook == nil {
		return Permanent(errors.New("slack adapter is not configured"))
	}
	return a.webhook.Deliver(ctx, targetRef, message)
}

type slackTextObject struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type slackBlock struct {
	Type     string            `json:"type"`
	Text     *slackTextObject  `json:"text,omitempty"`
	Fields   []slackTextObject `json:"fields,omitempty"`
	Elements []slackTextObject `json:"elements,omitempty"`
}

type slackPayload struct {
	Text   string       `json:"text"`
	Blocks []slackBlock `json:"blocks"`
}

func renderSlackPayload(message AdapterMessage) ([]byte, error) {
	plain := func(text string) slackTextObject { return slackTextObject{Type: "plain_text", Text: text} }
	header := plain("Manifest notification")
	payload := slackPayload{
		Text: "Manifest notification " + message.SourcePrefix,
		Blocks: []slackBlock{
			{Type: "header", Text: &header},
			{Type: "section", Fields: []slackTextObject{
				plain("Rule: " + string(message.Rule)),
				plain("Channel: " + string(message.Channel)),
				plain("Recipient: " + message.RecipientPrefix),
				plain("Source: " + message.SourcePrefix),
				plain("Occurred at: " + strconv.FormatInt(message.OccurredAt, 10)),
				plain("Attempt: " + strconv.FormatUint(message.Attempt, 10)),
			}},
			{Type: "context", Elements: []slackTextObject{plain("Idempotency: " + message.IdempotencyKey)}},
		},
	}
	return json.Marshal(payload)
}
