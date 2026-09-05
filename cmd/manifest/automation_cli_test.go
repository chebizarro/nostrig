package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutomationCLIRegistersOnlyRequestedCommands(t *testing.T) {
	root := newRootCmd()
	automation, _, err := root.Find([]string{"automation"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, child := range automation.Commands() {
		got[child.Name()] = true
	}
	for _, name := range []string{"validate-config", "status", "retry"} {
		if !got[name] {
			t.Fatalf("missing automation %s", name)
		}
	}
	for _, name := range []string{"run", "poll", "plan", "watch", "serve"} {
		if got[name] {
			t.Fatalf("unrequested automation %s registered", name)
		}
	}
}

func TestAutomationValidateConfigAndStatusAreLocalOnly(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "automation.yaml")
	dbPath := filepath.Join(dir, "automation.sqlite")
	config := `manifest_repository: repo
relays: [wss://relay.example]
coordinator: b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac
local_index_path: ` + filepath.Join(dir, "index.sqlite") + `
operational_db_path: ` + dbPath + `
automation_principal: b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac
grant_reference: grant
source_bindings: [{name: source, source: ci, reference: repo}]
rules: [{name: rule, source_binding: source, cli_operation: task-close, method: task/close}]
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"automation", "validate-config", "--config", configPath})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"valid":true`) {
		t.Fatalf("output=%s", out.String())
	}
	root = newRootCmd()
	root.SetArgs([]string{"automation", "status", "--config", configPath})
	if err := root.Execute(); err == nil {
		t.Fatal("status unexpectedly created a missing sidecar")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatal("status created operational database")
	}
}
