package taskfabric

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

func testMutationBundle() *MutationBundle {
	operation := gonostr.Event{ID: testID(81), Kind: 30910, CreatedAt: 100, Tags: gonostr.Tags{{"d", "task"}}, Content: "operation"}
	checkpoint := gonostr.Event{ID: testID(82), Kind: 30911, CreatedAt: 101, Tags: gonostr.Tags{{"d", "task"}}, Content: "checkpoint"}
	compatibility := gonostr.Event{ID: testID(83), Kind: 30900, CreatedAt: 102, Tags: gonostr.Tags{{"d", "task"}}, Content: "compatibility"}
	auxiliary := gonostr.Event{ID: testID(84), Kind: 5, CreatedAt: 103, Tags: gonostr.Tags{{"e", compatibility.ID.Hex()}}, Content: "auxiliary"}
	return &MutationBundle{
		BundleID: "bundle-journal", Repository: "30617:owner:repo", TaskID: "task",
		Operations:         []PreparedOperation{{Event: operation, LogicalOrdinal: 0}},
		CheckpointEvent:    &checkpoint,
		CompatibilityEvent: &compatibility,
		AuxiliaryEvents:    []BundleEvent{{Stage: BundleStageLegacyDelete, Ordinal: 0, Event: auxiliary}},
		ExpectedFrontier:   []string{operation.ID.Hex()},
	}
}

func beginBundleCommand(t *testing.T, journal *CommandJournal, now time.Time) *CommandRecord {
	t.Helper()
	command := buildJournalCommand(t, "task/update", map[string]any{"task_id": "task", "title": "updated"}, now, 80)
	record, created, err := journal.Begin(command, command, false, now)
	if err != nil || !created {
		t.Fatalf("begin: record=%#v created=%v err=%v", record, created, err)
	}
	return record
}

func TestCommandJournalMutationLifecycleUsesCASAndDefensiveClones(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "commands.json")
	journal := openTestJournal(t, path, 24*time.Hour)
	record := beginBundleCommand(t, journal, now)
	bundle := testMutationBundle()
	stored, err := journal.SaveBundle(record.EventID, bundle, now.Add(time.Second))
	if err != nil || stored.Phase != CommandBundlePrepared || stored.BundleFingerprint == "" || stored.PreparedAt.IsZero() {
		t.Fatalf("save bundle: record=%#v err=%v", stored, err)
	}

	// Mutating caller-owned and returned values must not affect durable state.
	bundle.Operations[0].Event.Tags[0][1] = "caller-mutated"
	stored.MutationBundle.ExpectedFrontier[0] = "returned-mutated"
	pending, err := journal.Pending()
	if err != nil || pending[0].MutationBundle.Operations[0].Event.Tags[0][1] != "task" || pending[0].MutationBundle.ExpectedFrontier[0] == "returned-mutated" {
		t.Fatalf("bundle was not defensively cloned: pending=%#v err=%v", pending, err)
	}

	progress := pending[0].BundleProgress
	progress.OperationsQuorum = 1
	if _, err := journal.AdvanceMutation(record.EventID, CommandBundlePrepared, CommandCheckpointQuorum, progress, now); !errors.Is(err, ErrIllegalPhaseTransition) {
		t.Fatalf("illegal phase skip was accepted: %v", err)
	}
	if _, err := journal.AdvanceMutation(record.EventID, CommandOperationsQuorum, CommandMaterialized, progress, now); !errors.Is(err, ErrCommandPhaseConflict) {
		t.Fatalf("stale expected phase was accepted: %v", err)
	}
	stored, err = journal.AdvanceMutation(record.EventID, CommandBundlePrepared, CommandOperationsQuorum, progress, now.Add(2*time.Second))
	if err != nil || stored.Phase != CommandOperationsQuorum {
		t.Fatalf("operations quorum: record=%#v err=%v", stored, err)
	}
	stored, err = journal.AdvanceMutation(record.EventID, CommandOperationsQuorum, CommandMaterialized, progress, now.Add(3*time.Second))
	if err != nil || stored.Phase != CommandMaterialized {
		t.Fatalf("materialized: record=%#v err=%v", stored, err)
	}
	receipt := &MutationReceipt{
		BundleID: bundle.BundleID, Repository: bundle.Repository, TaskID: bundle.TaskID,
		OperationEventIDs: []string{testID(81).Hex()}, CheckpointEventID: testID(82).Hex(),
		CompatibilityEventID: testID(83).Hex(), AuxiliaryEventIDs: []string{testID(84).Hex()},
		ResultJSON: json.RawMessage(`{"ok":true}`),
	}
	stored, err = journal.SaveMutationReceipt(record.EventID, receipt, now.Add(4*time.Second))
	if err != nil || stored.MutationReceipt == nil {
		t.Fatalf("save receipt: record=%#v err=%v", stored, err)
	}
	receipt.ResultJSON[2] = 'X'
	stored.MutationReceipt.ResultJSON[2] = 'Y'
	pending, _ = journal.Pending()
	var receiptResult map[string]bool
	if json.Unmarshal(pending[0].MutationReceipt.ResultJSON, &receiptResult) != nil || !receiptResult["ok"] {
		t.Fatalf("receipt raw JSON was not cloned: %s", pending[0].MutationReceipt.ResultJSON)
	}

	progress.CheckpointQuorum = true
	stored, err = journal.AdvanceMutation(record.EventID, CommandMaterialized, CommandCheckpointQuorum, progress, now.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	progress.CompatibilityQuorum = true
	stored, err = journal.AdvanceMutation(record.EventID, CommandCheckpointQuorum, CommandCompatibilityQuorum, progress, now.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	progress.AuxiliaryQuorum = 1
	stored, err = journal.AdvanceMutation(record.EventID, CommandCompatibilityQuorum, CommandAuxiliaryQuorum, progress, now.Add(7*time.Second))
	if err != nil || stored.Phase != CommandAuxiliaryQuorum {
		t.Fatalf("auxiliary quorum: record=%#v err=%v", stored, err)
	}
	response := &gonostr.Event{ID: testID(85), Kind: 30078, Content: `{"result":"ok"}`}
	stored, err = journal.SaveResponse(record.EventID, response, response.Content, now.Add(8*time.Second))
	if err != nil || stored.Phase != CommandResponsePending {
		t.Fatalf("response pending: record=%#v err=%v", stored, err)
	}
	stored, err = journal.Complete(record.EventID, now.Add(9*time.Second))
	if err != nil || stored.Phase != CommandComplete || stored.CompletedAt.IsZero() {
		t.Fatalf("complete: record=%#v err=%v", stored, err)
	}
}

func TestCommandJournalGroupPersistsAndActivatesChildrenInOrder(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	journal := openTestJournal(t, filepath.Join(t.TempDir(), "commands.json"), time.Hour)
	record := beginBundleCommand(t, journal, now)
	first, second := testMutationBundle(), testMutationBundle()
	first.BundleID, first.TaskID = "bundle-replacement", "replacement"
	second.BundleID, second.TaskID = "bundle-old", "old"
	stored, err := journal.SaveBundleGroup(record.EventID, []*MutationBundle{first, second}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.MutationBundles) != 2 || stored.MutationBundle.BundleID != first.BundleID || stored.ActiveBundleIndex != 0 {
		t.Fatalf("initial group=%#v", stored)
	}
	advance := func(expected, next CommandPhase) {
		t.Helper()
		var err error
		stored, err = journal.AdvanceMutation(record.EventID, expected, next, stored.BundleProgress, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	advance(CommandBundlePrepared, CommandOperationsQuorum)
	advance(CommandOperationsQuorum, CommandMaterialized)
	if _, err := journal.SaveMutationReceipt(record.EventID, &MutationReceipt{BundleID: first.BundleID, TaskID: first.TaskID}, now); err != nil {
		t.Fatal(err)
	}
	advance(CommandMaterialized, CommandCheckpointQuorum)
	advance(CommandCheckpointQuorum, CommandCompatibilityQuorum)
	advance(CommandCompatibilityQuorum, CommandAuxiliaryQuorum)
	if stored.GroupComplete {
		t.Fatal("group completed before second child")
	}
	stored, err = journal.ActivateNextBundle(record.EventID, now)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ActiveBundleIndex != 1 || stored.MutationBundle.BundleID != second.BundleID || stored.Phase != CommandBundlePrepared || stored.MutationReceipt != nil {
		t.Fatalf("activated second=%#v", stored)
	}
	advance(CommandBundlePrepared, CommandOperationsQuorum)
	advance(CommandOperationsQuorum, CommandMaterialized)
	if _, err := journal.SaveMutationReceipt(record.EventID, &MutationReceipt{BundleID: second.BundleID, TaskID: second.TaskID}, now); err != nil {
		t.Fatal(err)
	}
	advance(CommandMaterialized, CommandCheckpointQuorum)
	advance(CommandCheckpointQuorum, CommandCompatibilityQuorum)
	advance(CommandCompatibilityQuorum, CommandAuxiliaryQuorum)
	if !stored.GroupComplete || len(stored.MutationReceipts) != 2 || stored.MutationReceipts[0].TaskID != first.TaskID || stored.MutationReceipts[1].TaskID != second.TaskID {
		t.Fatalf("completed group=%#v", stored)
	}
}

func TestCommandJournalV2InFlightMigratesToSingletonGroup(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "commands.json")
	bundle := testMutationBundle()
	fingerprint, err := mutationBundleFingerprint(bundle)
	if err != nil {
		t.Fatal(err)
	}
	disk := commandJournalDisk{Version: 2, Commands: []*CommandRecord{{EventID: "v2", Phase: CommandOperationsQuorum, MutationBundle: bundle, BundleFingerprint: fingerprint, BundleProgress: initialBundleProgress(bundle), ReceivedAt: now, UpdatedAt: now}}}
	raw, _ := json.Marshal(disk)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	journal, err := OpenCommandJournal(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := journal.Pending()
	if err != nil || len(pending) != 1 || len(pending[0].MutationBundles) != 1 || pending[0].MutationBundles[0].BundleID != bundle.BundleID {
		t.Fatalf("migrated pending=%#v err=%v", pending, err)
	}
}

func TestCommandJournalV3MigratesTaskResourceAndProjectionProofs(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "commands.json")
	bundle := testMutationBundle()
	bundle.ResourceKind, bundle.ResourceID = "", ""
	fingerprint, err := mutationBundleFingerprint(bundle)
	if err != nil {
		t.Fatal(err)
	}
	progress := initialBundleProgress(bundle)
	progress.CheckpointQuorum = true
	progress.ProjectionEventID, progress.ProjectionQuorum = "", false
	receipt := &MutationReceipt{BundleID: bundle.BundleID, Repository: bundle.Repository, TaskID: bundle.TaskID, CheckpointEventID: bundle.CheckpointEvent.ID.Hex()}
	disk := commandJournalDisk{Version: 3, Commands: []*CommandRecord{{
		EventID: "v3", Phase: CommandCheckpointQuorum, MutationBundle: bundle, BundleFingerprint: fingerprint,
		BundleProgress: progress, MutationReceipt: receipt, ReceivedAt: now, UpdatedAt: now,
	}}}
	raw, _ := json.Marshal(disk)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	journal, err := OpenCommandJournal(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := journal.Pending()
	if err != nil || len(pending) != 1 {
		t.Fatalf("migrated pending=%#v err=%v", pending, err)
	}
	record := pending[0]
	if record.MutationBundle.ResourceKind != ResourceKindTask || record.MutationBundle.ResourceID != bundle.TaskID ||
		record.BundleProgress.ProjectionEventID != bundle.CheckpointEvent.ID.Hex() || !record.BundleProgress.ProjectionQuorum ||
		record.MutationReceipt.ResourceKind != ResourceKindTask || record.MutationReceipt.ResourceID != bundle.TaskID ||
		record.MutationReceipt.ProjectionEventID != bundle.CheckpointEvent.ID.Hex() {
		t.Fatalf("v3 migration did not derive resource/projection fields: %#v", record)
	}
}

func TestCommandJournalBundleFingerprintConflict(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	journal := openTestJournal(t, filepath.Join(t.TempDir(), "commands.json"), time.Hour)
	record := beginBundleCommand(t, journal, now)
	bundle := testMutationBundle()
	if _, err := journal.SaveBundle(record.EventID, bundle, now); err != nil {
		t.Fatal(err)
	}
	changed := testMutationBundle()
	changed.Operations[0].Event.Content = "different signed bytes"
	_, err := journal.SaveBundle(record.EventID, changed, now)
	var conflict *BundleFingerprintConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected bundle fingerprint conflict, got %v", err)
	}
}

func TestCommandJournalV1MigrationAndInFlightRefusal(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name      string
		phase     CommandPhase
		wantError bool
	}{
		{name: "completed migrates", phase: CommandComplete},
		{name: "in flight refuses", phase: CommandResponsePending, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "commands.json")
			disk := commandJournalDisk{Version: 1, Commands: []*CommandRecord{{EventID: "legacy", Phase: tc.phase, ReceivedAt: now, UpdatedAt: now, CompletedAt: now}}}
			raw, err := json.Marshal(disk)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			journal, err := OpenCommandJournal(path, time.Hour)
			if tc.wantError {
				if !errors.Is(err, ErrLegacyInFlightJournal) {
					t.Fatalf("expected legacy in-flight refusal, got %v", err)
				}
				return
			}
			if err != nil || journal == nil {
				t.Fatalf("completed migration: journal=%#v err=%v", journal, err)
			}
			var migrated commandJournalDisk
			data, _ := os.ReadFile(path)
			if json.Unmarshal(data, &migrated) != nil || migrated.Version != commandJournalVersion || len(migrated.Commands) != 1 || migrated.Commands[0].Phase != CommandComplete {
				t.Fatalf("bad migrated journal: %s", data)
			}
		})
	}
}
