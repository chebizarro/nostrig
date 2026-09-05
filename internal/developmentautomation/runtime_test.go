package developmentautomation

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testPrincipal = "b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac"

type snapshotStub struct {
	evidence RepositoryEvidence
	observed []bool
	calls    int
}

func (s *snapshotStub) Evidence(context.Context, PlannedAction) (RepositoryEvidence, error) {
	return s.evidence, nil
}
func (s *snapshotStub) OperationObserved(context.Context, string, string) (bool, error) {
	return s.nextMatch()
}
func (s *snapshotStub) OperationMatches(context.Context, PlannedAction, string) (bool, error) {
	return s.nextMatch()
}
func (s *snapshotStub) nextMatch() (bool, error) {
	s.calls++
	if len(s.observed) == 0 {
		return false, nil
	}
	value := s.observed[0]
	if len(s.observed) > 1 {
		s.observed = s.observed[1:]
	}
	return value, nil
}

type submitterStub struct {
	identity   PrincipalIdentity
	artifact   PreparedArtifact
	submission Submission
	prepareErr error
	submitErr  error
	prepared   int
	submitted  [][]byte
}

func (s *submitterStub) ResolvePrincipal(context.Context) (PrincipalIdentity, error) {
	return s.identity, nil
}
func (s *submitterStub) Prepare(context.Context, PlannedAction) (PreparedArtifact, error) {
	s.prepared++
	return cloneArtifact(s.artifact), s.prepareErr
}
func (s *submitterStub) Submit(_ context.Context, a PreparedArtifact) (Submission, error) {
	s.submitted = append(s.submitted, append([]byte(nil), a.GiftWrapEventJSON...))
	return s.submission, s.submitErr
}

func runtimeFixture(t *testing.T) (*Runtime, *SQLiteStore, *snapshotStub, *submitterStub, PlannedAction) {
	t.Helper()
	config := AutomationConfig{ManifestRepository: "repo", Relays: []string{"wss://relay.example"}, Coordinator: testPrincipal, LocalIndexPath: "index.sqlite", OperationalDBPath: "automation.sqlite", AutomationPrincipal: testPrincipal, GrantReference: "grant", SourceBindings: []SourceBinding{{Name: "source", Source: "ci", Reference: "repo"}}, Rules: []RuleConfig{{Name: "rule", SourceBinding: "source", CLIOperation: "task-close", Method: "task/close"}}}
	action := PlannedAction{ActionKey: "action", Source: SourceReference{Binding: "source", ExternalID: "external", Revision: "1", Digest: "digest"}, CLIOperation: "task-close", Method: "task/close", Repository: "repo", ExpectedOperationID: "operation", GrantReference: "grant", TaskCheckpoint: "checkpoint", Workflow: "workflow", WorkflowEventID: "workflow-event"}
	evidence := RepositoryEvidence{Complete: true, WorkflowRequired: true, Repository: "repo", Coordinator: testPrincipal, GrantReference: "grant", GrantState: "ACTIVE", GrantPrincipal: testPrincipal, GrantMethods: []string{"task/close"}, GrantRepositories: []string{"repo"}, TaskCheckpoint: "checkpoint", Workflow: "workflow", WorkflowEventID: "workflow-event", Generation: "generation"}
	store, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "automation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	snapshots := &snapshotStub{evidence: evidence}
	submitter := &submitterStub{identity: PrincipalIdentity{Signer: testPrincipal, Root: testPrincipal}, artifact: PreparedArtifact{InnerEventJSON: []byte("inner"), GiftWrapEventJSON: []byte("wrap"), RequestEventID: "request", PublishedEventID: "published", Recipient: testPrincipal, CorrelationID: "correlation"}, submission: Submission{Accepted: 1, Acknowledged: true, AckEventID: "ack"}}
	return &Runtime{Config: config, Store: store, Snapshots: snapshots, Submitter: submitter, Now: func() time.Time { return time.Unix(1700000000, 0).UTC() }}, store, snapshots, submitter, action
}

func TestRuntimeACKWithoutExactMaterializationStaysPublished(t *testing.T) {
	runtime, store, _, submitter, action := runtimeFixture(t)
	defer store.Close()
	record, err := runtime.Execute(context.Background(), action)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionPublished || record.AckEventID != "ack" || record.MaterializedEventID != "" {
		t.Fatalf("record=%+v", record)
	}
	if submitter.prepared != 1 {
		t.Fatalf("prepare calls=%d", submitter.prepared)
	}
}

func TestRuntimeMaterializesOnlyExactObservedOperation(t *testing.T) {
	runtime, store, snapshots, _, action := runtimeFixture(t)
	defer store.Close()
	snapshots.observed = []bool{false, true}
	record, err := runtime.Execute(context.Background(), action)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionMaterialized || record.MaterializedEventID != action.ExpectedOperationID {
		t.Fatalf("record=%+v", record)
	}
}

func TestRuntimeRecoversAfterSignerPreparationRefusal(t *testing.T) {
	runtime, store, snapshots, submitter, action := runtimeFixture(t)
	defer store.Close()
	submitter.prepareErr = errors.New("signer unavailable")
	record, err := runtime.Execute(context.Background(), action)
	if err == nil || record.State != ActionBlocked || record.Artifact != nil {
		t.Fatalf("signer refusal record=%+v err=%v", record, err)
	}
	submitter.prepareErr = nil
	snapshots.observed = []bool{false, false}
	record, err = runtime.Execute(context.Background(), action)
	if err != nil || record.State != ActionPublished || record.Artifact == nil {
		t.Fatalf("recovered execution record=%+v err=%v", record, err)
	}
}

func TestRuntimeRefusesWrongSignerGrantAndCoordinatorBeforeSigning(t *testing.T) {
	for name, mutate := range map[string]func(*Runtime, *PlannedAction, *snapshotStub, *submitterStub){
		"signer": func(_ *Runtime, _ *PlannedAction, _ *snapshotStub, s *submitterStub) { s.identity.Signer = "different" },
		"grant": func(_ *Runtime, _ *PlannedAction, s *snapshotStub, _ *submitterStub) {
			s.evidence.GrantReference = "different"
		},
		"coordinator": func(_ *Runtime, _ *PlannedAction, s *snapshotStub, _ *submitterStub) {
			s.evidence.Coordinator = "different"
		},
	} {
		t.Run(name, func(t *testing.T) {
			runtime, store, snapshots, submitter, action := runtimeFixture(t)
			defer store.Close()
			mutate(runtime, &action, snapshots, submitter)
			record, err := runtime.Execute(context.Background(), action)
			if err == nil {
				t.Fatal("invalid evidence was accepted")
			}
			if submitter.prepared != 0 {
				t.Fatal("runtime signed before verification")
			}
			if record.State != ActionBlocked {
				t.Fatalf("state=%s", record.State)
			}
		})
	}
}

func TestRuntimeMarksStaleCheckpointAndWorkflowAsConflictsBeforeSigning(t *testing.T) {
	for _, field := range []string{"checkpoint", "workflow", "policy"} {
		t.Run(field, func(t *testing.T) {
			runtime, store, snapshots, submitter, action := runtimeFixture(t)
			defer store.Close()
			switch field {
			case "checkpoint":
				snapshots.evidence.TaskCheckpoint = "new-checkpoint"
			case "workflow":
				snapshots.evidence.WorkflowEventID = "new-workflow-revision"
			case "policy":
				action.PolicyEventID = "old-policy"
				snapshots.evidence.PolicyEventID = "new-policy"
			}
			record, err := runtime.Execute(context.Background(), action)
			if err == nil || record.State != ActionConflicted || submitter.prepared != 0 {
				t.Fatalf("record=%+v prepared=%d err=%v", record, submitter.prepared, err)
			}
		})
	}
}

func TestRuntimeAmbiguousRestartRetriesExactStoredBytes(t *testing.T) {
	runtime, store, _, submitter, action := runtimeFixture(t)
	submitter.submission = Submission{Ambiguous: true}
	submitter.submitErr = errors.New("relay failed after acceptance")
	record, err := runtime.Execute(context.Background(), action)
	if err == nil || record.State != ActionPublished {
		t.Fatalf("state=%s err=%v", record.State, err)
	}
	original := append([]byte(nil), record.Artifact.GiftWrapEventJSON...)
	store.Close()
	reopened, err := OpenSQLite(context.Background(), store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	runtime.Store = reopened
	submitter.submitErr = nil
	submitter.submission = Submission{Accepted: 1}
	record, err = runtime.Retry(context.Background(), action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(submitter.submitted) != 2 || !reflect.DeepEqual(submitter.submitted[0], original) || !reflect.DeepEqual(submitter.submitted[1], original) {
		t.Fatal("retry did not republish exact stored bytes")
	}
	if record.State != ActionPublished {
		t.Fatalf("state=%s", record.State)
	}
}

func TestRuntimeReconcilesMaterializedResultBeforeStaleRetryEvidence(t *testing.T) {
	runtime, store, snapshots, submitter, action := runtimeFixture(t)
	defer store.Close()
	action.ExpectedOperationID = ""
	resultID := strings.Repeat("d", 64)
	submitter.submission.OperationIDs = []string{resultID}
	snapshots.observed = []bool{false, false}
	record, err := runtime.Execute(context.Background(), action)
	if err != nil || record.State != ActionPublished {
		t.Fatalf("record=%+v err=%v", record, err)
	}

	// Materializing the command may advance the task checkpoint before a
	// restarted automation process observes the result. Exact local evidence
	// must win before stale pre-publication evidence is evaluated.
	snapshots.evidence.TaskCheckpoint = "checkpoint-after-materialization"
	snapshots.observed = []bool{true}
	record, err = runtime.Retry(context.Background(), action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionMaterialized || record.MaterializedEventID != resultID || len(submitter.submitted) != 1 {
		t.Fatalf("record=%+v submissions=%d", record, len(submitter.submitted))
	}
}

func TestRuntimeLearnsExactResultFromACKButWaitsForLocalMaterialization(t *testing.T) {
	runtime, store, snapshots, submitter, action := runtimeFixture(t)
	action.ExpectedOperationID = ""
	resultID := strings.Repeat("d", 64)
	submitter.submission.OperationIDs = []string{resultID}
	snapshots.observed = []bool{false, false}
	record, err := runtime.Execute(context.Background(), action)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionPublished || len(record.ACKOperationIDs) != 1 || record.ACKOperationIDs[0] != resultID || record.ResultingOperationID != "" || record.MaterializedEventID != "" {
		t.Fatalf("ACK became authoritative: %+v", record)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSQLite(context.Background(), store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	runtime.Store = reopened
	snapshots.observed = []bool{true}
	record, err = runtime.Retry(context.Background(), action.ActionKey)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != ActionMaterialized || record.MaterializedEventID != resultID || len(submitter.submitted) != 1 {
		t.Fatalf("delayed exact materialization failed: %+v submissions=%d", record, len(submitter.submitted))
	}
}
