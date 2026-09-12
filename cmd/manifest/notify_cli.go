package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workspace"
)

const (
	notifyRunResultSchema    = "manifest.notify-run-result.v1"
	inboxDeriveResultSchema  = "manifest.inbox-derive-result.v1"
	defaultNotifyRunInterval = 15 * time.Second
)

// newNotifyCmd builds the worker surface.
//
// The worker exists for people who are not online to derive their own inbox,
// and for external channels. It decides nothing: it runs the same pure rules a
// relay-direct client runs, and its output carries the same idempotency keys,
// so a notification derived here and one derived in a browser are the same
// notification rather than two.
func newNotifyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notify",
		Short: "Derive notifications from indexed sources and deliver them privately",
	}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newNotifyRunCmd(), newNotifyDaemonCmd())
	return cmd
}

// notifyOptions are the pins a worker run needs beyond the workspace.
type notifyOptions struct {
	workspace                    workspaceFlagValues
	workerIdentity               string
	workerSignerRef              string
	notificationRelayPublishURLs []string
	policy                       string
	policyEventID                string
	grantEventID                 string
	coordinatorCapabilityRef     string
	maxEvents                    int
	dryRun                       bool
}

func addNotifyFlags(cmd *cobra.Command, opts *notifyOptions) {
	cmd.Flags().StringVar(&opts.workspace.repositoryAddr, "repo-addr", "", "Repository coordinate; falls back to the workspace")
	cmd.Flags().StringVar(&opts.workspace.indexPath, "index-db", "", "SQLite index the worker derives from")
	cmd.Flags().StringVar(&opts.workerIdentity, "worker-identity", "", "Worker identity this run is accountable under; must match the signed grant")
	cmd.Flags().StringVar(&opts.workerSignerRef, "notification-worker-signer-ref", "", "Non-secret worker signer reference env:MANIFEST_*")
	cmd.Flags().StringSliceVar(&opts.notificationRelayPublishURLs, "notification-publish-relay", nil, "Relay websocket URL for notification publication (repeatable); defaults to workspace relays")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate derivations are pinned to")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision; falls back to notification_policy_pin")
	cmd.Flags().StringVar(&opts.grantEventID, "grant-event-id", "", "Exact notification-worker grant event authorizing deliveries")
	cmd.Flags().StringVar(&opts.coordinatorCapabilityRef, "notification-coordinator-capability-ref", "", "Non-secret decrypter capability reference env:MANIFEST_*")
	cmd.Flags().IntVar(&opts.maxEvents, "max-events", notificationworker.DefaultMaxEvents, "Maximum source events one pass derives")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Derive and report without publishing or advancing the cursor")
}

func newNotifyRunCmd() *cobra.Command {
	var opts notifyOptions
	cmd := &cobra.Command{
		Use: "run", Short: "Derive and deliver one bounded pass, then exit", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runNotifyPass(cmd, opts)
		},
	}
	addNotifyFlags(cmd, &opts)
	return cmd
}

func newNotifyDaemonCmd() *cobra.Command {
	var opts notifyOptions
	intervals := defaultNotificationDaemonIntervals()
	cmd := &cobra.Command{
		Use: "daemon", Short: "Derive and deliver continuously until cancelled", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if intervals.source <= 0 {
				return exitError(exitUsage, fmt.Errorf("--interval must be positive"))
			}
			return runNotificationDaemonCommand(cmd, opts, intervals)
		},
	}
	addNotifyFlags(cmd, &opts)
	cmd.Flags().DurationVar(&intervals.source, "interval", defaultNotifyRunInterval, "Delay between source derivation passes")
	cmd.Flags().DurationVar(&intervals.timers, "timer-interval", defaultNotifyTimerInterval, "Delay between due-timer passes")
	cmd.Flags().DurationVar(&intervals.adapters, "adapter-interval", defaultNotifyAdapterInterval, "Delay between adapter-job drains")
	cmd.Flags().DurationVar(&intervals.shutdown, "shutdown-timeout", defaultNotifyShutdownTimeout, "Maximum time to finish in-flight work after cancellation")
	return cmd
}

// notificationDaemonBootDependencies keep the fail-closed checks directly
// testable without weakening the production path.
type notificationDaemonBootDependencies struct {
	lookupEnv                workspace.LookupEnv
	resolveWorkerSigner      func(context.Context, string) (notificationworker.DeliverySigner, string, error)
	openIndex                func(context.Context, string) (notificationDaemonIndex, error)
	buildAdapters            func([]workspace.AdapterConfig, workspace.LookupEnv) (*notificationworker.AdapterRegistry, error)
	connectCoordinatorBunker func(context.Context, string, string) (nostrcrypto.BunkerDecryptClient, error)
}

type notificationDaemonIndex interface {
	indexstore.Store
	Close() error
}

func defaultNotificationDaemonBootDependencies() notificationDaemonBootDependencies {
	return notificationDaemonBootDependencies{
		lookupEnv:           envutil.Lookup,
		resolveWorkerSigner: resolveNotificationWorkerSigner,
		openIndex: func(ctx context.Context, path string) (notificationDaemonIndex, error) {
			return indexsqlite.Open(ctx, path, indexsqlite.Options{})
		},
		buildAdapters: buildNotificationAdapterRegistry,
		connectCoordinatorBunker: func(ctx context.Context, bunkerURL, clientSecretKey string) (nostrcrypto.BunkerDecryptClient, error) {
			return nostrcrypto.ConnectNIP46SignerStable(ctx, bunkerURL, clientSecretKey)
		},
	}
}

func resolveNotifyWorkspaceFlags(cmd *cobra.Command, opts notifyOptions, skipDiscovery bool, lookup workspace.LookupEnv) (workspace.Resolved, error) {
	overrides := workspaceOverridesFromFlags(cmd, opts.workspace)
	if commandFlagChanged(cmd, "notification-worker-signer-ref") {
		overrides.NotificationWorkerSignerRef = &opts.workerSignerRef
	}
	if commandFlagChanged(cmd, "notification-publish-relay") {
		overrides.NotificationRelayPublishURLs = &opts.notificationRelayPublishURLs
	}
	if commandFlagChanged(cmd, "policy-event-id") {
		overrides.NotificationPolicyPin = &opts.policyEventID
	}
	if commandFlagChanged(cmd, "notification-coordinator-capability-ref") {
		overrides.NotificationCoordinatorCapabilityRef = &opts.coordinatorCapabilityRef
	}
	return workspace.Resolve(workspace.ResolveOptions{
		LookupEnv: lookup, SkipDiscovery: skipDiscovery, Overrides: overrides,
	})
}

func bootNotificationDaemon(cmd *cobra.Command, opts notifyOptions, deps notificationDaemonBootDependencies) (notificationDaemonBoot, error) {
	resolved, err := resolveNotifyWorkspaceFlags(cmd, opts, false, deps.lookupEnv)
	if err != nil {
		return notificationDaemonBoot{}, err
	}
	if strings.TrimSpace(resolved.RepositoryAddr) == "" {
		return notificationDaemonBoot{}, fmt.Errorf("repository address is required; use --repo-addr or initialize a workspace")
	}
	if strings.TrimSpace(resolved.IndexPath) == "" {
		return notificationDaemonBoot{}, fmt.Errorf("index path is required; use --index-db or initialize a workspace")
	}
	buildAdapters := deps.buildAdapters
	if buildAdapters == nil {
		buildAdapters = buildNotificationAdapterRegistry
	}
	adapters, err := buildAdapters(resolved.NotificationAdapters, deps.lookupEnv)
	if err != nil {
		return notificationDaemonBoot{}, err
	}
	workerSignerRef, err := workspace.ResolveEnvReference(
		"notification_worker_signer_ref", resolved.NotificationWorkerSignerRef, deps.lookupEnv)
	if err != nil {
		return notificationDaemonBoot{}, err
	}
	workerSigner, workerPubKey, err := deps.resolveWorkerSigner(cmd.Context(), workerSignerRef)
	if err != nil {
		return notificationDaemonBoot{}, fmt.Errorf("resolve notification_worker_signer_ref: %w", err)
	}
	workerPubKey = strings.ToLower(strings.TrimSpace(workerPubKey))
	if workerPubKey == "" {
		return notificationDaemonBoot{}, fmt.Errorf("notification_worker_signer_ref resolved a signer with an empty public key")
	}
	policyPin := strings.TrimSpace(resolved.NotificationPolicyPin)
	if policyPin == "" {
		return notificationDaemonBoot{}, fmt.Errorf("notification_policy_pin is required")
	}
	policy := strings.TrimSpace(opts.policy)
	if policy == "" {
		return notificationDaemonBoot{}, fmt.Errorf("--policy is required for notification_policy_pin self-check")
	}
	store, err := deps.openIndex(cmd.Context(), resolved.IndexPath)
	if err != nil {
		return notificationDaemonBoot{}, fmt.Errorf("open notification index for boot validation: %w", err)
	}
	decrypter, err := resolveNotificationCoordinatorDecrypter(cmd.Context(), store, resolved, policy, policyPin, deps.lookupEnv,
		resolved.NotificationCoordinatorCanaryProbe, deps.connectCoordinatorBunker)
	if err != nil {
		_ = store.Close()
		return notificationDaemonBoot{}, err
	}
	if decrypter != nil {
		coordinatorPubkey, err := decrypter.CoordinatorPubkey()
		if err != nil {
			_ = store.Close()
			return notificationDaemonBoot{}, fmt.Errorf("notification_coordinator_capability_ref decrypter cannot advertise coordinator identity: %w", err)
		}
		if err := cliapp.ValidateNotificationPrefsCoordinator(cmd.Context(), store, resolved.RepositoryAddr, policy, policyPin, coordinatorPubkey.Hex()); err != nil {
			_ = store.Close()
			return notificationDaemonBoot{}, fmt.Errorf("notification coordinator pubkey %s does not satisfy policy pin: %w", coordinatorPubkey.Hex(), err)
		}
	} else {
		if err := cliapp.ValidateNotificationPrefsCoordinator(cmd.Context(), store, resolved.RepositoryAddr, policy, policyPin, workerPubKey); err != nil {
			_ = store.Close()
			return notificationDaemonBoot{}, fmt.Errorf("notification_worker_signer_ref pubkey %s does not satisfy policy pin (single-key mode): %w", workerPubKey, err)
		}
	}
	return notificationDaemonBoot{
		Resolved: resolved, Index: store, Signer: workerSigner, Policy: policy,
		WorkerPublicKey: workerPubKey, Decrypter: decrypter, Adapters: adapters,
	}, nil
}

// runNotifyPass performs one bounded derivation pass.
func runNotifyPass(cmd *cobra.Command, opts notifyOptions) error {
	resolved, err := resolveNotifyWorkspaceFlags(cmd, opts, false, envutil.Lookup)
	if err != nil {
		return exitError(exitUsage, err)
	}
	repository := strings.TrimSpace(resolved.RepositoryAddr)
	if repository == "" {
		return exitError(exitUsage, fmt.Errorf("repository address is required; use --repo-addr or initialize a workspace"))
	}
	if strings.TrimSpace(resolved.IndexPath) == "" {
		return exitError(exitUsage, fmt.Errorf("index path is required; use --index-db or initialize a workspace"))
	}
	identity := strings.TrimSpace(opts.workerIdentity)
	if identity == "" {
		// The identity is the accountability record printed on every delivery
		// and the thing a grant binds. Defaulting it would produce deliveries
		// nobody authorized under a name nobody chose.
		return exitError(exitUsage, fmt.Errorf("--worker-identity is required; it must match the identity the signed grant binds"))
	}
	policyEventID := strings.TrimSpace(opts.policyEventID)
	if policyEventID == "" {
		policyEventID = resolved.NotificationPolicyPin
	}
	if strings.TrimSpace(opts.policy) == "" || policyEventID == "" {
		return exitError(exitUsage, fmt.Errorf("--policy and a policy pin (--policy-event-id or notification_policy_pin) are required; a derivation is pinned to one policy revision"))
	}

	ctx := cmd.Context()
	store, err := indexsqlite.Open(ctx, resolved.IndexPath, indexsqlite.Options{})
	if err != nil {
		return fmt.Errorf("open notification index: %w", err)
	}
	defer store.Close()

	if opts.dryRun {
		// A dry run derives nothing and publishes nothing. It reports what the
		// cursor would resume from, which is the question an operator actually
		// has before letting a worker loose on a backlog.
		feed := notificationworker.IndexSourceFeed{Store: store}
		generation, ok, err := feed.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !ok {
			return exitError(exitUsage, fmt.Errorf("repository %s has no active generation", repository))
		}
		cursor, _, err := feed.Cursor(ctx, repository, generation, identity)
		if err != nil {
			return err
		}
		from, rewound := cursor.Resume()
		result := notificationworker.RunResult{
			Repository: repository, WorkerIdentity: identity, Generation: generation,
			Rewound: rewound, From: from, Through: cursor.Evaluated,
		}
		return writeNotifyResult(cmd, result, true)
	}

	return runNotificationWorkerOnce(cmd, opts)
}

func writeNotifyResult(cmd *cobra.Command, result notificationworker.RunResult, dryRun bool) error {
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), struct {
			Schema string                       `json:"schema"`
			DryRun bool                         `json:"dry_run"`
			Result notificationworker.RunResult `json:"result"`
		}{Schema: notifyRunResultSchema, DryRun: dryRun, Result: result})
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "notify\t%s\t%s\t%t\t%d\t%d\t%d\n",
		result.WorkerIdentity, result.Generation, result.Rewound,
		result.SourcesScanned, result.Submitted, result.Pending)
	return err
}

// newInboxDeriveCmd derives this principal's own notifications locally.
//
// This is the Nostr-first claim as a command. It runs the same pure evaluator a
// browser would run, over the same signed facts this workspace already holds,
// with no worker and no service involved -- and it records what it found under
// the same idempotency key a worker's delivery would carry, so the two coalesce
// into one inbox entry rather than two.
func newInboxDeriveCmd() *cobra.Command {
	var opts notifyOptions
	var record bool
	cmd := &cobra.Command{
		Use: "derive", Short: "Derive your own notifications locally, with no worker", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolved, err := resolveWorkspaceFlags(cmd, opts.workspace, true)
			if err != nil {
				return exitError(exitUsage, err)
			}
			repository := strings.TrimSpace(resolved.RepositoryAddr)
			if repository == "" || strings.TrimSpace(resolved.IndexPath) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr and --index-db are required"))
			}
			if strings.TrimSpace(opts.policy) == "" || strings.TrimSpace(opts.policyEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--policy and --policy-event-id are required"))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			owner, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			identity := strings.TrimSpace(opts.workerIdentity)
			if identity == "" {
				// A local derivation is still accountable to somebody: itself.
				// The deriving key is the honest default, and it authorizes
				// nothing -- nothing is published.
				identity = owner
			}

			ctx := cmd.Context()
			store, err := indexsqlite.Open(ctx, resolved.IndexPath, indexsqlite.Options{})
			if err != nil {
				return fmt.Errorf("open notification index: %w", err)
			}
			defer store.Close()

			index, err := indexer.New(store, nil, nil, indexer.Options{
				Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "derive"},
			})
			if err != nil {
				return err
			}
			ownerKey, _ := cliapp.ResolvePrivateKey("")
			facts := notificationworker.IndexFactRepository{
				Store: store, Roots: notificationworker.SelfRootResolver{},
				Authority: notificationworker.OwnPrincipalReadAuthority{Principal: owner},
			}
			if ownerKey != "" {
				if sk, err := gonostr.SecretKeyFromHex(ownerKey); err == nil {
					facts.OwnerSecret = &sk
				}
			}
			feed := notificationworker.IndexSourceFeed{Store: store}
			generation, ok, err := feed.ActiveGeneration(ctx, repository)
			if err != nil {
				return err
			}
			if !ok {
				return exitError(exitUsage, fmt.Errorf("repository %s has no active generation", repository))
			}
			sources, err := feed.ScanSemantic(ctx, repository, generation,
				indexstore.NotificationSourceCursor{}, maxDeriveSources(opts.maxEvents))
			if err != nil {
				return err
			}

			now := time.Now().UTC()
			envelope := inboxDeriveEnvelope{
				Schema: inboxDeriveResultSchema, Repository: repository, Owner: owner,
				Generation: generation, EvaluatedAt: now.Unix(), Recorded: record,
				Notifications: []inboxDerivedNotification{},
			}
			for _, source := range sources {
				input, err := facts.BuildEvaluationInput(ctx, notificationworker.FactRequest{
					Repository: repository, Generation: generation, Source: source,
					Policy:      notification.PolicyPin{Coordinate: strings.TrimSpace(opts.policy), EventID: strings.TrimSpace(opts.policyEventID)},
					EvaluatedAt: now.Unix(),
				})
				if err != nil {
					envelope.Skipped++
					continue
				}
				evaluation, err := notification.Evaluate(input)
				if err != nil {
					// Incomplete evidence derives nothing, exactly as it does in
					// the worker. It is counted rather than raised: a client
					// with a partial index is an ordinary state, not a failure.
					envelope.Incomplete++
					continue
				}
				for _, candidate := range evaluation.Candidates {
					if candidate.Recipient != owner {
						// A client derives its own inbox. Other people's
						// notifications are not this command's business even
						// when the facts to derive them are present.
						continue
					}
					delivery, err := candidate.Delivery(identity)
					if err != nil {
						return err
					}
					if record {
						if _, err := index.RecordDerivedNotification(ctx, delivery, now.Unix()); err != nil {
							return err
						}
					}
					envelope.Notifications = append(envelope.Notifications, inboxDerivedNotification{
						IdempotencyKey: candidate.IdempotencyKey, Rule: candidate.Rule,
						Channel: candidate.Channel, Subject: candidate.Subject,
						SourceEventID: candidate.SourceEventID, OccurredAt: candidate.SourceCreatedAt,
						RuleRevision: candidate.RuleRevision,
					})
				}
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			for _, item := range envelope.Notifications {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "derived\t%s\t%s\t%s\t%d\n",
					item.IdempotencyKey, item.Rule, item.Subject, item.OccurredAt); err != nil {
					return err
				}
			}
			return nil
		},
	}
	addNotifyFlags(cmd, &opts)
	cmd.Flags().BoolVar(&record, "record", false, "Record what was derived into this workspace's inbox")
	return cmd
}

type inboxDeriveEnvelope struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	Owner      string `json:"owner"`
	Generation string `json:"generation"`
	// EvaluatedAt is the instant the rules were evaluated at. Two derivations
	// at different instants can legitimately differ, so the answer says which
	// one it is.
	EvaluatedAt   int64                      `json:"evaluated_at"`
	Recorded      bool                       `json:"recorded"`
	Incomplete    int                        `json:"incomplete"`
	Skipped       int                        `json:"skipped"`
	Notifications []inboxDerivedNotification `json:"notifications"`
}

type inboxDerivedNotification struct {
	IdempotencyKey string                         `json:"idempotency_key"`
	Rule           protocol.NotificationRuleV1    `json:"rule"`
	Channel        protocol.NotificationChannelV1 `json:"channel"`
	Subject        string                         `json:"subject"`
	SourceEventID  string                         `json:"source_event_id"`
	OccurredAt     int64                          `json:"occurred_at"`
	// RuleRevision travels so a client and a worker can be compared field by
	// field rather than only by the key they happened to agree on.
	RuleRevision string `json:"rule_revision"`
}

func maxDeriveSources(configured int) int {
	if configured > 0 {
		return configured
	}
	return notificationworker.DefaultMaxEvents
}
