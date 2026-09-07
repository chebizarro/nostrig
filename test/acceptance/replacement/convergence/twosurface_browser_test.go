package convergence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The browser end of the two-surface scenario, driven from Go.
//
// The Go test owns the choreography because the scenario's content is an
// interleaving: the browser has to be holding a queued mutation at the same
// instant the CLI is holding one, and a browser suite run before or after a Go
// suite could only describe that, not do it. So the browser is a participant
// the Go test can step, over a control channel this file serves.
//
// # What is real here, precisely
//
//   - A real headless Chromium, launched by Playwright.
//   - The real web application modules, bundled from web/src by esbuild and
//     executed in the page. The mutation service, the queue, the registry
//     eligibility check, the NIP-59 envelope, the relay pool, the WebSocket and
//     the materializer are all the shipped ones; see browser/harness.ts.
//   - A real network partition: Playwright's offline mode is enforced by the
//     browser, so the page's WebSocket cannot be opened while it is set.
//
// # What is not
//
//   - The page is a harness page, not the shipped SPA shell. The routing, the
//     service worker and the UI are not exercised here; they are exercised by
//     the Playwright suite under web/e2e. This test is about the queue.
//   - The signing key reaches the page through a harness-installed NIP-07
//     provider rather than a browser extension. The provider is a real one --
//     real schnorr, real NIP-44 -- and the application still reaches it only
//     through connectNip07.

// browserToolchainEnv makes the browser tier's absence a decision rather than
// an accident. A machine without pnpm, without the web dependencies installed,
// or without a Playwright browser cannot run this tier; setting this variable
// to "skip" says so out loud, and anything else fails.
const browserToolchainEnv = "MANIFEST_CONVERGENCE_BROWSER"

// browserSurface is one running browser participant.
type browserSurface struct {
	t       *testing.T
	control *httptest.Server
	page    *httptest.Server
	cmd     *exec.Cmd

	mu       sync.Mutex
	phase    map[string]any
	reported chan map[string]any
	finished chan error
}

// startBrowserSurface bundles the harness, serves it, and launches the driver.
func startBrowserSurface(t *testing.T, relayURL string, config map[string]any) *browserSurface {
	t.Helper()
	root := repositoryRoot(t)
	dir := filepath.Join(root, "test", "acceptance", "replacement", "convergence", "browser")

	staging := t.TempDir()
	bundleBrowserHarness(t, root, dir, staging)

	surface := &browserSurface{
		t:        t,
		reported: make(chan map[string]any, 1),
		finished: make(chan error, 1),
	}
	surface.setPhase(map[string]any{"name": "wait"})

	surface.page = httptest.NewServer(http.FileServer(http.Dir(staging)))
	t.Cleanup(surface.page.Close)

	mux := http.NewServeMux()
	mux.HandleFunc("/phase", func(writer http.ResponseWriter, _ *http.Request) {
		surface.mu.Lock()
		phase := surface.phase
		surface.mu.Unlock()
		writer.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(writer).Encode(phase)
	})
	mux.HandleFunc("/report", func(writer http.ResponseWriter, request *http.Request) {
		var report map[string]any
		if err := json.NewDecoder(request.Body).Decode(&report); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		surface.setPhase(map[string]any{"name": "wait"})
		select {
		case surface.reported <- report:
		default:
		}
		writer.Header().Set("content-type", "application/json")
		_, _ = writer.Write([]byte(`{"ok":true}`))
	})
	surface.control = httptest.NewServer(mux)
	t.Cleanup(surface.control.Close)

	cmd := exec.Command("node", filepath.Join(dir, "driver.mjs"))
	cmd.Dir = filepath.Join(root, "web")
	cmd.Env = append(os.Environ(),
		"CONVERGENCE_CONTROL="+surface.control.URL,
		"CONVERGENCE_PAGE="+surface.page.URL+"/index.html",
		"CONVERGENCE_WEB_DIR="+filepath.Join(root, "web"),
	)
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	cmd.Stdout = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("launch the browser driver: %v", err)
	}
	surface.cmd = cmd
	go func() { surface.finished <- cmd.Wait() }()
	t.Cleanup(func() {
		surface.setPhase(map[string]any{"name": "done"})
		select {
		case <-surface.finished:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
		}
		if t.Failed() && stderr.Len() > 0 {
			t.Logf("browser driver output:\n%s", stderr.String())
		}
	})

	config["relay"] = relayURL
	surface.step("start", map[string]any{"config": config})
	return surface
}

func (b *browserSurface) setPhase(phase map[string]any) {
	b.mu.Lock()
	b.phase = phase
	b.mu.Unlock()
}

var browserSequence int

// step asks the page for one action and returns what it reported.
func (b *browserSurface) step(name string, fields map[string]any) map[string]any {
	b.t.Helper()
	browserSequence++
	phase := map[string]any{"name": name, "sequence": browserSequence}
	for key, value := range fields {
		phase[key] = value
	}
	b.setPhase(phase)
	select {
	case report := <-b.reported:
		if report["phase"] == "error" {
			b.t.Fatalf("the browser driver failed during %s: %v", name, report["result"])
		}
		result, _ := report["result"].(map[string]any)
		if result == nil {
			return map[string]any{"value": report["result"]}
		}
		return result
	case err := <-b.finished:
		b.t.Fatalf("the browser driver exited during %s: %v", name, err)
	case <-time.After(120 * time.Second):
		b.t.Fatalf("the browser did not answer phase %s", name)
	}
	return nil
}

// stepList is step for a phase whose result is a JSON array.
func (b *browserSurface) stepList(name string, fields map[string]any) []any {
	b.t.Helper()
	browserSequence++
	phase := map[string]any{"name": name, "sequence": browserSequence}
	for key, value := range fields {
		phase[key] = value
	}
	b.setPhase(phase)
	select {
	case report := <-b.reported:
		if report["phase"] == "error" {
			b.t.Fatalf("the browser driver failed during %s: %v", name, report["result"])
		}
		list, _ := report["result"].([]any)
		return list
	case err := <-b.finished:
		b.t.Fatalf("the browser driver exited during %s: %v", name, err)
	case <-time.After(120 * time.Second):
		b.t.Fatalf("the browser did not answer phase %s", name)
	}
	return nil
}

// bundleBrowserHarness compiles browser/harness.ts, with every module it
// imports out of web/src, into one ES module beside the page.
//
// esbuild is used rather than the application's vite build because the entry is
// this harness rather than the application. What matters for the proof is that
// the MODULES are the application's, and they are: the bundle is built from
// web/src by path, so a change to the queue changes this test.
func bundleBrowserHarness(t *testing.T, root, dir, staging string) {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "index.html"), source, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pnpm", "--dir", filepath.Join(root, "web"), "exec", "esbuild",
		filepath.Join(dir, "harness.ts"),
		"--bundle", "--format=esm", "--target=chrome120",
		"--outfile="+filepath.Join(staging, "harness.js"),
		"--log-level=warning",
	)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "NODE_PATH="+filepath.Join(root, "web", "node_modules"))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bundle the browser harness: %v\n%s", err, output)
	}
}

// requireBrowserToolchain decides whether this machine can run the browser tier.
//
// A skipped tier reported as a pass would be the worst outcome this item could
// produce, so the skip is never inferred: it happens only when the environment
// says so, and it says so loudly.
func requireBrowserToolchain(t *testing.T) {
	t.Helper()
	root := repositoryRoot(t)
	missing := []string{}
	if _, err := exec.LookPath("node"); err != nil {
		missing = append(missing, "node")
	}
	if _, err := exec.LookPath("pnpm"); err != nil {
		missing = append(missing, "pnpm")
	}
	if _, err := os.Stat(filepath.Join(root, "web", "node_modules", "@playwright", "test")); err != nil {
		missing = append(missing, "web/node_modules (@playwright/test): run make web-install")
	}
	if !playwrightBrowserInstalled() {
		missing = append(missing, "a Playwright chromium build: run pnpm --dir web exec playwright install chromium")
	}
	if len(missing) == 0 {
		return
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv(browserToolchainEnv)), "skip") {
		t.Skipf("SKIPPING THE BROWSER SURFACE: %s is set to skip and this machine is missing %s. "+
			"The conjunction this test exists to prove is NOT proven by this run.",
			browserToolchainEnv, strings.Join(missing, ", "))
	}
	t.Fatalf("the browser surface cannot run here: missing %s. "+
		"This test is the only place a browser and a Go process converge together, so it fails rather than "+
		"skips; set %s=skip to acknowledge an environment that deliberately cannot run it.",
		strings.Join(missing, ", "), browserToolchainEnv)
}

// playwrightBrowserInstalled reports whether a chromium build is in the cache
// Playwright would use.
func playwrightBrowserInstalled() bool {
	roots := []string{}
	if custom := strings.TrimSpace(os.Getenv("PLAYWRIGHT_BROWSERS_PATH")); custom != "" {
		roots = append(roots, custom)
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots,
			filepath.Join(home, "Library", "Caches", "ms-playwright"),
			filepath.Join(home, ".cache", "ms-playwright"),
		)
	}
	for _, dir := range roots {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "chromium") {
				return true
			}
		}
	}
	return false
}

var errNoBrowser = errors.New("no browser")

var _ = fmt.Sprintf
var _ = errNoBrowser
