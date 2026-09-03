package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/workspace"
)

const syncCLIRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:sync-cli"

type syncCLIRelaySource struct {
	calls       int
	failStreams map[indexstore.RelayStream]error
}

func (source *syncCLIRelaySource) Backfill(_ context.Context, request indexer.BackfillRequest) (indexer.BackfillResult, error) {
	source.calls++
	if err := source.failStreams[request.Query.Stream]; err != nil {
		return indexer.BackfillResult{}, err
	}
	return indexer.BackfillResult{}, nil
}

func (*syncCLIRelaySource) Subscribe(context.Context, indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	return nil, errors.New("unexpected live subscription")
}

func TestSyncCLIWorkspaceRefreshUpdatesIndexBeforeCompatibility(t *testing.T) {
	root, indexPath := initializeSyncCLIWorkspace(t, []string{"wss://b.example", "wss://a.example"})
	source := &syncCLIRelaySource{}
	compatibilityCalls := 0
	installSyncCLIFakes(t, source, func(ctx context.Context, options taskfabric.SyncOptions) (localindex.CompatibilityReport, error) {
		compatibilityCalls++
		if options.RepoAddr != syncCLIRepository || len(options.Relays) != 2 || options.OutDir != root {
			t.Fatalf("compatibility options=%#v", options)
		}
		store, err := indexsqlite.OpenReadOnly(ctx, indexPath, indexsqlite.Options{})
		if err != nil {
			return localindex.CompatibilityReport{}, err
		}
		defer store.Close()
		var active bool
		err = store.View(ctx, func(tx indexstore.ReadTx) error {
			_, active, err = tx.ActiveGeneration(ctx, syncCLIRepository)
			return err
		})
		if err != nil || !active {
			return localindex.CompatibilityReport{}, errors.New("compatibility ran before active generation")
		}
		if err := os.MkdirAll(filepath.Join(root, ".beads"), 0o700); err != nil {
			return localindex.CompatibilityReport{}, err
		}
		if err := os.WriteFile(filepath.Join(root, ".manifest", "task-cache.jsonl"), []byte("cache\n"), 0o600); err != nil {
			return localindex.CompatibilityReport{}, err
		}
		if err := os.WriteFile(filepath.Join(root, ".beads", "issues.jsonl"), []byte("issues\n"), 0o600); err != nil {
			return localindex.CompatibilityReport{}, err
		}
		return localindex.CompatibilityReport{TaskCount: 1, EventCount: 2, CachePath: filepath.Join(root, ".manifest", "task-cache.jsonl")}, nil
	})

	report := runSyncCLI(t, root, "sync", "--json")
	if report.Incomplete || report.ActiveGeneration == "" || report.Compatibility.State != localindex.CompatibilityUpdated || compatibilityCalls != 1 || source.calls != 10 {
		t.Fatalf("report=%#v compatibility_calls=%d relay_calls=%d", report, compatibilityCalls, source.calls)
	}
	for _, path := range []string{filepath.Join(root, ".manifest", "task-cache.jsonl"), filepath.Join(root, ".beads", "issues.jsonl")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("compatibility output %s: %v", path, err)
		}
	}

	second := runSyncCLI(t, root, "sync", "--json")
	if second.ActiveGeneration == "" || compatibilityCalls != 2 || source.calls != 20 {
		t.Fatalf("second=%#v compatibility_calls=%d relay_calls=%d", second, compatibilityCalls, source.calls)
	}
}

func TestSyncCLIPartialRefreshReportsAndDoesNotTouchCompatibility(t *testing.T) {
	root, _ := initializeSyncCLIWorkspace(t, []string{"wss://relay.example"})
	source := &syncCLIRelaySource{failStreams: map[indexstore.RelayStream]error{indexstore.RelayStreamCheckpoints: errors.New("relay unavailable")}}
	compatibilityCalls := 0
	installSyncCLIFakes(t, source, func(context.Context, taskfabric.SyncOptions) (localindex.CompatibilityReport, error) {
		compatibilityCalls++
		return localindex.CompatibilityReport{}, nil
	})

	report := runSyncCLI(t, root, "sync", "--json", "--allow-incomplete")
	if !report.Incomplete || report.Compatibility.State != localindex.CompatibilityNotUpdatedIncomplete || compatibilityCalls != 0 {
		t.Fatalf("report=%#v compatibility_calls=%d", report, compatibilityCalls)
	}
	if _, err := os.Stat(filepath.Join(root, ".manifest", "task-cache.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial refresh touched compatibility cache: %v", err)
	}

	cmd := newRootCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{"sync", "--json"})
	t.Chdir(root)
	err := cmd.Execute()
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("partial exit=%d output=%q err=%v", commandErrorExitCode(err), output.String(), err)
	}
	var failed localindex.SyncReport
	if decodeErr := json.Unmarshal(output.Bytes(), &failed); decodeErr != nil || !failed.Incomplete {
		t.Fatalf("partial failure report=%q decode=%v", output.String(), decodeErr)
	}
}

func TestSyncCLIFailsBeforeRelayAccessWhenMaintainerLockHeld(t *testing.T) {
	root, _ := initializeSyncCLIWorkspace(t, []string{"wss://relay.example"})
	source := &syncCLIRelaySource{}
	installSyncCLIFakes(t, source, func(context.Context, taskfabric.SyncOptions) (localindex.CompatibilityReport, error) {
		return localindex.CompatibilityReport{}, nil
	})
	lock, err := acquireInstanceLock(filepath.Join(root, ".manifest", "index-maintainer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	cmd := newRootCmd()
	cmd.SetArgs([]string{"sync", "--json"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	t.Chdir(root)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "another manifest instance") {
		t.Fatalf("lock error=%v", err)
	}
	if source.calls != 0 {
		t.Fatalf("relay calls=%d, want 0", source.calls)
	}
}

func initializeSyncCLIWorkspace(t *testing.T, relays []string) (string, string) {
	t.Helper()
	clearSyncCLIEnvironment(t)
	root := t.TempDir()
	result, err := workspace.Initialize(root, workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: syncCLIRepository, Relays: relays, IndexPath: workspace.DefaultIndexPath,
	}, workspace.InitOptions{InitializeIndex: func(path string) error {
		store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
		if err != nil {
			return err
		}
		return store.Close()
	}})
	if err != nil {
		t.Fatal(err)
	}
	return result.Root, result.IndexPath
}

func installSyncCLIFakes(t *testing.T, source indexer.RelaySource, compatibility func(context.Context, taskfabric.SyncOptions) (localindex.CompatibilityReport, error)) {
	t.Helper()
	oldSource, oldAuthorizer, oldCompatibility := newSyncRelaySource, newSyncAuthorizer, runCompatibilitySync
	newSyncRelaySource = func() indexer.RelaySource { return source }
	newSyncAuthorizer = func([]string, indexstore.Store) indexer.Authorizer { return nil }
	runCompatibilitySync = compatibility
	t.Cleanup(func() {
		newSyncRelaySource, newSyncAuthorizer, runCompatibilitySync = oldSource, oldAuthorizer, oldCompatibility
	})
}

func runSyncCLI(t *testing.T, root string, args ...string) localindex.SyncReport {
	t.Helper()
	t.Chdir(root)
	cmd := newRootCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("sync args=%v output=%q err=%v", args, output.String(), err)
	}
	var report localindex.SyncReport
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatalf("decode report %q: %v", output.String(), err)
	}
	return report
}

func clearSyncCLIEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{"MANIFEST_REPO_ADDR", "MANIFEST_INDEX_DB", "MANIFEST_RELAYS", "NOSTR_RELAYS", "NOSTR_RELAY", "NOSTR_PRIVATE_KEY", "MANIFEST_SIGNER_BUNKER_URL"} {
		value, present := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		key, value, present := key, value, present
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}
