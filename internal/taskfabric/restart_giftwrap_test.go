package taskfabric

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// restartFixture is one coordinator identity, journal, and ledger across as
// many process lifetimes as a test needs. Each run is a separate Serve call
// against the same durable files, which is what a restart is.
type restartFixture struct {
	journalPath string
	ledger      *memoryLedger
	repository  string
	recipient   string
	// base is the coordinator's pinned clock and the instant every command
	// claims. Only the wraps around them move.
	base  int64
	inner map[string]*gonostr.Event
}

func newRestartFixture(t *testing.T) *restartFixture {
	t.Helper()
	return &restartFixture{
		journalPath: filepath.Join(t.TempDir(), "commands.json"),
		ledger:      &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}},
		repository:  "30617:owner:repo",
		recipient:   fmt.Sprintf("%064x", 1),
		base:        time.Now().UTC().Truncate(time.Second).Unix(),
		inner:       map[string]*gonostr.Event{},
	}
}

// wrap builds one command and the NIP-59 gift wrap that carries it. The
// command's own instant and its wrap's are supplied separately, because that is
// the whole shape of this transport: the caller stamps the command with its own
// clock, and NIP-59 requires the sender to randomize the wrap around it into
// the past, so a wrap published later routinely claims an earlier instant than
// one published before it.
func (f *restartFixture) wrap(t *testing.T, outerID byte, taskID string, issuedAt, wrappedAt int64) *gonostr.Event {
	t.Helper()
	command, err := nip34.BuildContextVMCommand("task/create", f.recipient,
		map[string]any{"task_id": taskID, "title": taskID, "repo_addr": f.repository}, time.Unix(issuedAt, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = testPubKey(1)
	command.ID = command.GetID()
	outer := &gonostr.Event{ID: testID(outerID), Kind: gonostr.Kind(cascadia.NIP59_GIFT_WRAP), CreatedAt: gonostr.Timestamp(wrappedAt)}
	f.inner[outer.ID.Hex()] = command
	return outer
}

func (f *restartFixture) options() ServeOptions {
	return ServeOptions{
		Relays:             []string{"wss://relay.example"},
		RepoAddrs:          []string{f.repository},
		Signer:             testServeSigner{},
		PubKey:             f.recipient,
		Authorization:      testAuthorization(),
		CommandJournalPath: f.journalPath,
		ledger:             f.ledger,
		verify:             func(*gonostr.Event) bool { return true },
		unwrap: func(_ context.Context, _ casnostr.Signer, outer *gonostr.Event) (*gonostr.Event, error) {
			if command, ok := f.inner[outer.ID.Hex()]; ok {
				return command, nil
			}
			return nil, fmt.Errorf("no command is wrapped in %s", outer.ID.Hex())
		},
		wrap: func(_ context.Context, _ casnostr.Signer, _ string, _ *gonostr.Event) (*gonostr.Event, error) {
			return &gonostr.Event{ID: testID(200), Kind: gonostr.Kind(cascadia.NIP59_GIFT_WRAP)}, nil
		},
		publishWrapped: func(context.Context, []string, *gonostr.Event) error { return nil },
		// A relay that answers and holds no stored commands. The fixture has to
		// say so explicitly: before nostrig-no7 an unset seam queried
		// wss://relay.example, which does not resolve, and that silent empty
		// result was indistinguishable from a relay that answered with nothing.
		// It no longer is, so a test that means "no stored history" states it.
		backfill: func(context.Context, []string, gonostr.Filter) ([]*gonostr.Event, error) { return nil, nil },
		now:      func() time.Time { return time.Unix(f.base, 0).UTC() },
	}
}

// closedChannel and idleChannel model the two subscriptions a run needs: one
// that delivers a finite history and then ends the run, and two that never
// deliver anything so the select cannot end the run early.
func deliverThenClose(events ...*gonostr.Event) <-chan gonostr.RelayEvent {
	ch := make(chan gonostr.RelayEvent, len(events))
	for _, event := range events {
		ch <- gonostr.RelayEvent{Event: *event}
	}
	close(ch)
	return ch
}

func idleChannel() <-chan gonostr.RelayEvent { return make(chan gonostr.RelayEvent) }

func (f *restartFixture) run(t *testing.T, opts ServeOptions, live ...*gonostr.Event) {
	t.Helper()
	opts.subscribe = func(_ context.Context, _ []string, filter gonostr.Filter) <-chan gonostr.RelayEvent {
		if len(filter.Kinds) == 1 && filter.Kinds[0] == gonostr.Kind(cascadia.NIP59_GIFT_WRAP) {
			return deliverThenClose(live...)
		}
		return idleChannel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := Serve(ctx, opts)
	if err == nil || (err.Error() != "subscription closed" && !errors.Is(err, context.Canceled)) {
		t.Fatalf("serve ended with %v, want the closed stored subscription", err)
	}
}

// A gift wrap's created_at is randomized into the past, so it is not a
// sequence. A coordinator that used it as one -- as a relay `since` and as a
// backfill high-water mark -- silently skipped every command whose wrap
// happened to be stamped before an already-processed one, which is roughly half
// of them, and the caller waited out its timeout on a command that was never
// run.
func TestRestartProcessesCommandsWrappedOutOfOrderExactlyOnce(t *testing.T) {
	fixture := newRestartFixture(t)
	base := fixture.base
	first := fixture.wrap(t, 40, "task-a", base-120, base-1*3600)
	// Issued after the first, wrapped nine hours before it.
	second := fixture.wrap(t, 41, "task-b", base-60, base-9*3600)

	fixture.run(t, fixture.options(), first)
	if _, ok := fixture.ledger.tasks["task-a"]; !ok {
		t.Fatal("the first command was never processed")
	}
	firstEventID := fixture.ledger.taskEventIDs["task-a"]

	// The restart. The relay still holds both wraps; the coordinator must fetch
	// far enough back to see the second and must not mistake its earlier
	// timestamp for "already processed".
	var since gonostr.Timestamp
	options := fixture.options()
	options.backfill = func(_ context.Context, _ []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
		since = filter.Since
		history := []*gonostr.Event{}
		for _, wrapped := range []*gonostr.Event{first, second} {
			if wrapped.CreatedAt >= filter.Since {
				history = append(history, wrapped)
			}
		}
		return history, nil
	}
	fixture.run(t, options)

	if since > gonostr.Timestamp(base-9*3600) {
		t.Fatalf("backfill since = %d excludes a wrap randomized to %d", since, base-9*3600)
	}
	if _, ok := fixture.ledger.tasks["task-b"]; !ok {
		t.Fatal("a command whose wrap predates an already-processed wrap was skipped across the restart")
	}
	if got := fixture.ledger.taskEventIDs["task-a"]; got != firstEventID {
		t.Fatalf("the already-processed command ran a second time: event %s became %s", firstEventID, got)
	}
}

// Widening the scan is not enough on its own. A relay may return more history
// than `since` asked for, and a resubscribe replays what it holds, so the
// coordinator must also stop deciding what it has handled from the randomized
// timestamp it happens to have seen the most recent of.
func TestRestartAdmitsRecoveredCommandsByIdentityNotByWrapTimestamp(t *testing.T) {
	fixture := newRestartFixture(t)
	base := fixture.base
	first := fixture.wrap(t, 42, "task-a", base-120, base-1*3600)
	second := fixture.wrap(t, 43, "task-b", base-60, base-9*3600)

	fixture.run(t, fixture.options(), first)
	firstEventID := fixture.ledger.taskEventIDs["task-a"]

	// A relay that ignores `since` entirely: the whole history comes back.
	answers := 0
	options := fixture.options()
	options.publishWrapped = func(context.Context, []string, *gonostr.Event) error {
		answers++
		return nil
	}
	options.backfill = func(context.Context, []string, gonostr.Filter) ([]*gonostr.Event, error) {
		return []*gonostr.Event{first, second}, nil
	}
	fixture.run(t, options)

	if _, ok := fixture.ledger.tasks["task-b"]; !ok {
		t.Fatal("a recovered command was skipped because its wrap was stamped before an already-processed one")
	}
	if got := fixture.ledger.taskEventIDs["task-a"]; got != firstEventID {
		t.Fatalf("the already-processed command ran a second time: event %s became %s", firstEventID, got)
	}
	// Exactly once is about execution, not about answering: a command the
	// journal already holds is answered again from its recorded response, which
	// is what makes re-scanning a wider window safe.
	if answers != 1 {
		t.Fatalf("the restart published %d responses, want one for the command it ran", answers)
	}
}

// The journal's memory has to outlast the history a restart re-scans, or the
// widened scan re-fetches commands it has already forgotten.
func TestCommandRetentionCoversTheGiftWrapScanWindow(t *testing.T) {
	journal, err := OpenCommandJournal(filepath.Join(t.TempDir(), "commands.json"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if journal.retention < giftWrapTimestampWindow {
		t.Fatalf("retention %s is shorter than the %s of history a restart re-scans",
			journal.retention, giftWrapTimestampWindow)
	}
}
