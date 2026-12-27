package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/workspace"
)

func TestInitCommandCreatesStrictIdempotentWorkspaceWithoutExposingSigner(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("MANIFEST_TEST_SIGNER_SECRET", "bunker://must-not-appear")
	owner := strings.Repeat("a", 64)
	args := []string{"init", "--repo-addr", "30617:" + owner + ":repo", "--relay", "wss://relay.example/", "--signer-ref", "env:MANIFEST_TEST_SIGNER_SECRET", "--index-db", ".manifest/index.db", "--json"}

	report := executeInitJSON(t, args)
	if report.Schema != "manifest.workspace-init.v1" || report.Status != "created" || !report.SignerConfigured {
		t.Fatalf("report=%#v", report)
	}
	if report.ConfigSchema != workspace.SchemaV1 || report.IndexSchema == 0 || report.SearchMode == "" {
		t.Fatalf("schema/search report=%#v", report)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if report.Root != canonicalRoot || report.ConfigPath != filepath.Join(canonicalRoot, ".manifest", "workspace.json") || report.IndexPath != filepath.Join(canonicalRoot, ".manifest", "index.db") {
		t.Fatalf("paths=%#v", report)
	}
	body, err := os.ReadFile(report.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte("bunker://must-not-appear")) {
		t.Fatalf("workspace config leaked resolved signer secret: %s", body)
	}
	config, err := workspace.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if config.SignerRef != "env:MANIFEST_TEST_SIGNER_SECRET" || config.Relays[0] != "wss://relay.example" {
		t.Fatalf("config=%#v", config)
	}

	report = executeInitJSON(t, args)
	if report.Status != "unchanged" {
		t.Fatalf("second init status=%q", report.Status)
	}
}

func TestInitCommandRejectsIndexOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	owner := strings.Repeat("a", 64)
	cmd := newRootCmd()
	cmd.SetArgs([]string{"init", "--repo-addr", "30617:" + owner + ":repo", "--relay", "wss://relay.example", "--index-db", filepath.Join(t.TempDir(), "outside.db")})
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	if err == nil || commandErrorExitCode(err) != exitUsage || !strings.Contains(err.Error(), "inside workspace") {
		t.Fatalf("error=%v code=%d output=%q", err, commandErrorExitCode(err), output.String())
	}
	if _, statErr := os.Stat(workspace.MarkerPath(root)); !os.IsNotExist(statErr) {
		t.Fatalf("marker unexpectedly exists: %v", statErr)
	}
}

func executeInitJSON(t *testing.T, args []string) workspaceInitReport {
	t.Helper()
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute %v: %v\n%s", args, err, output.String())
	}
	if strings.Contains(output.String(), "bunker://must-not-appear") {
		t.Fatalf("init output leaked signer secret: %s", output.String())
	}
	var report workspaceInitReport
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatalf("decode report %q: %v", output.String(), err)
	}
	return report
}
