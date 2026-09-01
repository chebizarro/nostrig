package taskfabric

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/dependency"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// A coordinator refuses every dependency mutation until it is given the strict
// policy of the repository the edge belongs to. That refusal is correct, and it
// was also the only configuration the binary could be given: nothing wired a
// policy into serve, so no deployment could accept an edge at all.

func writeDependencyPolicy(t *testing.T, dir, repository string) string {
	t.Helper()
	body, err := json.Marshal(dependency.CompatibilityPolicyV1(repository))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.ReplaceAll(repository, ":", "_")+".json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDependencyPoliciesBindToTheRepositoriesTheyName(t *testing.T) {
	dir := t.TempDir()
	served := nip34.RepoAddress(strings.Repeat("a", 64), "served")
	other := nip34.RepoAddress(strings.Repeat("b", 64), "other")
	provider, err := loadDependencyPolicies([]string{writeDependencyPolicy(t, dir, served)}, []string{served})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := provider.ResolveDependencyPolicy(context.Background(), served)
	if err != nil || policy.Repository != served {
		t.Fatalf("policy = %#v err = %v", policy, err)
	}
	// A repository with no configured policy resolves to an error, never to a
	// permissive default: an edge admitted under an invented policy would be
	// one no reviewed rule allowed.
	if _, err := provider.ResolveDependencyPolicy(context.Background(), other); err == nil ||
		!strings.Contains(err.Error(), "no dependency policy is configured") {
		t.Fatalf("an unconfigured repository resolved a policy: %v", err)
	}
}

func TestDependencyPolicyLoadingRefusesUnservedAndDuplicateRepositories(t *testing.T) {
	dir := t.TempDir()
	served := nip34.RepoAddress(strings.Repeat("a", 64), "served")
	stranger := nip34.RepoAddress(strings.Repeat("b", 64), "stranger")
	if _, err := loadDependencyPolicies([]string{writeDependencyPolicy(t, dir, stranger)}, []string{served}); err == nil ||
		!strings.Contains(err.Error(), "does not serve") {
		t.Fatalf("a policy for an unserved repository was loaded: %v", err)
	}
	first := writeDependencyPolicy(t, dir, served)
	second := filepath.Join(dir, "duplicate.json")
	body, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDependencyPolicies([]string{first, second}, []string{served}); err == nil ||
		!strings.Contains(err.Error(), "duplicates repository") {
		t.Fatalf("two policies for one repository were loaded: %v", err)
	}
	if _, err := loadDependencyPolicies([]string{filepath.Join(dir, "absent.json")}, []string{served}); err == nil {
		t.Fatal("a missing policy document was accepted")
	}
}

// A coordinator given policies but no indexed projection could load rules it
// could never apply, so it refuses to start rather than refusing every edge at
// run time.
func TestServeRefusesDependencyPoliciesWithoutAnIndexedProjection(t *testing.T) {
	repository := "30617:owner:repo"
	err := Serve(context.Background(), ServeOptions{
		Relays: []string{"wss://relay.example"}, RepoAddrs: []string{repository},
		Signer: testServeSigner{}, PubKey: testPubKey(1).Hex(), Authorization: testAuthorization(),
		DependencyPolicyPaths: []string{filepath.Join(t.TempDir(), "policy.json")},
	})
	if err == nil || !strings.Contains(err.Error(), "indexed projection database") {
		t.Fatalf("serve started with unusable dependency policies: %v", err)
	}
}
