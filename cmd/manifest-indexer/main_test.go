package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A service that starts while following no repository, or with a backend whose
// connection details are missing, is one an operator discovers is broken from a
// caller's error report. Each of these must be refused at load time.
func TestConfigRefusesIncoherentDeployments(t *testing.T) {
	base := Config{
		Repository: "30617:abc:manifest",
		Relays:     []string{"wss://relay.example"},
		Backend:    BackendSQLite,
		IndexPath:  "/tmp/index.db",
		HealthAddr: "127.0.0.1:0",
	}
	if err := base.validate(); err != nil {
		t.Fatalf("valid sqlite configuration rejected: %v", err)
	}

	for name, mutate := range map[string]func(*Config){
		"no repository":       func(c *Config) { c.Repository = "" },
		"no relays":           func(c *Config) { c.Relays = nil },
		"no health address":   func(c *Config) { c.HealthAddr = "" },
		"unknown backend":     func(c *Config) { c.Backend = "mysql" },
		"sqlite without path": func(c *Config) { c.IndexPath = "" },
		// A DSN alongside the SQLite backend means the operator believes they
		// configured PostgreSQL. Silently ignoring it would index into a local
		// file while they watch an empty hosted database.
		"sqlite with a dsn": func(c *Config) { c.DSN = "postgres://host/db" },
	} {
		candidate := base
		candidate.Relays = append([]string(nil), base.Relays...)
		mutate(&candidate)
		if err := candidate.validate(); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}

	postgres := Config{
		Repository: "30617:abc:manifest",
		Relays:     []string{"wss://relay.example"},
		Backend:    BackendPostgres,
		DSN:        "postgres://user:pw@host/db",
		HealthAddr: "127.0.0.1:0",
	}
	if err := postgres.validate(); err != nil {
		t.Fatalf("valid postgres configuration rejected: %v", err)
	}
	withPath := postgres
	withPath.IndexPath = "/tmp/index.db"
	if err := withPath.validate(); err == nil {
		t.Fatal("postgres backend accepted a sqlite index path")
	}
	withoutDSN := postgres
	withoutDSN.DSN = ""
	if err := withoutDSN.validate(); err == nil {
		t.Fatal("postgres backend accepted a missing dsn")
	}
}

// The descriptor reaches logs and the status surface, so it must never carry
// the DSN's password.
func TestRedactDSNDropsCredentials(t *testing.T) {
	redacted := redactDSN("postgres://indexer:hunter2@db.internal:5432/manifest?sslmode=require")
	if strings.Contains(redacted, "hunter2") || strings.Contains(redacted, "indexer") {
		t.Fatalf("redacted DSN leaked credentials: %q", redacted)
	}
	if !strings.Contains(redacted, "db.internal") {
		t.Fatalf("redacted DSN lost the host operators need: %q", redacted)
	}
	// Anything unparseable is replaced wholesale rather than echoed on the
	// assumption that it held no secret.
	if got := redactDSN("host=db user=indexer password=hunter2"); strings.Contains(got, "hunter2") {
		t.Fatalf("unparseable DSN was echoed: %q", got)
	}
}

// -check must not open the index or dial a relay: it answers whether the file
// is coherent, not whether the database is up right now.
func TestCheckOnlyDoesNotTouchTheIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "repository: 30617:abc:manifest\nrelays:\n  - wss://relay.example\nbackend: postgres\ndsn: postgres://user:pw@127.0.0.1:1/nope\nhealth_addr: 127.0.0.1:0\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	config, checkOnly, err := loadConfig([]string{"-config", path, "-check"})
	if err != nil {
		t.Fatal(err)
	}
	if !checkOnly {
		t.Fatal("-check did not request a configuration check")
	}
	if config.Backend != BackendPostgres {
		t.Fatalf("backend = %q", config.Backend)
	}
	if err := run([]string{"-config", path, "-check"}, os.Stderr); err != nil {
		t.Fatalf("-check against an unreachable database failed: %v", err)
	}
}

// The rendered configuration must not carry the DSN, because -check output is
// something operators paste into issues.
func TestCheckOutputOmitsTheDSN(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "repository: 30617:abc:manifest\nrelays:\n  - wss://relay.example\nbackend: postgres\ndsn: postgres://user:hunter2@host/db\nhealth_addr: 127.0.0.1:0\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	runErr := run([]string{"-config", path, "-check"}, os.Stderr)
	writer.Close()
	os.Stdout = stdout
	if runErr != nil {
		t.Fatal(runErr)
	}
	captured := make([]byte, 4096)
	n, _ := reader.Read(captured)
	if strings.Contains(string(captured[:n]), "hunter2") {
		t.Fatalf("-check output leaked the DSN: %s", captured[:n])
	}
}
