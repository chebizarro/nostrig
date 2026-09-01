package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type GateResponseMutationRequest struct {
	CommandID       string
	CommandSigner   string
	Repository      string
	SignedOperation gonostr.Event
}

type GatePreparingLedger interface {
	PrepareGateResponse(context.Context, GateResponseMutationRequest) (*MutationBundle, error)
}

type GateMutationState struct {
	Generation string
	Run        indexstore.MoleculeRunRecord
	Gate       *indexstore.GateStateRecord
}

type GateMutationStateRepository interface {
	LoadGateMutationState(context.Context, string, string, string, string) (GateMutationState, error)
}

type IndexstoreGateMutationStateRepository struct{ Store indexstore.Store }

func (r IndexstoreGateMutationStateRepository) LoadGateMutationState(ctx context.Context, repository, runID, taskID, gateID string) (GateMutationState, error) {
	if r.Store == nil {
		return GateMutationState{}, fmt.Errorf("gate indexstore is unavailable")
	}
	var result GateMutationState
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("active gate generation is unavailable")
		}
		run, found, err := tx.MoleculeRun(ctx, indexstore.MoleculeRunKey{Repository: repository, RunID: runID}, generation)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: molecule run %s", indexstore.ErrRevisionNotFound, runID)
		}
		result.Generation, result.Run = generation, run
		gate, present, err := tx.GateState(ctx, indexstore.GateKey{Repository: repository, SourceTaskID: taskID, GateID: gateID}, generation)
		if err != nil {
			return err
		}
		if present {
			copy := gate
			result.Gate = &copy
		}
		return nil
	})
	return result, err
}

func decodeGateOperationParam(params map[string]any) (*gonostr.Event, error) {
	raw, present := params["operation_event"]
	if !present || raw == nil {
		return nil, fmt.Errorf("operation_event is required")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var event gonostr.Event
	if err := json.Unmarshal(encoded, &event); err != nil {
		return nil, fmt.Errorf("decode gate operation event: %w", err)
	}
	return &event, nil
}

type GateMutationPreparer struct {
	State         GateMutationStateRepository
	Authorization materializer.AuthorizationDecision
}

func (p *GateMutationPreparer) PrepareGateResponse(ctx context.Context, request GateResponseMutationRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("gate mutation state is unavailable")
	}
	if request.CommandID == "" || request.CommandSigner == "" || request.Repository == "" {
		return nil, fmt.Errorf("gate command identity is incomplete")
	}
	if request.SignedOperation.ID == gonostr.ZeroID || !casnostr.VerifyEvent((*casnostr.Event)(&request.SignedOperation)) {
		return nil, fmt.Errorf("gate operation signature is invalid")
	}
	if request.SignedOperation.PubKey.Hex() != request.CommandSigner {
		return nil, fmt.Errorf("command signer must equal gate operation signer")
	}
	operation, err := protocol.ValidateOperationEvent(&request.SignedOperation)
	if err != nil {
		return nil, err
	}
	if operation.Repository != request.Repository || operation.Domain != protocol.DomainGate || operation.Op != protocol.OpGateRespond {
		return nil, fmt.Errorf("signed operation is not a gate response for this repository")
	}
	response, _, err := protocol.CanonicalGateResponseV1(operation.Value)
	if err != nil {
		return nil, err
	}
	if !hasAuthorityCapability(p.Authorization.Capabilities, materializer.CapabilityGate) || !hasAuthorityCapability(p.Authorization.Capabilities, materializer.CapabilityMutation) {
		return nil, fmt.Errorf("gate response lacks required capability evidence")
	}
	state, err := p.State.LoadGateMutationState(ctx, request.Repository, response.RunID, operation.TaskID, response.GateID)
	if err != nil {
		return nil, err
	}
	if state.Run.Run.Lifecycle == protocol.MoleculeLifecycleBurning || state.Run.Run.Lifecycle == protocol.MoleculeLifecycleBurned {
		return nil, &ConflictError{Resource: "gate:" + response.GateID, Reason: "molecule_lifecycle_conflict", ActualEventID: state.Run.EventID}
	}
	matched := false
	for _, edge := range state.Run.Run.Edges {
		if edge.SourceTaskID == operation.TaskID && edge.GateID == response.GateID {
			matched = true
			break
		}
	}
	if !matched {
		return nil, fmt.Errorf("gate response does not match an indexed active run edge")
	}
	currentProof := ""
	currentFrontier := []string{}
	if state.Gate != nil {
		currentProof = state.Gate.ProofRevision
		currentFrontier = append(currentFrontier, state.Gate.Frontier...)
		for _, existing := range state.Gate.Responses {
			if existing.EventID == request.SignedOperation.ID.Hex() {
				bundle := &MutationBundle{BundleID: stableMutationID("gate-response", existing.EventID), Repository: request.Repository,
					ResourceKind: ResourceKindGate, ResourceID: response.GateID, Unchanged: true,
					LegacyResult: gateResponseResult(response, existing.EventID, state.Gate.ProofRevision)}
				return bundle, nil
			}
		}
	}
	if response.ExpectedProofRevision != currentProof {
		return nil, &ConflictError{Resource: "gate:" + response.GateID, Reason: "gate_proof_conflict", ExpectedEventID: response.ExpectedProofRevision, ActualEventID: currentProof}
	}
	parents := append([]string(nil), operation.Parents...)
	sort.Strings(parents)
	sort.Strings(currentFrontier)
	if !equalGateStrings(parents, currentFrontier) {
		return nil, &ConflictError{Resource: "gate:" + response.GateID, Reason: "gate_proof_conflict", ExpectedEventID: strings.Join(currentFrontier, ","), ActualEventID: strings.Join(parents, ",")}
	}
	bundle := &MutationBundle{BundleID: stableMutationID("gate-response", request.SignedOperation.ID.Hex()), Repository: request.Repository,
		ResourceKind: ResourceKindGate, ResourceID: response.GateID,
		Operations:       []PreparedOperation{{Event: cloneBundleEvent(request.SignedOperation), Authorization: cloneBundleAuthorization(p.Authorization), LogicalOrdinal: 0}},
		ExpectedFrontier: currentFrontier, ExpectedSnapshotDigest: currentProof,
		LegacyResult: gateResponseResult(response, request.SignedOperation.ID.Hex(), currentProof)}
	return cloneMutationBundle(bundle), nil
}

func hasAuthorityCapability(values []materializer.AuthorityCapability, wanted materializer.AuthorityCapability) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func equalGateStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func gateResponseResult(response protocol.GateResponseV1, eventID, proof string) json.RawMessage {
	return mustResultJSON(map[string]any{"schema": "nostrig.molecule-gate-response.v1", "run_id": response.RunID, "gate_id": response.GateID,
		"decision": response.Decision, "operation_event_id": eventID, "based_on_proof_revision": proof})
}
