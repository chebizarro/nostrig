package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// triageAcceptFixture is the create fixture with an intake to accept.
type triageAcceptFixture struct {
	*dualWriteCreateFixture
	callerKey   gonostr.SecretKey
	submitter   string
	coordinate  string
	intakeEvent string
	policy      string
	policyEvent string
	state       *stubIntakeState
}

func newTriageAcceptFixture(t *testing.T) *triageAcceptFixture {
	t.Helper()
	base := newDualWriteCreateFixture(t)
	// The caller must be a real key: the acceptance is a signed event, and the
	// command signer has to equal its author.
	callerKey := gonostr.Generate()
	base.caller = callerKey.Public()
	base.handler.ACL = map[string]CallerPolicy{
		base.caller.Hex(): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
	}
	f := &triageAcceptFixture{
		dualWriteCreateFixture: base, callerKey: callerKey,
		submitter:   gonostr.Generate().Public().Hex(),
		intakeEvent: strings.Repeat("e", 64),
		policyEvent: strings.Repeat("c", 64),
		state:       &stubIntakeState{},
	}
	owner := strings.SplitN(f.repository, ":", 3)[1]
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + owner + ":" + policyD
	// The identity is content-bound, so the coordinate comes out of a real
	// retained revision -- which is also what the preparer resolves pins
	// against.
	revision, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
		Request: protocol.IntakeRequestV1{
			Schema: protocol.SchemaIntakeRequestV1, Repository: f.repository,
			Policy: f.policy, PolicyEventID: f.policyEvent,
			Source:    protocol.IntakeSourceSelfService,
			Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: f.submitter},
			Title:     "Docs build fails on a clean checkout",
		},
		EventID: f.intakeEvent, Author: f.submitter, CreatedAt: f.now.Unix() - 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.state.revision, f.state.hasRev = revision, true
	coordinate := revision.Coordinate
	f.coordinate = coordinate
	f.state.record = indexstore.IntakeTriageRecord{
		Coordinate: coordinate, HasRequest: true, CurrentEventID: f.intakeEvent,
		State: protocol.IntakeStateNew, Disposition: protocol.IntakeDispositionAdmitted,
		Completeness: indexstore.CompletenessComplete, AppliedPolicyEventID: f.policyEvent,
		EvidenceCompleteness: intake.Completeness{
			RequestObserved: true, AdmissionResolved: true,
			ConfigurationResolved: true, DecisionsSettled: true,
		},
	}
	f.state.found = true
	base.handler.Intakes = f.state
	base.handler.TriageMutations = &TriageMutationPreparer{Intakes: f.state}
	return f
}

func (f *triageAcceptFixture) acceptEvent(t *testing.T, taskID string) *gonostr.Event {
	t.Helper()
	event, err := nip34.BuildIntakeDecisionEvent(protocol.OpTriageAccept, protocol.IntakeDecisionV1{
		Intake: f.coordinate, IntakeEventID: f.intakeEvent,
		Reason: protocol.IntakeReasonActionable, LinkedTask: taskID,
	}, f.policy, f.policyEvent, "", nil, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(f.callerKey); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *triageAcceptFixture) prepareAccept(t *testing.T, params map[string]any) (*PreparedIntent, error) {
	t.Helper()
	command, err := nip34.BuildContextVMCommand("triage/accept", f.recipient, params, f.now)
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = f.caller
	command.ID = command.GetID()
	return f.handler.PrepareIntent(context.Background(), command, f.now)
}

// Accepting is two signed statements, prepared as one durable group: the task
// first, the acceptance last.
//
// The ordering is the point. If the acceptance published first and the creation
// failed, the intake would read `accepted` with a `linked_task` naming a task
// that does not exist -- a dangling reference in an audit trail whose whole
// purpose is to be trustworthy. Task-first leaves a created task whose back-link
// names a request still `new`: visible, repairable, and idempotent on retry.
func TestTriageAcceptPreparesTaskFirstAndAcceptanceLast(t *testing.T) {
	f := newTriageAcceptFixture(t)
	accept := f.acceptEvent(t, "task-1")
	prepared, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails on a clean checkout",
	})
	if err != nil {
		t.Fatalf("triage/accept was refused: %v", err)
	}
	if len(prepared.Bundles) != 2 {
		t.Fatalf("accept prepared %d children, want the task and the acceptance", len(prepared.Bundles))
	}
	taskBundle, decisionBundle := prepared.Bundles[0], prepared.Bundles[1]
	if taskBundle.ResourceKind != ResourceKindTask || taskBundle.TaskID != "task-1" {
		t.Fatalf("the first child is not the task creation: %+v", taskBundle)
	}
	if decisionBundle.ResourceKind != ResourceKindTriage || decisionBundle.ResourceID != f.coordinate {
		t.Fatalf("the last child is not the acceptance: %+v", decisionBundle)
	}
	// The acceptance is the primary result: the caller asked to accept a
	// request, and the task is how that was carried out.
	if prepared.Bundle.ResourceKind != ResourceKindTriage {
		t.Fatalf("primary bundle = %q", prepared.Bundle.ResourceKind)
	}
	if reservation := prepared.IntakeConversion; reservation == nil ||
		reservation.Repository != f.repository || reservation.Intake != f.coordinate ||
		reservation.FrontierDigest != protocol.FrontierDigest(nil) || reservation.TaskID != "task-1" {
		t.Fatalf("durable conversion reservation = %#v", reservation)
	}

	// The task went through the ordinary creation path: the same operations,
	// the same checkpoint, the same compatibility event any other task gets.
	if taskBundle.CheckpointEvent == nil || taskBundle.CompatibilityEvent == nil || len(taskBundle.Operations) == 0 {
		t.Fatalf("the created task did not travel the normal creation path: %+v", taskBundle)
	}
	// And the acceptance is republished byte for byte.
	if published := decisionBundle.Operations[0].Event; published.ID != accept.ID || published.Sig != accept.Sig {
		t.Fatal("the service rewrote the triager's own decision")
	}

	// The task links back to the intake, and the link comes from the decision
	// rather than from the caller, so the two cannot disagree.
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(taskBundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.Task.IntakeRequestRefs) != 1 || checkpoint.Task.IntakeRequestRefs[0] != f.coordinate {
		t.Fatalf("the created task does not link back to the intake: %v", checkpoint.Task.IntakeRequestRefs)
	}

	// The result names both halves.
	var result map[string]any
	if err := json.Unmarshal(prepared.LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if result["task_id"] != "task-1" || result["intake"] != f.coordinate {
		t.Fatalf("result = %+v", result)
	}
	if result["created_task"] == nil {
		t.Fatal("the result does not carry the task it created")
	}
}

type triagePreparationBarrier struct {
	next    TriagePreparingLedger
	arrived chan<- struct{}
	release <-chan struct{}
}

func (b triagePreparationBarrier) PrepareTriageDecision(ctx context.Context, request TriageDecisionPublishRequest) (*MutationBundle, error) {
	bundle, err := b.next.PrepareTriageDecision(ctx, request)
	if err != nil {
		return nil, err
	}
	b.arrived <- struct{}{}
	select {
	case <-b.release:
		return bundle, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *triageAcceptFixture) acceptCommand(t *testing.T, taskID string, offset time.Duration) *gonostr.Event {
	t.Helper()
	command, err := nip34.BuildContextVMCommand("triage/accept", f.recipient, map[string]any{
		"repo_addr": f.repository, "accept_event": f.acceptEvent(t, taskID),
		"task_id": taskID, "title": "Docs build fails on a clean checkout",
	}, f.now.Add(offset))
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = f.caller
	command.ID = command.GetID()
	return command
}

// Both coordinators finish the projected-frontier preflight before either is
// allowed to journal. Their CommandJournal instances are distinct process-local
// objects over the same durable path, so only the file lock and reservation --
// not a Go mutex or a refreshed projection -- can choose the winner.
func TestTriageAcceptFrontierReservationAdmitsOneCoordinator(t *testing.T) {
	f := newTriageAcceptFixture(t)
	// The durable journal rejects commands outside its real restart scan
	// window; this test exercises the live executor rather than historical
	// protocol validation, so give both coordinators a current command clock.
	f.now = time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "commands.json")
	firstJournal, err := OpenCommandJournal(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	secondJournal, err := OpenCommandJournal(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	commands := []*gonostr.Event{
		f.acceptCommand(t, "task-first", 0),
		f.acceptCommand(t, "task-second", time.Nanosecond),
	}
	journals := []*CommandJournal{firstJournal, secondJournal}
	records := make([]*CommandRecord, len(commands))
	for i := range commands {
		records[i], _, err = journals[i].Begin(commands[i], commands[i], false, f.now)
		if err != nil {
			t.Fatalf("begin coordinator %d: %v", i, err)
		}
	}

	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	barrier := triagePreparationBarrier{next: f.handler.TriageMutations, arrived: arrived, release: release}
	handlers := make([]*Handler, 2)
	executors := make([]*MutationExecutor, 2)
	for i := range handlers {
		copy := *f.handler
		copy.TriageMutations = barrier
		handlers[i] = &copy
		executors[i] = &MutationExecutor{Journal: journals[i], Handler: handlers[i], Now: func() time.Time { return f.now }}
	}

	type outcome struct {
		record *CommandRecord
		err    error
	}
	outcomes := make([]outcome, 2)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for i := range executors {
		wait.Add(1)
		go func(i int) {
			defer wait.Done()
			<-start
			outcomes[i].record, outcomes[i].err = executors[i].prepareAndPersist(context.Background(), records[i])
		}(i)
	}
	close(start)
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("both coordinators did not reach the stale projected-frontier boundary")
		}
	}
	close(release)
	wait.Wait()

	successes, conflicts := 0, 0
	var winningRecord *CommandRecord
	winningJournal := -1
	for i, outcome := range outcomes {
		if outcome.err == nil {
			successes++
			winningRecord, winningJournal = outcome.record, i
			if outcome.record == nil || len(outcome.record.MutationBundles) != 2 ||
				outcome.record.MutationBundles[0].ResourceKind != ResourceKindTask {
				t.Fatalf("coordinator %d winning record = %#v", i, outcome.record)
			}
			continue
		}
		var conflict *ConflictError
		if !errors.As(outcome.err, &conflict) || conflict.Reason != TriageConflictFrontierReserved {
			t.Fatalf("coordinator %d error = %v", i, outcome.err)
		}
		conflicts++
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("cross-coordinator conversion successes=%d conflicts=%d", successes, conflicts)
	}
	reservation, found, err := legacyIntakeConversionReservation(winningRecord)
	if err != nil || !found {
		t.Fatalf("recover winning reservation: found=%v err=%v", found, err)
	}
	if _, err := journals[winningJournal].SaveIntakeConversionGroup(winningRecord.EventID, winningRecord.MutationBundles, reservation, f.now); err != nil {
		t.Fatalf("exact winning replay: %v", err)
	}

	// The loser remains at received, so its task bundle can never enter the
	// outbox. Reopening the journal proves the winner was not an in-memory gate.
	reopened, err := OpenCommandJournal(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := reopened.Pending()
	if err != nil {
		t.Fatal(err)
	}
	preparedTasks := 0
	for _, record := range pending {
		if record.Phase == CommandBundlePrepared && len(record.MutationBundles) > 0 && record.MutationBundles[0].ResourceKind == ResourceKindTask {
			preparedTasks++
		}
	}
	if preparedTasks != 1 {
		t.Fatalf("durably publishable conversion tasks = %d, want 1", preparedTasks)
	}
}

type intakeReservationProcessInput struct {
	JournalPath string                      `json:"journal_path"`
	EventID     string                      `json:"event_id"`
	Bundles     []*MutationBundle           `json:"bundles"`
	Reservation IntakeConversionReservation `json:"reservation"`
	Now         time.Time                   `json:"now"`
}

// This helper is launched as a separate test process. It reports the CAS
// result through a file so both children can exit normally and the parent can
// distinguish the expected loser from an infrastructure failure.
func TestCommandJournalIntakeReservationProcessHelper(t *testing.T) {
	inputPath := os.Getenv("NOSTRIG_INTAKE_RESERVATION_INPUT")
	if inputPath == "" {
		return
	}
	readyPath := os.Getenv("NOSTRIG_INTAKE_RESERVATION_READY")
	releasePath := os.Getenv("NOSTRIG_INTAKE_RESERVATION_RELEASE")
	resultPath := os.Getenv("NOSTRIG_INTAKE_RESERVATION_RESULT")
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	var input intakeReservationProcessInput
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	journal, err := OpenCommandJournal(input.JournalPath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readyPath, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(releasePath); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("parent never released reservation contenders")
		}
		time.Sleep(time.Millisecond)
	}
	_, err = journal.SaveIntakeConversionGroup(input.EventID, input.Bundles, input.Reservation, input.Now)
	result := "success"
	if err != nil {
		var conflict *ConflictError
		if errors.As(err, &conflict) && conflict.Reason == TriageConflictFrontierReserved {
			result = "conflict"
		} else {
			result = "error: " + err.Error()
		}
	}
	if err := os.WriteFile(resultPath, []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Separate processes prove the correctness boundary is the journal flock, not
// either CommandJournal's in-memory mutex. Both commands have already passed
// the same stale projected-frontier preflight when the children are released.
func TestCommandJournalIntakeReservationFlockAcrossProcesses(t *testing.T) {
	f := newTriageAcceptFixture(t)
	f.now = time.Now().UTC().Truncate(time.Second)
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "commands.json")
	journal, err := OpenCommandJournal(journalPath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	commands := []*gonostr.Event{
		f.acceptCommand(t, "task-process-first", 0),
		f.acceptCommand(t, "task-process-second", time.Nanosecond),
	}
	prepared := make([]*PreparedIntent, 2)
	for i, command := range commands {
		if _, _, err := journal.Begin(command, command, false, f.now); err != nil {
			t.Fatal(err)
		}
		prepared[i], err = f.handler.PrepareIntent(context.Background(), command, f.now)
		if err != nil {
			t.Fatalf("coordinator %d preflight: %v", i, err)
		}
	}

	releasePath := filepath.Join(dir, "release")
	commandsToWait := make([]*exec.Cmd, 2)
	readyPaths := make([]string, 2)
	resultPaths := make([]string, 2)
	for i := range commands {
		input := intakeReservationProcessInput{
			JournalPath: journalPath, EventID: commands[i].ID.Hex(), Bundles: prepared[i].Bundles,
			Reservation: *prepared[i].IntakeConversion, Now: f.now,
		}
		inputPath := filepath.Join(dir, fmt.Sprintf("input-%d.json", i))
		readyPaths[i] = filepath.Join(dir, fmt.Sprintf("ready-%d", i))
		resultPaths[i] = filepath.Join(dir, fmt.Sprintf("result-%d", i))
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inputPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(os.Args[0], "-test.run=^TestCommandJournalIntakeReservationProcessHelper$")
		command.Env = append(os.Environ(),
			"NOSTRIG_INTAKE_RESERVATION_INPUT="+inputPath,
			"NOSTRIG_INTAKE_RESERVATION_READY="+readyPaths[i],
			"NOSTRIG_INTAKE_RESERVATION_RELEASE="+releasePath,
			"NOSTRIG_INTAKE_RESERVATION_RESULT="+resultPaths[i],
		)
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		commandsToWait[i] = command
	}
	deadline := time.Now().Add(10 * time.Second)
	for _, readyPath := range readyPaths {
		for {
			if _, err := os.Stat(readyPath); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if time.Now().After(deadline) {
				t.Fatal("subprocess coordinators did not become ready")
			}
			time.Sleep(time.Millisecond)
		}
	}
	if err := os.WriteFile(releasePath, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, command := range commandsToWait {
		if err := command.Wait(); err != nil {
			t.Fatalf("coordinator process %d: %v", i, err)
		}
	}
	successes, conflicts := 0, 0
	for _, resultPath := range resultPaths {
		result, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatal(err)
		}
		switch string(result) {
		case "success":
			successes++
		case "conflict":
			conflicts++
		default:
			t.Fatalf("subprocess reservation result = %q", result)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("subprocess conversion successes=%d conflicts=%d", successes, conflicts)
	}
}

func TestCommandJournalV5MigrationSeedsCompletedIntakeReservation(t *testing.T) {
	f := newTriageAcceptFixture(t)
	f.now = time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "commands.json")
	completed := f.acceptCommand(t, "task-v5", 0)
	prepared, err := f.handler.PrepareIntent(context.Background(), completed, f.now)
	if err != nil {
		t.Fatal(err)
	}
	disk := commandJournalDisk{Version: 5, Commands: []*CommandRecord{{
		EventID: completed.ID.Hex(), Command: cloneNostrEvent(*completed), Phase: CommandComplete,
		MutationBundles: cloneMutationBundles(prepared.Bundles), ReceivedAt: f.now, UpdatedAt: f.now, CompletedAt: f.now,
	}}}
	raw, err := json.Marshal(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	journal, err := OpenCommandJournal(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	competitor := f.acceptCommand(t, "task-v6", time.Nanosecond)
	record, _, err := journal.Begin(competitor, competitor, false, f.now)
	if err != nil {
		t.Fatal(err)
	}
	executor := &MutationExecutor{Journal: journal, Handler: f.handler, Now: func() time.Time { return f.now }}
	_, err = executor.prepareAndPersist(context.Background(), record)
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != TriageConflictFrontierReserved {
		t.Fatalf("post-migration conversion = %v", err)
	}
}

// The signed decision names the task. A command creating a different one would
// leave the intake pointing at a task nobody made.
func TestTriageAcceptRequiresTheDecisionAndCommandToNameOneTask(t *testing.T) {
	f := newTriageAcceptFixture(t)
	accept := f.acceptEvent(t, "task-1")
	_, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-2", "title": "Docs build fails",
	})
	if err == nil {
		t.Fatal("an acceptance naming one task created another")
	}
	if !strings.Contains(err.Error(), "task-1") || !strings.Contains(err.Error(), "task-2") {
		t.Fatalf("the refusal does not name both tasks: %v", err)
	}
}

// A method scoped to acceptance must carry an acceptance. Otherwise the five
// triage method scopes would be interchangeable at the wire.
func TestTriageAcceptRefusesAnotherDecision(t *testing.T) {
	f := newTriageAcceptFixture(t)
	decline, err := nip34.BuildIntakeDecisionEvent(protocol.OpTriageDecline, protocol.IntakeDecisionV1{
		Intake: f.coordinate, IntakeEventID: f.intakeEvent, Reason: protocol.IntakeReasonOutOfScope,
	}, f.policy, f.policyEvent, "", nil, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := decline.Sign(f.callerKey); err != nil {
		t.Fatal(err)
	}
	if _, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": decline,
		"task_id": "task-1", "title": "Docs build fails",
	}); err == nil {
		t.Fatal("triage/accept published a decline")
	}
}

// An acceptance whose intake is unknown, or whose stream has moved, is refused
// before any task is created -- so a failed acceptance leaves no orphan.
func TestTriageAcceptRefusesBeforeCreatingAnything(t *testing.T) {
	f := newTriageAcceptFixture(t)
	f.state.found = false
	accept := f.acceptEvent(t, "task-1")
	if _, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails",
	}); err == nil {
		t.Fatal("an acceptance of an unknown intake created a task")
	}

	f.state.found = true
	f.state.record.ObservedFrontier = []string{strings.Repeat("7", 64)}
	if _, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails",
	}); err == nil {
		t.Fatal("an acceptance against a moved stream created a task")
	}
}

// Routing records a destination and acceptance is where a task exists to put in
// it. The queue travels through `task/create`'s own parameter, so the task
// lands in the queue by the same machinery every other creation uses.
func TestTriageAcceptPlacesTheTaskInTheRoutedQueue(t *testing.T) {
	f := newTriageAcceptFixture(t)
	accept := f.acceptEvent(t, "task-1")
	prepared, err := f.prepareAccept(t, map[string]any{
		"repo_addr": f.repository, "accept_event": accept,
		"task_id": "task-1", "title": "Docs build fails", "queue": "platform",
	})
	if err != nil {
		t.Fatalf("an acceptance naming a queue was refused: %v", err)
	}
	if len(prepared.Bundles) != 2 {
		t.Fatalf("accept prepared %d children", len(prepared.Bundles))
	}
	// The queue is an ordered container of tasks, and it never became the
	// triage lifecycle: the intake's own state is what the decision stream
	// says, and the queue holds the task the acceptance produced.
	var result map[string]any
	if err := json.Unmarshal(prepared.Bundles[0].LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if result["task_id"] != "task-1" {
		t.Fatalf("task result = %+v", result)
	}
}
