package liveacceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// These tests certify the harness itself.
//
// A live suite that failed would otherwise be ambiguous: nobody could tell
// whether the product broke or whether the infrastructure helper mis-reported
// readiness, leaked a key into an artifact, or shared an index between two
// workspaces that were supposed to be independent. Everything provable without
// Docker is proved here.

const testRepository = "30617:0000000000000000000000000000000000000000000000000000000000000001:live-harness"

// An actor's secret must reach a child process and nothing else.
func TestActorExposesItsSecretOnlyThroughTheProcessEnvironment(t *testing.T) {
	actor, err := NewActor("Netward")
	if err != nil {
		t.Fatal(err)
	}
	environment := actor.ProcessEnvironment()
	secret := environment[SignerEnv]
	if secret == "" {
		t.Fatal("the process environment must carry the signing key")
	}
	if secret == actor.PubKey {
		t.Fatal("the process environment must carry the secret, not the public key")
	}

	// Every route out of the value other than ProcessEnvironment is redacted.
	for name, rendered := range map[string]string{
		"%v":  fmt.Sprintf("%v", actor),
		"%s":  fmt.Sprintf("%s", actor),
		"%#v": fmt.Sprintf("%#v", actor),
	} {
		if strings.Contains(rendered, secret) {
			t.Errorf("%s rendering leaked the secret: %s", name, rendered)
		}
		if !strings.Contains(rendered, actor.PubKey) {
			t.Errorf("%s rendering must still identify the actor: %s", name, rendered)
		}
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secret) {
		t.Errorf("JSON encoding leaked the secret: %s", encoded)
	}

	// Mutating the returned map must not change the actor's identity.
	environment[SignerEnv] = "tampered"
	if actor.ProcessEnvironment()[SignerEnv] != secret {
		t.Error("the process environment must be a fresh copy each call")
	}

	if _, err := NewActor("  "); err == nil {
		t.Error("an unnamed actor must be refused")
	}
	other, err := NewActor("Stew")
	if err != nil {
		t.Fatal(err)
	}
	if other.PubKey == actor.PubKey {
		t.Error("actors must be generated per run, not shared")
	}
}

// Two workspaces in one set must be genuinely separate: separate roots,
// separate markers, and separate index files.
func TestWorkspaceSetCreatesIsolatedWorkspaces(t *testing.T) {
	set := newTestWorkspaceSet(t)
	ctx := context.Background()
	if err := set.CreateNamed(ctx, SourceWorkspace, testRepository); err != nil {
		t.Fatal(err)
	}
	if err := set.CreateNamed(ctx, DestinationWorkspace, testRepository); err != nil {
		t.Fatal(err)
	}

	source, destination := set.Source, set.Destination
	if source.Root == "" || destination.Root == "" {
		t.Fatalf("the well-known members must be populated: %#v %#v", source, destination)
	}
	if source.Root == destination.Root || source.IndexPath == destination.IndexPath {
		t.Fatalf("workspaces share storage: %s vs %s", source.IndexPath, destination.IndexPath)
	}
	for _, created := range []Workspace{source, destination} {
		marker, err := os.ReadFile(created.ConfigPath)
		if err != nil {
			t.Fatalf("%s marker: %v", created.Name, err)
		}
		var config struct {
			Schema         string   `json:"schema"`
			RepositoryAddr string   `json:"repository_addr"`
			Relays         []string `json:"relays"`
			IndexPath      string   `json:"index_path"`
		}
		if err := json.Unmarshal(marker, &config); err != nil {
			t.Fatalf("%s marker is not strict JSON: %v", created.Name, err)
		}
		if config.Schema != "manifest.workspace.v1" {
			t.Errorf("%s schema = %q", created.Name, config.Schema)
		}
		if len(config.Relays) == 0 {
			t.Errorf("%s marker declares no relay", created.Name)
		}
		if info, err := os.Stat(created.IndexPath); err != nil || info.Size() == 0 {
			t.Errorf("%s index was not initialized: %v", created.Name, err)
		}
		if env := created.Env(); env["MANIFEST_INDEX_DB"] != created.IndexPath ||
			env["MANIFEST_REPO_ADDR"] == "" {
			t.Errorf("%s environment = %#v", created.Name, env)
		}
	}

	if got := strings.Join(set.Names(), ","); got != "destination,source" {
		t.Errorf("names = %s, want destination,source", got)
	}
	if err := set.CreateNamed(ctx, SourceWorkspace, testRepository); err == nil {
		t.Error("creating the same workspace twice must be refused")
	}
	if err := set.CreateNamed(ctx, "Not An Identifier", testRepository); err == nil {
		t.Error("an unsafe workspace name must be refused")
	}
	if err := set.SyncUntilQualified(ctx, "never-created", 0, 0); err == nil {
		t.Error("syncing an uncreated workspace must be refused")
	}

	// The journal and outbox live outside every workspace, so a workspace
	// assertion can never accidentally depend on service evidence.
	for _, path := range []string{set.JournalPath, set.OutboxPath} {
		if strings.HasPrefix(path, source.Root) || strings.HasPrefix(path, destination.Root) {
			t.Errorf("service evidence %s lives inside a workspace", path)
		}
	}
}

// A workspace set needs relays: an index that could never be refreshed would
// silently produce an unqualified read the suite would misreport.
func TestWorkspaceSetRequiresARootAndRelays(t *testing.T) {
	if _, err := NewWorkspaceSet("", []string{"ws://127.0.0.1:1"}); err == nil {
		t.Error("an unrooted workspace set must be refused")
	}
	if _, err := NewWorkspaceSet(t.TempDir(), []string{"  "}); err == nil {
		t.Error("a workspace set without relays must be refused")
	}
}

// A qualifying refresh must be recorded as evidence and surface in the
// diagnostics, so a passing live run states what it proved rather than only
// that it passed.
//
// This exercises the loop's bookkeeping against an empty history, which is the
// part that belongs to the harness. It runs against a relay that is genuinely
// reachable and genuinely holds nothing, because since nostrig-no7 those are
// different facts: a refresh that never reached a relay now reports incomplete
// coverage with an open gap, so completeness is once again a claim about what
// was seen. The live suite still proves readiness with WaitRelay first, for a
// stronger reason than liveness -- a relay can accept a connection seconds
// before it will accept an event.
func TestSyncUntilQualifiedRecordsTheQualifyingEvidence(t *testing.T) {
	set := newTestWorkspaceSet(t)
	ctx := context.Background()
	if err := set.CreateNamed(ctx, SourceWorkspace, testRepository); err != nil {
		t.Fatal(err)
	}
	if _, recorded := set.Report(SourceWorkspace); recorded {
		t.Fatal("a workspace must hold no refresh evidence before it syncs")
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := set.SyncUntilQualified(bounded, SourceWorkspace, 0, 0); err != nil {
		t.Fatalf("sync: %v", err)
	}

	report, recorded := set.Report(SourceWorkspace)
	if !recorded {
		t.Fatal("a qualifying refresh must be retained as evidence")
	}
	if !qualified(report) {
		t.Fatalf("the retained report is not qualified: %#v", report.Coverage)
	}
	if report.Repository != set.Source.Repository || report.IndexPath != set.Source.IndexPath {
		t.Errorf("the report must describe the workspace it refreshed: %#v", report)
	}

	var source WorkspaceDiagnostic
	for _, diagnostic := range set.Diagnostics() {
		if diagnostic.Name == SourceWorkspace {
			source = diagnostic
		}
	}
	if !source.IndexPresent || source.CoverageState != string(indexstore.CompletenessComplete) ||
		source.OpenGaps != 0 || source.ActiveGeneration == "" {
		t.Errorf("diagnostics must report the qualifying evidence: %#v", source)
	}
	if _, recorded := set.Report(DestinationWorkspace); recorded {
		t.Error("evidence must be recorded per workspace")
	}
}

// A cancelled sync must fail, name the workspace, and record nothing.
func TestSyncUntilQualifiedReportsCancellationWithoutRecordingEvidence(t *testing.T) {
	set := newTestWorkspaceSet(t)
	if err := set.CreateNamed(context.Background(), SourceWorkspace, testRepository); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	err := set.SyncUntilQualified(cancelled, SourceWorkspace, 0, 0)
	if err == nil {
		t.Fatal("a cancelled sync must not report qualified coverage")
	}
	if !strings.Contains(err.Error(), SourceWorkspace) {
		t.Errorf("the failure must name the workspace: %v", err)
	}
	if _, recorded := set.Report(SourceWorkspace); recorded {
		t.Error("a cancelled refresh must not be recorded as evidence")
	}
}

// The supervisor must notice a service that died during startup and report
// that, rather than reporting a readiness timeout.
func TestWaitReadyReportsAServiceThatExitedFirst(t *testing.T) {
	addr, err := FreeLoopbackAddress()
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("authorization configuration is incomplete")
	service, err := startService(context.Background(), addr, func(context.Context) error { return failure })
	if err != nil {
		t.Fatal(err)
	}
	waitErr := service.WaitReady(context.Background())
	if waitErr == nil {
		t.Fatal("a service that exited must not be reported ready")
	}
	if !errors.Is(waitErr, failure) {
		t.Errorf("the readiness failure must carry the serve error: %v", waitErr)
	}
	if exited, err := service.Exited(); !exited || !errors.Is(err, failure) {
		t.Errorf("exited = %v, err = %v, want the cached serve error", exited, err)
	}
	if err := service.Close(context.Background()); err == nil {
		t.Error("closing a service that failed must report the failure")
	}
}

// Readiness, cancellation, and a repeated close are the three things a live
// test does to a service, so they are proved together.
func TestServiceBecomesReadyThenStopsIdempotently(t *testing.T) {
	addr, err := FreeLoopbackAddress()
	if err != nil {
		t.Fatal(err)
	}
	stopReady := serveReadiness(t, addr)
	defer stopReady()

	observed := make(chan struct{}, 1)
	service, err := startService(context.Background(), addr, func(ctx context.Context) error {
		<-ctx.Done()
		observed <- struct{}{}
		// Serve reports its own cancellation this way; the supervisor must
		// treat it as an ordinary shutdown rather than a failure.
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.WaitReady(context.Background()); err != nil {
		t.Fatalf("readiness: %v", err)
	}
	if service.Addr() != addr {
		t.Errorf("addr = %q, want %q", service.Addr(), addr)
	}
	if err := service.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("close must cancel the running service")
	}
	if err := service.Close(context.Background()); err != nil {
		t.Errorf("a repeated close must be a no-op, got %v", err)
	}
	if exited, _ := service.Exited(); !exited {
		t.Error("a closed service must report that it exited")
	}
}

// A service that never answers must fail on the caller's deadline.
func TestWaitReadyHonorsTheCallerDeadline(t *testing.T) {
	addr, err := FreeLoopbackAddress()
	if err != nil {
		t.Fatal(err)
	}
	service, err := startService(context.Background(), addr, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = service.Close(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	waitErr := service.WaitReady(ctx)
	if waitErr == nil || !errors.Is(waitErr, context.DeadlineExceeded) {
		t.Fatalf("readiness error = %v, want a deadline", waitErr)
	}
	if !strings.Contains(waitErr.Error(), addr) {
		t.Errorf("the failure must name the endpoint: %v", waitErr)
	}
}

func TestStartServiceRejectsAnIncompleteConfiguration(t *testing.T) {
	if _, err := startService(context.Background(), "", func(context.Context) error { return nil }); err == nil {
		t.Error("a service without a readiness address must be refused")
	}
	if _, err := startService(context.Background(), "127.0.0.1:1", nil); err == nil {
		t.Error("a service with nothing to run must be refused")
	}
}

func TestFreeLoopbackAddressIsUsableAndDistinct(t *testing.T) {
	first, err := FreeLoopbackAddress()
	if err != nil {
		t.Fatal(err)
	}
	second, err := FreeLoopbackAddress()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Errorf("two reservations returned the same address %s", first)
	}
	listener, err := net.Listen("tcp", first)
	if err != nil {
		t.Fatalf("the reserved address must be bindable: %v", err)
	}
	_ = listener.Close()
}

func TestWaitRelayRejectsAnIncompleteProbe(t *testing.T) {
	actor, err := NewActor("probe")
	if err != nil {
		t.Fatal(err)
	}
	if err := WaitRelay(context.Background(), "  ", actor.Signer); err == nil {
		t.Error("a relay probe without a URL must be refused")
	}
	if err := WaitRelay(context.Background(), "ws://127.0.0.1:1", nil); err == nil {
		t.Error("a relay probe without a signer must be refused")
	}
	if err := WaitRelays(context.Background(), nil, actor.Signer); err == nil {
		t.Error("an empty relay set must be refused")
	}
}

// A retained artifact is attached to a build, so it must be safe to publish.
func TestWriteDiagnosticsRedactsSecretsAndRemoteAddresses(t *testing.T) {
	actor, err := NewActor("Gus")
	if err != nil {
		t.Fatal(err)
	}
	secret := actor.ProcessEnvironment()[SignerEnv]
	path := filepath.Join(t.TempDir(), "nested", "diagnostics.json")

	environment := map[string]string{
		"MANIFEST_REPO_ADDR":         testRepository,
		"NOSTR_PRIVATE_KEY":          secret,
		"MANIFEST_SIGNER_BUNKER_URL": "bunker://relay?secret=abc",
		"MANIFEST_ACCEPTANCE_TIER":   "live",
	}
	if err := WriteDiagnostics(path, DiagnosticSnapshot{
		Scenario:        "live-relay-roundtrip",
		ServiceState:    "running",
		ReadyAddr:       "127.0.0.1:4400",
		Relays:          []string{"ws://127.0.0.1:10547", "wss://relay.example.test", "wss://user:pw@relay.example.test"},
		Actors:          Identities(actor),
		Workspaces:      []WorkspaceDiagnostic{{Name: "source", IndexPresent: true, CoverageState: "complete"}},
		JournalCommands: 7,
		OutboxEntries:   0,
		Environment:     environment,
		Notes:           []string{"relay-3 restarted mid-flow"},
	}); err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rendered := string(body)
	if strings.Contains(rendered, secret) {
		t.Error("diagnostics leaked the signing key")
	}
	if strings.Contains(rendered, "relay.example.test") {
		t.Error("diagnostics leaked a remote relay address")
	}
	if !strings.Contains(rendered, "ws://127.0.0.1:10547") {
		t.Error("a disposable loopback relay must stay readable")
	}
	if !strings.Contains(rendered, RedactedToken) {
		t.Error("diagnostics must record that values were withheld")
	}
	if !strings.Contains(rendered, actor.PubKey) || !strings.Contains(rendered, DiagnosticSchema) {
		t.Error("diagnostics must retain safe identifiers and the schema")
	}
	if !strings.Contains(rendered, `"journal_commands": 7`) {
		t.Errorf("diagnostics must record durable counts: %s", rendered)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("diagnostics mode = %v, want 0600", perm)
	}

	if got := RedactedNames(environment); strings.Join(got, ",") != "MANIFEST_SIGNER_BUNKER_URL,NOSTR_PRIVATE_KEY" {
		t.Errorf("redacted names = %v", got)
	}
	if err := WriteDiagnostics("", DiagnosticSnapshot{}); err == nil {
		t.Error("an unrooted diagnostics path must be refused")
	}
}

// Redaction is name-based and value-based, because a key in a safely named
// variable is still a key.
func TestRedactionCoversNamesAndValues(t *testing.T) {
	redacted := RedactEnvironment(map[string]string{
		"MANIFEST_REPO_ADDR": testRepository,
		"HARMLESS_LOOKING":   "nsec1qqqqqqqqqqqqqqqqqqqqqqqqqq",
		"CI":                 "true",
	})
	if redacted["MANIFEST_REPO_ADDR"] != testRepository || redacted["CI"] != "true" {
		t.Errorf("safe values must survive: %#v", redacted)
	}
	if redacted["HARMLESS_LOOKING"] != RedactedToken {
		t.Errorf("key material must be redacted whatever the name: %#v", redacted)
	}
	if RedactEnvironment(nil) != nil {
		t.Error("an empty environment must stay empty")
	}
	if got := RedactURL("not a url at all\x7f"); got != RedactedToken {
		t.Errorf("an unparseable URL = %q, want it redacted", got)
	}
}

// The write is refused outright rather than half-redacted, so an artifact that
// exists has been fully checked.
func TestWriteDiagnosticsRefusesKeyMaterialItCannotAttribute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diagnostics.json")
	err := WriteDiagnostics(path, DiagnosticSnapshot{
		ServiceState: "running",
		Notes:        []string{"connected via bunker://relay?secret=leaked"},
	})
	if err == nil {
		t.Fatal("key material in a free-text note must refuse the write")
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Error("a refused write must leave no artifact behind")
	}
}

func TestCountJSONArrayReadsDurableEvidence(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "commands.json")
	if err := os.WriteFile(journal,
		[]byte(`{"cursor":{"created_at":0},"commands":[{"event_id":"a"},{"event_id":"b"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if count, err := CountJSONArray(journal, "commands"); err != nil || count != 2 {
		t.Errorf("journal commands = %d, err = %v, want 2", count, err)
	}
	if count, err := CountJSONArray(journal, "outbox"); err != nil || count != 0 {
		t.Errorf("an absent field = %d, err = %v, want 0", count, err)
	}
	// A service that never wrote its outbox is itself a diagnostic, not an
	// error that should prevent the snapshot from being written.
	if count, err := CountJSONArray(filepath.Join(dir, "absent.json"), "commands"); err != nil || count != 0 {
		t.Errorf("a missing file = %d, err = %v, want 0", count, err)
	}
	outbox := filepath.Join(dir, "outbox.json")
	if err := os.WriteFile(outbox, []byte(`[{"id":"a"},{"id":"b"},{"id":"c"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if count, err := CountJSONArray(outbox, ""); err != nil || count != 3 {
		t.Errorf("outbox entries = %d, err = %v, want 3", count, err)
	}
	if _, err := CountJSONArray(journal, "cursor"); err == nil {
		t.Error("a field that is not an array must be reported")
	}
}

func newTestWorkspaceSet(t *testing.T) *WorkspaceSet {
	t.Helper()
	// A loopback relay that answers every query and holds nothing: a refresh
	// here can never reach real infrastructure, and a refresh that could not
	// reach anything would now correctly refuse to qualify itself.
	relay := fakerelay.Start(t, fakerelay.Script{})
	set, err := NewWorkspaceSet(filepath.Join(t.TempDir(), "run"), []string{relay.URL(), relay.URL(), " "})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close() })
	if got := set.Relays(); len(got) != 1 {
		t.Fatalf("relays = %v, want the deduplicated set", got)
	}
	return set
}

// serveReadiness stands in for the service's observability endpoint.
func serveReadiness(t *testing.T, addr string) func() {
	t.Helper()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close() }
}
