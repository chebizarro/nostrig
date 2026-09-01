package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/formula"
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
