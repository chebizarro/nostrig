package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"git.sharegap.net/cascadia/cascadia-go/board"
	"github.com/chebizarro/nostrig/internal/boardclient"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/coder/websocket"
)

func setBoardEnv(t *testing.T, relay string, owner, grant nostr.PubKey) {
	t.Helper()
	t.Setenv("MANIFEST_BOARD_RELAY_URL", relay)
	t.Setenv("MANIFEST_BOARD_OWNER_PUBKEY", owner.Hex())
	t.Setenv("MANIFEST_BOARD_GRANT_PUBKEY", grant.Hex())
	t.Setenv("MANIFEST_ENV", "development")
	t.Setenv("MANIFEST_SIGNER_BUNKER_URL", "")
}

func runBoardCLI(args ...string) (int, []byte, error) {
	cmd := newRootCmd()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(append([]string{"task", "--json"}, args...))
	err := cmd.Execute()
	return commandErrorExitCode(err), stdout.Bytes(), err
}

func TestBoardConfiguration(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	owner, grant := nostr.GetPublicKey(nostr.Generate()), nostr.GetPublicKey(nostr.Generate())
	for _, k := range []string{"BOARD_RELAY_URL", "BOARD_OWNER_PUBKEY", "BOARD_GRANT_PUBKEY"} {
		t.Setenv("MANIFEST_"+k, "")
	}
	cfg, err := resolveBoardConfig()
	if err != nil || cfg.relay != "" {
		t.Fatalf("unconfigured: %v %#v", err, cfg)
	}
	for _, k := range []string{"BOARD_RELAY_URL", "BOARD_OWNER_PUBKEY", "BOARD_GRANT_PUBKEY"} {
		if err := os.Unsetenv("MANIFEST_" + k); err != nil {
			t.Fatal(err)
		}
		t.Setenv("NOSTRIG_"+k, "")
		if err := os.Unsetenv("NOSTRIG_" + k); err != nil {
			t.Fatal(err)
		}
	}
	path := workspace.MarkerPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	err = workspace.EncodeConfig(f, workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: "30617:" + owner.Hex() + ":test",
		Relays: []string{"wss://legacy.example"}, IndexPath: "index.db",
		BoardRelayURL: "wss://board.example", BoardOwnerPubkey: owner.Hex(), BoardGrantPubkey: grant.Hex(),
	})
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = resolveBoardConfig()
	if err != nil || cfg.relay != "wss://board.example" || cfg.owner != owner || cfg.grant != grant {
		t.Fatalf("workspace: %#v %v", cfg, err)
	}
	t.Setenv("MANIFEST_BOARD_RELAY_URL", "wss://other.example")
	cfg, err = resolveBoardConfig()
	if err != nil || cfg.relay != "wss://other.example" {
		t.Fatalf("override: %#v %v", cfg, err)
	}
	t.Setenv("MANIFEST_BOARD_GRANT_PUBKEY", "")
	if _, err = resolveBoardConfig(); err == nil {
		t.Fatal("partial config silently accepted")
	}
}

func TestBoardReadBeforeEOSEIsIncomplete(t *testing.T) {
	t.Chdir(t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_, _, _ = c.Read(r.Context())
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`["CLOSED","board-1","restricted: test"]`))
	}))
	defer server.Close()
	key := nostr.Generate()
	t.Setenv("NOSTR_PRIVATE_KEY", key.Hex())
	setBoardEnv(t, "ws"+strings.TrimPrefix(server.URL, "http"), nostr.GetPublicKey(key), nostr.GetPublicKey(nostr.Generate()))
	code, _, err := runBoardCLI("ready")
	if code != 7 || !strings.Contains(fmt.Sprint(err), "restricted: test") {
		t.Fatalf("exit %d: %v", code, err)
	}
}

// startBoardRelay runs the real board relay binary named by
// MANIFEST_BOARD_TEST_RELAY on a free port until the test ends, points the
// board configuration at it and publishes the owner's role lists. Without the
// variable the test is skipped.
func startBoardRelay(t *testing.T, owner, grant nostr.SecretKey, roles map[string][]nostr.SecretKey) (context.Context, string) {
	t.Helper()
	bin := os.Getenv("MANIFEST_BOARD_TEST_RELAY")
	if bin == "" {
		t.Skip("set MANIFEST_BOARD_TEST_RELAY to the board relay binary")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	ownerPK, grantPK := nostr.GetPublicKey(owner), nostr.GetPublicKey(grant)
	secretPath := filepath.Join(dir, "relay.key")
	if err := os.WriteFile(secretPath, []byte(grant.Hex()), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	if port < 1024 || port == 10547 {
		t.Fatalf("invalid test port %d", port)
	}
	host := fmt.Sprintf("127.0.0.1:%d", port)
	relayURL := "ws://" + host
	metadata := filepath.Join(dir, "metadata.json")
	if err := os.WriteFile(metadata, []byte(`{"name":"Board integration","description":"Disposable test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	relay := exec.CommandContext(ctx, bin)
	relay.Dir = dir
	relay.Env = []string{
		"HOME=" + dir, "PATH=" + os.Getenv("PATH"), fmt.Sprintf("PORT=%d", port), "DB_PATH=" + filepath.Join(dir, "db"),
		"RELAY_POLICY_PATH=" + filepath.Join(dir, "policy.json"), "RELAY_METADATA=" + metadata, "METRICS_ENABLED=false",
		"CONFIG_IMPORT_ENV_SEED_AUTHORIZED_BY=" + ownerPK.Hex(), "NIP86_ADMIN_PUBKEYS=" + ownerPK.Hex(),
		"BOARD_ENABLED=true", "BOARD_OWNER_PUBKEY=" + ownerPK.Hex(), "BOARD_GRANT_SECRET_FILE=" + secretPath, "BOARD_GRANT_TTL=30s",
	}
	log, err := os.Create(filepath.Join(dir, "relay.log"))
	if err != nil {
		t.Fatal(err)
	}
	relay.Stdout, relay.Stderr = log, log
	if err := relay.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- relay.Wait() }()
	t.Cleanup(func() { _ = relay.Process.Kill(); <-done; _ = log.Close() })
	health := http.Client{Timeout: 250 * time.Millisecond}
	ready := time.NewTicker(25 * time.Millisecond)
	defer ready.Stop()
	for {
		resp, err := health.Get("http://" + host + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("relay startup failed: %v", err)
		case <-ctx.Done():
			t.Fatal("relay did not become healthy")
		case <-ready.C:
		}
	}
	setBoardEnv(t, relayURL, ownerPK, grantPK)
	seed, err := boardclient.Dial(ctx, relayURL, func(_ context.Context, e *nostr.Event) error { return e.Sign(owner) })
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close()
	for role, keys := range roles {
		e := nostr.Event{Kind: board.ListKind, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"d", board.RoleListID(role)}}}
		for _, k := range keys {
			e.Tags = append(e.Tags, nostr.Tag{"p", nostr.GetPublicKey(k).Hex()})
		}
		if err := e.Sign(owner); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.Publish(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, relayURL
}

func TestBoardRelayIntegration(t *testing.T) {
	owner, grant, w1, w2, stranger := nostr.Generate(), nostr.Generate(), nostr.Generate(), nostr.Generate(), nostr.Generate()
	ownerPK := nostr.GetPublicKey(owner)
	ctx, _ := startBoardRelay(t, owner, grant, map[string][]nostr.SecretKey{"worker": {w1, w2}, "ops": {owner}})

	// Run the real command entrypoint in isolated child processes so the race
	// uses independent signer environments and assertions see actual exit codes.
	invoke := func(key nostr.SecretKey, args ...string) (int, []byte, string) {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBoardCLIProcess$", "--")
		cmd.Args = append(cmd.Args, args...)
		cmd.Env = append(os.Environ(), "MANIFEST_BOARD_TEST_CHILD=1", "NOSTR_PRIVATE_KEY="+key.Hex())
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if err == nil {
			return 0, stdout.Bytes(), stderr.String()
		}
		if failed, ok := err.(*exec.ExitError); ok {
			return failed.ExitCode(), stdout.Bytes(), stderr.String()
		}
		return -1, stdout.Bytes(), err.Error()
	}
	expect := func(want int, key nostr.SecretKey, args ...string) []byte {
		t.Helper()
		code, out, reason := invoke(key, args...)
		if code != want {
			t.Fatalf("%v: exit %d want %d: %s", args, code, want, reason)
		}
		return out
	}
	ref := "30900:" + ownerPK.Hex() + ":race"
	expect(0, owner, "create", "--task-id", "race", "--title", "Race", "--label", "role:worker")
	expect(0, owner, "create", "--task-id", "ops-task", "--title", "Ops", "--label", "role:ops")
	for _, args := range [][]string{{"ready"}, {"ready", "--role", "worker"}} {
		raw := expect(0, w1, args...)
		var list taskListEnvelope
		if err := json.Unmarshal(raw, &list); err != nil || list.Count != 1 || len(list.Tasks) != 1 || list.Tasks[0].Coordinate != ref {
			t.Fatalf("%v: expected only worker task, got %s (%v)", args, raw, err)
		}
	}
	type claimResult struct {
		key    nostr.SecretKey
		code   int
		out    []byte
		reason string
	}
	results := make(chan claimResult, 2)
	start := make(chan struct{})
	for _, key := range []nostr.SecretKey{w1, w2} {
		go func() {
			<-start
			code, out, reason := invoke(key, "claim", "--task-id", ref)
			results <- claimResult{key, code, out, reason}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.code == 3 {
		a, b = b, a
	}
	if a.code != 0 || b.code != 3 {
		t.Fatalf("claim exits %d, %d: %s / %s", a.code, b.code, a.reason, b.reason)
	}
	var receipt struct {
		Result struct {
			Grant   string          `json:"grant_event_id"`
			Expires nostr.Timestamp `json:"expires_at"`
		} `json:"result"`
	}
	if err := json.Unmarshal(a.out, &receipt); err != nil || receipt.Result.Grant == "" || receipt.Result.Expires <= nostr.Now() {
		t.Fatalf("missing winning grant receipt: %s (%v)", a.out, err)
	}
	expect(0, a.key, "escalate", ref, "--reason", "triage requested")
	out := expect(0, a.key, "get", "--task-id", "race")
	var view taskEnvelope
	if err := json.Unmarshal(out, &view); err != nil || view.Task.Task == nil || view.Task.Task.Assignee != nostr.GetPublicKey(a.key).Hex() ||
		len(view.Task.Task.Comments) != 1 {
		t.Fatalf("unexpected claimed task: %s (%v)", out, err)
	}
	expect(0, a.key, "close", "--task-id", ref)
	out = expect(0, a.key, "get", ref)
	if err := json.Unmarshal(out, &view); err != nil || view.Task.Task.Status != "closed" {
		t.Fatalf("unexpected close: %s (%v)", out, err)
	}
	code, _, reason := invoke(stranger, "create", "--task-id", "stranger", "--title", "Rejected")
	if code != 6 || !strings.Contains(reason, "restricted:") {
		t.Fatalf("stranger: exit %d: %s", code, reason)
	}
	expect(4, w1, "get", "does-not-exist")
}

func TestBoardCLIProcess(t *testing.T) {
	if os.Getenv("MANIFEST_BOARD_TEST_CHILD") != "1" {
		t.Skip("integration subprocess only")
	}
	args := os.Args[slicesIndex("--")+1:]
	code, out, err := runBoardCLI(args...)
	_, _ = os.Stdout.Write(out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func slicesIndex(s string) int {
	for i, v := range os.Args {
		if v == s {
			return i
		}
	}
	panic("missing argument separator")
}
