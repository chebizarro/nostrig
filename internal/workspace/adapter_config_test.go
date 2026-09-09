package workspace

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestNotificationAdapterConfigCanonicalSchema(t *testing.T) {
	config := validTestConfig()
	config.NotificationAdapters = []AdapterConfig{
		{Kind: "slack", Name: "ops/slack", Slack: &SlackAdapterConfig{WebhookURL: "https://hooks.slack.com/services/example"}},
		{Kind: "webhook", Name: "ops/webhook", Webhook: &WebhookAdapterConfig{
			URL: "https://hooks.example/notify", SigningSecretRef: "env:MANIFEST_WEBHOOK_SIGNING_SECRET",
		}},
	}
	var encoded bytes.Buffer
	if err := EncodeConfig(&encoded, config); err != nil {
		t.Fatal(err)
	}
	body := encoded.String()
	for _, fragment := range []string{`"notification_adapters"`, `"kind": "webhook"`, `"url": "https://hooks.example/notify"`, `"signing_secret_ref": "env:MANIFEST_WEBHOOK_SIGNING_SECRET"`, `"webhook_url": "https://hooks.slack.com/services/example"`} {
		if !strings.Contains(body, fragment) {
			t.Fatalf("encoded config omitted %s:\n%s", fragment, body)
		}
	}
	decoded, err := DecodeConfig(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.NotificationAdapters) != 2 || decoded.NotificationAdapters[0].Name != "ops/slack" || decoded.NotificationAdapters[1].Name != "ops/webhook" {
		t.Fatalf("canonical adapters = %#v", decoded.NotificationAdapters)
	}
}

func TestNotificationAdapterConfigRefusalsAreTyped(t *testing.T) {
	validWebhook := func(name string) AdapterConfig {
		return AdapterConfig{Kind: "webhook", Name: name, Webhook: &WebhookAdapterConfig{
			URL: "https://hooks.example/notify", SigningSecretRef: "env:MANIFEST_WEBHOOK_SECRET",
		}}
	}
	tests := []struct {
		name     string
		adapters []AdapterConfig
		wantEnv  bool
	}{
		{name: "raw secret", adapters: []AdapterConfig{{Kind: "webhook", Name: "ops", Webhook: &WebhookAdapterConfig{URL: "https://hooks.example", SigningSecretRef: "raw-secret"}}}, wantEnv: true},
		{name: "missing webhook secret reference", adapters: []AdapterConfig{{Kind: "webhook", Name: "ops", Webhook: &WebhookAdapterConfig{URL: "https://hooks.example"}}}, wantEnv: true},
		{name: "duplicate name", adapters: []AdapterConfig{validWebhook("ops"), validWebhook("ops")}},
		{name: "invalid kind", adapters: []AdapterConfig{{Kind: "email", Name: "ops"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := validTestConfig()
			config.NotificationAdapters = test.adapters
			err := ValidateConfig(config)
			var envErr *EnvReferenceError
			var adapterErr *AdapterConfigError
			if test.wantEnv && !errors.As(err, &envErr) {
				t.Fatalf("error = %T %v, want *EnvReferenceError", err, err)
			}
			if !test.wantEnv && !errors.As(err, &adapterErr) {
				t.Fatalf("error = %T %v, want *AdapterConfigError", err, err)
			}
		})
	}
}
