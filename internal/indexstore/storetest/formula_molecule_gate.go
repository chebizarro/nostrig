package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func runFormulaMoleculeGateContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("formula-molecule-gate-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		repository := "30617:" + strings.Repeat("a", 64) + ":manifest/test"
		generation := "formula-generation"
		now := time.Unix(100, 0).UTC()
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("formula")), StartedAt: now}); err != nil {
				return err
			}
			formula, err := protocol.CanonicalFormulaV1(protocol.FormulaV1{Schema: protocol.SchemaFormulaV1, FormulaID: "build", Name: "Build", Category: protocol.FormulaCategoryWork, Steps: []protocol.FormulaStepV1{{Key: "root", Title: "Root"}}}, repository)
			if err != nil {
				return err
			}
			if _, err = tx.ReplaceFormulaProjection(ctx, indexstore.FormulaRecord{Key: indexstore.FormulaKey{Repository: repository, FormulaID: "build"}, ProjectionGeneration: generation, Formula: formula, EventID: strings.Repeat("1", 64), Author: strings.Repeat("b", 64), CreatedAt: 100, Completeness: indexstore.CompletenessComplete}, 0); err != nil {
				return err
			}
			expires := int64(99)
			run := protocol.MoleculeRunV1{Schema: protocol.SchemaMoleculeRunV1, Repository: repository, RunID: "run", InstanceKey: "instance", FormulaID: "build", FormulaRevision: formula.Revision, ProtoDigest: strings.Repeat("2", 64), PlanDigest: strings.Repeat("3", 64), Category: protocol.FormulaCategoryWork, Mode: protocol.MoleculeModeWisp, Lifecycle: protocol.MoleculeLifecyclePreparing, LifecycleRevision: 1, CreatedAt: 1, ExpiresAt: &expires, RootTaskID: "task", Steps: []protocol.MoleculeStepBindingV1{{StepKey: "root", TaskID: "task", Queue: "default", TemplateID: "template"}}, Edges: []protocol.MoleculeEdgeBindingV1{}}
			if _, err = tx.ReplaceMoleculeRunProjection(ctx, indexstore.MoleculeRunRecord{Key: indexstore.MoleculeRunKey{Repository: repository, RunID: "run"}, ProjectionGeneration: generation, Run: run, EventID: strings.Repeat("4", 64), Author: strings.Repeat("b", 64), EventCreatedAt: 2, Completeness: indexstore.CompletenessComplete}, 0); err != nil {
				return err
			}
			gate := indexstore.CanonicalGateStateRecord(indexstore.GateStateRecord{Key: indexstore.GateKey{Repository: repository, SourceTaskID: "task", GateID: "approval"}, ProjectionGeneration: generation, RunID: "run", Decision: protocol.GateDecisionApproved, WinnerEventID: strings.Repeat("5", 64), Frontier: []string{strings.Repeat("5", 64)}, ProofRevision: strings.Repeat("6", 64), Completeness: indexstore.CompletenessComplete, Responses: []indexstore.GateResponseEvent{}})
			_, err = tx.ReplaceGateStateProjection(ctx, gate, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			page, err := tx.ListFormulas(ctx, generation, indexstore.FormulaQuery{Repository: repository, Category: protocol.FormulaCategoryWork})
			if err != nil || len(page.Formulas) != 1 {
				t.Fatalf("formula page=%#v err=%v", page, err)
			}
			runs, err := tx.ListExpiredWisps(ctx, repository, generation, now)
			if err != nil || len(runs) != 1 {
				t.Fatalf("expired runs=%#v err=%v", runs, err)
			}
			gate, found, err := tx.GateState(ctx, indexstore.GateKey{Repository: repository, SourceTaskID: "task", GateID: "approval"}, generation)
			if err != nil || !found || gate.Decision != protocol.GateDecisionApproved {
				t.Fatalf("gate=%#v found=%v err=%v", gate, found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
