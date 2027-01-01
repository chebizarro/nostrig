package deployreport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"git.sharegap.net/cascadia/cascadia-go/board"
)

const failedRun, fineRun = "01a2c895-bb86-7815-a0c6-93deb16be8ea", "01a2c6c8-40af-71b8-884e-ef586b00d67a"

// recordContent has the fields of a failed run as Bahia publishes it (keys as
// read from production on 2027-01-01; the failure is an object there).
const recordContent = `{"deleted":false,"deployment_unit_key":"bahia-relay","endpoint_ref":"edge-01-docker","exit_code":1,
	"phase":"health","failure":{"reason":"did not   become healthy\nbefore the deadline"},"metadata":{"env":"not copied"},
	"finished_at":"2027-01-01T09:18:00Z","status":"failed","worker_name":""}`

// relay stands in for Bahia's relay: it delivers its stored records, reports
// the end of them, delivers the live ones, and then closes the subscription.
type relay struct {
	stored, live []nostr.Event
	filter       nostr.Filter
}

var errClosed = errors.New("subscription closed")

func (s *relay) Follow(_ context.Context, filter nostr.Filter, handle func(nostr.Event) error, stored func() error) error {
	s.filter = filter
	for _, record := range s.stored {
		if err := handle(record); err != nil {
			return err
		}
	}
	if err := stored(); err != nil {
		return err
	}
	for _, record := range s.live {
		if err := handle(record); err != nil {
			return err
		}
	}
	return errClosed
}

// fleetBoard keeps what is published to it and answers queries by author and d.
type fleetBoard struct {
	tasks  []nostr.Event
	refuse bool
}

func (b *fleetBoard) Query(_ context.Context, filters []nostr.Filter) ([]nostr.Event, error) {
	var found []nostr.Event
	for _, task := range b.tasks {
		if filters[0].Matches(task) {
			found = append(found, task)
		}
	}
	return found, nil
}

func (b *fleetBoard) Publish(_ context.Context, task nostr.Event) (bool, error) {
	if b.refuse {
		return false, nil
	}
	b.tasks = append(b.tasks, task)
	return true, nil
}

type fixture struct {
	reporter *Reporter
	relay    *relay
	board    *fleetBoard
	bahia    nostr.SecretKey
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	own, bahia := nostr.Generate(), nostr.Generate()
	f := &fixture{relay: &relay{}, board: &fleetBoard{}, bahia: bahia}
	f.reporter = &Reporter{
		Source: f.relay, Board: f.board,
		Sign:       func(_ context.Context, e *nostr.Event) error { return e.Sign(own) },
		Self:       nostr.GetPublicKey(own),
		Deployer:   nostr.GetPublicKey(bahia),
		Checkpoint: filepath.Join(t.TempDir(), "position"),
		Now:        func() nostr.Timestamp { return 5000 },
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return f
}

func (f *fixture) record(t *testing.T, at nostr.Timestamp, run, status string) nostr.Event {
	t.Helper()
	e := nostr.Event{Kind: board.StateKind, CreatedAt: at, Tags: nostr.Tags{
		{"d", "deployment:run:" + run}, {"t", runTopic}, {"run", run}, {"status", status},
		{"intent", "0114fbe9-f8c6-434b-8be1-ad9b8957dd53"}, {"unit", "bahia-relay"},
	}, Content: recordContent}
	if err := e.Sign(f.bahia); err != nil {
		t.Fatal(err)
	}
	return e
}

func (f *fixture) position(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(f.reporter.Checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(body))
}

func TestAFailedRunBecomesOneOpsTaskAndASuccessfulOneNothing(t *testing.T) {
	f := newFixture(t)
	f.relay.live = []nostr.Event{
		f.record(t, 5010, fineRun, "succeeded"),
		f.record(t, 5020, failedRun, "running"),
		f.record(t, 5030, failedRun, "failed"),
		f.record(t, 5031, failedRun, "failed"), // Bahia republishes a run it touches again
	}
	if err := f.reporter.Run(context.Background()); !errors.Is(err, errClosed) {
		t.Fatalf("Run = %v, want the reason the relay gave", err)
	}
	if len(f.board.tasks) != 1 {
		t.Fatalf("board holds %d tasks, want one for the failed run", len(f.board.tasks))
	}
	task := f.board.tasks[0]
	if !board.IsTask(task) || !task.CheckID() || !task.VerifySignature() || task.PubKey != f.reporter.Self {
		t.Fatalf("not a board task signed by the reporter: %v", task)
	}
	got := board.TagValue(task, "d")
	if got != "deploy-01a2c895bb867815a0c693" {
		t.Fatalf("task id = %q", got)
	}
	// Relays index a tag value up to 100 bytes and the agents' board reader
	// takes no longer coordinate; one byte more and the task is not seen.
	if coordinate := fmt.Sprintf("%d:%s:%s", task.Kind, task.PubKey.Hex(), got); len(coordinate) > 100 {
		t.Fatalf("task coordinate is %d bytes, want at most 100: %s", len(coordinate), coordinate)
	}
	for _, want := range []string{"Deploy failed: bahia-relay (run 01a2c895)", "- unit: bahia-relay", "- run: " + failedRun,
		"- exit code: 1", "- phase: health", `- failure: {"reason":"did not become healthy\nbefore the deadline"}`,
		"- endpoint: edge-01-docker", "- finished: 2027-01-01T09:18:00Z", "NOT ALLOWED: any deploy"} {
		if !strings.Contains(task.Content, want) {
			t.Errorf("task text lacks %q:\n%s", want, task.Content)
		}
	}
	if strings.Contains(task.Content, "not copied") || strings.Contains(task.Content, "worker:") {
		t.Errorf("the task copies only the named facts, and no empty ones:\n%s", task.Content)
	}
	var labels []string
	for _, tag := range task.Tags {
		if tag[0] == "t" {
			labels = append(labels, tag[1])
		}
	}
	if strings.Join(labels, ",") != "role:ops,code-factory,deploy-failure" {
		t.Errorf("labels = %v", labels)
	}
	if f.relay.filter.Since != 5000 || f.relay.filter.Authors[0] != f.reporter.Deployer || f.relay.filter.Tags["t"][0] != runTopic {
		t.Errorf("a first start follows Bahia's runs from now on; filter = %+v", f.relay.filter)
	}
	if got := f.position(t); got != "5031" {
		t.Errorf("position = %s, want the newest record handled", got)
	}
}

// A release Bahia could not plan is recorded as a failed run with no unit
// (Bahia master of 2027-01-01). The task names the service from the failure
// and says nothing was deployed.
func TestARefusedDeploymentIsNamedByItsService(t *testing.T) {
	f := newFixture(t)
	refused := f.record(t, 5040, failedRun, "failed")
	refused.Tags = nostr.Tags{{"d", "deployment:run:" + failedRun}, {"t", runTopic}, {"run", failedRun},
		{"status", "failed"}, {"intent", "0114fbe9-f8c6-434b-8be1-ad9b8957dd53"}, {"unit", "default"}}
	refused.Content = `{"deleted":false,"exit_code":1,"phase":"desired_state","status":"failed","failure":{"code":"deployment_refused",
		"message":"build staging desired state: managed secret reference for \"API_TOKEN\" is not effective for this service and environment",
		"phase":"desired_state","service":"deploy-\nreporter","environment":"edge"}}`
	if err := refused.Sign(f.bahia); err != nil {
		t.Fatal(err)
	}
	f.relay.live = []nostr.Event{refused}
	if err := f.reporter.Run(context.Background()); !errors.Is(err, errClosed) {
		t.Fatalf("Run = %v", err)
	}
	if len(f.board.tasks) != 1 {
		t.Fatalf("board holds %d tasks, want one", len(f.board.tasks))
	}
	text := f.board.tasks[0].Content
	for _, want := range []string{"Deploy refused: deploy- reporter (run 01a2c895)\n", "so it deployed nothing", "- phase: desired_state",
		`API_TOKEN`, "- unit id: default"} {
		if !strings.Contains(text, want) {
			t.Errorf("task text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Deploy failed") {
		t.Errorf("a refusal is not called a deployment Bahia ran:\n%s", text)
	}
}

// Stored records come in no promised order. If the reporter recorded its
// position from the first of them and then stopped, a restart would skip the
// older failure it had not reached.
func TestThePositionMovesOnlyWhenAllStoredRecordsAreHandled(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(f.reporter.Checkpoint, []byte("4000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.relay.stored = []nostr.Event{f.record(t, 4500, fineRun, "succeeded"), f.record(t, 4100, failedRun, "failed")}
	f.board.refuse = true
	if err := f.reporter.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "did not take the task") {
		t.Fatalf("Run = %v, want the board's refusal", err)
	}
	if got := f.position(t); got != "4000" {
		t.Fatalf("position = %s after a failure among the stored records, want it unmoved", got)
	}

	f.board.refuse = false
	if err := f.reporter.Run(context.Background()); !errors.Is(err, errClosed) {
		t.Fatal(err)
	}
	if f.relay.filter.Since != 4000 {
		t.Errorf("resumed from %d, want the checkpoint", f.relay.filter.Since)
	}
	if len(f.board.tasks) != 1 || f.position(t) != "4500" {
		t.Fatalf("after the retry: %d tasks, position %s; want the one task and 4500", len(f.board.tasks), f.position(t))
	}

	// A restart replays from the position; the run already has its task.
	if err := f.reporter.Run(context.Background()); !errors.Is(err, errClosed) || len(f.board.tasks) != 1 {
		t.Fatalf("after a replay: %v, %d tasks; want still one", err, len(f.board.tasks))
	}
}

func TestARecordThatNamesNoRunIsNotReported(t *testing.T) {
	f := newFixture(t)
	f.relay.live = []nostr.Event{f.record(t, 5010, "not-a-run", "failed")}
	if err := f.reporter.Run(context.Background()); !errors.Is(err, errClosed) || len(f.board.tasks) != 0 {
		t.Fatalf("Run = %v with %d tasks; want none", err, len(f.board.tasks))
	}
}
