package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/workspace"
)

// The outbound-webhook replay command is the single carve-out from the
// adapter-SDK-only integration boundary that ships as first-class code. Every
// other external integration is expected to live in a third-party adapter built
// on the versioned SDK; replaying the built-in delivery lane's own dead letters
// is an operator-facing recovery action, not an integration, so it belongs in
// the daemon's own toolchain.
//
// It reaches the outbox directly rather than over a socket because the
// notification daemon has no control socket: its lanes are an in-process loop
// over the same SQLite index this command opens. Replay therefore needs only
// two things -- the store and the adapter registry -- and deliberately does not
// touch the notification coordinator, worker signer, or grant machinery the
// daemon's derivation lanes require; a dead-letter re-post neither derives nor
// signs a canonical notification, it re-sends one that was already published.

const (
	webhookReplayListSchema   = "manifest.webhook-replay-list.v1"
	webhookReplayResultSchema = "manifest.webhook-replay-result.v1"
	defaultWebhookReplayLimit = 256
)

type webhookReplayOptions struct {
	workspace workspaceFlagValues
	limit     int
	since     string
	target    string
	all       bool
	dryRun    bool
}

// webhookReplayDeps are the seams a test replaces: the index it opens and the
// adapter registry it delivers through. Both default to the same production
// wiring the notification daemon uses.
type webhookReplayDeps struct {
	lookupEnv     workspace.LookupEnv
	openIndex     func(context.Context, string) (notificationDaemonIndex, error)
	buildRegistry func([]workspace.AdapterConfig, workspace.LookupEnv) (*notificationworker.AdapterRegistry, error)
	now           func() time.Time
}

func defaultWebhookReplayDeps() webhookReplayDeps {
	return webhookReplayDeps{
		lookupEnv: envutil.Lookup,
		openIndex: func(ctx context.Context, path string) (notificationDaemonIndex, error) {
			return indexsqlite.Open(ctx, path, indexsqlite.Options{})
		},
		buildRegistry: buildNotificationAdapterRegistry,
		now:           func() time.Time { return time.Now().UTC() },
	}
}

// withDefaults fills any seam a caller left nil from the production wiring, so a
// partially-populated test deps struct still runs and a nil collaborator can
// never be dereferenced.
func (d webhookReplayDeps) withDefaults() webhookReplayDeps {
	base := defaultWebhookReplayDeps()
	if d.lookupEnv == nil {
		d.lookupEnv = base.lookupEnv
	}
	if d.openIndex == nil {
		d.openIndex = base.openIndex
	}
	if d.buildRegistry == nil {
		d.buildRegistry = base.buildRegistry
	}
	if d.now == nil {
		d.now = base.now
	}
	return d
}

func newWebhookReplayCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "webhook-replay",
		Short: "Inspect and replay dead-lettered outbound deliveries",
		Long: "Inspect and replay the notification worker's dead-lettered outbound\n" +
			"deliveries. A delivery is dead-lettered after its bounded retry budget is\n" +
			"exhausted or a permanent failure (bad status, TLS rejection); replay\n" +
			"re-attempts it through the ordinary outbound path. This covers every\n" +
			"external channel that shares the hardened webhook transport, including\n" +
			"Slack. Replay re-sends the original idempotency key, so a receiver that\n" +
			"already accepted a delivery recorded as failed drops the repeat.",
	}
	cmd.AddCommand(newWebhookReplayListCmd(), newWebhookReplayRunCmd())
	return cmd
}

func newWebhookReplayListCmd() *cobra.Command {
	var opts webhookReplayOptions
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List dead-lettered outbound deliveries awaiting replay",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWebhookReplayList(cmd, opts, defaultWebhookReplayDeps())
		},
	}
	addWebhookReplayWorkspaceFlags(cmd, &opts)
	cmd.Flags().IntVar(&opts.limit, "limit", defaultWebhookReplayLimit, "Maximum dead-letter entries to list")
	return cmd
}

func newWebhookReplayRunCmd() *cobra.Command {
	var opts webhookReplayOptions
	cmd := &cobra.Command{
		Use:   "replay [id ...]",
		Short: "Re-attempt dead-lettered outbound deliveries",
		Long: "Re-attempt dead-lettered outbound deliveries, either by the ids shown by\n" +
			"'webhook-replay list' or by a filter. Selection is by id or by filter,\n" +
			"never both. An unfiltered bulk replay requires --all so a sweep of the\n" +
			"whole dead-letter queue is always explicit.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWebhookReplay(cmd, args, opts, defaultWebhookReplayDeps())
		},
	}
	addWebhookReplayWorkspaceFlags(cmd, &opts)
	cmd.Flags().IntVar(&opts.limit, "limit", defaultWebhookReplayLimit, "Maximum dead-letter entries to scan for filter matches")
	cmd.Flags().StringVar(&opts.since, "since", "", "Only replay entries last updated at or after this RFC3339 time or unix seconds")
	cmd.Flags().StringVar(&opts.target, "target", "", "Only replay entries whose target reference contains this substring")
	cmd.Flags().BoolVar(&opts.all, "all", false, "Replay every dead-letter entry (required for an unfiltered bulk replay)")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Report which entries would be replayed without delivering")
	return cmd
}

func addWebhookReplayWorkspaceFlags(cmd *cobra.Command, opts *webhookReplayOptions) {
	cmd.Flags().StringVar(&opts.workspace.repositoryAddr, "repo-addr", "", "Repository coordinate; falls back to the workspace")
	cmd.Flags().StringVar(&opts.workspace.indexPath, "index-db", "", "SQLite index the outbox lives in")
}

func webhookReplayResolve(cmd *cobra.Command, opts webhookReplayOptions, lookup workspace.LookupEnv) (workspace.Resolved, error) {
	resolved, err := workspace.Resolve(workspace.ResolveOptions{
		LookupEnv: lookup, SkipDiscovery: false,
		Overrides: workspaceOverridesFromFlags(cmd, opts.workspace),
	})
	if err != nil {
		return workspace.Resolved{}, err
	}
	if strings.TrimSpace(resolved.RepositoryAddr) == "" {
		return workspace.Resolved{}, fmt.Errorf("repository address is required; use --repo-addr or initialize a workspace")
	}
	if strings.TrimSpace(resolved.IndexPath) == "" {
		return workspace.Resolved{}, fmt.Errorf("index path is required; use --index-db or initialize a workspace")
	}
	return resolved, nil
}

func runWebhookReplayList(cmd *cobra.Command, opts webhookReplayOptions, deps webhookReplayDeps) error {
	deps = deps.withDefaults()
	resolved, err := webhookReplayResolve(cmd, opts, deps.lookupEnv)
	if err != nil {
		return exitError(exitUsage, err)
	}
	ctx := cmd.Context()
	store, err := deps.openIndex(ctx, resolved.IndexPath)
	if err != nil {
		return fmt.Errorf("open notification index: %w", err)
	}
	defer store.Close()
	feed := notificationworker.IndexSourceFeed{Store: store}
	jobs, err := feed.ListDeadAdapterJobs(ctx, resolved.RepositoryAddr, opts.limit)
	if err != nil {
		return err
	}
	return writeWebhookReplayList(cmd, jobs)
}

func runWebhookReplay(cmd *cobra.Command, args []string, opts webhookReplayOptions, deps webhookReplayDeps) error {
	deps = deps.withDefaults()

	// Selection is either explicit ids or a filter, never both: an operator who
	// typed an id meant that entry, and silently unioning it with a --since
	// sweep would replay more than they asked for.
	ids := map[string]struct{}{}
	for _, arg := range args {
		if trimmed := strings.TrimSpace(arg); trimmed != "" {
			ids[trimmed] = struct{}{}
		}
	}
	filterSet := opts.all || strings.TrimSpace(opts.since) != "" || strings.TrimSpace(opts.target) != ""
	switch {
	case len(ids) > 0 && filterSet:
		return exitError(exitUsage, fmt.Errorf("replay by id or by filter, not both"))
	case len(ids) == 0 && !filterSet:
		return exitError(exitUsage, fmt.Errorf("replay requires one or more ids, or a filter (--since/--target/--all)"))
	}

	var since int64
	if raw := strings.TrimSpace(opts.since); raw != "" {
		parsed, err := parseWebhookReplaySince(raw)
		if err != nil {
			return exitError(exitUsage, err)
		}
		since = parsed
	}

	resolved, err := webhookReplayResolve(cmd, opts, deps.lookupEnv)
	if err != nil {
		return exitError(exitUsage, err)
	}
	ctx := cmd.Context()
	store, err := deps.openIndex(ctx, resolved.IndexPath)
	if err != nil {
		return fmt.Errorf("open notification index: %w", err)
	}
	defer store.Close()
	feed := notificationworker.IndexSourceFeed{Store: store}
	jobs, err := feed.ListDeadAdapterJobs(ctx, resolved.RepositoryAddr, opts.limit)
	if err != nil {
		return err
	}

	selected, err := selectWebhookReplayJobs(jobs, ids, since, strings.TrimSpace(opts.target))
	if err != nil {
		return exitError(exitNotFound, err)
	}

	if opts.dryRun {
		return writeWebhookReplayResult(cmd, notificationworker.ReplayOutcome{Selected: len(selected)}, selected, true)
	}

	registry, err := deps.buildRegistry(resolved.NotificationAdapters, deps.lookupEnv)
	if err != nil {
		return err
	}
	outcome, err := notificationworker.ReplayDeadLetters(ctx, feed, registry, selected, deps.now())
	if err != nil {
		return err
	}
	return writeWebhookReplayResult(cmd, outcome, selected, false)
}

// selectWebhookReplayJobs narrows the dead-letter listing to what the operator
// asked for: an exact id set, or a since/target filter. An id that names no
// dead letter is an error rather than a silent no-op, so a typo does not look
// like a completed replay.
func selectWebhookReplayJobs(jobs []indexstore.NotificationAdapterJob, ids map[string]struct{}, since int64, target string) ([]indexstore.NotificationAdapterJob, error) {
	if len(ids) > 0 {
		byID := make(map[string]indexstore.NotificationAdapterJob, len(jobs))
		for _, job := range jobs {
			byID[notificationworker.AdapterJobID(job)] = job
		}
		selected := make([]indexstore.NotificationAdapterJob, 0, len(ids))
		missing := make([]string, 0)
		for id := range ids {
			job, ok := byID[id]
			if !ok {
				missing = append(missing, id)
				continue
			}
			selected = append(selected, job)
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return nil, fmt.Errorf("no dead-letter entry for id(s): %s", strings.Join(missing, ", "))
		}
		return selected, nil
	}
	selected := make([]indexstore.NotificationAdapterJob, 0, len(jobs))
	for _, job := range jobs {
		if since > 0 && job.UpdatedAt < since {
			continue
		}
		if target != "" && !strings.Contains(job.TargetRef, target) {
			continue
		}
		selected = append(selected, job)
	}
	return selected, nil
}

func parseWebhookReplaySince(raw string) (int64, error) {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds < 0 {
			return 0, fmt.Errorf("--since must not be negative")
		}
		if seconds == 0 {
			// --since 0 (or 1970-01-01T00:00:00Z) selects every dead letter,
			// which is what --all exists to force operators to make explicit.
			// Requiring an actual instant here keeps the "unfiltered sweep is
			// a deliberate flag" guarantee that the id/filter parse enforces
			// for --since as a category.
			return 0, fmt.Errorf("--since 0 selects the whole queue; use --all for an unfiltered sweep")
		}
		return seconds, nil
	}
	instant, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return 0, fmt.Errorf("--since must be RFC3339 or unix seconds: %q", raw)
	}
	if instant.UTC().Unix() <= 0 {
		return 0, fmt.Errorf("--since %q selects the whole queue; use --all for an unfiltered sweep", raw)
	}
	return instant.UTC().Unix(), nil
}

// webhookReplayEntry is the operator's view of one dead letter. It carries only
// the identifiers an adapter payload is already allowed to reveal: the opaque
// job id, the channel, the operator-owned target reference, the rule, the
// attempt count, and the redacted last error. The recipient is never shown.
type webhookReplayEntry struct {
	ID          string `json:"id"`
	Channel     string `json:"channel"`
	TargetRef   string `json:"target_ref"`
	Rule        string `json:"rule"`
	Attempts    uint64 `json:"attempts"`
	LastError   string `json:"last_error,omitempty"`
	LastAttempt int64  `json:"last_attempt_at"`
	OccurredAt  int64  `json:"occurred_at"`
}

func webhookReplayEntryOf(job indexstore.NotificationAdapterJob) webhookReplayEntry {
	return webhookReplayEntry{
		ID:          notificationworker.AdapterJobID(job),
		Channel:     string(job.Channel),
		TargetRef:   job.TargetRef,
		Rule:        string(job.Rule),
		Attempts:    job.Attempts,
		LastError:   job.LastError,
		LastAttempt: job.UpdatedAt,
		OccurredAt:  job.OccurredAt,
	}
}

func writeWebhookReplayList(cmd *cobra.Command, jobs []indexstore.NotificationAdapterJob) error {
	entries := make([]webhookReplayEntry, 0, len(jobs))
	for _, job := range jobs {
		entries = append(entries, webhookReplayEntryOf(job))
	}
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), struct {
			Schema  string               `json:"schema"`
			Entries []webhookReplayEntry `json:"entries"`
		}{Schema: webhookReplayListSchema, Entries: entries})
	}
	for _, entry := range entries {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "dead\t%s\t%s\t%s\t%s\t%d\t%s\n",
			entry.ID, entry.Channel, entry.TargetRef, entry.Rule, entry.Attempts, entry.LastError); err != nil {
			return err
		}
	}
	return nil
}

func writeWebhookReplayResult(cmd *cobra.Command, outcome notificationworker.ReplayOutcome, selected []indexstore.NotificationAdapterJob, dryRun bool) error {
	entries := make([]webhookReplayEntry, 0, len(selected))
	for _, job := range selected {
		entries = append(entries, webhookReplayEntryOf(job))
	}
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), struct {
			Schema   string                           `json:"schema"`
			DryRun   bool                             `json:"dry_run"`
			Outcome  notificationworker.ReplayOutcome `json:"outcome"`
			Selected []webhookReplayEntry             `json:"selected"`
		}{Schema: webhookReplayResultSchema, DryRun: dryRun, Outcome: outcome, Selected: entries})
	}
	if dryRun {
		for _, entry := range entries {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "would-replay\t%s\t%s\t%s\n", entry.ID, entry.Channel, entry.TargetRef); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "replayed\tselected=%d\tdelivered=%d\trequeued=%d\tdead=%d\n",
		outcome.Selected, outcome.Delivered, outcome.Requeued, outcome.Dead)
	return err
}
