package main

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/statepath"
	"github.com/spf13/cobra"
)

func newOutboxCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "outbox", Short: "Inspect and recover durable relay publications"}
	cmd.AddCommand(newOutboxListCmd(false), newOutboxListCmd(true), newOutboxBundlesCmd(), newOutboxReleaseCmd(), newOutboxRetryCmd())
	return cmd
}

func newOutboxListCmd(deadLetters bool) *cobra.Command {
	path := defaultOutboxPath()
	use, short := "list", "List queued relay publications"
	if deadLetters {
		use, short = "dlq", "List dead-lettered relay publications"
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
		return json.NewEncoder(cmd.OutOrStdout()).Encode(entries)
	}}
	cmd.Flags().StringVar(&path, "path", path, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	return cmd
}

func newOutboxBundlesCmd() *cobra.Command {
	path := defaultOutboxPath()
	cmd := &cobra.Command{Use: "bundles", Short: "List retained ordered-bundle quorum receipts", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := nip34.OpenOutbox(path)
		if err != nil {
			return err
		}
		bundles, err := store.ListBundles()
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(bundles)
	}}
	cmd.Flags().StringVar(&path, "path", path, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	return cmd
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
		Use:   "retry [event-id...]",
		Short: "Return selected dead letters to the retry queue (all when omitted)",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, ids []string) error {
			store, err := nip34.OpenOutbox(path)
			if err != nil {
				return err
			}
			count, err := store.Retry(ids...)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"scheduled": count, "event_ids": ids})
		},
	}
	cmd.Flags().StringVar(&path, "path", path, "Outbox state file; defaults to MANIFEST_OUTBOX_PATH")
	return cmd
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
