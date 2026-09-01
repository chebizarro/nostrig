package dependency

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// IndexGateStateProvider resolves asynchronous human gates strictly from the
// active indexed proof supplied by the caller. It never polls relays.
type IndexGateStateProvider struct {
	Store indexstore.Store
}

func (p IndexGateStateProvider) ResolveHumanGate(ctx context.Context, request HumanGateRequest) (HumanGateResult, error) {
	if p.Store == nil {
		return HumanGateResult{State: ResolutionUnresolved, Detail: "gate index is unavailable"}, nil
	}
	var record indexstore.GateStateRecord
	var found bool
	err := p.Store.View(ctx, func(tx indexstore.ReadTx) error {
		active, ok, err := tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !ok || active != request.GenerationID {
			return indexstore.ErrGenerationChanged
		}
		record, found, err = tx.GateState(ctx, indexstore.GateKey{Repository: request.Repository, SourceTaskID: request.SourceTaskID, GateID: request.GateID}, active)
		return err
	})
	if err != nil {
		return HumanGateResult{}, err
	}
	if !found {
		return HumanGateResult{State: ResolutionUnresolved, Detail: "human gate proof is missing"}, nil
	}
	if record.ProjectionGeneration != request.GenerationID || record.RunID != request.RunID || record.Key.Repository != request.Repository || record.Key.SourceTaskID != request.SourceTaskID || record.Key.GateID != request.GateID {
		return HumanGateResult{State: ResolutionUnresolved, Detail: "human gate proof identity is inconsistent"}, nil
	}
	if record.Completeness != indexstore.CompletenessComplete || record.ProofRevision == "" || record.WinnerEventID == "" {
		return HumanGateResult{State: ResolutionUnresolved, Detail: "human gate proof is incomplete"}, nil
	}
	switch record.Decision {
	case protocol.GateDecisionApproved:
		return HumanGateResult{State: ResolutionSatisfied, ProofRevision: record.ProofRevision}, nil
	case protocol.GateDecisionRejected:
		return HumanGateResult{State: ResolutionUnsatisfied, ProofRevision: record.ProofRevision, Detail: "human gate was rejected"}, nil
	default:
		return HumanGateResult{State: ResolutionUnresolved, Detail: fmt.Sprintf("human gate decision %q is invalid", record.Decision)}, nil
	}
}
