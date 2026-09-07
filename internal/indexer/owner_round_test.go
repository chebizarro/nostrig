package indexer

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// These are rule tests, not family tests. Every entity owner in this package
// shares one ingest shape -- resolve the generation, take the repository gate,
// fold a retained revision set, persist -- and the two defects they cover were
// present identically in every family that copied the shape. Asserting them per
// family would mean fixing the next family that is written by finding the bug
// again, so they are asserted once, over the package as a whole.

// ownerRoundAllowlist is the set of functions that may touch the repository gate
// directly. Everything else must obtain a generation and the gate together from
// the shared round, which is what makes the two impossible to order wrongly.
var ownerRoundAllowlist = map[string]struct{}{
	"ensureActiveGeneration":        {},
	"beginRepositoryRound":          {},
	"beginExclusiveRepositoryRound": {},
	"RebuildRepository":             {},
	// rebuildRepository is RebuildRepository's body, split out so the exported
	// entry point can wrap the whole rebuild in the per-repository containment
	// barrier. It owns the gate for the same reason its caller did.
	"rebuildRepository": {},
	// verifyRepository builds a throwaway generation to compare against the
	// active one and never activates anything, so it owns the gate on the same
	// terms a rebuild does.
	"verifyRepository": {},
}

// A generation read before the repository gate is a generation that may already
// have been replaced by the time the pass writes: a rebuild activating under the
// write lock between the two steps leaves the ingest folding into a generation
// no reader will consult, while reporting success. The ordering therefore cannot
// be left to each owner to get right.
func TestEveryOwnerTakesTheRepositoryGateThroughTheSharedRound(t *testing.T) {
	for name, function := range indexerPackageFunctions(t) {
		if _, allowed := ownerRoundAllowlist[functionName(name)]; allowed {
			continue
		}
		if callsFunction(function, "repositoryGate") {
			t.Errorf("%s acquires the repository gate directly; use beginRepositoryRound so the generation is resolved inside the gate", name)
		}
		if callsFunction(function, "ensureActiveGeneration") {
			t.Errorf("%s resolves a generation outside the shared round; use beginRepositoryRound", name)
		}
	}
}

// A fold does not classify only the event that triggered it: admitting one
// arrival can release, or invalidate, events classified rounds ago. An owner
// that persisted a bare disposition would record the arrival and leave its
// siblings misstated, so the persistence step takes a whole classification and
// every owner must produce or receive one.
func TestEveryOwnerPersistsAWholeClassification(t *testing.T) {
	for name, function := range indexerPackageFunctions(t) {
		if !callsFunction(function, "persistVerifiedInput") || functionName(name) == "persistVerifiedInput" {
			continue
		}
		if acceptsClassification(function) {
			continue
		}
		builds := callsFunction(function, "classifyIngest") ||
			callsFunction(function, "singleEventClassification")
		if !builds {
			t.Errorf("%s persists a verified input without building a classification; "+
				"use classifyIngest for a fold, or singleEventClassification for an owner that folds nothing", name)
		}
	}
}

func indexerPackageFunctions(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	set := token.NewFileSet()
	packages, err := parser.ParseDir(set, ".", func(info fs.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	functions := map[string]*ast.FuncDecl{}
	for _, pkg := range packages {
		for path, file := range pkg.Files {
			for _, declaration := range file.Decls {
				function, ok := declaration.(*ast.FuncDecl)
				if !ok {
					continue
				}
				functions[filepath.Base(path)+":"+function.Name.Name] = function
			}
		}
	}
	if len(functions) == 0 {
		t.Fatal("no indexer functions were parsed; the rule would pass vacuously")
	}
	return functions
}

func functionName(qualified string) string {
	_, name, _ := strings.Cut(qualified, ":")
	return name
}

func callsFunction(function *ast.FuncDecl, name string) bool {
	found := false
	ast.Inspect(function, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch target := call.Fun.(type) {
		case *ast.Ident:
			found = found || target.Name == name
		case *ast.SelectorExpr:
			found = found || target.Sel.Name == name
		}
		return !found
	})
	return found
}

func acceptsClassification(function *ast.FuncDecl) bool {
	if function.Type.Params == nil {
		return false
	}
	for _, field := range function.Type.Params.List {
		if identifier, ok := field.Type.(*ast.Ident); ok && identifier.Name == "ingestClassification" {
			return true
		}
	}
	return false
}

// ownerFamilyCase is one entity family reduced to the arrival order that
// exposes the defect: a revision that names a predecessor nobody has observed,
// and the predecessor that later releases it.
type ownerFamilyCase struct {
	name  string
	build func(t *testing.T) (idx *Indexer, store indexstore.Store, repository string, withheld, successor *gonostr.Event)
}

func ownerFamilyCases() []ownerFamilyCase {
	return []ownerFamilyCase{
		{
			name: "project",
			build: func(t *testing.T) (*Indexer, indexstore.Store, string, *gonostr.Event, *gonostr.Event) {
				scenario := newProjectScenario(t)
				root := scenario.signProject(t, scenario.project("", "Roadmap", 100), scenario.owner, scenario.at)
				successor := scenario.signProject(t, scenario.project(root.ID.Hex(), "Roadmap 2026", 200), scenario.owner, scenario.at.Add(time.Minute))
				idx, store := newProjectIndexer(t, filepath.Join(t.TempDir(), "project.db"))
				return idx, store, scenario.repository, root, successor
			},
		},
		{
			name: "cycle",
			build: func(t *testing.T) (*Indexer, indexstore.Store, string, *gonostr.Event, *gonostr.Event) {
				scenario := newCycleScenario(t)
				first := scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-01", 1, "2026-01-05", "2026-01-19", "", "", ""), scenario.owner, scenario.at)
				second := scenario.sign(t, scenario.cycle(t, scenario.ownerPub, "c-02", 2, "2026-01-21", "2026-02-04",
					scenario.coordinate(t, scenario.ownerPub, "c-01"), first.ID.Hex(), ""), scenario.owner, scenario.at.Add(time.Minute))
				idx, store := newCycleIndexer(t, filepath.Join(t.TempDir(), "cycle.db"))
				return idx, store, scenario.repository, first, second
			},
		},
		{
			name: "workflow configuration",
			build: func(t *testing.T) (*Indexer, indexstore.Store, string, *gonostr.Event, *gonostr.Event) {
				scenario := newWorkflowScenario(t)
				first := scenario.event(t, scenario.configuration(""), scenario.at)
				second := scenario.event(t, scenario.configuration(first.ID.Hex()), scenario.at.Add(time.Minute))
				idx, store := newWorkflowIndexer(t, filepath.Join(t.TempDir(), "workflow.db"))
				return idx, store, scenario.repository, first, second
			},
		},
		{
			name: "template",
			build: func(t *testing.T) (*Indexer, indexstore.Store, string, *gonostr.Event, *gonostr.Event) {
				scenario := newTemplateScenario(t)
				first := scenario.event(t, scenario.issue("", "Weekly report"), scenario.at)
				second := scenario.event(t, scenario.issue(first.ID.Hex(), "Weekly status report"), scenario.at.Add(time.Minute))
				idx, store := newTemplateIndexer(t, filepath.Join(t.TempDir(), "template.db"))
				return idx, store, scenario.repository, first, second
			},
		},
		{
			name: "saved view",
			build: func(t *testing.T) (*Indexer, indexstore.Store, string, *gonostr.Event, *gonostr.Event) {
				scenario := newSavedViewScenario(t)
				first := scenario.signView(t, scenario.view(t, scenario.ownerPub, protocol.ViewScopePersonal, "my-work", ""), scenario.owner, scenario.at)
				revised := scenario.view(t, scenario.ownerPub, protocol.ViewScopePersonal, "my-work", first.ID.Hex())
				revised.Name = "My work (revised)"
				second := scenario.signView(t, revised, scenario.owner, scenario.at.Add(time.Minute))
				idx, store := newSavedViewIndexer(t, filepath.Join(t.TempDir(), "view.db"))
				return idx, store, scenario.repository, first, second
			},
		},
	}
}

// A disposition is the index's own account of what it did with one signed
// event. Recording the successor as waiting for a parent it has since been
// given makes that account contradict the projection it is supposed to explain,
// and no family may be the one that still does it.
func TestArrivalReclassifiesTheEventsItReleasedInEveryFamily(t *testing.T) {
	ctx := context.Background()
	for _, family := range ownerFamilyCases() {
		t.Run(family.name, func(t *testing.T) {
			idx, store, repository, withheld, successor := family.build(t)
			result, err := idx.Ingest(ctx, SourceEnvelope{Event: successor})
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != IngestQuarantined || result.Reason != indexstore.ReasonMissingParent {
				t.Fatalf("orphan successor = %#v", result)
			}
			pending := persistedDisposition(t, store, repository, successor.ID.Hex())
			if pending.Disposition != indexstore.DispositionPendingParent {
				t.Fatalf("orphan successor disposition = %q, want pending_parent", pending.Disposition)
			}
			if pending.Reason != indexstore.ReasonMissingParent {
				t.Fatalf("orphan successor reason = %q, want missing_parent", pending.Reason)
			}

			if _, err := idx.Ingest(ctx, SourceEnvelope{Event: withheld}); err != nil {
				t.Fatal(err)
			}
			released := persistedDisposition(t, store, repository, successor.ID.Hex())
			if released.Disposition != indexstore.DispositionApplied {
				t.Fatalf("released successor is still recorded as %q; the arrival updated rows but not the earlier event's disposition",
					released.Disposition)
			}
			if released.Reason != "" {
				t.Fatalf("released successor still carries reason %q", released.Reason)
			}
			if parent := persistedDisposition(t, store, repository, withheld.ID.Hex()); parent.Disposition != indexstore.DispositionApplied {
				t.Fatalf("predecessor disposition = %q, want applied", parent.Disposition)
			}
		})
	}
}

// The released event's coverage gap is closed by the same pass, because a gap
// is an open question about one event and the question is answered whether the
// event or the evidence it waited for arrived last.
func TestReleasedEventsLeaveNoOpenGap(t *testing.T) {
	ctx := context.Background()
	for _, family := range ownerFamilyCases() {
		t.Run(family.name, func(t *testing.T) {
			idx, store, repository, withheld, successor := family.build(t)
			if _, err := idx.Ingest(ctx, SourceEnvelope{Event: successor}); err != nil {
				t.Fatal(err)
			}
			if _, err := idx.Ingest(ctx, SourceEnvelope{Event: withheld}); err != nil {
				t.Fatal(err)
			}
			var open []indexstore.CoverageGap
			if err := store.View(ctx, func(tx indexstore.ReadTx) error {
				var e error
				open, e = tx.OpenGaps(ctx, repository)
				return e
			}); err != nil {
				t.Fatal(err)
			}
			settled := map[string]struct{}{
				eventGapID(successor.ID.Hex(), "authorization"): {},
				eventGapID(successor.ID.Hex(), "pending"):       {},
				eventGapID(withheld.ID.Hex(), "authorization"):  {},
				eventGapID(withheld.ID.Hex(), "pending"):        {},
			}
			for _, gap := range open {
				if _, settledGap := settled[gap.ID]; settledGap {
					t.Fatalf("a settled event still has an open gap: %#v", gap)
				}
			}
		})
	}
}

// persistedDisposition reads what the index recorded about one event in the
// repository's active generation.
func persistedDisposition(t *testing.T, store indexstore.Store, repository, eventID string) indexstore.DispositionRecord {
	t.Helper()
	ctx := context.Background()
	var record indexstore.DispositionRecord
	var found bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		inputs, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, input := range inputs {
			if input.Event.EventID != eventID || input.Disposition == nil {
				continue
			}
			record, found = *input.Disposition, true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("no disposition was persisted for %s", eventID)
	}
	return record
}
