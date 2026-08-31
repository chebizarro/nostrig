package formula

import (
	"context"
	"encoding/json"
	"errors"
)

// Validate runs the same resolver and compiler used by cook and returns a
// stable report without exposing supplied variable values.
func Validate(ctx context.Context, source SourceFormula, bindings map[string]json.RawMessage, resolver Resolver) ValidationReport {
	report := ValidationReport{
		Source: source.Origin, FormulaID: source.FormulaID, Category: source.Category,
		Counts:             ValidationCounts{Variables: len(source.Variables), Steps: len(source.Steps), Dependencies: len(source.Dependencies), Components: len(source.Components)},
		ComponentRevisions: []RevisionProvenance{}, Warnings: []ValidationIssue{}, Errors: []ValidationIssue{},
	}
	proto, err := Cook(ctx, source, bindings, resolver)
	if err != nil {
		var typed *Error
		if errors.As(err, &typed) {
			report.Errors = append(report.Errors, ValidationIssue{Code: typed.Code, Path: typed.Path, Detail: typed.Detail})
		} else {
			report.Errors = append(report.Errors, ValidationIssue{Code: CodeDecode, Detail: err.Error()})
		}
		return report
	}
	report.FormulaID = proto.FormulaID
	report.Revision = proto.FormulaRevision
	report.Category = proto.Category
	report.Counts = ValidationCounts{Variables: len(proto.Variables), Steps: len(proto.Steps), Dependencies: len(proto.Dependencies), Components: len(proto.Provenance) - 1}
	if len(proto.Provenance) > 1 {
		report.ComponentRevisions = append(report.ComponentRevisions, proto.Provenance[1:]...)
	}
	return report
}
