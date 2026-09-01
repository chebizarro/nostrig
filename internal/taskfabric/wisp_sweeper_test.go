package taskfabric

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type recordingWispBurner struct {
	runs     []string
	commands []string
}

func (b *recordingWispBurner) BurnExpiredWisp(_ context.Context, run indexstore.MoleculeRunRecord, commandID string) error {
	b.runs = append(b.runs, run.Run.RunID)
	b.commands = append(b.commands, commandID)
	return nil
}

func TestWispSweeperIsBoundedAndSchedulesDeterministicBurns(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "index.sqlite"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	repository := "30617:" + strings.Repeat("a", 64) + ":repo"
	generation := "generation"
	now := time.Unix(100, 0).UTC()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("wisps")), StartedAt: now}); err != nil {
			return err
		}
		for index, runID := range []string{"run-a", "run-b"} {
			expires := int64(90 + index)
			run := protocol.MoleculeRunV1{Schema: protocol.SchemaMoleculeRunV1, Repository: repository, RunID: runID, InstanceKey: runID,
				FormulaID: "formula", FormulaRevision: strings.Repeat("1", 64), ProtoDigest: strings.Repeat("2", 64), PlanDigest: strings.Repeat(string(rune('3'+index)), 64),
				Category: protocol.FormulaCategoryWork, Mode: protocol.MoleculeModeWisp, Lifecycle: protocol.MoleculeLifecyclePreparing, LifecycleRevision: 1,
				CreatedAt: 1, ExpiresAt: &expires, RootTaskID: runID + "-root", Steps: []protocol.MoleculeStepBindingV1{{StepKey: "step", TaskID: runID + "-task", Queue: "work", TemplateID: "formula@revision"}}, Edges: []protocol.MoleculeEdgeBindingV1{}}
			if _, err := tx.ReplaceMoleculeRunProjection(ctx, indexstore.MoleculeRunRecord{Key: indexstore.MoleculeRunKey{Repository: repository, RunID: runID}, ProjectionGeneration: generation, Run: run,
				EventID: strings.Repeat(string(rune('5'+index)), 64), Author: strings.Repeat("b", 64), EventCreatedAt: 2, Completeness: indexstore.CompletenessComplete}, 0); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, repository, generation, "")
	}); err != nil {
		t.Fatal(err)
	}
	burner := &recordingWispBurner{}
	sweeper := &WispSweeper{Store: store, Repositories: []string{repository}, Burner: burner, Limit: 1, Now: func() time.Time { return now }}
	processed, err := sweeper.Sweep(ctx)
	if err != nil || processed != 1 || len(burner.runs) != 1 || burner.runs[0] != "run-a" {
		t.Fatalf("first sweep processed=%d runs=%v err=%v", processed, burner.runs, err)
	}
	firstCommand := burner.commands[0]
	processed, err = sweeper.Sweep(ctx)
	if err != nil || processed != 1 || burner.commands[1] != firstCommand {
		t.Fatalf("repeated sweep processed=%d commands=%v err=%v", processed, burner.commands, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sweeper.Sweep(canceled); err == nil {
		t.Fatal("canceled sweep continued")
	}
}
