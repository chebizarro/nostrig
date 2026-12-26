package taskfabric

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
)

type blockedResponseSigner struct {
	testServeSigner
	started, timedOut, recovered chan struct{}
	startOnce, timeoutOnce       sync.Once
}

func (s *blockedResponseSigner) Encrypt(ctx context.Context, plaintext string, _ gonostr.PubKey) (string, error) {
	if strings.Contains(plaintext, "blocked-task") {
		s.startOnce.Do(func() { close(s.started) })
		select {
		case <-s.recovered:
		case <-ctx.Done():
			s.timeoutOnce.Do(func() { close(s.timedOut) })
			return "", ctx.Err()
		}
	}
	return plaintext, nil
}

func TestBlockedResponseDoesNotBlockMutationsAndIsRetried(t *testing.T) {
	f := newRestartFixture(t)
	first := f.wrap(t, 11, "blocked-task", f.base-10, f.base)
	second := f.wrap(t, 12, "later-task", f.base-5, f.base)
	opts := f.options()
	journal, err := OpenCommandJournal(f.journalPath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	signer := &blockedResponseSigner{started: make(chan struct{}), timedOut: make(chan struct{}), recovered: make(chan struct{})}
	published := make(chan string, 4)
	p := &commandProcessor{
		journal: journal,
		handler: &Handler{Ledger: f.ledger, Recipient: f.recipient, RepoAddrs: opts.RepoAddrs, ACL: opts.Authorization.Callers, ClosePolicy: opts.Authorization.ClosePolicy, Audit: NewJSONAuditSink(io.Discard)},
		signer:  signer, contextSigner: signer, unwrap: opts.unwrap, verify: opts.verify, now: opts.now,
		timeout:     500 * time.Millisecond,
		reportError: func(stage string, err error, _ *gonostr.Event) { t.Log(stage, err) },
		wrap: func(ctx context.Context, signer casnostr.Signer, _ string, ev *gonostr.Event) (*gonostr.Event, error) {
			content, err := signer.Encrypt(ctx, ev.Content, ev.PubKey)
			if err != nil {
				return nil, err
			}
			return &gonostr.Event{Content: content}, nil
		},
		publishWrapped: func(_ context.Context, _ []string, event *gonostr.Event) error {
			published <- event.Content
			return nil
		},
	}
	o := newServiceObserver(nil, 0, 0)
	o.progressTimeout = time.Minute
	for name := range o.checks {
		o.setCheck(name, true, "")
	}
	p.delivery = startResponseDelivery(ctx, p, o)
	defer func() { cancel(); p.delivery.wg.Wait() }()
	await := func(ch <-chan struct{}, label string) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", label)
		}
	}
	awaitInactive := func(key string) {
		t.Helper()
		p.delivery.mu.Lock()
		for p.delivery.active[key] {
			changed := p.delivery.changed
			p.delivery.mu.Unlock()
			await(changed, "delivery completion")
			p.delivery.mu.Lock()
		}
		p.delivery.mu.Unlock()
	}

	assertResponse := func(task string) {
		t.Helper()
		select {
		case got := <-published:
			if !strings.Contains(got, task) {
				t.Fatalf("expected response for %s, got %s", task, got)
			}
		case <-ctx.Done():
			t.Fatalf("no response for %s", task)
		}
	}
	assertReady := func(status int) {
		t.Helper()
		w := httptest.NewRecorder()
		o.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if w.Code != status {
			t.Fatalf("readiness: got %d, want %d: %s", w.Code, status, w.Body)
		}
	}

	assertReady(http.StatusOK)
	if err := p.Process(ctx, first); err != nil {
		t.Fatal(err)
	}
	await(signer.started, "blocked Encrypt")
	if err := p.Process(ctx, second); err != nil {
		t.Fatal(err)
	}
	assertResponse("later-task")
	awaitInactive(f.inner[second.ID.Hex()].ID.Hex())
	await(signer.timedOut, "Encrypt deadline")

	pending, err := journal.Pending()
	if err != nil {
		t.Fatal(err)
	}
	foundDraft := false
	for _, rec := range pending {
		if rec.Source.ID == first.ID && rec.Phase == CommandResponsePending && rec.Response == nil && rec.ResponseDraft != nil {
			foundDraft = true
		}
	}
	if !foundDraft {
		t.Fatal("blocked response was not kept as a durable draft")
	}
	firstRevision := f.ledger.taskRevision("blocked-task")
	if firstRevision == "" {
		t.Fatal("first mutation never committed")
	}
	if err := p.Replay(ctx, first); err != nil {
		t.Fatal(err)
	}

	// Advance the watchdog's observed time without scheduling a sleep.
	o.mu.Lock()
	o.lastProcessed.At = time.Now().Add(-2 * o.progressTimeout)
	o.pendingSince = o.lastProcessed.At
	o.mu.Unlock()
	assertReady(http.StatusServiceUnavailable)
	w := httptest.NewRecorder()
	o.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(w.Body.String(), "nostrig_command_progress_stalled 1\n") {
		t.Fatal("missing stall metric")
	}

	close(signer.recovered)
	assertResponse("blocked-task")
	awaitInactive(f.inner[first.ID.Hex()].ID.Hex())
	select {
	case duplicate := <-published:
		t.Fatalf("unexpected duplicate response: %s", duplicate)
	default:
	}
	assertReady(http.StatusOK)
	if got := f.ledger.taskRevision("blocked-task"); got != firstRevision {
		t.Fatalf("delivery retry changed the task revision: got %s, want %s", got, firstRevision)
	}
	if pending, err := journal.Pending(); err != nil || len(pending) != 0 {
		t.Fatalf("pending after recovery: %v, %v", pending, err)
	}
}
