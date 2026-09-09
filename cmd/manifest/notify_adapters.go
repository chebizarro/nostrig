package main

import (
	"fmt"
	"net/url"
	"sort"

	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/workspace"
)

type notificationAdapterFactory func(notificationworker.WebhookAdapterConfig) (notificationworker.DeliveryAdapter, error)

type notificationAdapterFactories struct {
	webhook notificationAdapterFactory
	slack   notificationAdapterFactory
}

func defaultNotificationAdapterFactories() notificationAdapterFactories {
	return notificationAdapterFactories{
		webhook: func(config notificationworker.WebhookAdapterConfig) (notificationworker.DeliveryAdapter, error) {
			return notificationworker.NewWebhookAdapter(config)
		},
		slack: func(config notificationworker.WebhookAdapterConfig) (notificationworker.DeliveryAdapter, error) {
			return notificationworker.NewSlackAdapter(config)
		},
	}
}

func buildNotificationAdapterRegistry(configs []workspace.AdapterConfig, lookup workspace.LookupEnv) (*notificationworker.AdapterRegistry, error) {
	return buildNotificationAdapterRegistryWithFactories(configs, lookup, defaultNotificationAdapterFactories())
}

func buildNotificationAdapterRegistryWithFactories(configs []workspace.AdapterConfig, lookup workspace.LookupEnv, factories notificationAdapterFactories) (*notificationworker.AdapterRegistry, error) {
	targets := map[string][]notificationworker.WebhookTargetConfig{"webhook": {}, "slack": {}}
	origins := map[string]map[string]struct{}{"webhook": {}, "slack": {}}
	seen := make(map[string]struct{}, len(configs))
	for index, config := range configs {
		if _, duplicate := seen[config.Name]; duplicate {
			return nil, &workspace.AdapterConfigError{Index: index, Name: config.Name, Detail: "name is duplicated"}
		}
		seen[config.Name] = struct{}{}

		var endpoint, secretRef, field string
		switch config.Kind {
		case "webhook":
			if config.Webhook == nil || config.Slack != nil {
				return nil, &workspace.AdapterConfigError{Index: index, Name: config.Name, Detail: "kind webhook requires only a webhook object"}
			}
			endpoint, secretRef = config.Webhook.URL, config.Webhook.SigningSecretRef
			field = fmt.Sprintf("notification_adapters[%d].webhook.signing_secret_ref", index)
		case "slack":
			if config.Slack == nil || config.Webhook != nil {
				return nil, &workspace.AdapterConfigError{Index: index, Name: config.Name, Detail: "kind slack requires only a slack object"}
			}
			endpoint, secretRef = config.Slack.WebhookURL, config.Slack.SigningSecretRef
			field = fmt.Sprintf("notification_adapters[%d].slack.signing_secret_ref", index)
		default:
			return nil, &workspace.AdapterConfigError{Index: index, Name: config.Name, Detail: fmt.Sprintf("kind %q is not supported", config.Kind)}
		}

		var secret []byte
		if secretRef != "" || config.Kind == "webhook" {
			resolved, err := workspace.ResolveEnvReference(field, secretRef, lookup)
			if err != nil {
				return nil, err
			}
			secret = []byte(resolved)
		}
		origin, err := notificationAdapterOrigin(endpoint)
		if err != nil {
			return nil, &workspace.AdapterConfigError{Index: index, Name: config.Name, Detail: err.Error()}
		}
		targets[config.Kind] = append(targets[config.Kind], notificationworker.WebhookTargetConfig{
			TargetRef: config.Name, Endpoint: endpoint, Secret: secret,
		})
		origins[config.Kind][origin] = struct{}{}
	}

	adapters := make([]notificationworker.DeliveryAdapter, 0, 2)
	for _, kind := range []string{"webhook", "slack"} {
		if len(targets[kind]) == 0 {
			continue
		}
		allowed := make([]string, 0, len(origins[kind]))
		for origin := range origins[kind] {
			allowed = append(allowed, origin)
		}
		sort.Strings(allowed)
		config := notificationworker.WebhookAdapterConfig{AllowedOrigins: allowed, Targets: targets[kind]}
		factory := factories.webhook
		if kind == "slack" {
			factory = factories.slack
		}
		if factory == nil {
			return nil, fmt.Errorf("notification %s adapter factory is not configured", kind)
		}
		adapter, err := factory(config)
		if err != nil {
			return nil, fmt.Errorf("construct notification %s adapter: %w", kind, err)
		}
		adapters = append(adapters, adapter)
	}
	return notificationworker.NewAdapterRegistry(adapters...)
}

func notificationAdapterOrigin(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || !parsed.IsAbs() || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("adapter endpoint must be an absolute URL")
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}
