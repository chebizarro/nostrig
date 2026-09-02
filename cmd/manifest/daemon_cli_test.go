package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localdaemon"
)

func TestDaemonCLIUsesDiscoveredWorkspaceDefaults(t *testing.T) {
	root, indexPath := initializeSyncCLIWorkspace(t, []string{"wss://b.example", "wss://a.example"})
	t.Chdir(root)

	var captured localdaemon.Config
	var capturedStatus localdaemon.Snapshot
	sourceCalls := 0
	installDaemonCLIFakes(t,
		func() indexer.RelaySource {
			sourceCalls++
			return &syncCLIRelaySource{}
		},
		func(_ context.Context, config localdaemon.Config, dependencies localdaemon.Dependencies) error {
			captured = config
			capturedStatus = dependencies.Status.Snapshot()
			if dependencies.CloseStore {
				return dependencies.Store.Close()
			}
			return nil
		},
	)

	cmd := newRootCmd()
	cmd.SetArgs([]string{"daemon", "--health-addr", "127.0.0.1:0"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if sourceCalls != 1 {
		t.Fatalf("relay source calls=%d", sourceCalls)
	}
	if captured.Repository != syncCLIRepository || captured.IndexPath != indexPath {
		t.Fatalf("daemon config=%#v", captured)
	}
	if !reflect.DeepEqual(captured.Relays, []string{"wss://a.example", "wss://b.example"}) {
		t.Fatalf("daemon relays=%v", captured.Relays)
	}
	if capturedStatus.WorkspaceID == "" || capturedStatus.WorkspaceID == "none" || capturedStatus.IndexID == "" || capturedStatus.IndexID == "none" {
		t.Fatalf("daemon status identifiers=%#v", capturedStatus)
	}
}

func TestDaemonCLIExplicitFlagsWorkOutsideWorkspace(t *testing.T) {
	clearSyncCLIEnvironment(t)
	root := t.TempDir()
	t.Chdir(root)
	indexPath := filepath.Join(root, "explicit.db")
	var captured localdaemon.Config
	installDaemonCLIFakes(t,
		func() indexer.RelaySource { return &syncCLIRelaySource{} },
		func(_ context.Context, config localdaemon.Config, dependencies localdaemon.Dependencies) error {
			captured = config
			return dependencies.Store.Close()
		},
	)

	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"daemon", "--health-addr", "127.0.0.1:0",
		"--repo-addr", syncCLIRepository, "--relay", "wss://explicit.example", "--index-db", indexPath,
	})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if captured.Repository != syncCLIRepository || captured.IndexPath != indexPath || !reflect.DeepEqual(captured.Relays, []string{"wss://explicit.example"}) {
		t.Fatalf("daemon config=%#v", captured)
	}
}

func TestDaemonCLITreatsParentCancellationAsCleanShutdown(t *testing.T) {
	root, _ := initializeSyncCLIWorkspace(t, []string{"wss://relay.example"})
	t.Chdir(root)
	started := make(chan struct{})
	installDaemonCLIFakes(t,
		func() indexer.RelaySource { return &syncCLIRelaySource{} },
		func(ctx context.Context, _ localdaemon.Config, dependencies localdaemon.Dependencies) error {
			close(started)
			<-ctx.Done()
			return errors.Join(ctx.Err(), dependencies.Store.Close())
		},
	)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := newRootCmd()
	cmd.SetArgs([]string{"daemon", "--health-addr", "127.0.0.1:0"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	result := make(chan error, 1)
	go func() { result <- cmd.ExecuteContext(ctx) }()
	<-started
	cancel()
	if err := <-result; err != nil {
		t.Fatalf("signal-style cancellation returned %v", err)
	}
}

func TestDaemonCLIFailsBeforeRelayAccessWhenMaintainerLockHeld(t *testing.T) {
	root, _ := initializeSyncCLIWorkspace(t, []string{"wss://relay.example"})
	t.Chdir(root)
	lock, err := acquireInstanceLock(filepath.Join(root, ".manifest", "index-maintainer.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	sourceCalls, runCalls := 0, 0
	installDaemonCLIFakes(t,
		func() indexer.RelaySource {
			sourceCalls++
			return &syncCLIRelaySource{}
		},
		func(context.Context, localdaemon.Config, localdaemon.Dependencies) error {
			runCalls++
			return errors.New("unexpected supervisor call")
		},
	)
	cmd := newRootCmd()
	cmd.SetArgs([]string{"daemon", "--health-addr", "127.0.0.1:0"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "another manifest instance") {
		t.Fatalf("lock error=%v", err)
	}
	if sourceCalls != 0 || runCalls != 0 {
		t.Fatalf("source calls=%d run calls=%d", sourceCalls, runCalls)
	}
}

func installDaemonCLIFakes(
	t *testing.T,
	source func() indexer.RelaySource,
	run func(context.Context, localdaemon.Config, localdaemon.Dependencies) error,
) {
	t.Helper()
	oldSource, oldAuthorizer, oldRun := newDaemonRelaySource, newDaemonAuthorizer, runDaemonSupervisor
	newDaemonRelaySource = source
	newDaemonAuthorizer = func([]string, indexstore.Store) indexer.Authorizer { return nil }
	runDaemonSupervisor = run
	t.Cleanup(func() {
		newDaemonRelaySource, newDaemonAuthorizer, runDaemonSupervisor = oldSource, oldAuthorizer, oldRun
	})
}
