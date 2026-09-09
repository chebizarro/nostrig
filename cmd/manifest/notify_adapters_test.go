package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workspace"
)

type daemonWebhookTestAdapter struct {
	client   *http.Client
	endpoint string
}

func (*daemonWebhookTestAdapter) Channel() protocol.NotificationChannelV1 {
	return protocol.NotificationChannelWebhook
}

func (a *daemonWebhookTestAdapter) Deliver(ctx context.Context, _ string, message notificationworker.AdapterMessage) error {
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := a.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("test webhook returned %d", response.StatusCode)
	}
	return nil
}

type idleNotificationDaemonRunner struct{}

func (idleNotificationDaemonRunner) Run(context.Context, notificationworker.RunRequest) (notificationworker.RunResult, error) {
	return notificationworker.RunResult{}, nil
}

func (idleNotificationDaemonRunner) RunDueTimers(context.Context, notificationworker.TimerRunRequest) (notificationworker.TimerRunResult, error) {
	return notificationworker.TimerRunResult{}, nil
}

func writeNotificationAdapterWorkspace(t *testing.T, root string, config workspace.Config) {
	t.Helper()
	manifestDir := filepath.Join(root, ".manifest")
	if err := os.MkdirAll(manifestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(manifestDir, "workspace.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.EncodeConfig(file, config); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeNotificationAdapterWorkspaceBody(t *testing.T, adapters string) string {
	t.Helper()
	root := t.TempDir()
	owner := strings.Repeat("a", 64)
	body := fmt.Sprintf(`{"schema":"manifest.workspace.v1","repository_addr":"30617:%s:repo","relays":["wss://relay.example"],"index_path":"index.db","notification_worker_signer_ref":"env:MANIFEST_NOTIFICATION_WORKER","notification_policy_pin":"%s","notification_adapters":%s}`,
		owner, strings.Repeat("b", 64), adapters)
	manifestDir := filepath.Join(root, ".manifest")
	if err := os.MkdirAll(manifestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestDir, "workspace.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestBuildNotificationAdapterRegistrySupportsEmptyAndSlackWithoutSecret(t *testing.T) {
	for name, configs := range map[string][]workspace.AdapterConfig{
		"empty": nil,
		"unsigned Slack": {{Kind: "slack", Name: "ops/slack", Slack: &workspace.SlackAdapterConfig{
			WebhookURL: "https://hooks.slack.com/services/example",
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			registry, err := buildNotificationAdapterRegistry(configs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if registry == nil {
				t.Fatal("builder returned a nil registry")
			}
		})
	}
}

func TestNotificationDaemonAdapterBootRefusalsAreTyped(t *testing.T) {
	tests := []struct {
		name     string
		adapters string
		wantEnv  bool
	}{
		{name: "missing environment value", adapters: `[{"kind":"webhook","name":"ops","webhook":{"url":"https://hooks.example/notify","signing_secret_ref":"env:MANIFEST_MISSING_ADAPTER_SECRET"}}]`, wantEnv: true},
		{name: "malformed environment reference", adapters: `[{"kind":"webhook","name":"ops","webhook":{"url":"https://hooks.example/notify","signing_secret_ref":"raw-secret"}}]`, wantEnv: true},
		{name: "duplicate name", adapters: `[{"kind":"webhook","name":"ops","webhook":{"url":"https://one.example/notify","signing_secret_ref":"env:MANIFEST_ONE"}},{"kind":"slack","name":"ops","slack":{"webhook_url":"https://hooks.slack.com/services/example"}}]`},
		{name: "invalid kind", adapters: `[{"kind":"email","name":"ops"}]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := writeNotificationAdapterWorkspaceBody(t, test.adapters)
			t.Chdir(root)
			ownerKey := gonostr.Generate()
			cmd, opts := parseNotificationDaemonBootOptions(t, "--policy", "30910:"+strings.Repeat("a", 64)+":policy")
			deps := notificationDaemonTestDependencies(t, map[string]string{
				"MANIFEST_NOTIFICATION_WORKER": "bunker://notification-worker",
			}, ownerKey)
			_, err := bootNotificationDaemon(cmd, opts, deps)
			var envErr *workspace.EnvReferenceError
			var adapterErr *workspace.AdapterConfigError
			if test.wantEnv && !errors.As(err, &envErr) {
				t.Fatalf("error = %T %v, want *workspace.EnvReferenceError", err, err)
			}
			if !test.wantEnv && !errors.As(err, &adapterErr) {
				t.Fatalf("error = %T %v, want *workspace.AdapterConfigError", err, err)
			}
		})
	}
}

func TestNotificationDaemonConfiguredWebhookDrainsPendingJob(t *testing.T) {
	received := make(chan notificationworker.AdapterMessage, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		defer request.Body.Close()
		var message notificationworker.AdapterMessage
		if err := json.NewDecoder(request.Body).Decode(&message); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		received <- message
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	owner := inboxCLISigner(t)
	repository, policy, _, _ := inboxCLIFixture(t, owner)
	coordinator, worker := gonostr.Generate(), gonostr.Generate()
	fixture := seedNotificationSubscriptionIndex(t, repository, owner.Public().Hex())
	policyPin := seedNotificationPolicyEvent(t, fixture.indexDB, repository, owner, coordinator.Public().Hex())
	root := filepath.Dir(fixture.indexDB)
	writeNotificationAdapterWorkspace(t, root, workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: repository, Relays: []string{"wss://relay.example"},
		IndexPath: filepath.Base(fixture.indexDB), NotificationWorkerSignerRef: "env:MANIFEST_NOTIFICATION_WORKER",
		NotificationPolicyPin: policyPin,
		NotificationAdapters: []workspace.AdapterConfig{{Kind: "webhook", Name: "ops/primary", Webhook: &workspace.WebhookAdapterConfig{
			URL: server.URL + "/notify", SigningSecretRef: "env:MANIFEST_WEBHOOK_SECRET",
		}}},
	})
	t.Chdir(root)
	cmd, opts := parseNotificationDaemonBootOptions(t, "--policy", policy)
	deps := notificationDaemonTestDependencies(t, map[string]string{
		"MANIFEST_NOTIFICATION_WORKER": "bunker://notification-worker",
		"MANIFEST_WEBHOOK_SECRET":      strings.Repeat("s", notificationworker.MinWebhookSecretBytes),
	}, worker)
	deps.buildAdapters = func(configs []workspace.AdapterConfig, lookup workspace.LookupEnv) (*notificationworker.AdapterRegistry, error) {
		return buildNotificationAdapterRegistryWithFactories(configs, lookup, notificationAdapterFactories{
			webhook: func(config notificationworker.WebhookAdapterConfig) (notificationworker.DeliveryAdapter, error) {
				if len(config.Targets) != 1 || config.Targets[0].TargetRef != "ops/primary" ||
					string(config.Targets[0].Secret) != strings.Repeat("s", notificationworker.MinWebhookSecretBytes) {
					return nil, fmt.Errorf("unexpected resolved webhook config: %#v", config)
				}
				return &daemonWebhookTestAdapter{client: server.Client(), endpoint: config.Targets[0].Endpoint}, nil
			},
		})
	}
	boot, err := bootNotificationDaemon(cmd, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer boot.Index.Close()
	if boot.Adapters == nil {
		t.Fatal("boot returned a nil adapter registry")
	}

	now := time.Unix(1700000200, 0).UTC()
	feed := notificationworker.IndexSourceFeed{Store: boot.Index}
	job := indexstore.NotificationAdapterJob{
		Repository: repository, ProjectionGeneration: "notification-subscriptions",
		Recipient: strings.Repeat("b", 64), IdempotencyKey: strings.Repeat("c", 64),
		Channel: protocol.NotificationChannelWebhook, TargetRef: "ops/primary", Rule: protocol.NotificationRuleTaskAssigned,
		SourceEventID: strings.Repeat("d", 64), OccurredAt: now.Add(-time.Minute).Unix(), State: indexstore.NotificationAdapterPending,
		NextAttemptAt: now.Unix(), CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
	}
	if err := feed.StageAdapterJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	daemon := &notificationworker.Daemon{
		Runner: idleNotificationDaemonRunner{}, Feed: feed, Registry: boot.Adapters,
		Config: notificationworker.DaemonConfig{
			Repository: repository, WorkerIdentity: "fleet-notify-1",
			Policy:         notification.PolicyPin{Coordinate: policy, EventID: policyPin},
			SourceInterval: time.Hour, TimerInterval: time.Hour, AdapterInterval: 10 * time.Millisecond,
			ShutdownTimeout: time.Second, Now: func() time.Time { return now },
		},
	}
	go func() { done <- daemon.Run(ctx) }()
	select {
	case message := <-received:
		if message.IdempotencyKey != job.IdempotencyKey || message.Channel != protocol.NotificationChannelWebhook {
			cancel()
			t.Fatalf("webhook message = %#v", message)
		}
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("configured webhook did not receive the pending adapter job")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	var delivered []indexstore.NotificationAdapterJob
	if err := boot.Index.View(context.Background(), func(tx indexstore.ReadTx) error {
		var readErr error
		delivered, readErr = tx.ListNotificationAdapterJobs(context.Background(), "notification-subscriptions", indexstore.NotificationAdapterQuery{
			Repository: repository, State: indexstore.NotificationAdapterDelivered, Limit: 10,
		})
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 || delivered[0].Attempts != 1 || delivered[0].LastError != "" {
		t.Fatalf("delivered jobs = %#v", delivered)
	}
}
