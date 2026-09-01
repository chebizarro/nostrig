package indexer

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestFormulaIngestionCanonicalSelection(t *testing.T) {
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	auth := &testAuthorizer{result: allowAuthorization()}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	formula, err := protocol.CanonicalFormulaV1(protocol.FormulaV1{Schema: protocol.SchemaFormulaV1, FormulaID: "build", Name: "Build", Category: protocol.FormulaCategoryWork, Steps: []protocol.FormulaStepV1{{Key: "root", Title: "Root"}}}, testRepository)
	if err != nil {
		t.Fatal(err)
	}
	older, err := nip34.BuildFormulaEntityEvent(formula, testRepository, time.Unix(10, 0))
	if err != nil {
		t.Fatal(err)
	}
	newer, err := nip34.BuildFormulaEntityEvent(formula, testRepository, time.Unix(20, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err = older.Sign([32]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err = newer.Sign([32]byte{2}); err != nil {
		t.Fatal(err)
	}
	if _, err = idx.Ingest(ctx, SourceEnvelope{Event: newer}); err != nil {
		t.Fatal(err)
	}
	if _, err = idx.Ingest(ctx, SourceEnvelope{Event: older}); err != nil {
		t.Fatal(err)
	}
	record, found, err := idx.Formula(ctx, indexstore.FormulaKey{Repository: testRepository, FormulaID: "build"})
	if err != nil || !found || record.EventID != newer.ID.Hex() {
		t.Fatalf("record=%#v found=%v err=%v", record, found, err)
	}
}
