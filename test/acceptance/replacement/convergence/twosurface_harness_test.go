package convergence

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/testsupport/liveacceptance"
)

// convergenceActor is one signing identity whose secret the scenario can hand
// to a participant.
//
// liveacceptance.Actor deliberately hides its secret, which is right for a
// suite that only ever hands keys to child processes through an environment
// map. This scenario has to give the browser a key so the page can sign, and
// give the CLI runtime one so its production signer resolver can, so the secret
// is held explicitly here. The keys are generated per run and never leave the
// test process except into the participants that must sign with them.
type convergenceActor struct {
	Name      string
	PubKey    string
	SecretHex string
	Signer    *manifestnostr.PrivateKeySigner
}

func newConvergenceActor(t *testing.T, name string) convergenceActor {
	t.Helper()
	secret := gonostr.Generate()
	signer, err := manifestnostr.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatalf("actor %s: %v", name, err)
	}
	return convergenceActor{
		Name: name, PubKey: secret.Public().Hex(), SecretHex: secret.Hex(), Signer: signer,
	}
}

// startCoordinator runs the production coordinator against the in-process
// relay for the lifetime of the test.
//
// Nothing about it is narrowed for the test. It is taskfabric.Serve with the
// real authorization config, the real reliable publisher, a real command
// journal, and dual-write on -- which is what makes it publish the V3
// operations both surfaces later fold. The only thing the scenario chooses is
// which relay endpoint it talks to.
func startCoordinator(
	t *testing.T,
	relay *convergenceRelay,
	coordinator convergenceActor,
	repository string,
	policy liveacceptance.PolicyEvidence,
	callers map[string]convergenceActor,
) {
	t.Helper()
	tempDir := t.TempDir()
	readyAddr, err := liveacceptance.FreeLoopbackAddress()
	if err != nil {
		t.Fatal(err)
	}
	hub := relay.URL(hubEndpoint)

	policies := map[string]taskfabric.CallerPolicy{}
	for _, caller := range callers {
		policies[caller.PubKey] = taskfabric.CallerPolicy{
			Roles:        []taskfabric.Role{taskfabric.RoleMaintainer},
			Repositories: []string{repository},
			WorkerID:     caller.PubKey,
		}
	}

	options := taskfabric.ServeOptions{
		Relays:            []string{hub},
		RepoAddrs:         []string{repository},
		Signer:            coordinator.Signer,
		PubKey:            coordinator.PubKey,
		ObservabilityAddr: readyAddr,
		Authorization:     taskfabric.AuthorizationConfig{Callers: policies},
		Publication: manifestnostr.ReliablePublisherOptions{
			RequiredRelays: []string{hub},
			AckQuorum:      1,
			OutboxPath:     filepath.Join(tempDir, "outbox.json"),
			PublishTimeout: 10 * time.Second,
			MaxAttempts:    3,
		},
		CommandJournalPath: filepath.Join(tempDir, "commands.json"),
		CommandRetention:   24 * time.Hour,
		HierarchyIndexPath: filepath.Join(tempDir, "coordinator-index.db"),
		DualWrite: taskfabric.DualWriteConfig{
			Enabled:                 true,
			StrictShadowEquivalence: true,
			MaterializerStatePath:   filepath.Join(tempDir, "materializer.json"),
			ProtocolVersion:         localindex.DefaultProtocolVersion,
			MaterializerVersion:     localindex.DefaultMaterializerVersion,
			MigrationAuthorization: materializer.AuthorizationDecision{
				Outcome:      materializer.AuthorizationAllow,
				Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
			},
			PolicyReferences: map[string]taskfabric.PolicyReference{
				repository: {Coordinate: policy.Coordinate, EventID: policy.EventID},
			},
		},
	}
	service, err := liveacceptance.StartService(context.Background(), options, readyAddr)
	if err != nil {
		t.Fatalf("start the coordinator: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), liveacceptance.DefaultStopTimeout)
		defer cancel()
		_ = service.Close(stopCtx)
	})
	readyCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := service.WaitReady(readyCtx); err != nil {
		t.Fatalf("the coordinator never became ready: %v", err)
	}
}

// refreshLocalIndex runs one production local refresh against the relay.
//
// The authorizer is the production policy authorizer, resolving the same signed
// repository policy the coordinator authorized against, so the index the flush
// proves materialization from is not admitted by a rule invented here.
//
// The refresh is allowed to complete bounded-incomplete, and the reason is
// reported rather than hidden. A workspace that has never held this task's
// history has no exact replay basis for the coordinator's checkpoint, so the
// rebuild is checkpoint-only -- which is a true statement about this workspace
// and not a failure of the drain. What that costs this test is stated where it
// is spent: the CLI's queued mutation is asserted PUBLISHED and ACKNOWLEDGED by
// the coordinator, and the further step to `materialized` is owned by
// internal/mutationqueue.TestFlushLifecycleEndsInMaterialized.
func refreshLocalIndex(t *testing.T, indexPath, repository string, relays []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	store, err := indexsqlite.Open(ctx, indexPath, indexsqlite.Options{})
	if err != nil {
		t.Fatalf("open the local index: %v", err)
	}
	defer func() { _ = store.Close() }()
	features := store.Features()
	report, err := localindex.Refresh(ctx, localindex.Config{
		Repository:          repository,
		Relays:              append([]string(nil), relays...),
		IndexPath:           indexPath,
		MaxEvents:           localindex.DefaultMaxEvents,
		ProtocolVersion:     localindex.DefaultProtocolVersion,
		MaterializerVersion: localindex.DefaultMaterializerVersion,
		AllowIncomplete:     true,
	}, localindex.Dependencies{
		Store:         store,
		Relay:         indexer.NewDefaultNostrSource(),
		Authorizer:    localindex.NewPolicyAuthorizer(relays),
		FTS5Available: features.FTS5Available,
		FTS5Enabled:   features.FTS5Enabled,
	})
	if err != nil {
		t.Fatalf("refresh the local index: %v", err)
	}
	t.Logf("local index refresh: coverage=%s reason=%s active_generation=%q",
		report.Coverage.State, report.Coverage.Reason, report.ActiveGeneration)
}

var _ = fmt.Sprintf
