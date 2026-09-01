package formula

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

type PublishedRun struct {
	PublishedReadEvidence
	Found bool                         `json:"found"`
	Run   indexstore.MoleculeRunRecord `json:"run,omitempty"`
}

type RunService struct {
	Store         indexstore.Store
	Repository    string
	Evidence      MoleculeEvidenceSource
	Policies      dependency.PolicyProvider
	Claims        dependency.ClaimStateProvider
	GateResolvers dependency.GateResolverRegistry
}

func (s RunService) Get(ctx context.Context, identifier string) (PublishedRun, error) {
	if s.Store == nil || s.Repository == "" || identifier == "" {
		return PublishedRun{}, fmt.Errorf("run index, repository, and identifier are required")
	}
	result := PublishedRun{}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, s.Repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("active molecule generation is unavailable")
		}
		coverage, err := tx.Coverage(ctx, s.Repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, s.Repository)
		if err != nil {
			return err
		}
		completeness, _ := indexstore.AggregateCoverage(coverage, gaps)
		result.PublishedReadEvidence = PublishedReadEvidence{Repository: s.Repository, GenerationID: generation, Completeness: completeness, Gaps: append([]indexstore.CoverageGap(nil), gaps...)}
		page, err := tx.ListMoleculeRuns(ctx, generation, indexstore.MoleculeRunQuery{Repository: s.Repository, RunID: identifier})
		if err != nil {
			return err
		}
		if len(page.Runs) == 0 {
			page, err = tx.ListMoleculeRuns(ctx, generation, indexstore.MoleculeRunQuery{Repository: s.Repository, InstanceKey: identifier})
			if err != nil {
				return err
			}
		}
		if len(page.Runs) > 1 {
			return fmt.Errorf("molecule identifier is ambiguous")
		}
		if len(page.Runs) == 1 {
			result.Found, result.Run = true, page.Runs[0]
		}
		return nil
	})
	return result, err
}
