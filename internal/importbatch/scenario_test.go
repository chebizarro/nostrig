package importbatch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	scenarioBatchID = "imp-" + "1111111111111111111111111111111111111111111111111111111111111111"
	scenarioSource  = "linear.export-file.v1"
)

// scenario is the small test-only interchange of raw signed operations the
// batch core is exercised through: a pre-existing task, a batch that creates a
// parent and a child linked to it, and a batch link added to the pre-existing
// task pointing at the created parent.
type scenario struct {
	t          *testing.T
	repository string
	config     materializer.Config
	policy     taskfabric.PolicyReference
	signer     *nip34.PrivateKeySigner
	signerPub  string
	store      indexstore.Store
	generation string
	sequence   uint64
	// current holds each task's latest bundle: the checkpoint event and
	// replay basis a coordinator would restore from.
	current       map[string]*taskfabric.MutationBundle
	preImport     map[string]protocol.TaskStateV3
	batchEventIDs map[string][]string
	// thirdPartyEventIDs are post-import events by a principal outside the
	// batch, per task.
	thirdPartyEventIDs map[string][]string
}

func scenarioAllow() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}
}

func buildScenario(t *testing.T, withThirdPartyEdit bool) *scenario {
	t.Helper()
	ctx := context.Background()
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest/repo"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatal(err)
	}
	signerPub, err := signer.PublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := &scenario{t: t, repository: repository,
		config: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "importbatch-test"},
		policy: taskfabric.PolicyReference{Coordinate: "30910:" + strings.Repeat("b", 64) + ":" + policyD, EventID: strings.Repeat("c", 64)},
		signer: signer, signerPub: signerPub, generation: "generation-1",
		current: map[string]*taskfabric.MutationBundle{}, preImport: map[string]protocol.TaskStateV3{}, batchEventIDs: map[string][]string{}, thirdPartyEventIDs: map[string][]string{}}

	base := time.Unix(1_700_000_000, 0).UTC()
	issue := func(id, title string) *beadspb.Issue {
		return &beadspb.Issue{Id: id, Title: title, Description: "body", Status: beadspb.Status_STATUS_OPEN,
			Priority: beadspb.Priority_PRIORITY_P2, Repository: repository, Created: timestamppb.New(base.Add(-time.Hour))}
	}

	// A native task that exists before the batch.
	s.plan(ctx, "task-pre", taskfabric.TaskMutationIntent{CommandID: "cmd-pre-create", Repository: repository,
		Desired: issue("task-pre", "Pre-existing"), Policy: s.policy, At: base}, signer, nil)
	encodedPre, _ := json.Marshal(s.current["task-pre"].ResultCheckpoint.Task)
	var preState protocol.TaskStateV3
	_ = json.Unmarshal(encodedPre, &preState)
	s.preImport["task-pre"] = preState

	batchMeta := func(sourceID string) *protocol.ImportMetadata {
		return &protocol.ImportMetadata{BatchID: scenarioBatchID, Source: scenarioSource, SourceID: sourceID}
	}
	// The batch creates a parent carrying its original identifier as an
	// imported alias in the existing alias metadata.
	parent := issue("task-parent", "Imported parent")
	parent.Metadata = &beadspb.Metadata{Custom: map[string]string{"manifest.aliases": `["LIN-123"]`}}
	s.plan(ctx, "task-parent", taskfabric.TaskMutationIntent{CommandID: "cmd-parent-import", Repository: repository,
		Desired: parent, Policy: s.policy, At: base.Add(10 * time.Second), Import: batchMeta("issue/LIN-123")}, signer, nil)

	// The batch creates a child that depends on the parent.
	child := issue("task-child", "Imported child")
	child.Dependencies = []*beadspb.Dependency{{IssueId: "task-child", DependsOnId: "task-parent", Type: "blocks"}}
	s.plan(ctx, "task-child", taskfabric.TaskMutationIntent{CommandID: "cmd-child-import", Repository: repository,
		Desired: child, Policy: s.policy, At: base.Add(20 * time.Second), Import: batchMeta("issue/LIN-124")}, signer, nil)

	// The batch links the pre-existing task to the created parent. An existing
	// task never infers edges from the lossy projection: the delta is explicit.
	pre := issue("task-pre", "Pre-existing")
	s.plan(ctx, "task-pre", taskfabric.TaskMutationIntent{CommandID: "cmd-pre-link", Repository: repository,
		Desired: pre, Policy: s.policy, At: base.Add(30 * time.Second), Import: batchMeta("issue/LIN-122"),
		DependencyDelta:         &dependency.EdgeDelta{Adds: []protocol.DependencyEdge{{Source: "task-pre", Target: "task-parent", Type: "blocks"}}},
		DependencySnapshotToken: "snapshot-1", DependencyPolicyRevision: "policy-1",
		ReplayBasis: &s.current["task-pre"].ResultReplayBasis}, signer, s.current["task-pre"])

	if withThirdPartyEdit {
		outsider, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
		if err != nil {
			t.Fatal(err)
		}
		edited := issue("task-child", "Imported child")
		edited.Description = "third-party work worth keeping"
		edited.Dependencies = []*beadspb.Dependency{{IssueId: "task-child", DependsOnId: "task-parent", Type: "blocks"}}
		s.plan(ctx, "task-child", taskfabric.TaskMutationIntent{CommandID: "cmd-third-party", Repository: repository,
			Desired: edited, Policy: s.policy, At: base.Add(40 * time.Second),
			ReplayBasis: &s.current["task-child"].ResultReplayBasis}, outsider, s.current["task-child"])
	}

	s.seed(ctx)
	t.Cleanup(func() { _ = s.store.Close() })
	return s
}

// plan signs one task mutation the way a granted principal would and records
// the resulting bundle as the task's current authoritative state.
func (s *scenario) plan(ctx context.Context, taskID string, intent taskfabric.TaskMutationIntent, signer nip34.Signer, current *taskfabric.MutationBundle) {
	s.t.Helper()
	request := taskfabric.TaskMutationPlanRequest{Intent: intent, Config: s.config, Signer: signer, Authorization: scenarioAllow()}
	if current != nil {
		request.CurrentCheckpointEvent = current.CheckpointEvent
		request.CurrentCheckpointAuthorization = scenarioAllow()
	}
	bundle, err := taskfabric.PlanTaskMutation(ctx, request)
	if err != nil {
		s.t.Fatalf("plan %s (%s): %v", taskID, intent.CommandID, err)
	}
	for _, prepared := range bundle.Operations {
		event := prepared.Event
		operation, err := protocol.ValidateOperationEvent(&event)
		if err != nil {
			s.t.Fatal(err)
		}
		if operation.Import != nil && operation.Import.BatchID == scenarioBatchID {
			s.batchEventIDs[taskID] = append(s.batchEventIDs[taskID], event.ID.Hex())
		}
		if operation.Import == nil && intent.Import == nil && intent.CommandID == "cmd-third-party" {
			s.thirdPartyEventIDs[taskID] = append(s.thirdPartyEventIDs[taskID], event.ID.Hex())
		}
	}
	s.current[taskID] = bundle
}

// seed materializes the scenario into a real SQLite index: validated signed
// batch events (the canonical history the manifest is derived from) and each
// task's authoritative projection with its exact replay basis.
func (s *scenario) seed(ctx context.Context) {
	s.t.Helper()
	store, err := indexsqlite.Open(ctx, s.t.TempDir()+"/importbatch.db", indexsqlite.Options{})
	if err != nil {
		s.t.Fatal(err)
	}
	s.store = store
	err = store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: s.repository, GenerationID: s.generation,
			Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		for taskID, bundle := range s.current {
			checkpoint, err := json.Marshal(bundle.ResultCheckpoint)
			if err != nil {
				return err
			}
			basis, err := json.Marshal(bundle.ResultReplayBasis)
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
				Key: indexstore.TaskKey{Repository: s.repository, TaskID: taskID}, ProjectionGeneration: s.generation,
				CheckpointJSON: checkpoint, ReplayBasisJSON: basis, MaterializerCompleteness: indexstore.CompletenessComplete,
				ProtocolVersion: "3", MaterializerVersion: s.config.MaterializerVersion})
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
			for _, node := range bundle.ResultReplayBasis.Nodes {
				operation := node.Context.Operation
				if operation.Import == nil || operation.Import.BatchID != scenarioBatchID {
					continue
				}
				raw := []byte(`{"id":"` + node.Context.EventID + `"}`)
				s.sequence++
				if _, err := tx.PutValidEvent(ctx, indexstore.ValidEventRecord{EventID: node.Context.EventID,
					Kind: protocol.KindOperation, PubKey: node.Context.Signer, CreatedAt: node.Context.CreatedAt,
					Repository: s.repository, TaskID: taskID, OperationDomain: operation.Domain, OperationSelector: operation.Op,
					Import: operation.Import, Raw: raw, RawDigest: indexstore.DigestBytes(raw),
					Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: s.sequence,
					FirstSeenAt: time.Unix(node.Context.CreatedAt, 0).UTC()}); err != nil {
					return err
				}
			}
		}
		key := indexstore.CursorKey{Repository: s.repository, Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
		if err := tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessComplete, ScanGeneration: s.generation, ObservedAt: time.Unix(2, 0).UTC()}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, s.repository, s.generation, "")
	})
	if err != nil {
		s.t.Fatal(err)
	}
}
