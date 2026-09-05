package developmentautomation

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
	"github.com/chebizarro/nostrig/internal/integrationsdk/conformance"
)

func materializedForgeFixture(t *testing.T, store *SQLiteStore) (ActionRecord, Observation) {
	t.Helper()
	at := time.Unix(10, 0).UTC()
	sha := strings.Repeat("a", 40)
	pr := &ForgePullRequest{Number: 12, Provider: "github", Title: "private title", Body: "private body", Merged: true, MergedAt: at, UpdatedAt: at}
	observation := landingObservation(t, "github-source", "primary", sha, at, pr, nil)
	action := testAction("magic:"+strings.Repeat("b", 64), observation.Reference.ExternalID)
	action.Source = observation.Reference
	action.Params = map[string]any{"task_id": "MANIFEST-42"}
	action.Method = "task/close"
	if _, _, err := store.PutObserved(context.Background(), action, at); err != nil {
		t.Fatal(err)
	}
	eventID := strings.Repeat("c", 64)
	if _, err := store.db.ExecContext(context.Background(), `UPDATE automation_actions SET state=?,materialized_event_id=?,resulting_operation_id=? WHERE action_key=?`, ActionMaterialized, eventID, eventID, action.ActionKey); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitObservationBatch(context.Background(), map[string]string{"github-source": "cursor"}, []Observation{observation}, at); err != nil {
		t.Fatal(err)
	}
	record, err := store.GetAction(context.Background(), action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	return record, observation
}

func TestForgeSideEffectsJournalRetryRestartAndNoRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "automation.sqlite")
	store, err := OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	action, _ := materializedForgeFixture(t, store)
	fake := &conformance.FakeForgeWriter{Err: errors.New("forbidden private response")}
	watcher := &Watcher{Store: store, ForgeWriters: []BoundForgeWriter{{Provider: "github", RepositoryBinding: "primary", Writer: fake}}}
	at := time.Unix(20, 0).UTC()
	if err := watcher.runForgeWrites(context.Background(), at); err != nil {
		t.Fatal(err)
	}
	writes, err := store.ForgeWrites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(writes) != 2 {
		t.Fatalf("writes=%d", len(writes))
	}
	for _, record := range writes {
		if record.State != ForgeWriteRetryable || record.Attempts != 1 || record.SafeError == nil || strings.Contains(record.SafeError.Message, "private") {
			t.Fatalf("failed record=%#v", record)
		}
	}
	manifest, err := store.GetAction(context.Background(), action.Action.ActionKey)
	if err != nil || manifest.State != ActionMaterialized || manifest.MaterializedEventID != action.MaterializedEventID {
		t.Fatalf("manifest action changed=%#v err=%v", manifest, err)
	}
	fake.Err = nil
	fake.Receipt = integrationsdk.ForgeWriteReceipt{ProviderID: "provider-1", ProviderRevision: "revision-1"}
	if err := watcher.runForgeWrites(context.Background(), at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	writes, err = store.ForgeWrites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range writes {
		if record.State != ForgeWriteApplied || record.Attempts != 2 || record.Receipt == nil {
			t.Fatalf("applied record=%#v", record)
		}
		var payload integrationsdk.ForgeWritePayload
		if json.Unmarshal(record.Write.Payload, &payload) != nil {
			t.Fatal("invalid payload")
		}
		raw := string(record.Write.Payload)
		if strings.Contains(raw, "private title") || strings.Contains(raw, "private body") || payload.TaskID != "MANIFEST-42" || payload.OperationID != action.MaterializedEventID {
			t.Fatalf("unsafe payload=%s", raw)
		}
		if record.Write.OriginMarker != integrationsdk.OriginMarker(action.Action.ActionKey) {
			t.Fatalf("marker=%q", record.Write.OriginMarker)
		}
	}
	calls := len(fake.Writes)
	if err := watcher.runForgeWrites(context.Background(), at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(fake.Writes) != calls {
		t.Fatal("applied writes repeated")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	restartFake := &conformance.FakeForgeWriter{Receipt: fake.Receipt}
	restart := &Watcher{Store: store, ForgeWriters: watcher.ForgeWriters}
	restart.ForgeWriters[0].Writer = restartFake
	if err := restart.runForgeWrites(context.Background(), at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(restartFake.Writes) != 0 {
		t.Fatal("restart duplicated applied write")
	}
}

func TestForgeWriteJournalRejectsKeyCollision(t *testing.T) {
	store, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	action, _ := materializedForgeFixture(t, store)
	payload, _ := json.Marshal(integrationsdk.ForgeWritePayload{Kind: integrationsdk.ForgeWriteStatus, TaskID: "MANIFEST-42", OperationID: action.MaterializedEventID, CommitSHA: strings.Repeat("a", 40), State: "success"})
	write := ForgeWrite{IdempotencyKey: action.Action.ActionKey, OriginMarker: integrationsdk.OriginMarker(action.Action.ActionKey), Payload: payload}
	record := ForgeWriteRecord{WriteKey: "forge-key", ManifestActionKey: action.Action.ActionKey, MaterializedEventID: action.MaterializedEventID, RepositoryBinding: "primary", Provider: "github", Kind: integrationsdk.ForgeWriteStatus, Write: write}
	if _, created, err := store.PutForgeWrite(context.Background(), record, time.Unix(20, 0)); err != nil || !created {
		t.Fatalf("created=%t err=%v", created, err)
	}
	record.Provider = "gitea"
	if _, _, err := store.PutForgeWrite(context.Background(), record, time.Unix(21, 0)); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("collision err=%v", err)
	}
}
