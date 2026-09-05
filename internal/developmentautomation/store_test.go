package developmentautomation

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testAction(key, external string) PlannedAction {
	return PlannedAction{ActionKey: key, Source: SourceReference{Binding: "source", ExternalID: external, Revision: "1", Digest: "digest"}, CLIOperation: "task-close", Method: "task/close", Repository: "repo", ExpectedOperationID: "operation", GrantReference: "grant"}
}

func TestSQLiteMigrationReopenAndExactBytes(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "automation.sqlite")
	now := time.Unix(1700000000, 0).UTC()
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	action := testAction("action-1", "origin-1")
	if _, duplicate, err := store.PutObserved(ctx, action, now); err != nil || duplicate {
		t.Fatalf("PutObserved duplicate=%v err=%v", duplicate, err)
	}
	artifact := PreparedArtifact{InnerEventJSON: []byte("exact-inner"), GiftWrapEventJSON: []byte("exact-wrap"), RequestEventID: "request", PublishedEventID: "published", Recipient: "recipient", CorrelationID: "correlation"}
	if _, err := store.RecordSigned(ctx, action.ActionKey, artifact, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	record, err := store.GetAction(ctx, action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(record.Artifact.InnerEventJSON, artifact.InnerEventJSON) || !bytes.Equal(record.Artifact.GiftWrapEventJSON, artifact.GiftWrapEventJSON) {
		t.Fatal("signed artifacts changed across restart")
	}
}

func TestSQLiteDuplicateKeyAndTransactionAbort(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	first := testAction("action-1", "same-origin")
	if _, _, err := store.PutObserved(ctx, first, now); err != nil {
		t.Fatal(err)
	}
	changed := first
	changed.Method = "task/update"
	if _, _, err := store.PutObserved(ctx, changed, now); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("changed duplicate err=%v", err)
	}
	second := testAction("action-2", "same-origin")
	if _, _, err := store.PutObserved(ctx, second, now); err == nil {
		t.Fatal("duplicate origin unexpectedly committed")
	}
	if _, err := store.GetAction(ctx, second.ActionKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("aborted action exists: %v", err)
	}
}

func TestACKDoesNotMaterializeAndAmbiguousStaysPublished(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	action := testAction("action-1", "origin")
	if _, _, err := store.PutObserved(ctx, action, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordSigned(ctx, action.ActionKey, PreparedArtifact{InnerEventJSON: []byte("i"), GiftWrapEventJSON: []byte("w"), RequestEventID: "r", PublishedEventID: "p"}, now); err != nil {
		t.Fatal(err)
	}
	record, err := store.RecordSubmission(ctx, action.ActionKey, Submission{Ambiguous: true, Acknowledged: true, AckEventID: "ack"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionPublished || record.MaterializedEventID != "" {
		t.Fatalf("ACK state=%s materialized=%q", record.State, record.MaterializedEventID)
	}
	if _, err := store.MarkMaterialized(ctx, action.ActionKey, "wrong", now); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("wrong operation err=%v", err)
	}
	record, err = store.MarkMaterialized(ctx, action.ActionKey, action.ExpectedOperationID, now)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionMaterialized {
		t.Fatalf("state=%s", record.State)
	}
	record, err = store.RecordSubmission(ctx, action.ActionKey, Submission{Acknowledged: true, AckEventID: "late-ack"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionMaterialized || record.AckEventID != "late-ack" {
		t.Fatal("late ACK regressed or was not recorded")
	}
}

func TestSQLiteReadOnlyRequiresExistingAndDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	if _, err := OpenSQLiteReadOnly(ctx, path); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing read-only err=%v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("read-only open created the sidecar")
	}
	writer, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	writer.Close()
	reader, err := OpenSQLiteReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := reader.SetSourceCursor(ctx, "source", "cursor", time.Now()); err == nil {
		t.Fatal("read-only sidecar accepted a write")
	}
}

func TestSQLiteRefusesNewerAndCorruptFilesWithoutReplacing(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "newer.sqlite")
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, "PRAGMA user_version=999"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	if _, err := OpenSQLite(ctx, path); !errors.Is(err, ErrTooNew) {
		t.Fatalf("newer err=%v", err)
	}
	corrupt := filepath.Join(t.TempDir(), "corrupt.sqlite")
	original := []byte("not a sqlite database")
	if err := os.WriteFile(corrupt, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSQLite(ctx, corrupt); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("corrupt err=%v", err)
	}
	after, err := os.ReadFile(corrupt)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, original) {
		t.Fatal("corrupt file was replaced")
	}
}
