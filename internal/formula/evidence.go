package formula

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// MoleculeEvidence is a generation-consistent proof bundle for one run.
type MoleculeEvidence struct {
	Run      indexstore.MoleculeRunRecord
	Snapshot dependency.GraphSnapshot
	Gates    []indexstore.GateStateRecord
}

type MoleculeEvidenceSource interface {
	Load(context.Context, string, string) (MoleculeEvidence, error)
}

// IndexstoreMoleculeEvidenceSource binds the graph proof to run and gate rows
// and rejects active-generation drift instead of combining generations.
type IndexstoreMoleculeEvidenceSource struct {
	Store    indexstore.Store
	Policies dependency.PolicyProvider
}

func (s IndexstoreMoleculeEvidenceSource) Load(ctx context.Context, repository, runID string) (MoleculeEvidence, error) {
	if s.Store == nil || s.Policies == nil {
		return MoleculeEvidence{}, fmt.Errorf("molecule evidence store and policy provider are required")
	}
	var out MoleculeEvidence
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		snapshot, err := dependency.NewIndexStoreSource(evidenceReadStore{tx: tx}, s.Policies).Load(ctx, repository)
		if err != nil {
			return err
		}
		out.Snapshot = snapshot
		active := snapshot.GenerationID
		if active == "" {
			return fmt.Errorf("%w: active molecule generation is unavailable", indexstore.ErrRevisionNotFound)
		}
		run, found, err := tx.MoleculeRun(ctx, indexstore.MoleculeRunKey{Repository: repository, RunID: runID}, active)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: molecule run %s", indexstore.ErrRevisionNotFound, runID)
		}
		out.Run = run
		out.Gates = []indexstore.GateStateRecord{}
		seen := map[string]struct{}{}
		for _, edge := range run.Run.Edges {
			if edge.GateID == "" {
				continue
			}
			key := edge.SourceTaskID + "\x00" + edge.GateID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			record, present, err := tx.GateState(ctx, indexstore.GateKey{Repository: repository, SourceTaskID: edge.SourceTaskID, GateID: edge.GateID}, active)
			if err != nil {
				return err
			}
			if present {
				out.Gates = append(out.Gates, record)
			}
		}
		return nil
	})
	if err != nil {
		return MoleculeEvidence{}, err
	}
	return out, nil
}

// evidenceReadStore lets the dependency snapshot builder share the caller's
// already-open read transaction. Mutating or closing this adapter is forbidden.
type evidenceReadStore struct{ tx indexstore.ReadTx }

func (s evidenceReadStore) SchemaVersion(context.Context) (int, error) { return 0, nil }
func (s evidenceReadStore) View(_ context.Context, read func(indexstore.ReadTx) error) error {
	return read(s.tx)
}
func (evidenceReadStore) Write(context.Context, func(indexstore.WriteTx) error) error {
	return fmt.Errorf("molecule evidence transaction is read-only")
}
func (evidenceReadStore) Close() error { return nil }

type evidenceHumanGateProvider struct {
	generation string
	records    map[indexstore.GateKey]indexstore.GateStateRecord
}

func newEvidenceHumanGateProvider(evidence MoleculeEvidence) dependency.HumanGateStateProvider {
	records := make(map[indexstore.GateKey]indexstore.GateStateRecord, len(evidence.Gates))
	for _, record := range evidence.Gates {
		records[record.Key] = record
	}
	return evidenceHumanGateProvider{generation: evidence.Snapshot.GenerationID, records: records}
}

func (p evidenceHumanGateProvider) ResolveHumanGate(_ context.Context, request dependency.HumanGateRequest) (dependency.HumanGateResult, error) {
	if request.GenerationID != p.generation {
		return dependency.HumanGateResult{State: dependency.ResolutionUnresolved, Detail: "gate proof generation changed"}, nil
	}
	record, found := p.records[indexstore.GateKey{Repository: request.Repository, SourceTaskID: request.SourceTaskID, GateID: request.GateID}]
	if !found || record.RunID != request.RunID {
		return dependency.HumanGateResult{State: dependency.ResolutionUnresolved, Detail: "human gate proof is missing"}, nil
	}
	if record.Completeness != indexstore.CompletenessComplete || record.ProofRevision == "" || record.WinnerEventID == "" {
		return dependency.HumanGateResult{State: dependency.ResolutionUnresolved, Detail: "human gate proof is incomplete"}, nil
	}
	switch record.Decision {
	case "approved":
		return dependency.HumanGateResult{State: dependency.ResolutionSatisfied, ProofRevision: record.ProofRevision}, nil
	case "rejected":
		return dependency.HumanGateResult{State: dependency.ResolutionUnsatisfied, ProofRevision: record.ProofRevision, Detail: "human gate was rejected"}, nil
	default:
		return dependency.HumanGateResult{State: dependency.ResolutionUnresolved, Detail: "human gate decision is invalid"}, nil
	}
}
