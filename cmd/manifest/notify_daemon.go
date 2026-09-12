package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationauthority"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/workspace"
)

const (
	defaultNotifyTimerInterval   = notificationworker.DefaultDaemonTimerInterval
	defaultNotifyAdapterInterval = notificationworker.DefaultDaemonAdapterInterval
	defaultNotifyShutdownTimeout = notificationworker.DefaultDaemonShutdownTimeout
)

type notificationDaemonIntervals struct {
	source   time.Duration
	timers   time.Duration
	adapters time.Duration
	shutdown time.Duration
}

func defaultNotificationDaemonIntervals() notificationDaemonIntervals {
	return notificationDaemonIntervals{
		source: defaultNotifyRunInterval, timers: defaultNotifyTimerInterval,
		adapters: defaultNotifyAdapterInterval, shutdown: defaultNotifyShutdownTimeout,
	}
}

// notificationDaemonBoot owns an open index. A successful caller must close it.
type notificationDaemonBoot struct {
	Resolved        workspace.Resolved
	Index           notificationDaemonIndex
	Signer          notificationworker.DeliverySigner
	Policy          string
	WorkerPublicKey string
	Decrypter       nostrcrypto.Decrypter
	Adapters        *notificationworker.AdapterRegistry
}

type notificationDaemonRuntime struct {
	worker   *notificationworker.Worker
	feed     notificationworker.IndexSourceFeed
	timers   *notificationworker.SQLiteTimerStore
	adapters *notificationworker.AdapterRegistry
}

func resolveNotificationWorkerSigner(ctx context.Context, bunkerURL string) (notificationworker.DeliverySigner, string, error) {
	signer, _, err := cliapp.ResolveSigner(ctx, cliapp.SignerOptions{BunkerURL: bunkerURL}, true)
	if err != nil {
		return nil, "", err
	}
	deliverySigner, ok := signer.(notificationworker.DeliverySigner)
	if !ok {
		return nil, "", fmt.Errorf("notification worker signer does not support NIP-59 delivery encryption")
	}
	pubkey, err := cliapp.PublicKeyFromSigner(ctx, signer)
	if err != nil {
		return nil, "", err
	}
	return deliverySigner, strings.ToLower(strings.TrimSpace(pubkey)), nil
}

func resolveNotificationCoordinatorDecrypter(ctx context.Context, store indexstore.Store, resolved workspace.Resolved,
	policy, policyPin string, lookup workspace.LookupEnv, canaryProbe bool,
	connectBunker func(context.Context, string, string) (nostrcrypto.BunkerDecryptClient, error),
) (nostrcrypto.Decrypter, error) {
	if err := requireNotificationPolicyPin(ctx, store, resolved.RepositoryAddr, policyPin); err != nil {
		return nil, err
	}
	reference := strings.TrimSpace(resolved.NotificationCoordinatorCapabilityRef)
	if reference == "" {
		sealed, err := indexedSealedPreferences(ctx, store, resolved.RepositoryAddr)
		if err != nil {
			return nil, err
		}
		if sealed {
			return nil, fmt.Errorf("sealed notification preferences are indexed but notification_coordinator_capability_ref is not configured")
		}
		return nil, nil
	}
	ref, err := workspace.ResolveEnvReferenceCleared("notification_coordinator_capability_ref", reference, lookup)
	if err != nil {
		return nil, err
	}
	raw, err := ref.Value()
	if err != nil {
		return nil, err
	}
	defer ref.Clear()

	if isCoordinatorBunkerReference(raw) {
		return resolveBunkerCoordinatorDecrypter(ctx, store, resolved, policy, policyPin, raw, canaryProbe, connectBunker)
	}
	if isRemoteCoordinatorCapabilityURL(raw) {
		pinned, err := cliapp.PinnedNotificationPrefsCoordinator(ctx, store, resolved.RepositoryAddr, policy, policyPin)
		if err != nil {
			return nil, fmt.Errorf("resolve pinned notification coordinator for remote decrypter: %w", err)
		}
		remote, err := nostrcrypto.NewRemoteCoordinatorDecrypter(raw, pinned)
		if err != nil {
			return nil, err
		}
		return remote, nil
	}
	if len(raw) != 64 || raw != strings.ToLower(raw) {
		return nil, fmt.Errorf("notification_coordinator_capability_ref must resolve to a 64-lowercase-hex secret, a bunker:// URL, or a remote decrypter URL")
	}
	if cliapp.IsProductionEnv() {
		return nil, fmt.Errorf("raw notification coordinator secrets are forbidden when MANIFEST_ENV=production; configure a bunker:// or remote decrypter capability")
	}
	secret, err := gonostr.SecretKeyFromHex(raw)
	if err != nil {
		return nil, fmt.Errorf("notification coordinator capability did not resolve to a valid local secret")
	}
	coordinator := secret.Public().Hex()
	if err := cliapp.ValidateNotificationPrefsCoordinator(ctx, store, resolved.RepositoryAddr, policy, policyPin, coordinator); err != nil {
		return nil, fmt.Errorf("notification coordinator pubkey %s does not satisfy policy pin: %w", coordinator, err)
	}
	return nostrcrypto.NewLocalCoordinatorDecrypter(secret), nil
}

// resolveBunkerCoordinatorDecrypter connects the NIP-46 transport and performs
// the boot-time split-key check: the bunker's advertised public key must equal
// the policy-pinned coordinator. The worker holds no coordinator secret.
func resolveBunkerCoordinatorDecrypter(ctx context.Context, store indexstore.Store, resolved workspace.Resolved,
	policy, policyPin, bunkerURL string, canaryProbe bool,
	connectBunker func(context.Context, string, string) (nostrcrypto.BunkerDecryptClient, error),
) (nostrcrypto.Decrypter, error) {
	if connectBunker == nil {
		return nil, fmt.Errorf("notification coordinator bunker transport is not configured")
	}
	pinned, err := cliapp.PinnedNotificationPrefsCoordinator(ctx, store, resolved.RepositoryAddr, policy, policyPin)
	if err != nil {
		return nil, fmt.Errorf("resolve pinned notification coordinator for bunker decrypter: %w", err)
	}
	clientSecretKey, err := cliapp.ResolveClientSecretKey("")
	if err != nil {
		return nil, fmt.Errorf("resolve notification coordinator client key: %w", err)
	}
	client, err := connectBunker(ctx, bunkerURL, clientSecretKey)
	if err != nil {
		return nil, fmt.Errorf("connect notification coordinator bunker: %w", err)
	}
	return nostrcrypto.NewBunkerCoordinatorDecrypter(ctx, client, pinned, nostrcrypto.BunkerCoordinatorOptions{CanarySignEventProbe: canaryProbe})
}

// isCoordinatorBunkerReference reports whether a resolved capability value is a
// NIP-46 bunker URL.
func isCoordinatorBunkerReference(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return false
	}
	return strings.EqualFold(parsed.Scheme, "bunker")
}

// isRemoteCoordinatorCapabilityURL reports whether a capability reference is an
// operator-owned remote decrypter transport rather than an env:MANIFEST_* secret.
func isRemoteCoordinatorCapabilityURL(reference string) bool {
	parsed, err := url.Parse(strings.TrimSpace(reference))
	if err != nil || !parsed.IsAbs() {
		return false
	}
	return parsed.Scheme == "https" || parsed.Scheme == "http"
}

func requireNotificationPolicyPin(ctx context.Context, store indexstore.Store, repository, eventID string) error {
	return store.View(ctx, func(tx indexstore.ReadTx) error {
		record, found, err := tx.ValidEvent(ctx, eventID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("referenced policy event %s is not present in the local index", eventID)
		}
		if record.Repository != repository {
			return fmt.Errorf("referenced policy event belongs to repository %s, not %s", record.Repository, repository)
		}
		return nil
	})
}

func indexedSealedPreferences(ctx context.Context, store indexstore.Store, repository string) (bool, error) {
	sealed := false
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !found {
			return err
		}
		records, err := tx.ListNotificationPreferences(ctx, generation, indexstore.NotificationPreferencesQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range records {
			if record.Preferences.Sealed != nil {
				sealed = true
				break
			}
		}
		return nil
	})
	return sealed, err
}

func validateNotificationRuntimeOptions(opts notifyOptions) (string, string, error) {
	identity := strings.TrimSpace(opts.workerIdentity)
	if identity == "" {
		return "", "", fmt.Errorf("--worker-identity is required; it must match the signed grant binding")
	}
	grant := strings.TrimSpace(opts.grantEventID)
	if !lowerHexEventID(grant) {
		return "", "", fmt.Errorf("--grant-event-id must be a 64-character lowercase event ID")
	}
	return identity, grant, nil
}

func lowerHexEventID(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			if char < 'a' || char > 'f' {
				return false
			}
		}
	}
	return true
}

type notificationGrantResolver interface {
	Resolve(context.Context, teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error)
}

func verifyNotificationWorkerGrant(ctx context.Context, resolver notificationGrantResolver, repository, signer, identity, grant string, now time.Time) error {
	decision, err := resolver.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: repository, Signer: signer, CommandAt: now.UTC().Unix(),
		Check: teampolicy.AuthorityCheckDispatchLive, Method: coordination.NotificationDeliverMethod,
		WorkerIdentity: identity, GrantReference: grant,
	})
	if err != nil {
		return fmt.Errorf("verify notification worker grant: %w", err)
	}
	role := false
	for _, effective := range decision.EffectiveRoles {
		role = role || effective == protocol.GrantRoleNotificationWorker
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.GrantID != grant || !role || decision.WorkerIdentity != identity {
		return fmt.Errorf("notification worker signer is not authorized by grant %s: resolution=%s reason=%s", grant, decision.Resolution, decision.Reason)
	}
	return nil
}

func assembleNotificationDaemon(ctx context.Context, boot notificationDaemonBoot, identity, grant string) (notificationDaemonRuntime, error) {
	resolver, err := teampolicy.NewEffectivePermissionResolver(boot.Index, teampolicy.ResolverOptions{})
	if err != nil {
		return notificationDaemonRuntime{}, err
	}
	if err := verifyNotificationWorkerGrant(ctx, resolver, boot.Resolved.RepositoryAddr, boot.WorkerPublicKey, identity, grant, time.Now().UTC()); err != nil {
		return notificationDaemonRuntime{}, err
	}
	outboxPath := defaultOutboxPath()
	outbox, err := nostrcrypto.OpenOutbox(outboxPath)
	if err != nil {
		return notificationDaemonRuntime{}, fmt.Errorf("open notification outbox: %w", err)
	}
	publisher := &notificationworker.OutboxWrapPublisher{Store: outbox, Relays: boot.Resolved.NotificationRelayPublishURLs}
	wrapper, err := nostrcrypto.NewNotificationDeliveryWrapper(boot.Signer)
	if err != nil {
		return notificationDaemonRuntime{}, err
	}
	authority := notificationauthority.New(boot.Index)
	facts := notificationworker.IndexFactRepository{
		Store: boot.Index, Authority: authority, Roots: authority,
		Decrypter: boot.Decrypter, RequireDecrypterForSealed: true,
	}
	feed := notificationworker.IndexSourceFeed{Store: boot.Index}
	timers, err := notificationworker.OpenSQLiteTimerStore(ctx,
		filepath.Join(filepath.Dir(outboxPath), "notification-timers.db"))
	if err != nil {
		return notificationDaemonRuntime{}, err
	}
	registry := boot.Adapters
	if registry == nil {
		registry, err = notificationworker.NewAdapterRegistry()
		if err != nil {
			_ = timers.Close()
			return notificationDaemonRuntime{}, err
		}
	}
	worker := &notificationworker.Worker{
		Feed: feed, Facts: facts, Timers: timers, TimerFacts: facts,
		Submitter: &notificationworker.SigningSubmitter{
			Signer: boot.Signer, Wrapper: wrapper, Publisher: publisher,
			Policy:         boot.Policy,
			WorkerIdentity: identity, GrantEventID: grant,
		},
	}
	return notificationDaemonRuntime{worker: worker, feed: feed, timers: timers, adapters: registry}, nil
}

func runNotificationWorkerOnce(cmd *cobra.Command, opts notifyOptions) error {
	identity, grant, err := validateNotificationRuntimeOptions(opts)
	if err != nil {
		return exitError(exitUsage, err)
	}
	boot, err := bootNotificationDaemon(cmd, opts, defaultNotificationDaemonBootDependencies())
	if err != nil {
		return exitError(exitUsage, err)
	}
	defer boot.Index.Close()
	runtime, err := assembleNotificationDaemon(cmd.Context(), boot, identity, grant)
	if err != nil {
		return err
	}
	defer runtime.timers.Close()
	result, err := runtime.worker.Run(cmd.Context(), notificationworker.RunRequest{
		Repository: boot.Resolved.RepositoryAddr, WorkerIdentity: identity,
		Policy: notification.PolicyPin{Coordinate: boot.Policy, EventID: boot.Resolved.NotificationPolicyPin},
		Now:    time.Now().UTC(), MaxEvents: opts.maxEvents,
	})
	if err != nil {
		return err
	}
	return writeNotifyResult(cmd, result, false)
}

func runNotificationDaemonCommand(cmd *cobra.Command, opts notifyOptions, intervals notificationDaemonIntervals) error {
	if intervals.source <= 0 || intervals.timers <= 0 || intervals.adapters <= 0 || intervals.shutdown <= 0 {
		return exitError(exitUsage, fmt.Errorf("daemon intervals and shutdown timeout must be positive"))
	}
	identity, grant, err := validateNotificationRuntimeOptions(opts)
	if err != nil {
		return exitError(exitUsage, err)
	}
	boot, err := bootNotificationDaemon(cmd, opts, defaultNotificationDaemonBootDependencies())
	if err != nil {
		return exitError(exitUsage, err)
	}
	defer boot.Index.Close()
	runtime, err := assembleNotificationDaemon(cmd.Context(), boot, identity, grant)
	if err != nil {
		return err
	}
	defer runtime.timers.Close()
	logger := func(event notificationworker.DaemonEvent) {
		_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(event)
	}
	if boot.Decrypter == nil {
		logger(notificationworker.DaemonEvent{
			Schema: "manifest.notification-daemon-event.v1", Lane: "boot", Status: "plaintext-preferences-only",
		})
	}
	daemon := &notificationworker.Daemon{
		Runner: runtime.worker, Feed: runtime.feed, Registry: runtime.adapters,
		Config: notificationworker.DaemonConfig{
			Repository: boot.Resolved.RepositoryAddr, WorkerIdentity: identity,
			Policy:    notification.PolicyPin{Coordinate: boot.Policy, EventID: boot.Resolved.NotificationPolicyPin},
			MaxEvents: opts.maxEvents, SourceInterval: intervals.source, TimerInterval: intervals.timers,
			AdapterInterval: intervals.adapters, ShutdownTimeout: intervals.shutdown, Log: logger,
		},
	}
	return daemon.Run(cmd.Context())
}
