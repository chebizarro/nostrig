package taskfabric

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
)

func TestCommandJournalV6PersistsImmutableMutationGroup(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	journal := openTestJournal(t, filepath.Join(t.TempDir(), "commands.json"), time.Hour)
	record := beginBundleCommand(t, journal, now)
	first, second := testMutationBundle(), testMutationBundle()
	first.BundleID, first.TaskID, first.ResourceID = "preparing", "", "run"
	first.ResourceKind = ResourceKindMoleculeRun
	second.BundleID, second.TaskID, second.ResourceID = "active", "", "run"
	second.ResourceKind = ResourceKindMoleculeRun
	proof := dependency.ValidatedMutationGroup{Repository: "repo", ProposedTaskIDs: []string{"a"}, SnapshotToken: "snapshot", PolicyRevision: "policy", ProofDigest: "proof"}
	group := &MutationGroup{GroupID: "group", Kind: MutationGroupMoleculePour, Repository: "repo", ResourceID: "run", PlanDigest: "plan", SnapshotToken: "snapshot", PolicyRevision: "policy", Proof: proof, BundleIDs: []string{"preparing", "active"}, Bundles: []*MutationBundle{first, second}}
	stored, err := journal.SaveMutationGroup(record.EventID, group, now)
	if err != nil {
		t.Fatal(err)
	}
	if stored.GroupKind != MutationGroupMoleculePour || stored.GroupID != "group" || stored.GroupPlanDigest != "plan" || stored.GroupProof == nil || stored.GroupProof.ProofDigest != "proof" || len(stored.OrderedBundleIDs) != 2 || stored.OrderedBundleIDs[1] != "active" || stored.ActiveBundleIndex != 0 {
		t.Fatalf("stored group=%#v", stored)
	}
	if _, err := journal.SaveMutationGroup(record.EventID, group, now); err != nil {
		t.Fatalf("exact retry: %v", err)
	}
	changed := cloneMutationGroup(group)
	changed.PlanDigest = "other"
	if _, err := journal.SaveMutationGroup(record.EventID, changed, now); err == nil {
		t.Fatal("changed group metadata was accepted")
	}
}

func TestCommandJournalV5MigrationRejectsIncompleteButAllowsComplete(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, test := range []struct {
		name    string
		phase   CommandPhase
		wantErr bool
	}{{"incomplete", CommandBundlePrepared, true}, {"complete", CommandComplete, false}} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "commands.json")
			disk := commandJournalDisk{Version: 5, Commands: []*CommandRecord{{EventID: "legacy-v5", Phase: test.phase, ReceivedAt: now, UpdatedAt: now, CompletedAt: now}}}
			raw, _ := json.Marshal(disk)
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := OpenCommandJournal(path, time.Hour)
			if test.wantErr && !errors.Is(err, ErrLegacyInFlightJournal) {
				t.Fatalf("expected in-flight refusal, got %v", err)
			}
			if !test.wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCommandJournalV4MigrationRejectsIncompleteButAllowsComplete(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, test := range []struct {
		name    string
		phase   CommandPhase
		wantErr bool
	}{{"incomplete", CommandBundlePrepared, true}, {"complete", CommandComplete, false}} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "commands.json")
			disk := commandJournalDisk{Version: 4, Commands: []*CommandRecord{{EventID: "legacy-v4", Phase: test.phase, ReceivedAt: now, UpdatedAt: now, CompletedAt: now}}}
			raw, _ := json.Marshal(disk)
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := OpenCommandJournal(path, time.Hour)
			if test.wantErr && !errors.Is(err, ErrLegacyInFlightJournal) {
				t.Fatalf("expected in-flight refusal, got %v", err)
			}
			if !test.wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}
