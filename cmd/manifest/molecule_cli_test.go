package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workspace"
)

func TestMoleculeCookCLIWritesVerifiedArtifact(t *testing.T) {
	root := t.TempDir()
	formulaPath := filepath.Join(root, "formula.json")
	if err := os.WriteFile(formulaPath, []byte(`{"schema":"manifest.formula.v1","formula_id":"cook","name":"Cook","category":"swarm","steps":[{"key":"one","title":"One"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(root, "output", "proto.json")
	output, err := runMoleculeCLI("molecule", "cook", formulaPath, "--json", "--out", artifact)
	if err != nil {
		t.Fatal(err)
	}
	var envelope moleculeCookEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.molecule-proto.v1" || envelope.ArtifactPath != artifact || envelope.Proto.ProtoDigest == "" {
		t.Fatalf("envelope=%#v", envelope)
	}
	body, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := formula.DecodeProto(body)
	if err != nil || decoded.ProtoDigest != envelope.Proto.ProtoDigest {
		t.Fatalf("proto=%#v err=%v", decoded, err)
	}
}

func TestMoleculeCookCLIDefaultsToWorkspaceProtoStore(t *testing.T) {
	root := t.TempDir()
	_, err := workspace.Initialize(root, workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: "30617:" + strings.Repeat("a", 64) + ":repo",
		Relays: []string{"wss://relay.example"}, IndexPath: workspace.DefaultIndexPath,
	}, workspace.InitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	formulaPath := filepath.Join(root, "formula.yaml")
	if err := os.WriteFile(formulaPath, []byte("schema: manifest.formula.v1\nformula_id: stored\nname: Stored\ncategory: work\nsteps: [{key: one, title: One}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := runMoleculeCLI("molecule", "cook", formulaPath, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var envelope moleculeCookEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(canonicalRoot, ".manifest", "protos", envelope.Proto.ProtoDigest+".json")
	if envelope.ArtifactPath != expected {
		t.Fatalf("artifact=%q want=%q", envelope.ArtifactPath, expected)
	}
	if _, err := os.Stat(expected); err != nil {
		t.Fatal(err)
	}
}

func TestMoleculePourDryRunUsesTypedMethodAndStableEnvelope(t *testing.T) {
	root := t.TempDir()
	proto := formula.ProtoV1{Schema: formula.SchemaProtoV1, FormulaID: "pour", FormulaRevision: strings.Repeat("a", 64), Category: protocol.FormulaCategoryWork,
		Provenance: []formula.RevisionProvenance{}, Variables: []protocol.FormulaVariableV1{}, Bindings: map[string]json.RawMessage{}, Steps: []protocol.FormulaStepV1{{Key: "one", Title: "One"}}, Dependencies: []protocol.FormulaDependencyV1{}}
	var err error
	proto.ProtoDigest, err = formula.ProtoDigest(proto)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "proto.json")
	if err := formula.WriteProtoAtomic(path, proto); err != nil {
		t.Fatal(err)
	}
	recipient := gonostr.Generate().Public().Hex()
	output, err := runMoleculeCLI("molecule", "pour", path, "--json", "--dry-run", "--recipient", recipient,
		"--repo-addr", "30617:"+recipient+":repo", "--instance-key", "instance", "--policy", "30910:"+recipient+":policy:repo:current", "--policy-event-id", strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.molecule-pour.v1" || !envelope.DryRun || envelope.Event == nil {
		t.Fatalf("envelope=%#v", envelope)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "molecule/pour" || request.Params["instance_key"] != "instance" || request.Params["mode"] != "persistent" {
		t.Fatalf("request=%#v", request)
	}
}

func TestMoleculeShowReadsIndexedRunOffline(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	repository := "30617:" + strings.Repeat("a", 64) + ":repo"
	run := protocol.MoleculeRunV1{Schema: protocol.SchemaMoleculeRunV1, Repository: repository, RunID: "run", InstanceKey: "instance", FormulaID: "formula", FormulaRevision: strings.Repeat("1", 64), ProtoDigest: strings.Repeat("2", 64), PlanDigest: strings.Repeat("3", 64), Category: protocol.FormulaCategoryWork, Mode: protocol.MoleculeModePersistent, Lifecycle: protocol.MoleculeLifecyclePreparing, LifecycleRevision: 1, CreatedAt: 1, RootTaskID: "run-root", Steps: []protocol.MoleculeStepBindingV1{{StepKey: "one", TaskID: "run-s-one", Queue: "work", TemplateID: "formula@revision/one"}}, Edges: []protocol.MoleculeEdgeBindingV1{}}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		generation := indexstore.GenerationRecord{Repository: repository, GenerationID: "generation", Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("generation"))}
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		if _, err := tx.ReplaceMoleculeRunProjection(ctx, indexstore.MoleculeRunRecord{Key: indexstore.MoleculeRunKey{Repository: repository, RunID: "run"}, ProjectionGeneration: "generation", Run: run, EventID: strings.Repeat("4", 64), Author: strings.Repeat("a", 64), EventCreatedAt: 2, Completeness: indexstore.CompletenessComplete}, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, repository, "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := runMoleculeCLI("molecule", "show", "instance", "--json", "--allow-incomplete", "--index-db", path, "--repo-addr", repository)
	if err != nil {
		t.Fatal(err)
	}
	var envelope moleculeShowEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.molecule-show.v1" || !envelope.Found || envelope.Run.Run.RunID != "run" || envelope.GenerationID != "generation" {
		t.Fatalf("show envelope=%#v", envelope)
	}
}

func TestMoleculeCookCoordinateFailsClosed(t *testing.T) {
	_, err := runMoleculeCLI("molecule", "cook", "30910:"+strings.Repeat("a", 64)+":formula", "--revision", strings.Repeat("b", 64), "--out", filepath.Join(t.TempDir(), "proto.json"))
	if commandErrorExitCode(err) != exitIncomplete {
		t.Fatalf("error=%v code=%d", err, commandErrorExitCode(err))
	}
}

func runMoleculeCLI(args ...string) (string, error) {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	return output.String(), err
}
