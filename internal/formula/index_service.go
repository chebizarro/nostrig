package formula

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type PublishedReadEvidence struct {
	Repository   string                   `json:"repository"`
	GenerationID string                   `json:"generation_id"`
	Completeness indexstore.Completeness  `json:"completeness"`
	Gaps         []indexstore.CoverageGap `json:"gaps"`
}

type PublishedFormula struct {
	Repository          string                   `json:"repository"`
	GenerationID        string                   `json:"generation_id"`
	Completeness        indexstore.Completeness  `json:"completeness"`
	Gaps                []indexstore.CoverageGap `json:"gaps"`
	FormulaEventID      string                   `json:"formula_event_id"`
	Author              string                   `json:"author"`
	Revision            string                   `json:"revision"`
	CanonicalDataDigest string                   `json:"canonical_data_digest"`
	Formula             protocol.FormulaV1       `json:"formula"`
}

type FormulaListResult struct {
	PublishedReadEvidence
	Formulas []PublishedFormula `json:"formulas"`
}
type FormulaReadResult struct {
	PublishedReadEvidence
	Found   bool             `json:"found"`
	Formula PublishedFormula `json:"formula,omitempty"`
}

type PublishedService struct {
	Store      indexstore.Store
	Repository string
}

func (s PublishedService) List(ctx context.Context, query indexstore.FormulaQuery) (FormulaListResult, error) {
	if s.Store == nil {
		return FormulaListResult{}, fmt.Errorf("formula index is unavailable")
	}
	if query.Repository == "" {
		query.Repository = s.Repository
	}
	result := FormulaListResult{}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil {
			return e
		}
		if !found {
			return fmt.Errorf("active formula generation is unavailable")
		}
		page, e := tx.ListFormulas(ctx, generation, query)
		if e != nil {
			return e
		}
		coverage, e := tx.Coverage(ctx, query.Repository)
		if e != nil {
			return e
		}
		gaps, e := tx.OpenGaps(ctx, query.Repository)
		if e != nil {
			return e
		}
		completeness, _ := indexstore.AggregateCoverage(coverage, gaps)
		result.PublishedReadEvidence = PublishedReadEvidence{Repository: query.Repository, GenerationID: generation, Completeness: completeness, Gaps: append([]indexstore.CoverageGap(nil), gaps...)}
		result.Formulas = make([]PublishedFormula, 0, len(page.Formulas))
		for _, record := range page.Formulas {
			itemCompleteness := completeness
			if record.Completeness != indexstore.CompletenessComplete {
				itemCompleteness = record.Completeness
			}
			result.Formulas = append(result.Formulas, publishedFormula(record, generation, itemCompleteness, gaps))
		}
		return nil
	})
	return result, err
}

func (s PublishedService) Get(ctx context.Context, formulaID string) (FormulaReadResult, error) {
	list, err := s.List(ctx, indexstore.FormulaQuery{Repository: s.Repository, FormulaID: formulaID})
	if err != nil {
		return FormulaReadResult{}, err
	}
	out := FormulaReadResult{PublishedReadEvidence: list.PublishedReadEvidence}
	if len(list.Formulas) > 0 {
		out.Found = true
		out.Formula = list.Formulas[0]
	}
	return out, nil
}

func publishedFormula(record indexstore.FormulaRecord, generation string, completeness indexstore.Completeness, gaps []indexstore.CoverageGap) PublishedFormula {
	return PublishedFormula{Repository: record.Key.Repository, GenerationID: generation, Completeness: completeness, Gaps: append([]indexstore.CoverageGap(nil), gaps...), FormulaEventID: record.EventID, Author: record.Author, Revision: record.Formula.Revision, CanonicalDataDigest: record.CanonicalDataDigest, Formula: record.Formula}
}

type PublishedResolver struct {
	Store      indexstore.Store
	Repository string
}

func (r PublishedResolver) ResolveFormula(ctx context.Context, reference FormulaReference) (ResolvedFormula, error) {
	coordinate := strings.TrimSpace(reference.Coordinate)
	revision := strings.TrimSpace(reference.Revision)
	parts := strings.SplitN(coordinate, ":", 3)
	if len(parts) != 3 {
		return ResolvedFormula{}, domainError(CodeDecode, coordinate, "invalid formula coordinate")
	}
	kind, err := strconv.Atoi(parts[0])
	if err != nil || kind != protocol.KindCollaborationEntity {
		return ResolvedFormula{}, domainError(CodeDecode, coordinate, "formula coordinate must use kind %d", protocol.KindCollaborationEntity)
	}
	d, err := protocol.ParseDValue(parts[2])
	if err != nil || d.Namespace != "formula" {
		return ResolvedFormula{}, domainError(CodeDecode, coordinate, "coordinate is not a formula")
	}
	if r.Repository != "" && d.Scope != r.Repository {
		return ResolvedFormula{}, domainError(CodeDecode, coordinate, "formula repository mismatch")
	}
	service := PublishedService{Store: r.Store, Repository: d.Scope}
	read, err := service.Get(ctx, d.ID)
	if err != nil {
		return ResolvedFormula{}, err
	}
	if !read.Found {
		return ResolvedFormula{}, domainError(CodeDecode, coordinate, "published formula not found")
	}
	if revision == "" || read.Formula.Revision != revision {
		return ResolvedFormula{}, domainError(CodeDecode, coordinate, "published formula revision mismatch")
	}
	if read.Formula.Completeness != indexstore.CompletenessComplete {
		return ResolvedFormula{}, domainError(CodeDecode, coordinate, "published formula evidence is incomplete")
	}
	return ResolvedFormula{Source: sourceFromPublished(read.Formula.Formula, coordinate), Coordinate: coordinate, Revision: revision}, nil
}

func sourceFromPublished(f protocol.FormulaV1, origin string) SourceFormula {
	components := make([]SourceComponent, len(f.Components))
	for i, c := range f.Components {
		components[i] = SourceComponent{Alias: c.Alias, FormulaCoordinate: c.FormulaCoordinate, Revision: c.Revision, Bindings: c.Bindings}
	}
	return SourceFormula{Schema: f.Schema, FormulaID: f.FormulaID, Revision: f.Revision, Name: f.Name, Description: f.Description, Category: f.Category, Variables: f.Variables, Steps: f.Steps, Dependencies: f.Dependencies, Components: components, Origin: origin}
}
