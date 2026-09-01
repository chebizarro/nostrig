package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestOfflineFormulaListAndCoordinateCook(t *testing.T) {
	database := filepath.Join(t.TempDir(), "index.db")
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest/test"
	formula, author := seedFormulaIndex(t, database, repository)
	cmd := newRootCmd()
	cmd.SetArgs([]string{"formula", "list", "--json", "--index-db", database, "--repo-addr", repository, "--formula-id", formula.FormulaID})
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope formulaListEnvelope
	if err := json.Unmarshal(output.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.formula-list.v1" || len(envelope.Formulas) != 1 || envelope.Formulas[0].Author != author {
		t.Fatalf("envelope=%#v", envelope)
	}
	d, err := protocol.EntityDValue(protocol.EntityFormula, repository, formula.FormulaID)
	if err != nil {
		t.Fatal(err)
	}
	coordinate := fmt.Sprintf("30910:%s:%s", author, d)
	out := filepath.Join(t.TempDir(), "proto.json")
	cmd = newRootCmd()
	cmd.SetArgs([]string{"molecule", "cook", coordinate, "--revision", formula.Revision, "--index-db", database, "--repo-addr", repository, "--out", out, "--json"})
	output.Reset()
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	cooked, err := decodeCookEnvelope(output.Bytes())
	if err != nil || cooked.Proto.FormulaRevision != formula.Revision {
		t.Fatalf("cooked=%#v err=%v", cooked, err)
	}
}

func seedFormulaIndex(t testing.TB, path, repository string) (protocol.FormulaV1, string) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	formula, err := protocol.CanonicalFormulaV1(protocol.FormulaV1{Schema: protocol.SchemaFormulaV1, FormulaID: "build", Name: "Build", Category: protocol.FormulaCategoryWork, Steps: []protocol.FormulaStepV1{{Key: "root", Title: "Root"}}}, repository)
	if err != nil {
		t.Fatal(err)
	}
	author := strings.Repeat("b", 64)
	generation := "generation"
	now := time.Unix(100, 0).UTC()
	err = store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("formula")), StartedAt: now}); err != nil {
			return err
		}
		record := indexstore.FormulaRecord{Key: indexstore.FormulaKey{Repository: repository, FormulaID: formula.FormulaID}, ProjectionGeneration: generation, Formula: formula, EventID: strings.Repeat("c", 64), Author: author, CreatedAt: 100, Completeness: indexstore.CompletenessComplete}
		if _, err := tx.ReplaceFormulaProjection(ctx, record, 0); err != nil {
			return err
		}
		coverage := indexstore.Coverage{Key: indexstore.CursorKey{Relay: "wss://offline", Repository: repository, Stream: indexstore.RelayStreamEntities, FilterDigest: indexstore.DigestBytes([]byte("filter"))}, NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete, ScanGeneration: "scan", ObservedAt: now}
		if err := tx.PutCoverage(ctx, coverage); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, repository, generation, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	return formula, author
}
