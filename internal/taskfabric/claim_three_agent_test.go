package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/proto"
)

func TestThreeAgentClaimRaceExactlyOneConfirmedGrant(t *testing.T) {
	scenarios := []struct {
		name    string
		methods []string
	}{
		{name: "task_claim", methods: []string{"task/claim", "task/claim", "task/claim"}},
		{name: "queue_claim_next", methods: []string{"queue/claim-next", "queue/claim-next", "queue/claim-next"}},
		{name: "mixed", methods: []string{"task/claim", "queue/claim-next", "task/claim"}},
	}
	for _, scenario := range scenarios {
		for permutationIndex, permutation := range threeAgentPermutations() {
			t.Run(fmt.Sprintf("%s/permutation_%d", scenario.name, permutationIndex), func(t *testing.T) {
				fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
				callers := []gonostr.SecretKey{gonostr.Generate(), gonostr.Generate(), gonostr.Generate()}
				handler := claimAcceptanceHandler(fixture, callers)
				commands := make([]*gonostr.Event, len(callers))
				for index, caller := range callers {
					commands[index] = buildAcceptanceClaimCommand(t, scenario.methods[index], byte(80+index), caller.Public(), fixture, fmt.Sprintf("race-%d-%d", permutationIndex, index))
				}

				journal, err := OpenCommandJournal(filepath.Join(t.TempDir(), "commands.json"), 100*365*24*time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				publisher := newFakeOrderedPublisher()
				capture := &responseCapture{}
				processors := make([]*commandProcessor, len(callers))
				for index := range processors {
					processors[index] = claimAcceptanceProcessor(journal, handler, fixture, publisher, capture)
				}

				start := make(chan struct{})
				errs := make(chan error, len(callers))
				var work sync.WaitGroup
				for _, index := range permutation {
					index := index
					work.Add(1)
					go func() {
						defer work.Done()
						<-start
						errs <- processors[index].processCommand(context.Background(), commands[index], commands[index], false)
					}()
				}
				close(start)
				work.Wait()
				close(errs)
				for err := range errs {
					if err != nil {
						t.Fatal(err)
					}
				}

				responses := capturedResponsesByCommand(capture)
				if len(responses) != 3 {
					t.Fatalf("race responses=%d want=3", len(responses))
				}
				var winnerCommand *gonostr.Event
				var winnerResponse *gonostr.Event
				var winnerResult map[string]any
				losers := make([]*ConflictError, 0, 2)
				for _, command := range commands {
					response := responses[command.ID.Hex()]
					body := decodeAtomicResponse(t, response)
					if body.Error == nil {
						if body.Result["confirmed"] != true || body.Result["claim_status"] != ClaimStatusConfirmed {
							t.Fatalf("successful race response was not confirmed: %s", response.Content)
						}
						if winnerCommand != nil {
							t.Fatalf("more than one confirmed response: %s and %s", winnerCommand.ID.Hex(), command.ID.Hex())
						}
						winnerCommand, winnerResponse, winnerResult = command, response, body.Result
						continue
					}
					if body.Error.Code != conflictErrorCode {
						t.Fatalf("loser did not receive structured conflict: %s", response.Content)
					}
					var conflict ConflictError
					if err := json.Unmarshal(body.Error.Data, &conflict); err != nil {
						t.Fatal(err)
					}
					losers = append(losers, &conflict)
				}
				if winnerCommand == nil || len(losers) != 2 {
					t.Fatalf("race winner=%v losers=%d", winnerCommand != nil, len(losers))
				}
				winnerGrant := winnerResult["grant_event_id"].(string)
				winnerLease := winnerResult["lease_id"].(string)
				winnerWorker := winnerResult["worker"].(string)
				for _, loser := range losers {
					if loser.Reason != "active_claim" || loser.GrantEventID != winnerGrant || loser.LeaseID != winnerLease || loser.Worker != winnerWorker || loser.ExpiresAt == "" {
						t.Fatalf("loser did not identify exact winner: %#v winner=%#v", loser, winnerResult)
					}
				}

				record, created, err := journal.Begin(winnerCommand, winnerCommand, false, fixture.now)
				if err != nil || created || record.MutationBundle == nil {
					t.Fatalf("winner journal record created=%v record=%#v err=%v", created, record, err)
				}
				assertSingleConfirmedGrant(t, record.MutationBundle, winnerGrant, winnerLease)
				assertClaimV2ProjectionEquivalent(t, record.MutationBundle, winnerResult)

				// Response loss and an identical post-restart request replay must return
				// the exact signed ACK without preparing or publishing another grant.
				beforeEvents := len(capture.contents())
				restarted := claimAcceptanceProcessor(journal, handler, fixture, publisher, capture)
				if err := restarted.processCommand(context.Background(), winnerCommand, winnerCommand, false); err != nil {
					t.Fatal(err)
				}
				capture.mu.Lock()
				replayed := cloneBundleEventPointer(capture.events[len(capture.events)-1])
				capture.mu.Unlock()
				if len(capture.contents()) != beforeEvents+1 || replayed.ID != winnerResponse.ID || replayed.Content != winnerResponse.Content {
					t.Fatalf("winner replay changed ACK: first=%s replay=%s", winnerResponse.Content, replayed.Content)
				}
				if countClaimGrantPublications(publisher.bundle) != 1 {
					t.Fatalf("race/replay produced %d grant publications", countClaimGrantPublications(publisher.bundle))
				}
			})
		}
	}
}

func TestEventualClaimPermutationsConvergeAndRemainUnsafe(t *testing.T) {
	owner := gonostr.Generate()
	callers := []gonostr.SecretKey{gonostr.Generate(), gonostr.Generate(), gonostr.Generate()}
	prepared := make([]*PreparedIntent, len(callers))
	var base *StoredMaterializerState
	for index, caller := range callers {
		fixture := newClaimFixture(t, protocol.CoordinationEventual, owner)
		handler := claimAcceptanceHandler(fixture, []gonostr.SecretKey{caller})
		command := buildAcceptanceClaimCommand(t, "task/claim", byte(100+index), caller.Public(), fixture, fmt.Sprintf("eventual-%d", index))
		intent, err := handler.PrepareIntent(context.Background(), command, fixture.now)
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(intent.LegacyResult, &result); err != nil {
			t.Fatal(err)
		}
		if result["confirmed"] != false || result["claim_status"] != ClaimStatusUnsafeUntilConfirmed || result["candidate_request_id"] == "" ||
			result["lease_id"] != nil || result["grant_event_id"] != nil || intent.Bundle.ResultIssue.Assignee != "" || len(intent.Bundle.AuxiliaryEvents) != 0 {
			t.Fatalf("eventual ACK/bundle was not explicitly unsafe: result=%#v bundle=%#v", result, intent.Bundle)
		}
		prepared[index] = intent
		if index == 0 {
			base, err = fixture.state.Load(context.Background(), intent.Bundle.Repository, intent.Bundle.TaskID)
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	var checkpointBytes, streamBytes []byte
	winnerID := ""
	for _, intent := range prepared {
		id := intent.Bundle.Operations[0].Event.ID.Hex()
		if id > winnerID {
			winnerID = id
		}
	}
	for permutationIndex, permutation := range threeAgentPermutations() {
		fold, err := base.Restore()
		if err != nil {
			t.Fatal(err)
		}
		for _, index := range permutation {
			operation := prepared[index].Bundle.Operations[0]
			result := fold.Apply(&operation.Event, operation.Authorization)
			if result.Status != materializer.StatusApplied && !result.Duplicate {
				t.Fatalf("permutation %d apply=%#v", permutationIndex, result)
			}
		}
		checkpoint, err := fold.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		basis, err := fold.ExportReplayBasis()
		if err != nil {
			t.Fatal(err)
		}
		requests, err := coordination.EventualRequestsFromReplay(basis, 300*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		operationTime := time.Unix(int64(prepared[0].Bundle.Operations[0].Event.CreatedAt), 0).UTC()
		candidate, found := coordination.SelectEventualWinner(requests, operationTime.Add(time.Second))
		if !found || candidate.EventID != winnerID || checkpoint.Task.Assignee != "" {
			t.Fatalf("permutation %d candidate=%#v found=%v assignee=%q", permutationIndex, candidate, found, checkpoint.Task.Assignee)
		}
		checkpointJSON, _ := json.Marshal(checkpoint)
		streamJSON, _ := json.Marshal(requests)
		if permutationIndex == 0 {
			checkpointBytes, streamBytes = checkpointJSON, streamJSON
		} else if string(checkpointBytes) != string(checkpointJSON) || string(streamBytes) != string(streamJSON) {
			t.Fatalf("eventual permutation diverged\ncheckpoint=%s\nwant=%s\nstream=%s\nwant=%s", checkpointJSON, checkpointBytes, streamJSON, streamBytes)
		}
	}
}

func claimAcceptanceHandler(fixture *claimFixture, callers []gonostr.SecretKey) *Handler {
	handler := b3ClaimHandler(fixture)
	repository := fixture.resolver.resolved.Repository
	for index, caller := range callers {
		pubkey := caller.Public().Hex()
		worker := fmt.Sprintf("worker-%d", index+1)
		fixture.workers[pubkey] = worker
		handler.ACL[pubkey] = CallerPolicy{Roles: []Role{RoleWorker}, Repositories: []string{repository}, WorkerID: worker}
	}
	return handler
}

func buildAcceptanceClaimCommand(t *testing.T, method string, id byte, caller gonostr.PubKey, fixture *claimFixture, requestID string) *gonostr.Event {
	t.Helper()
	params := map[string]any{"lease_seconds": 120}
	if method == "queue/claim-next" || method == "queue/dequeue" {
		params["repo_addr"] = fixture.resolver.resolved.Repository
		params["queue"] = "backlog"
		params["base_event_id"] = "queue-base"
	} else {
		params["task_id"] = "task-1"
		params["base_event_id"] = fixture.task.EventID
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	request := cascontextvm.Request{JSONRPC: cascontextvm.JSONRPCVersion, ID: json.RawMessage(fmt.Sprintf("%q", requestID)), Method: method, Params: paramsJSON}
	content, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return &gonostr.Event{ID: testID(id), PubKey: caller, Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: gonostr.Timestamp(fixture.now.Unix()), Content: string(content)}
}

func claimAcceptanceProcessor(journal *CommandJournal, handler *Handler, fixture *claimFixture, publisher OrderedBundlePublisher, capture *responseCapture) *commandProcessor {
	executor := &MutationExecutor{
		Journal: journal, Publisher: publisher, State: fixture.state, Handler: handler,
		Config: fixture.config, Authorization: allowA1Mutation(), Now: func() time.Time { return fixture.now },
	}
	return &commandProcessor{
		journal: journal, handler: handler, executor: executor, signer: fixture.signer,
		now: func() time.Time { return fixture.now }, publishPlain: capture.publish,
		reportError: func(string, error, *gonostr.Event) {},
	}
}

func capturedResponsesByCommand(capture *responseCapture) map[string]*gonostr.Event {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	out := make(map[string]*gonostr.Event, len(capture.events))
	for _, response := range capture.events {
		commandID, _ := nip34.TagFirst(response, "e")
		out[commandID] = cloneBundleEventPointer(response)
	}
	return out
}

func assertSingleConfirmedGrant(t *testing.T, bundle *MutationBundle, grantEventID, leaseID string) {
	t.Helper()
	grants := 0
	for _, prepared := range bundle.Operations {
		operation, err := protocol.ValidateOperationEvent(&prepared.Event)
		if err != nil {
			t.Fatal(err)
		}
		if operation.Op != protocol.OpClaimGrant {
			continue
		}
		grants++
		var payload materializer.ClaimGrantPayload
		if err := json.Unmarshal(operation.Value, &payload); err != nil {
			t.Fatal(err)
		}
		if prepared.Event.ID.Hex() != grantEventID || payload.LeaseID != leaseID {
			t.Fatalf("grant does not match ACK: event=%s payload=%#v", prepared.Event.ID.Hex(), payload)
		}
	}
	if grants != 1 {
		t.Fatalf("bundle grant count=%d want=1", grants)
	}
}

func assertClaimV2ProjectionEquivalent(t *testing.T, bundle *MutationBundle, ack map[string]any) {
	t.Helper()
	checkpoint, err := protocol.ValidateTaskCheckpointEvent(bundle.CheckpointEvent)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := materializer.ProjectV3ToV2(checkpoint.Task)
	if err != nil {
		t.Fatal(err)
	}
	compatibility, err := nip34.ParseTaskStateEvent(bundle.CompatibilityEvent)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(projected, compatibility) || !proto.Equal(projected, bundle.ResultIssue) {
		t.Fatalf("V3 projection, compatibility event, and prepared V2 result diverged\nprojected=%#v\ncompatibility=%#v\nresult=%#v", projected, compatibility, bundle.ResultIssue)
	}
	if ack["v3_revision"] != bundle.CheckpointEvent.ID.Hex() || ack["compatibility_revision"] != bundle.CompatibilityRevision {
		t.Fatalf("ACK proof/revision fields diverged: %#v", ack)
	}
	wantEventID := bundle.CompatibilityEvent.ID.Hex()
	if _, isQueueResult := ack["queue"]; isQueueResult {
		for _, auxiliary := range bundle.AuxiliaryEvents {
			if auxiliary.Stage == BundleStageQueueProjection {
				wantEventID = auxiliary.Event.ID.Hex()
				break
			}
		}
		leases, ok := ack["leases"].([]any)
		if !ok || len(leases) != 1 {
			t.Fatalf("legacy queue ACK lease projection=%#v", ack["leases"])
		}
		lease, ok := leases[0].(map[string]any)
		if !ok || lease["task_id"] != ack["task_id"] || lease["worker"] != ack["worker"] ||
			lease["lease_id"] != ack["lease_id"] || lease["expires_at"] != ack["lease_expires_at"] {
			t.Fatalf("legacy queue lease diverged from grant ACK: lease=%#v ack=%#v", lease, ack)
		}
	}
	if ack["event_id"] != wantEventID || ack["revision"] != wantEventID {
		t.Fatalf("legacy ACK revision diverged: want=%s ack=%#v", wantEventID, ack)
	}
	if assignee, present := ack["assignee"]; present && assignee != projected.Assignee {
		t.Fatalf("legacy ACK assignee=%#v projected=%q", assignee, projected.Assignee)
	}
}

func countClaimGrantPublications(bundle nip34.SignedPublicationBundle) int {
	count := 0
	for _, publication := range bundle.Events {
		if publication.Stage != nip34.PublicationStageOperation {
			continue
		}
		operation, err := protocol.ValidateOperationEvent(&publication.Event)
		if err == nil && operation.Op == protocol.OpClaimGrant {
			count++
		}
	}
	return count
}

func threeAgentPermutations() [][]int {
	return [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
}
