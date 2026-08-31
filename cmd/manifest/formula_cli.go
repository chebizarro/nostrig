package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/spf13/cobra"
)

type formulaValidationEnvelope struct {
	Schema string `json:"schema"`
	formula.ValidationReport
}

type formulaSourceOptions struct {
	format      string
	variables   []string
	formulaRoot string
}

func newFormulaCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "formula", Short: "Validate and manage declarative workflow formulas"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newFormulaValidateCmd())
	return cmd
}

func newFormulaValidateCmd() *cobra.Command {
	var opts formulaSourceOptions
	cmd := &cobra.Command{
		Use: "validate <file|->", Short: "Strictly validate a local YAML or JSON formula", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			source, bindings, resolver, err := loadFormulaSource(cmd.Context(), cmd.InOrStdin(), args[0], opts)
			if err != nil {
				report := formula.ValidationReport{Source: args[0], ComponentRevisions: []formula.RevisionProvenance{}, Warnings: []formula.ValidationIssue{}, Errors: []formula.ValidationIssue{formulaIssue(err)}}
				if outputErr := emitFormulaValidation(cmd, report); outputErr != nil {
					return outputErr
				}
				return exitError(exitConflict, fmt.Errorf("formula validation failed"))
			}
			report := formula.Validate(cmd.Context(), source, bindings, resolver)
			if err := emitFormulaValidation(cmd, report); err != nil {
				return err
			}
			if len(report.Errors) != 0 {
				return exitError(exitConflict, fmt.Errorf("formula validation failed"))
			}
			return nil
		},
	}
	addFormulaSourceFlags(cmd, &opts)
	return cmd
}

func addFormulaSourceFlags(cmd *cobra.Command, opts *formulaSourceOptions) {
	cmd.Flags().StringVar(&opts.format, "format", "", "Source format: yaml or json; required for stdin")
	cmd.Flags().StringArrayVar(&opts.variables, "var", nil, "Typed variable binding name=json-value (repeatable)")
	cmd.Flags().StringVar(&opts.formulaRoot, "formula-root", "", "Root directory allowed for local component paths")
}

func loadFormulaSource(ctx context.Context, stdin io.Reader, path string, opts formulaSourceOptions) (formula.SourceFormula, map[string]json.RawMessage, formula.Resolver, error) {
	if err := ctx.Err(); err != nil {
		return formula.SourceFormula{}, nil, nil, err
	}
	source, _, err := formula.ReadSource(path, opts.format, stdin)
	if err != nil {
		return formula.SourceFormula{}, nil, nil, err
	}
	bindings, err := parseFormulaVariables(opts.variables)
	if err != nil {
		return formula.SourceFormula{}, nil, nil, err
	}
	root, err := formula.FormulaRoot(source, opts.formulaRoot)
	if err != nil {
		return formula.SourceFormula{}, nil, nil, err
	}
	return source, bindings, formula.FileResolver{Root: root}, nil
}

func parseFormulaVariables(values []string) (map[string]json.RawMessage, error) {
	output := make(map[string]json.RawMessage, len(values))
	for _, value := range values {
		name, encoded, ok := strings.Cut(value, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || encoded == "" {
			return nil, fmt.Errorf("--var must use name=json-value")
		}
		if _, duplicate := output[name]; duplicate {
			return nil, fmt.Errorf("duplicate --var %q", name)
		}
		decoder := json.NewDecoder(strings.NewReader(encoded))
		decoder.UseNumber()
		var typed any
		if err := decoder.Decode(&typed); err != nil {
			return nil, fmt.Errorf("--var %s must contain valid JSON", name)
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			return nil, fmt.Errorf("--var %s must contain one JSON value", name)
		}
		canonical, err := json.Marshal(typed)
		if err != nil {
			return nil, fmt.Errorf("encode --var %s: %w", name, err)
		}
		output[name] = canonical
	}
	return output, nil
}

func formulaIssue(err error) formula.ValidationIssue {
	var typed *formula.Error
	if errors.As(err, &typed) {
		return formula.ValidationIssue{Code: typed.Code, Path: typed.Path, Detail: typed.Detail}
	}
	return formula.ValidationIssue{Code: formula.CodeDecode, Detail: err.Error()}
}

func emitFormulaValidation(cmd *cobra.Command, report formula.ValidationReport) error {
	if report.ComponentRevisions == nil {
		report.ComponentRevisions = []formula.RevisionProvenance{}
	}
	if report.Warnings == nil {
		report.Warnings = []formula.ValidationIssue{}
	}
	if report.Errors == nil {
		report.Errors = []formula.ValidationIssue{}
	}
	sort.Slice(report.Errors, func(i, j int) bool {
		if report.Errors[i].Code != report.Errors[j].Code {
			return report.Errors[i].Code < report.Errors[j].Code
		}
		if report.Errors[i].Path != report.Errors[j].Path {
			return report.Errors[i].Path < report.Errors[j].Path
		}
		return report.Errors[i].Detail < report.Errors[j].Detail
	})
	envelope := formulaValidationEnvelope{Schema: "nostrig.formula-validation.v1", ValidationReport: report}
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), envelope)
	}
	valid := len(report.Errors) == 0
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "formula\t%s\t%s\t%s\t%s\t%t\t%d\t%d\t%d\t%d\n", report.Source, report.FormulaID, report.Revision,
		report.Category, valid, report.Counts.Variables, report.Counts.Steps, report.Counts.Dependencies, report.Counts.Components); err != nil {
		return err
	}
	for _, component := range report.ComponentRevisions {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "component\t%s\t%s\t%s\t%s\n", component.Alias, component.FormulaID, component.Revision, component.Coordinate); err != nil {
			return err
		}
	}
	for _, warning := range report.Warnings {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "warning\t%s\t%s\t%s\n", warning.Code, warning.Path, warning.Detail); err != nil {
			return err
		}
	}
	for _, issue := range report.Errors {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "error\t%s\t%s\t%s\n", issue.Code, issue.Path, issue.Detail); err != nil {
			return err
		}
	}
	return nil
}
