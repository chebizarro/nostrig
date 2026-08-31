package main

import (
	"os"
	"path/filepath"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

func TestResolveWorkspaceFlagsUsesChangedFlagsOverExecutionTimeEnvironment(t *testing.T) {
	root := t.TempDir()
	configOwner, environmentOwner, flagOwner := gonostr.Generate().Public().Hex(), gonostr.Generate().Public().Hex(), gonostr.Generate().Public().Hex()
	config := workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: "30617:" + configOwner + ":config",
		Relays: []string{"wss://config.example"}, IndexPath: workspace.DefaultIndexPath,
	}
	if _, err := workspace.Initialize(root, config, workspace.InitOptions{}); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	t.Setenv("MANIFEST_REPO_ADDR", "30617:"+environmentOwner+":environment")
	t.Setenv("MANIFEST_RELAYS", "wss://environment.example")
	t.Setenv("MANIFEST_INDEX_DB", "relative/environment.db")

	values := workspaceFlagValues{}
	cmd := &cobra.Command{Use: "probe"}
	cmd.Flags().StringVar(&values.repositoryAddr, "repo-addr", "", "")
	cmd.Flags().StringSliceVar(&values.relays, "relay", nil, "")
	cmd.Flags().StringVar(&values.signerRef, "signer-ref", "", "")
	cmd.Flags().StringVar(&values.indexPath, "index-db", "", "")
	flagRepository := "30617:" + flagOwner + ":flag"
	if err := cmd.Flags().Parse([]string{"--repo-addr", flagRepository}); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveWorkspaceFlags(cmd, values, false)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.RepositoryAddr != flagRepository || resolved.Sources.RepositoryAddr != workspace.SourceFlag {
		t.Fatalf("repository=%q source=%q", resolved.RepositoryAddr, resolved.Sources.RepositoryAddr)
	}
	if len(resolved.Relays) != 1 || resolved.Relays[0] != "wss://environment.example" || resolved.Sources.Relays != workspace.SourceEnvironment {
		t.Fatalf("relays=%#v source=%q", resolved.Relays, resolved.Sources.Relays)
	}
	canonicalNested, _ := filepath.EvalSymlinks(nested)
	if resolved.IndexPath != filepath.Join(canonicalNested, "relative", "environment.db") || resolved.Sources.IndexPath != workspace.SourceEnvironment {
		t.Fatalf("index=%q source=%q", resolved.IndexPath, resolved.Sources.IndexPath)
	}
}
