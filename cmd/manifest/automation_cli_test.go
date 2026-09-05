package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestAutomationACKResultUsesOperationIDsNotCompatibilityEventID(t *testing.T) {
	operation := strings.Repeat("a", 64)
	compatibility := strings.Repeat("b", 64)
	raw := json.RawMessage(`{"event_id":"` + compatibility + `","operation_id":"` + operation + `","operation_ids":["` + operation + `"]}`)
	got := automationResultOperationIDs(raw)
	if len(got) != 1 || got[0] != operation {
		t.Fatalf("operation IDs=%v", got)
	}
	if got := automationResultOperationIDs(json.RawMessage(`{"event_id":"` + compatibility + `"}`)); len(got) != 0 {
		t.Fatalf("compatibility event ID became an operation candidate: %v", got)
	}
	if got := automationResultOperationIDs(json.RawMessage(`{"comment_revision_id":"` + compatibility + `"}`)); len(got) != 1 || got[0] != compatibility {
		t.Fatalf("comment revision ID was not an operation candidate: %v", got)
	}
}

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
	for _, name := range []string{"validate-config", "status", "retry", "branch", "parse-directives", "run", "daemon"} {
		if !got[name] {
			t.Fatalf("missing automation %s", name)
		}
	}
	for _, name := range []string{"poll", "plan", "watch", "serve"} {
		if got[name] {
			t.Fatalf("unrequested automation %s registered", name)
		}
	}
}

func seedAutomationNamingIndex(t *testing.T, path string) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	frontier := []string{}
	state := protocol.TaskStateV3{ID: "task-alpha", Repository: "repo", Title: "Fix Parser", Aliases: []string{"mani-a1b2c3d4", "legacy-1"}, Metadata: map[string]string{protocol.DisplayAliasMetadataKey: "mani-a1b2c3d4"}}
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: "repo", ProtocolVersion: "v3", MaterializerVersion: "m1", Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier), Task: state})
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: indexstore.TaskKey{Repository: "repo", TaskID: state.ID}, ProjectionGeneration: "generation", CheckpointJSON: checkpoint, ReplayBasisJSON: json.RawMessage(`{"version":"v1"}`), Frontier: frontier, MaterializerCompleteness: indexstore.CompletenessComplete, ProtocolVersion: "v3", MaterializerVersion: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: "repo", GenerationID: "generation", Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("input")), StartedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, "repo", "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
}

func automationNamingConfig(t *testing.T, dir, indexPath string) string {
	t.Helper()
	path := filepath.Join(dir, "automation.yaml")
	body := `manifest_repository: repo
relays: [wss://relay.example]
coordinator: b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac
local_index_path: ` + indexPath + `
operational_db_path: ` + filepath.Join(dir, "automation.sqlite") + `
automation_principal: b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac
grant_reference: grant
source_bindings: [{name: source, source: ci, reference: repo}]
rules: [{name: rule, source_binding: source, cli_operation: task-close, method: task/close}]
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAutomationBranchAndParseDirectivesUseLocalProjection(t *testing.T) {
	dir := t.TempDir()
	indexPath := filepath.Join(dir, "index.sqlite")
	seedAutomationNamingIndex(t, indexPath)
	configPath := automationNamingConfig(t, dir, indexPath)

	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"automation", "branch", "task-alpha", "--config", configPath})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	want, err := developmentautomation.GenerateBranchName(developmentautomation.BranchNameInput{Repository: "repo", CanonicalTaskID: "task-alpha", Title: "Fix Parser", CertifiedDisplayAlias: "mani-a1b2c3d4"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != want {
		t.Fatalf("branch=%q want=%q", strings.TrimSpace(out.String()), want)
	}

	root = newRootCmd()
	out.Reset()
	root.SetOut(&out)
	root.SetIn(strings.NewReader("> Fixes mani-a1b2c3d4\n```\nFixes mani-a1b2c3d4\n```\nFixes legacy-1\nFixes mani-a1b2c3d4\n"))
	root.SetArgs([]string{"automation", "parse-directives", "--config", configPath})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	var directives []developmentautomation.MagicWordDirective
	if err := json.Unmarshal(out.Bytes(), &directives); err != nil {
		t.Fatal(err)
	}
	wantDirectives := []developmentautomation.MagicWordDirective{{Verb: developmentautomation.MagicFixes, Reference: "mani-a1b2c3d4", CanonicalTaskID: "task-alpha", ReferenceKind: developmentautomation.ReferenceCertified}}
	if body, wantBody := mustJSON(t, directives), mustJSON(t, wantDirectives); !bytes.Equal(body, wantBody) {
		t.Fatalf("directives=%s want=%s", body, wantBody)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestAutomationWatcherBuildsGitHubSource(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "github-token")
	if err := os.WriteFile(tokenFile, []byte("token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := developmentautomation.AutomationConfig{
		ManifestRepository: "repo", OperationalDBPath: filepath.Join(dir, "automation.sqlite"),
		RepositoryBindings: []developmentautomation.RepositoryBinding{{Name: "primary", ForgeOrigin: "https://api.github.com", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: "repo", TokenFile: tokenFile, WriteEnabled: true, DefaultBranch: "main", PollingInterval: "30s"}},
		SourceBindings:     []developmentautomation.SourceBinding{{Name: "github", Source: "github", Reference: "primary"}},
	}
	watcher, interval, err := automationWatcher(context.Background(), config, signingOptions{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Store.Close()
	if interval != 30*time.Second || len(watcher.Sources) != 1 {
		t.Fatalf("interval=%s sources=%d", interval, len(watcher.Sources))
	}
	if _, ok := watcher.Sources[0].Source.(*developmentautomation.GitHubSource); !ok {
		t.Fatalf("source=%T", watcher.Sources[0].Source)
	}
	if len(watcher.ForgeWriters) != 1 || watcher.ForgeWriters[0].Provider != "github" {
		t.Fatalf("writers=%#v", watcher.ForgeWriters)
	}
}

func TestAutomationWatcherBuildsGitLabSource(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "gitlab-token")
	if err := os.WriteFile(tokenFile, []byte("token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := developmentautomation.AutomationConfig{
		ManifestRepository: "repo", OperationalDBPath: filepath.Join(dir, "automation.sqlite"),
		RepositoryBindings: []developmentautomation.RepositoryBinding{{Name: "primary", ForgeOrigin: "https://gitlab.example.com", ForgeOwner: "owner", ForgeRepository: "repo", NIP34Coordinate: "repo", TokenFile: tokenFile, WriteEnabled: true, DefaultBranch: "main", PollingInterval: "30s"}},
		SourceBindings:     []developmentautomation.SourceBinding{{Name: "gitlab", Source: "gitlab", Reference: "primary"}},
	}
	watcher, interval, err := automationWatcher(context.Background(), config, signingOptions{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Store.Close()
	if interval != 30*time.Second || len(watcher.Sources) != 1 {
		t.Fatalf("interval=%s sources=%d", interval, len(watcher.Sources))
	}
	if _, ok := watcher.Sources[0].Source.(*developmentautomation.GitLabSource); !ok {
		t.Fatalf("source=%T", watcher.Sources[0].Source)
	}
	if len(watcher.ForgeWriters) != 1 || watcher.ForgeWriters[0].Provider != "gitlab" {
		t.Fatalf("writers=%#v", watcher.ForgeWriters)
	}
}

func TestAutomationValidateConfigAcceptsForgeExamples(t *testing.T) {
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"automation", "validate-config", "--config", "../../config/development-automation.example.yaml"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"valid":true`) {
		t.Fatalf("output=%s", out.String())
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
