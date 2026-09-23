package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workspace"
)

type stubReplayAdapter struct {
	channel protocol.NotificationChannelV1
	err     error
	calls   int
}

func (a *stubReplayAdapter) Channel() protocol.NotificationChannelV1 { return a.channel }

func (a *stubReplayAdapter) Deliver(context.Context, string, notificationworker.AdapterMessage) error {
	a.calls++
	return a.err
}

const replayTestGeneration = "gen-1"

func replayTestRepository() string {
	return "30617:" + strings.Repeat("aa", 32) + ":manifest"
}

func replayDeadJob(repository, targetRef string) indexstore.NotificationAdapterJob {
	return indexstore.NotificationAdapterJob{
		Repository: repository, ProjectionGeneration: replayTestGeneration,
		Recipient: strings.Repeat("ab", 32), IdempotencyKey: strings.Repeat("cd", 32),
		Channel: protocol.NotificationChannelWebhook, TargetRef: targetRef,
		Rule: protocol.NotificationRuleTaskAssigned, SourceEventID: strings.Repeat("ef", 32),
		OccurredAt: 100, State: indexstore.NotificationAdapterDead, Attempts: notificationworker.MaxAdapterAttempts,
		LastError: "webhook returned retryable HTTP 503", NextAttemptAt: 150, CreatedAt: 100, UpdatedAt: 150,
	}
}

// seedDeadLetterIndex writes an active generation and the given adapter jobs
// into a real SQLite index, then returns its path. It uses the real store so
// the test exercises the outbox upsert's monotonic-attempts guard, which a
// stubbed feed would not enforce.
func seedDeadLetterIndex(t *testing.T, repository string, jobs ...indexstore.NotificationAdapterJob) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	generation := indexstore.GenerationRecord{
		Repository: repository, GenerationID: replayTestGeneration, Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("seed")),
		StartedAt: time.Unix(100, 0).UTC(),
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		if err := tx.ActivateGeneration(ctx, repository, generation.GenerationID, ""); err != nil {
			return err
		}
		for _, job := range jobs {
			if err := tx.PutNotificationAdapterJob(ctx, job); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func adapterJobsInState(t *testing.T, path, repository string, state indexstore.NotificationAdapterState) []indexstore.NotificationAdapterJob {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var jobs []indexstore.NotificationAdapterJob
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var readErr error
		jobs, readErr = tx.ListNotificationAdapterJobs(ctx, replayTestGeneration, indexstore.NotificationAdapterQuery{
			Repository: repository, State: state,
		})
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	return jobs
}

func replayTestDeps(adapter notificationworker.DeliveryAdapter) webhookReplayDeps {
	return webhookReplayDeps{
		lookupEnv: func(string) (string, bool) { return "", false },
		openIndex: func(ctx context.Context, path string) (notificationDaemonIndex, error) {
			return indexsqlite.Open(ctx, path, indexsqlite.Options{})
		},
		buildRegistry: func([]workspace.AdapterConfig, workspace.LookupEnv) (*notificationworker.AdapterRegistry, error) {
			return notificationworker.NewAdapterRegistry(adapter)
		},
		now: func() time.Time { return time.Unix(1000, 0).UTC() },
	}
}

func newReplayTestCmd(t *testing.T, indexPath string, args ...string) (*cobra.Command, *webhookReplayOptions, *bytes.Buffer) {
	t.Helper()
	opts := &webhookReplayOptions{}
	cmd := &cobra.Command{Use: "replay"}
	cmd.SetContext(context.Background())
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	cmd.Flags().Bool("json", false, "")
	addWebhookReplayWorkspaceFlags(cmd, opts)
	cmd.Flags().IntVar(&opts.limit, "limit", defaultWebhookReplayLimit, "")
	cmd.Flags().StringVar(&opts.since, "since", "", "")
	cmd.Flags().StringVar(&opts.target, "target", "", "")
	cmd.Flags().BoolVar(&opts.all, "all", false, "")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "")
	full := append([]string{"--index-db", indexPath, "--repo-addr", replayTestRepository()}, args...)
	if err := cmd.Flags().Parse(full); err != nil {
		t.Fatal(err)
	}
	return cmd, opts, buf
}

func TestWebhookReplayListThenReplayDeliversAndIsIdempotent(t *testing.T) {
	t.Chdir(t.TempDir())
	repository := replayTestRepository()
	job := replayDeadJob(repository, "ops/primary")
	path := seedDeadLetterIndex(t, repository, job)
	id := notificationworker.AdapterJobID(job)

	// list surfaces the dead letter with its opaque id and never the recipient.
	listCmd, listOpts, listBuf := newReplayTestCmd(t, path)
	if err := runWebhookReplayList(listCmd, *listOpts, replayTestDeps(&stubReplayAdapter{channel: protocol.NotificationChannelWebhook})); err != nil {
		t.Fatal(err)
	}
	listing := listBuf.String()
	if !strings.Contains(listing, id) || !strings.Contains(listing, "ops/primary") {
		t.Fatalf("listing missing id or target: %q", listing)
	}
	if strings.Contains(listing, job.Recipient) {
		t.Fatalf("listing leaked the recipient: %q", listing)
	}

	// replay <id> delivers exactly once and the row becomes terminal-delivered,
	// which the real outbox upsert only accepts because attempts did not go
	// backwards.
	adapter := &stubReplayAdapter{channel: protocol.NotificationChannelWebhook}
	runCmd, runOpts, runBuf := newReplayTestCmd(t, path, id)
	if err := runWebhookReplay(runCmd, runCmd.Flags().Args(), *runOpts, replayTestDeps(adapter)); err != nil {
		t.Fatal(err)
	}
	if adapter.calls != 1 {
		t.Fatalf("adapter delivered %d times, want 1", adapter.calls)
	}
	if !strings.Contains(runBuf.String(), "delivered=1") {
		t.Fatalf("replay result = %q", runBuf.String())
	}
	delivered := adapterJobsInState(t, path, repository, indexstore.NotificationAdapterDelivered)
	if len(delivered) != 1 || delivered[0].Attempts <= job.Attempts {
		t.Fatalf("delivered rows = %+v (attempts must exceed %d)", delivered, job.Attempts)
	}
	if remaining := adapterJobsInState(t, path, repository, indexstore.NotificationAdapterDead); len(remaining) != 0 {
		t.Fatalf("dead rows after replay = %+v", remaining)
	}

	// Replaying the same id again finds no dead letter -- the entry is delivered
	// -- so it is refused rather than re-posted. This is the double-delivery
	// guarantee at the command boundary.
	againAdapter := &stubReplayAdapter{channel: protocol.NotificationChannelWebhook}
	againCmd, againOpts, _ := newReplayTestCmd(t, path, id)
	err := runWebhookReplay(againCmd, againCmd.Flags().Args(), *againOpts, replayTestDeps(againAdapter))
	if err == nil || !strings.Contains(err.Error(), "no dead-letter entry") {
		t.Fatalf("second replay error = %v, want no-dead-letter", err)
	}
	if againAdapter.calls != 0 {
		t.Fatalf("a delivered entry was re-posted: %d calls", againAdapter.calls)
	}
}

func TestWebhookReplaySelectionRules(t *testing.T) {
	t.Chdir(t.TempDir())
	repository := replayTestRepository()
	job := replayDeadJob(repository, "ops/primary")
	path := seedDeadLetterIndex(t, repository, job)
	id := notificationworker.AdapterJobID(job)

	// id and filter are mutually exclusive.
	bothCmd, bothOpts, _ := newReplayTestCmd(t, path, id, "--all")
	if err := runWebhookReplay(bothCmd, bothCmd.Flags().Args(), *bothOpts, replayTestDeps(&stubReplayAdapter{channel: protocol.NotificationChannelWebhook})); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("id+filter error = %v", err)
	}

	// neither id nor filter is refused, so a bare 'replay' never sweeps.
	bareCmd, bareOpts, _ := newReplayTestCmd(t, path)
	if err := runWebhookReplay(bareCmd, bareCmd.Flags().Args(), *bareOpts, replayTestDeps(&stubReplayAdapter{channel: protocol.NotificationChannelWebhook})); err == nil || !strings.Contains(err.Error(), "requires one or more ids") {
		t.Fatalf("bare replay error = %v", err)
	}

	// dry-run with a filter reports the selection without delivering.
	dryAdapter := &stubReplayAdapter{channel: protocol.NotificationChannelWebhook}
	dryCmd, dryOpts, dryBuf := newReplayTestCmd(t, path, "--target", "ops/primary", "--dry-run")
	if err := runWebhookReplay(dryCmd, dryCmd.Flags().Args(), *dryOpts, replayTestDeps(dryAdapter)); err != nil {
		t.Fatal(err)
	}
	if dryAdapter.calls != 0 {
		t.Fatalf("dry-run delivered %d times", dryAdapter.calls)
	}
	if !strings.Contains(dryBuf.String(), "would-replay\t"+id) {
		t.Fatalf("dry-run output = %q", dryBuf.String())
	}
	// nothing moved: still dead.
	if dead := adapterJobsInState(t, path, repository, indexstore.NotificationAdapterDead); len(dead) != 1 {
		t.Fatalf("dry-run mutated the outbox: %+v", dead)
	}

	// a target that matches nothing selects nothing rather than erroring.
	missAdapter := &stubReplayAdapter{channel: protocol.NotificationChannelWebhook}
	missCmd, missOpts, missBuf := newReplayTestCmd(t, path, "--target", "ops/nowhere")
	if err := runWebhookReplay(missCmd, missCmd.Flags().Args(), *missOpts, replayTestDeps(missAdapter)); err != nil {
		t.Fatal(err)
	}
	if missAdapter.calls != 0 || !strings.Contains(missBuf.String(), "selected=0") {
		t.Fatalf("empty filter result calls=%d out=%q", missAdapter.calls, missBuf.String())
	}
}

func TestWebhookReplayListJSONEnvelope(t *testing.T) {
	t.Chdir(t.TempDir())
	repository := replayTestRepository()
	job := replayDeadJob(repository, "ops/primary")
	path := seedDeadLetterIndex(t, repository, job)

	cmd, opts, buf := newReplayTestCmd(t, path, "--json")
	if err := runWebhookReplayList(cmd, *opts, replayTestDeps(&stubReplayAdapter{channel: protocol.NotificationChannelWebhook})); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Schema  string               `json:"schema"`
		Entries []webhookReplayEntry `json:"entries"`
	}
	if err := json.Unmarshal(buf.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v (%q)", err, buf.String())
	}
	if envelope.Schema != webhookReplayListSchema || len(envelope.Entries) != 1 {
		t.Fatalf("envelope = %+v", envelope)
	}
	entry := envelope.Entries[0]
	if entry.ID != notificationworker.AdapterJobID(job) || entry.Channel != string(protocol.NotificationChannelWebhook) || entry.TargetRef != "ops/primary" {
		t.Fatalf("entry = %+v", entry)
	}
}

// TestParseWebhookReplaySinceRejectsUnfilteredSweep pins the guard added after
// an adversarial review found `replay --since 0` and `--since 1970-01-01T00:00:00Z`
// slipped past the "requires a filter" gate: both parse as valid `--since`
// values, but both select every dead-letter row and are therefore a de facto
// unfiltered sweep -- which `--all` exists to force operators to make explicit.
func TestParseWebhookReplaySinceRejectsUnfilteredSweep(t *testing.T) {
	for _, raw := range []string{
		"0",
		"1970-01-01T00:00:00Z",
	} {
		if _, err := parseWebhookReplaySince(raw); err == nil {
			t.Errorf("parseWebhookReplaySince(%q) = nil, want an error naming --all", raw)
		}
	}
	for _, raw := range []string{
		"1",
		"2026-09-01T00:00:00Z",
	} {
		if _, err := parseWebhookReplaySince(raw); err != nil {
			t.Errorf("parseWebhookReplaySince(%q) = %v, want nil (legitimate since)", raw, err)
		}
	}
}
