package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	graphqlapi "github.com/chebizarro/nostrig/internal/api/graphql"
)

func writeOwnerOnly(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(contents), 0o400); err != nil {
		t.Fatal(err)
	}
	return path
}

func baseArgs(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	secret := writeOwnerOnly(t, dir, "api.secret", strings.Repeat("k", 48))
	return []string{
		"-listen", "127.0.0.1:0",
		"-public-base-url", "https://api.example",
		"-index", filepath.Join(dir, "index.db"),
		"-secret-file", secret,
		"-repositories", "30617:" + strings.Repeat("a", 64) + ":manifest",
	}
}

// A configuration this service cannot serve safely is a startup failure. The
// alternative is a process that starts, reports itself healthy, and refuses
// every request for a reason no caller can act on.
func TestConfigurationRefusesWhatItCannotServe(t *testing.T) {
	for name, removed := range map[string]string{
		"no public base URL": "-public-base-url",
		"no index":           "-index",
		"no secret file":     "-secret-file",
		"no repositories":    "-repositories",
	} {
		t.Run(name, func(t *testing.T) {
			args := baseArgs(t)
			trimmed := make([]string, 0, len(args))
			for index := 0; index < len(args); index += 2 {
				if args[index] == removed {
					continue
				}
				trimmed = append(trimmed, args[index], args[index+1])
			}
			if _, _, err := loadConfig(trimmed); err == nil {
				t.Fatalf("a configuration with %s was accepted", name)
			}
		})
	}
	config, _, err := loadConfig(baseArgs(t))
	if err != nil {
		t.Fatalf("a complete configuration was refused: %v", err)
	}
	// A listen address has a loopback default: binding somewhere safe by
	// default is not the same as serving something unsafe by default, and every
	// value that decides who may read what is required above.
	if config.OperationalAddr == "" {
		t.Fatal("no operational listener was defaulted")
	}
}

// A repository allowlist is not a filter, it is the blast radius. A value that
// is not a repository coordinate would silently serve nothing while looking
// configured.
func TestConfigurationValidatesRepositoryCoordinates(t *testing.T) {
	args := append(baseArgs(t), "-repositories", "not-a-coordinate")
	if _, _, err := loadConfig(args); err == nil {
		t.Fatal("a non-coordinate repository was accepted")
	}
}

// The mutation surface is all-or-nothing: a service that could prepare a
// command but had nowhere to publish it would fail at the moment a caller
// depends on it.
func TestMutationSurfaceIsConfiguredWhole(t *testing.T) {
	recipient := strings.Repeat("b", 64)
	if _, _, err := loadConfig(append(baseArgs(t), "-recipient", recipient)); err == nil {
		t.Fatal("a coordinator with no relay was accepted")
	}
	config, _, err := loadConfig(append(baseArgs(t), "-recipient", recipient, "-relays", "wss://relay.example"))
	if err != nil {
		t.Fatalf("a complete mutation surface was refused: %v", err)
	}
	if config.Recipient != recipient || len(config.Relays) != 1 {
		t.Fatalf("configuration = %+v", config)
	}
}

// Production refuses a plaintext public origin: a signed request over http is a
// signed request anybody on the path can read and replay within its freshness
// window.
func TestProductionRefusesAPlaintextPublicOrigin(t *testing.T) {
	t.Setenv("MANIFEST_ENV", "production")
	args := baseArgs(t)
	for index := range args {
		if args[index] == "-public-base-url" {
			args[index+1] = "http://api.example"
		}
	}
	if _, _, err := loadConfig(args); err == nil {
		t.Fatal("production accepted a plaintext public origin")
	}
	for index := range args {
		if args[index] == "-public-base-url" {
			args[index+1] = "https://api.example"
		}
	}
	if _, _, err := loadConfig(args); err != nil {
		t.Fatalf("production refused an https origin: %v", err)
	}
}

// A secret readable beyond its owner is a secret shared with every process on
// the host, and an empty one is a provisioning step that failed silently.
func TestServiceRefusesUnsafeSecretFiles(t *testing.T) {
	dir := t.TempDir()
	permissive := filepath.Join(dir, "permissive.secret")
	if err := os.WriteFile(permissive, []byte(strings.Repeat("k", 48)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := graphqlapi.LoadSecretKeyringFile(permissive); err == nil {
		t.Fatal("a world-readable secret file was accepted")
	}
	empty := writeOwnerOnly(t, dir, "empty.secret", "   ")
	if _, err := graphqlapi.LoadSecretKeyringFile(empty); err == nil {
		t.Fatal("an empty secret file was accepted")
	}
	short := writeOwnerOnly(t, dir, "short.secret", "tooshort")
	if _, err := graphqlapi.LoadSecretKeyringFile(short); err == nil {
		t.Fatal("a forgeable short secret was accepted")
	}
}

// A broker file readable beyond its owner is refused for the same reason.
func TestBrokerFileMustBeOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "brokers.yaml")
	if err := os.WriteFile(path, []byte("[]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBrokers(path); err == nil {
		t.Fatal("a world-readable broker file was accepted")
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBrokers(path); err != nil {
		t.Fatalf("an owner-only broker file was refused: %v", err)
	}
}

// The environment configures the same fields as the flags, and flags win. A
// deployment that set both and got the environment would be one whose override
// silently did nothing.
func TestFlagsOverrideTheEnvironment(t *testing.T) {
	t.Setenv("MANIFEST_API_LISTEN", "127.0.0.1:9999")
	t.Setenv("MANIFEST_API_PUBLIC_BASE_URL", "https://from-env.example")
	config, _, err := loadConfig(baseArgs(t))
	if err != nil {
		t.Fatal(err)
	}
	if config.ListenAddr != "127.0.0.1:0" {
		t.Fatalf("listen address = %q, want the flag value", config.ListenAddr)
	}
	if config.PublicBaseURL != "https://api.example" {
		t.Fatalf("public base URL = %q, want the flag value", config.PublicBaseURL)
	}
}

// The check mode validates and prints without opening an index or connecting a
// signer, which is what an operator validating a unit file is asking for.
func TestCheckModeValidatesWithoutAssembling(t *testing.T) {
	_, check, err := loadConfig(append(baseArgs(t), "-check"))
	if err != nil {
		t.Fatal(err)
	}
	if !check {
		t.Fatal("-check did not select configuration validation")
	}
}

// Building against an index that does not exist is a startup failure, not a
// runtime surprise on the first request.
func TestBuildRefusesAMissingIndex(t *testing.T) {
	config, _, err := loadConfig(baseArgs(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Build(t.Context()); err == nil {
		t.Fatal("a missing index was accepted at startup")
	}
}
