package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/statepath"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

type outboxEntryStatus struct {
	*nip34.OutboxEntry
	Bundle *nip34.BundleReport `json:"bundle,omitempty"`
}

type journalCommandStatus struct {
	EventID           string                            `json:"event_id"`
	RequestKey        string                            `json:"request_key,omitempty"`
	Phase             taskfabric.CommandPhase           `json:"phase"`
	GroupKind         taskfabric.MutationGroupKind      `json:"group_kind,omitempty"`
	GroupID           string                            `json:"group_id,omitempty"`
	GroupPlanDigest   string                            `json:"group_plan_digest,omitempty"`
	OrderedBundleIDs  []string                          `json:"ordered_bundle_ids,omitempty"`
	ActiveBundleIndex int                               `json:"active_bundle_index,omitempty"`
	GroupComplete     bool                              `json:"group_complete,omitempty"`
	BundleProgress    taskfabric.BundleProgress         `json:"bundle_progress,omitempty"`
	WorkflowError     *taskfabric.MutationWorkflowError `json:"workflow_error,omitempty"`
	BundleReleased    bool                              `json:"bundle_released,omitempty"`
	UpdatedAt         time.Time                         `json:"updated_at"`
	CompletedAt       time.Time                         `json:"completed_at,omitempty"`
}

type commandJournalStatusDisk struct {
	Version  int                     `json:"version"`
	Commands []*journalCommandStatus `json:"commands"`
}

func newOutboxCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "outbox", Short: "Inspect and recover durable relay publications and command phases"}
	cmd.AddCommand(newOutboxListCmd(false), newOutboxListCmd(true), newOutboxBundlesCmd(), newOutboxJournalCmd(), newOutboxStatusCmd(), newOutboxReleaseCmd(), newOutboxRetryCmd())
	return cmd
}

func newOutboxListCmd(deadLetters bool) *cobra.Command {
	path := defaultOutboxPath()
	use, short := "list", "List queued relay publications with bundle progress"
	if deadLetters {
		use, short = "dlq", "List dead-lettered relay publications with bundle progress"
	}
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := nip34.OpenOutbox(path)
		if err != nil {
			return err
		}
		entries, err := store.List()
		if deadLetters {
			entries, err = store.DeadLetters()
		}
		if err != nil {
			return err
		}
		statuses, err := entryStatuses(store, entries)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(statuses)
	}}
	cmd.Flags().StringVar(&path, "path", path, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	return cmd
}

func entryStatuses(store *nip34.OutboxStore, entries []*nip34.OutboxEntry) ([]outboxEntryStatus, error) {
	statuses := make([]outboxEntryStatus, 0, len(entries))
	bundles := make(map[string]*nip34.BundleReport)
	for _, entry := range entries {
		status := outboxEntryStatus{OutboxEntry: entry}
		if entry.BundleID != "" {
			report, ok := bundles[entry.BundleID]
			if !ok {
				var err error
				report, err = store.BundleStatus(entry.BundleID)
				if err != nil {
					return nil, err
				}
				bundles[entry.BundleID] = report
			}
			status.Bundle = report
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func newOutboxBundlesCmd() *cobra.Command {
	path := defaultOutboxPath()
	cmd := &cobra.Command{Use: "bundles", Short: "List retained ordered-bundle stage and quorum progress", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := nip34.OpenOutbox(path)
		if err != nil {
			return err
		}
		bundles, err := store.ListBundles()
		if err != nil {
			return err
		}
		reports := make([]*nip34.BundleReport, 0, len(bundles))
		for _, bundle := range bundles {
			report, err := store.BundleStatus(bundle.BundleID)
			if err != nil {
				return err
			}
			reports = append(reports, report)
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(reports)
	}}
	cmd.Flags().StringVar(&path, "path", path, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	return cmd
}

func newOutboxJournalCmd() *cobra.Command {
	path := defaultCommandJournalPath(defaultOutboxPath())
	var includeComplete bool
	cmd := &cobra.Command{Use: "journal", Short: "List durable command phases and bundle progress", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		commands, _, err := readJournalStatus(path, includeComplete)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(commands)
	}}
	cmd.Flags().StringVar(&path, "journal-path", path, "Command journal file; defaults to MANIFEST_COMMAND_JOURNAL_PATH or beside the outbox")
	cmd.Flags().BoolVar(&includeComplete, "include-complete", false, "Include completed commands whose bundle cleanup is finished")
	return cmd
}

func newOutboxStatusCmd() *cobra.Command {
	outboxPath := defaultOutboxPath()
	journalPath := defaultCommandJournalPath(outboxPath)
	cmd := &cobra.Command{Use: "status", Short: "Summarize outbox bundles, dead letters, and journal phases", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := nip34.OpenOutbox(outboxPath)
		if err != nil {
			return err
		}
		entries, err := store.List()
		if err != nil {
			return err
		}
		dead, err := store.DeadLetters()
		if err != nil {
			return err
		}
		bundles, err := store.ListBundles()
		if err != nil {
			return err
		}
		commands, version, err := readJournalStatus(journalPath, false)
		if err != nil {
			return err
		}
		phaseCounts := map[taskfabric.CommandPhase]int{}
		workflowErrors := 0
		for _, command := range commands {
			phaseCounts[command.Phase]++
			if command.WorkflowError != nil {
				workflowErrors++
			}
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
			"outbox_path": outboxPath, "journal_path": journalPath, "journal_version": version,
			"queued_events": len(entries), "dead_letters": len(dead), "retained_bundles": len(bundles),
			"recoverable_commands": len(commands), "workflow_errors": workflowErrors, "journal_phases": phaseCounts,
		})
	}}
	cmd.Flags().StringVar(&outboxPath, "path", outboxPath, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	cmd.Flags().StringVar(&journalPath, "journal-path", journalPath, "Command journal file; defaults beside the outbox")
	return cmd
}

func readJournalStatus(path string, includeComplete bool) ([]*journalCommandStatus, int, error) {
	data, err := durableJSONRead(path)
	if err != nil {
		return nil, 0, err
	}
	var disk commandJournalStatusDisk
	if err := json.Unmarshal(data, &disk); err != nil {
		return nil, 0, fmt.Errorf("decode command journal: %w", err)
	}
	commands := make([]*journalCommandStatus, 0, len(disk.Commands))
	for _, command := range disk.Commands {
		if command == nil {
			continue
		}
		if !includeComplete && command.Phase == taskfabric.CommandComplete && command.BundleReleased {
			continue
		}
		commands = append(commands, command)
	}
	sort.Slice(commands, func(i, j int) bool {
		if !commands[i].UpdatedAt.Equal(commands[j].UpdatedAt) {
			return commands[i].UpdatedAt.Before(commands[j].UpdatedAt)
		}
		return commands[i].EventID < commands[j].EventID
	})
	return commands, disk.Version, nil
}

func durableJSONRead(path string) ([]byte, error) {
	data, err := osReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read durable state %s: %w", path, err)
	}
	return data, nil
}

var osReadFile = func(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func newOutboxReleaseCmd() *cobra.Command {
	path := defaultOutboxPath()
	cmd := &cobra.Command{Use: "release <bundle-id>", Short: "Release a completed ordered-bundle receipt", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, err := nip34.OpenOutbox(path)
		if err != nil {
			return err
		}
		if err := store.ReleaseBundle(args[0]); err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"released": args[0]})
	}}
	cmd.Flags().StringVar(&path, "path", path, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	return cmd
}

func newOutboxRetryCmd() *cobra.Command {
	path := defaultOutboxPath()
	cmd := &cobra.Command{
		Use:   "retry [event-id-or-bundle-id...]",
		Short: "Return selected dead letters to retry by event or bundle ID (all when omitted)",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, selectors []string) error {
			store, err := nip34.OpenOutbox(path)
			if err != nil {
				return err
			}
			ids, err := expandRetrySelectors(store, selectors)
			if err != nil {
				return err
			}
			count, err := store.Retry(ids...)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"scheduled": count, "selectors": selectors, "event_ids": ids})
		},
	}
	cmd.Flags().StringVar(&path, "path", path, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	return cmd
}

func expandRetrySelectors(store *nip34.OutboxStore, selectors []string) ([]string, error) {
	if len(selectors) == 0 {
		return nil, nil
	}
	bundles, err := store.ListBundles()
	if err != nil {
		return nil, err
	}
	byID := make(map[string][]string, len(bundles))
	for _, bundle := range bundles {
		for _, slot := range bundle.Slots {
			byID[bundle.BundleID] = append(byID[bundle.BundleID], slot.EventID)
		}
	}
	seen := map[string]struct{}{}
	ids := make([]string, 0, len(selectors))
	for _, selector := range selectors {
		selector = strings.TrimSpace(selector)
		if selector == "" {
			continue
		}
		expanded := byID[selector]
		if len(expanded) == 0 {
			expanded = []string{selector}
		}
		for _, id := range expanded {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func defaultOutboxPath() string {
	if path := strings.TrimSpace(envutil.Get("MANIFEST_OUTBOX_PATH")); path != "" {
		return path
	}
	return statepath.PreferredFile(".", "outbox.json")
}

func defaultCommandJournalPath(outboxPath string) string {
	if path := strings.TrimSpace(envutil.Get("MANIFEST_COMMAND_JOURNAL_PATH")); path != "" {
		return path
	}
	return filepath.Join(filepath.Dir(outboxPath), "commands.json")
}
