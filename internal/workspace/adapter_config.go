package workspace

import (
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const maxNotificationAdapters = 256

// AdapterConfigError identifies a structurally invalid notification adapter.
type AdapterConfigError struct {
	Index  int
	Name   string
	Detail string
}

func (e *AdapterConfigError) Error() string {
	if e.Name == "" {
		return fmt.Sprintf("notification_adapters[%d]: %s", e.Index, e.Detail)
	}
	return fmt.Sprintf("notification adapter %q: %s", e.Name, e.Detail)
}

// AdapterConfig is one named external-channel target. Name is the opaque
// target_ref used by notification jobs; per-kind objects keep secrets typed.
type AdapterConfig struct {
	Kind    string                `json:"kind"`
	Name    string                `json:"name"`
	Webhook *WebhookAdapterConfig `json:"webhook,omitempty"`
	Slack   *SlackAdapterConfig   `json:"slack,omitempty"`
}

type WebhookAdapterConfig struct {
	URL              string `json:"url"`
	SigningSecretRef string `json:"signing_secret_ref"`
}

type SlackAdapterConfig struct {
	WebhookURL       string `json:"webhook_url"`
	SigningSecretRef string `json:"signing_secret_ref,omitempty"`
}

func normalizeAdapterConfigs(configs []AdapterConfig) ([]AdapterConfig, error) {
	if len(configs) > maxNotificationAdapters {
		return nil, &AdapterConfigError{Index: len(configs), Detail: fmt.Sprintf("at most %d adapters are allowed", maxNotificationAdapters)}
	}
	seen := make(map[string]struct{}, len(configs))
	out := make([]AdapterConfig, 0, len(configs))
	for index, input := range configs {
		current := AdapterConfig{Kind: strings.TrimSpace(input.Kind), Name: strings.TrimSpace(input.Name)}
		if !protocol.OpaqueReference(current.Name, protocol.MaxNotificationTargetRefBytes) {
			return nil, &AdapterConfigError{Index: index, Name: current.Name, Detail: "name must be a valid opaque target reference"}
		}
		if _, exists := seen[current.Name]; exists {
			return nil, &AdapterConfigError{Index: index, Name: current.Name, Detail: "name is duplicated"}
		}
		seen[current.Name] = struct{}{}
		switch current.Kind {
		case "webhook":
			if input.Webhook == nil || input.Slack != nil {
				return nil, &AdapterConfigError{Index: index, Name: current.Name, Detail: "kind webhook requires only a webhook object"}
			}
			ref, err := normalizeEnvReference(fmt.Sprintf("notification_adapters[%d].webhook.signing_secret_ref", index), input.Webhook.SigningSecretRef, true)
			if err != nil {
				return nil, err
			}
			current.Webhook = &WebhookAdapterConfig{URL: strings.TrimSpace(input.Webhook.URL), SigningSecretRef: ref}
			if current.Webhook.URL == "" {
				return nil, &AdapterConfigError{Index: index, Name: current.Name, Detail: "webhook.url is required"}
			}
		case "slack":
			if input.Slack == nil || input.Webhook != nil {
				return nil, &AdapterConfigError{Index: index, Name: current.Name, Detail: "kind slack requires only a slack object"}
			}
			ref, err := normalizeEnvReference(fmt.Sprintf("notification_adapters[%d].slack.signing_secret_ref", index), input.Slack.SigningSecretRef, false)
			if err != nil {
				return nil, err
			}
			current.Slack = &SlackAdapterConfig{WebhookURL: strings.TrimSpace(input.Slack.WebhookURL), SigningSecretRef: ref}
			if current.Slack.WebhookURL == "" {
				return nil, &AdapterConfigError{Index: index, Name: current.Name, Detail: "slack.webhook_url is required"}
			}
		default:
			return nil, &AdapterConfigError{Index: index, Name: current.Name, Detail: fmt.Sprintf("kind %q is not supported", current.Kind)}
		}
		out = append(out, current)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
