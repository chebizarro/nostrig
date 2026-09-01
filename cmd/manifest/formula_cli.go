package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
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
	cmd.AddCommand(newFormulaValidateCmd(), newFormulaPublishCmd(), newFormulaListCmd())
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

type formulaListEnvelope struct {
	Schema string `json:"schema"`
	formula.FormulaListResult
}

func newFormulaPublishCmd() *cobra.Command {
	var format, repository, expectedEventID, indexDB string
	mutation := defaultMutationOptions()
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	cmd := &cobra.Command{Use: "publish <file|->", Short: "Publish an exact caller-signed formula entity", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if repository == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
		}
		source, _, err := formula.ReadSource(args[0], format, cmd.InOrStdin())
		if err != nil {
			return exitError(exitConflict, err)
		}
		for _, component := range source.Components {
			if strings.TrimSpace(component.Path) != "" {
				return exitError(exitUsage, fmt.Errorf("published formulas cannot contain local component paths"))
			}
		}
		var resolver formula.Resolver
		var store indexstore.Store
		if len(source.Components) > 0 {
			indexed := indexedReadOptions{indexDB: indexDB, repoAddr: repository, timeout: mutation.timeout}
			if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
				return err
			}
			repository, indexDB = indexed.repoAddr, indexed.indexDB
			store, err = indexsqlite.OpenReadOnly(cmd.Context(), indexDB, indexsqlite.Options{})
			if err != nil {
				return exitError(exitIncomplete, fmt.Errorf("open formula index: %w", err))
			}
			defer store.Close()
			resolver = formula.PublishedResolver{Store: store, Repository: repository}
		}
		canonical, err := formula.Normalize(cmd.Context(), source, resolver)
		if err != nil {
			return exitError(exitConflict, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		entityEvent, err := nip34.BuildFormulaEntityEvent(canonical, repository, time.Now().UTC())
		if err != nil {
			return exitError(exitUsage, err)
		}
		if err = signer.SignEvent(cmd.Context(), entityEvent); err != nil {
			return err
		}
		params := map[string]any{"repo_addr": repository, "formula_event": entityEvent}
		if expectedEventID != "" {
			params["expected_event_id"] = expectedEventID
		}
		command, err := buildAgentCommand("formula-publish", mutation, params)
		if err != nil {
			return err
		}
		return runSignedFormulaCommand(cmd, command, entityEvent, canonical, mutation, signer)
	}}
	cmd.Flags().StringVar(&format, "format", "", "Source format: yaml or json; required for stdin")
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed formula event ID when replacing")
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index used for published component resolution")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func runSignedFormulaCommand(cmd *cobra.Command, command, formulaEvent *gonostr.Event, definition protocol.FormulaV1, opts mutationOptions, signer nip34.Signer) error {
	envelope := mutationEnvelope{Schema: "nostrig.formula-publication.v1", Operation: "formula-publish", DryRun: opts.dryRun, SubmittedEvidenceIDs: []string{}, EvidenceIDs: []string{}}
	if opts.dryRun {
		envelope.Event = command
		envelope.Result, _ = json.Marshal(map[string]any{"formula_id": definition.FormulaID, "formula_revision": definition.Revision, "formula_event_id": formulaEvent.ID.Hex(), "formula_event": formulaEvent})
		return writeJSON(cmd.OutOrStdout(), envelope)
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	result, err := exchangeSignedAgentRequest(ctx, command, opts, signer, !opts.noWait)
	envelope.RequestEventID, envelope.PublishedEventID, envelope.ResponseEventID = result.requestID, result.publishedID, result.responseID
	envelope.CorrelationID, envelope.Ambiguous = result.correlation, result.ambiguous
	if err != nil {
		envelope.Error = err.Error()
		if agentJSON(cmd) {
			_ = writeJSON(cmd.OutOrStdout(), envelope)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return exitError(exitTimeout, err)
		}
		return err
	}
	if !opts.noWait {
		envelope.Acknowledged = true
		envelope.Result = result.result
		envelope.Error, envelope.ErrorCode, envelope.ErrorData = result.remoteError, result.remoteCode, result.remoteData
		if envelope.Error == "" {
			var ack struct {
				FormulaID       string `json:"formula_id"`
				FormulaRevision string `json:"formula_revision"`
				FormulaEventID  string `json:"formula_event_id"`
			}
			if json.Unmarshal(envelope.Result, &ack) != nil || ack.FormulaID != definition.FormulaID || ack.FormulaRevision != definition.Revision || ack.FormulaEventID != formulaEvent.ID.Hex() {
				envelope.Error = "formula ACK does not match submitted entity"
			}
		}
	}
	if agentJSON(cmd) {
		if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "formula-publish\t%s\t%s\n", definition.FormulaID, formulaEvent.ID.Hex()); err != nil {
			return err
		}
	}
	if envelope.Error != "" {
		code := exitRejected
		if envelope.ErrorCode == taskfabric.ConflictErrorCode || strings.Contains(strings.ToLower(envelope.Error), "stale") {
			code = exitConflict
		}
		return exitError(code, fmt.Errorf("remote command rejected: %s", envelope.Error))
	}
	return nil
}

func newFormulaListCmd() *cobra.Command {
	var indexDB, repository, formulaID, category string
	var allowIncomplete bool
	var timeout time.Duration
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	timeout = 30 * time.Second
	cmd := &cobra.Command{Use: "list", Short: "List formulas from the local active index without relay access", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		opts := indexedReadOptions{indexDB: indexDB, repoAddr: repository, timeout: timeout, allowIncomplete: allowIncomplete}
		if err := resolveIndexedReadOptions(cmd, &opts); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
		defer cancel()
		store, err := indexsqlite.OpenReadOnly(ctx, opts.indexDB, indexsqlite.Options{})
		if err != nil {
			return exitError(exitIncomplete, fmt.Errorf("open formula index: %w", err))
		}
		defer store.Close()
		query := indexstore.FormulaQuery{Repository: opts.repoAddr, FormulaID: strings.TrimSpace(formulaID), Category: protocol.FormulaCategory(strings.TrimSpace(category))}
		if query.Category != "" && !query.Category.Valid() {
			return exitError(exitUsage, fmt.Errorf("invalid formula category %q", category))
		}
		result, err := (formula.PublishedService{Store: store, Repository: opts.repoAddr}).List(ctx, query)
		if err != nil {
			return err
		}
		if result.Completeness != indexstore.CompletenessComplete && !allowIncomplete {
			return exitError(exitIncomplete, fmt.Errorf("formula index evidence is incomplete"))
		}
		envelope := formulaListEnvelope{Schema: "nostrig.formula-list.v1", FormulaListResult: result}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), envelope)
		}
		if result.Completeness != indexstore.CompletenessComplete {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "# generation=%s completeness=%s\n", result.GenerationID, result.Completeness); err != nil {
				return err
			}
		}
		for _, item := range result.Formulas {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "formula\t%s\t%s\t%s\t%s\t%s\n", item.Formula.FormulaID, item.Revision, item.Formula.Category, item.FormulaEventID, item.Author); err != nil {
				return err
			}
		}
		return nil
	}}
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to environment and workspace")
	cmd.Flags().StringVar(&formulaID, "formula-id", "", "Exact formula ID")
	cmd.Flags().StringVar(&category, "category", "", "Exact category: work, swarm, or patrol")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Allow qualified incomplete local evidence")
	cmd.Flags().DurationVar(&timeout, "timeout", timeout, "Bound for the local indexed read")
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
