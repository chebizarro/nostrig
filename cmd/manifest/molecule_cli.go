package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/statepath"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

type moleculeCookEnvelope struct {
	Schema       string          `json:"schema"`
	ArtifactPath string          `json:"artifact_path"`
	Proto        formula.ProtoV1 `json:"proto"`
}

func newMoleculeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "molecule", Short: "Cook and run deterministic workflow molecules"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newMoleculeCookCmd(), newMoleculePourCmd(), newMoleculeShowCmd(), newMoleculeProgressCmd(), newMoleculeReadyCmd(), newMoleculePromoteCmd(), newMoleculeBurnCmd(), newMoleculeGateCmd())
	return cmd
}

func newMoleculeCookCmd() *cobra.Command {
	var opts formulaSourceOptions
	var outputPath, indexDB, repository, revision string
	var timeout time.Duration
	timeout = 30 * time.Second
	cmd := &cobra.Command{
		Use: "cook <file|formula-coordinate>", Short: "Cook a local formula into a deterministic reusable proto", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var source formula.SourceFormula
			var bindings map[string]json.RawMessage
			var resolver formula.Resolver
			var err error
			if strings.HasPrefix(strings.TrimSpace(args[0]), "30910:") {
				if strings.TrimSpace(revision) == "" {
					return exitError(exitUsage, fmt.Errorf("--revision is required for a published formula coordinate"))
				}
				indexed := indexedReadOptions{indexDB: indexDB, repoAddr: repository, timeout: timeout}
				if err = resolveIndexedReadOptions(cmd, &indexed); err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
				defer cancel()
				store, openErr := indexsqlite.OpenReadOnly(ctx, indexed.indexDB, indexsqlite.Options{})
				if openErr != nil {
					return exitError(exitIncomplete, fmt.Errorf("open formula index: %w", openErr))
				}
				defer store.Close()
				published := formula.PublishedResolver{Store: store, Repository: indexed.repoAddr}
				resolved, resolveErr := published.ResolveFormula(ctx, formula.FormulaReference{Coordinate: strings.TrimSpace(args[0]), Revision: strings.TrimSpace(revision)})
				if resolveErr != nil {
					return exitError(exitIncomplete, resolveErr)
				}
				source = resolved.Source
				bindings, err = parseFormulaVariables(opts.variables)
				resolver = published
			} else {
				source, bindings, resolver, err = loadFormulaSource(cmd.Context(), cmd.InOrStdin(), args[0], opts)
			}
			if err != nil {
				return exitError(exitConflict, err)
			}
			proto, err := formula.Cook(cmd.Context(), source, bindings, resolver)
			if err != nil {
				if errors.Is(err, cmd.Context().Err()) {
					return err
				}
				return exitError(exitConflict, err)
			}
			artifactPath, err := writeCookedProto(outputPath, proto)
			if err != nil {
				return err
			}
			envelope := moleculeCookEnvelope{Schema: "nostrig.molecule-proto.v1", ArtifactPath: artifactPath, Proto: proto}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "proto\t%s\t%s\t%s\t%s\t%d\t%d\t%d\n", proto.ProtoDigest, proto.FormulaID,
				proto.FormulaRevision, artifactPath, len(proto.Variables), len(proto.Steps), len(proto.Dependencies))
			return err
		},
	}
	addFormulaSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&outputPath, "out", "", "Write the proto atomically to this path; defaults to the shared workspace proto store")
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index for published formula resolution")
	cmd.Flags().StringVar(&repository, "repo-addr", "", "Repository coordinate for published formula resolution")
	cmd.Flags().StringVar(&revision, "revision", "", "Exact published formula revision")
	cmd.Flags().DurationVar(&timeout, "timeout", timeout, "Bound for the local indexed read")
	return cmd
}

func newMoleculePourCmd() *cobra.Command {
	var repository, instanceKey, policy, policyEventID, mode, displayPrefix, rootAlias, teamID, expectedGeneration string
	var variables []string
	var ttlSeconds int64
	var ttl time.Duration
	var wisp, allocateDisplayIDs bool
	mutation := defaultMutationOptions()
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	policy = strings.TrimSpace(envutil.Get("MANIFEST_POLICY"))
	policyEventID = strings.TrimSpace(envutil.Get("MANIFEST_POLICY_EVENT_ID"))
	mode = string(protocol.MoleculeModePersistent)
	cmd := &cobra.Command{Use: "pour <proto-file|proto-digest>", Short: "Instantiate a persistent molecule through the durable task pipeline", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if repository == "" || instanceKey == "" || policy == "" || policyEventID == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr, --instance-key, --policy, and --policy-event-id are required"))
		}
		if wisp {
			mode = string(protocol.MoleculeModeWisp)
		}
		if ttl != 0 {
			if ttl%time.Second != 0 {
				return exitError(exitUsage, fmt.Errorf("--ttl must use whole seconds"))
			}
			if ttlSeconds != 0 && ttlSeconds != int64(ttl/time.Second) {
				return exitError(exitUsage, fmt.Errorf("--ttl and --ttl-seconds disagree"))
			}
			ttlSeconds = int64(ttl / time.Second)
		}
		if !protocol.MoleculeMode(mode).Valid() {
			return exitError(exitUsage, fmt.Errorf("invalid molecule mode %q", mode))
		}
		if protocol.MoleculeMode(mode) == protocol.MoleculeModePersistent && ttlSeconds != 0 {
			return exitError(exitUsage, fmt.Errorf("persistent molecule pour forbids TTL"))
		}
		if protocol.MoleculeMode(mode) == protocol.MoleculeModeWisp && ttlSeconds == 0 {
			return exitError(exitUsage, fmt.Errorf("wisp molecule pour requires --ttl"))
		}
		proto, err := loadMoleculeProto(args[0])
		if err != nil {
			return exitError(exitConflict, err)
		}
		bindings, err := parseFormulaVariables(variables)
		if err != nil {
			return exitError(exitUsage, err)
		}
		params := map[string]any{
			"repo_addr": repository, "proto": proto, "bindings": bindings, "instance_key": strings.TrimSpace(instanceKey),
			"category": proto.Category, "mode": mode, "evaluation_time": time.Now().UTC().Unix(), "policy": policy, "policy_event_id": policyEventID,
		}
		if ttlSeconds != 0 {
			params["ttl_seconds"] = ttlSeconds
		}
		if expectedGeneration != "" {
			params["expected_generation"] = expectedGeneration
		}
		if allocateDisplayIDs {
			params["allocate_display_ids"] = true
		}
		if displayPrefix != "" {
			params["display_prefix"] = displayPrefix
		}
		if rootAlias != "" {
			params["root_alias"] = rootAlias
		}
		if teamID != "" {
			params["team_id"] = teamID
		}
		command, err := buildAgentCommand("molecule-pour", mutation, params)
		if err != nil {
			return err
		}
		return runAgentCommandWithSchema(cmd, "nostrig.molecule-pour.v1", "molecule.pour", command, mutation, nil)
	}}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&instanceKey, "instance-key", "", "Stable idempotency key for this molecule instance")
	cmd.Flags().StringArrayVar(&variables, "var", nil, "Final typed variable binding name=json-value (repeatable)")
	cmd.Flags().StringVar(&policy, "policy", policy, "Pinned repository policy coordinate; defaults to MANIFEST_POLICY")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", policyEventID, "Pinned policy event ID; defaults to MANIFEST_POLICY_EVENT_ID")
	cmd.Flags().StringVar(&mode, "mode", mode, "Molecule mode (persistent or wisp)")
	cmd.Flags().BoolVar(&wisp, "wisp", false, "Pour a temporary wisp")
	cmd.Flags().DurationVar(&ttl, "ttl", 0, "Bounded wisp lifetime (60s to 720h)")
	cmd.Flags().Int64Var(&ttlSeconds, "ttl-seconds", 0, "Bounded wisp lifetime in seconds (compatibility alias)")
	cmd.Flags().StringVar(&expectedGeneration, "expected-generation", "", "Expected active index generation")
	cmd.Flags().BoolVar(&allocateDisplayIDs, "allocate-display-ids", false, "Reserve permanent display aliases for every task")
	cmd.Flags().StringVar(&displayPrefix, "display-prefix", "", "Display alias prefix for the root")
	cmd.Flags().StringVar(&rootAlias, "root-alias", "", "Preferred permanent root alias")
	cmd.Flags().StringVar(&teamID, "team-id", "", "Display alias team namespace")
	addMutationFlags(cmd, &mutation)
	return cmd
}

type moleculeShowEnvelope struct {
	Schema string `json:"schema"`
	formula.PublishedRun
}

func newMoleculeShowCmd() *cobra.Command {
	var indexDB, repository string
	var allowIncomplete bool
	var timeout time.Duration
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	timeout = 30 * time.Second
	cmd := &cobra.Command{Use: "show <run-id|instance-key>", Short: "Read an indexed molecule run offline", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		opts := indexedReadOptions{indexDB: indexDB, repoAddr: repository, timeout: timeout, allowIncomplete: allowIncomplete}
		if err := resolveIndexedReadOptions(cmd, &opts); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
		defer cancel()
		store, err := indexsqlite.OpenReadOnly(ctx, opts.indexDB, indexsqlite.Options{})
		if err != nil {
			return exitError(exitIncomplete, fmt.Errorf("open molecule index: %w", err))
		}
		defer store.Close()
		result, err := (formula.RunService{Store: store, Repository: opts.repoAddr}).Get(ctx, strings.TrimSpace(args[0]))
		if err != nil {
			return err
		}
		if !result.Found {
			return exitError(exitNotFound, fmt.Errorf("molecule run %q was not found", args[0]))
		}
		if result.Completeness != indexstore.CompletenessComplete && !allowIncomplete {
			return exitError(exitIncomplete, fmt.Errorf("molecule index evidence is incomplete"))
		}
		envelope := moleculeShowEnvelope{Schema: "nostrig.molecule-show.v1", PublishedRun: result}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), envelope)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "molecule\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", result.Run.Run.RunID, result.Run.Run.InstanceKey, result.Run.Run.Lifecycle, result.Run.Run.PlanDigest, result.Run.EventID, result.GenerationID, result.Completeness)
		return err
	}}
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to environment and workspace")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Allow qualified incomplete local evidence")
	cmd.Flags().DurationVar(&timeout, "timeout", timeout, "Bound for the local indexed read")
	return cmd
}

type moleculeAnalysisOptions struct {
	indexDB, repository, dependencyPolicy, at string
	allowIncomplete                           bool
	timeout                                   time.Duration
}

func defaultMoleculeAnalysisOptions() moleculeAnalysisOptions {
	return moleculeAnalysisOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")),
		dependencyPolicy: strings.TrimSpace(envutil.Get("MANIFEST_DEPENDENCY_POLICY")), timeout: 30 * time.Second}
}

func addMoleculeAnalysisFlags(cmd *cobra.Command, opts *moleculeAnalysisOptions) {
	cmd.Flags().StringVar(&opts.indexDB, "index-db", "", "Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Repository coordinate")
	cmd.Flags().StringVar(&opts.dependencyPolicy, "dependency-policy", opts.dependencyPolicy, "Dependency policy JSON used by the readiness engine")
	cmd.Flags().StringVar(&opts.at, "at", "", "UTC evaluation time (RFC3339 or Unix seconds; defaults to now)")
	cmd.Flags().BoolVar(&opts.allowIncomplete, "allow-incomplete", false, "Allow qualified incomplete indexed evidence")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the local indexed read")
}

func moleculeAnalysisService(cmd *cobra.Command, opts moleculeAnalysisOptions) (*indexsqlite.Store, formula.RunService, time.Time, error) {
	indexed := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repository, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
		return nil, formula.RunService{}, time.Time{}, err
	}
	at, err := readinessEvaluationTime(opts.at)
	if err != nil {
		return nil, formula.RunService{}, time.Time{}, exitError(exitUsage, err)
	}
	body, err := os.ReadFile(strings.TrimSpace(opts.dependencyPolicy))
	if err != nil {
		return nil, formula.RunService{}, time.Time{}, exitError(exitIncomplete, fmt.Errorf("read dependency policy: %w", err))
	}
	policy, err := dependency.DecodePolicy(body)
	if err != nil {
		return nil, formula.RunService{}, time.Time{}, exitError(exitIncomplete, fmt.Errorf("decode dependency policy: %w", err))
	}
	if policy.Repository != indexed.repoAddr {
		return nil, formula.RunService{}, time.Time{}, exitError(exitIncomplete, fmt.Errorf("dependency policy repository %q does not match %q", policy.Repository, indexed.repoAddr))
	}
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), indexed.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, formula.RunService{}, time.Time{}, exitError(exitIncomplete, fmt.Errorf("open molecule index: %w", err))
	}
	provider := fixedDependencyPolicy{policy: policy}
	service := formula.RunService{Store: store, Repository: indexed.repoAddr, Policies: provider,
		GateResolvers: dependency.GateResolverRegistry{Human: dependency.IndexGateStateProvider{Store: store}}}
	return store, service, at, nil
}

func newMoleculeProgressCmd() *cobra.Command {
	opts := defaultMoleculeAnalysisOptions()
	cmd := &cobra.Command{Use: "progress <run>", Short: "Derive molecule progress from one indexed proof", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, service, at, err := moleculeAnalysisService(cmd, opts)
		if err != nil {
			return err
		}
		defer store.Close()
		published, err := service.Get(cmd.Context(), strings.TrimSpace(args[0]))
		if err != nil || !published.Found {
			if err == nil {
				err = fmt.Errorf("molecule run %q was not found", args[0])
			}
			return exitError(exitNotFound, err)
		}
		result, err := service.Progress(cmd.Context(), formula.MoleculeProgressRequest{Repository: service.Repository, RunID: published.Run.Run.RunID, At: at})
		if err != nil {
			return exitError(exitConflict, err)
		}
		if agentJSON(cmd) {
			err = writeJSON(cmd.OutOrStdout(), result)
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "proof\t%s\t%s\t%s\t%s\nstate\t%s\ncounts\tplanned=%d\tpresent=%d\tready=%d\texcluded=%d\tcompleted=%d\tcanceled=%d\n",
				result.GenerationID, result.SnapshotToken, result.PolicyRevision, result.Completeness, result.State, result.Counts.Planned, result.Counts.Present,
				result.Counts.Ready, result.Counts.Excluded, result.Counts.Completed, result.Counts.Canceled)
			for _, step := range result.Steps {
				if err == nil {
					_, err = fmt.Fprintf(cmd.OutOrStdout(), "step\t%s\t%s\t%s\t%t\n", step.StepKey, step.TaskID, step.StatusCategory, step.Ready)
				}
			}
		}
		if err != nil {
			return err
		}
		if !opts.allowIncomplete && (result.Completeness != indexstore.CompletenessComplete || len(result.Gaps) != 0 || result.State == formula.MoleculeStatePartial) {
			return exitError(exitIncomplete, fmt.Errorf("molecule progress evidence is incomplete"))
		}
		return nil
	}}
	addMoleculeAnalysisFlags(cmd, &opts)
	return cmd
}

func newMoleculeReadyCmd() *cobra.Command {
	opts := defaultMoleculeAnalysisOptions()
	cmd := &cobra.Command{Use: "ready <run>", Short: "List run step tasks admitted by indexed readiness proof", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, service, at, err := moleculeAnalysisService(cmd, opts)
		if err != nil {
			return err
		}
		defer store.Close()
		published, err := service.Get(cmd.Context(), strings.TrimSpace(args[0]))
		if err != nil || !published.Found {
			if err == nil {
				err = fmt.Errorf("molecule run %q was not found", args[0])
			}
			return exitError(exitNotFound, err)
		}
		result, err := service.Ready(cmd.Context(), formula.MoleculeProgressRequest{Repository: service.Repository, RunID: published.Run.Run.RunID, At: at})
		if err != nil {
			return exitError(exitConflict, err)
		}
		if agentJSON(cmd) {
			err = writeJSON(cmd.OutOrStdout(), result)
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "proof\t%s\t%s\t%s\t%s\n", result.GenerationID, result.SnapshotToken, result.PolicyRevision, result.Completeness)
			for _, step := range result.Ready {
				if err == nil {
					_, err = fmt.Fprintf(cmd.OutOrStdout(), "ready\t%s\t%s\n", step.StepKey, step.TaskID)
				}
			}
			for _, step := range result.Excluded {
				if err == nil {
					_, err = fmt.Fprintf(cmd.OutOrStdout(), "excluded\t%s\t%s\t%d\n", step.StepKey, step.TaskID, len(step.Exclusions))
				}
			}
		}
		if err != nil {
			return err
		}
		if !opts.allowIncomplete && (result.Completeness != indexstore.CompletenessComplete || len(result.Gaps) != 0) {
			return exitError(exitIncomplete, fmt.Errorf("molecule readiness evidence is incomplete"))
		}
		return nil
	}}
	addMoleculeAnalysisFlags(cmd, &opts)
	return cmd
}

type moleculeLifecycleCLIOptions struct {
	indexDB, repository, policy, policyEventID string
	timeout                                    time.Duration
	mutation                                   mutationOptions
}

func defaultMoleculeLifecycleCLIOptions() moleculeLifecycleCLIOptions {
	return moleculeLifecycleCLIOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), policy: strings.TrimSpace(envutil.Get("MANIFEST_POLICY")),
		policyEventID: strings.TrimSpace(envutil.Get("MANIFEST_POLICY_EVENT_ID")), timeout: 30 * time.Second, mutation: defaultMutationOptions()}
}

func newMoleculePromoteCmd() *cobra.Command { return newMoleculeLifecycleCmd(true) }
func newMoleculeBurnCmd() *cobra.Command    { return newMoleculeLifecycleCmd(false) }

func newMoleculeLifecycleCmd(promote bool) *cobra.Command {
	opts := defaultMoleculeLifecycleCLIOptions()
	name, schema := "burn", "nostrig.molecule-burn.v1"
	if promote {
		name, schema = "promote", "nostrig.molecule-promote.v1"
	}
	cmd := &cobra.Command{Use: name + " <run>", Short: name + " a molecule through signed grouped mutations", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if opts.repository == "" || opts.policy == "" || opts.policyEventID == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr, --policy, and --policy-event-id are required"))
		}
		indexed := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repository, timeout: opts.timeout}
		if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
		defer cancel()
		store, err := indexsqlite.OpenReadOnly(ctx, indexed.indexDB, indexsqlite.Options{})
		if err != nil {
			return exitError(exitIncomplete, err)
		}
		defer store.Close()
		published, err := (formula.RunService{Store: store, Repository: indexed.repoAddr}).Get(ctx, strings.TrimSpace(args[0]))
		if err != nil || !published.Found {
			if err == nil {
				err = fmt.Errorf("molecule run %q was not found", args[0])
			}
			return exitError(exitNotFound, err)
		}
		run := published.Run
		bases := map[string]string{}
		err = store.View(ctx, func(tx indexstore.ReadTx) error {
			ids := []string{run.Run.RootTaskID}
			for _, step := range run.Run.Steps {
				ids = append(ids, step.TaskID)
			}
			for _, id := range ids {
				record, found, err := tx.Task(ctx, indexstore.TaskKey{Repository: indexed.repoAddr, TaskID: id}, published.GenerationID)
				if err != nil {
					return err
				}
				if !found {
					return fmt.Errorf("molecule task %s proof is unavailable", id)
				}
				var checkpoint protocol.TaskCheckpointV3
				if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
					return err
				}
				bases[id] = checkpoint.CompatibilityRevision
			}
			return nil
		})
		if err != nil {
			return exitError(exitIncomplete, err)
		}
		params := map[string]any{"repo_addr": indexed.repoAddr, "run_id": run.Run.RunID, "expected_run_event_id": run.EventID,
			"expected_run_revision": run.RowRevision, "expected_generation": published.GenerationID, "plan_digest": run.Run.PlanDigest,
			"task_base_revisions": bases, "evaluation_time": time.Now().UTC().Unix(), "policy": opts.policy, "policy_event_id": opts.policyEventID}
		operation := "molecule-" + name
		event, err := buildAgentCommand(operation, opts.mutation, params)
		if err != nil {
			return err
		}
		return runAgentCommandWithSchema(cmd, schema, "molecule."+name, event, opts.mutation, nil)
	}}
	cmd.Flags().StringVar(&opts.indexDB, "index-db", "", "Read-only SQLite index used to bind exact run/task proof")
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Repository coordinate")
	cmd.Flags().StringVar(&opts.policy, "policy", opts.policy, "Pinned repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", opts.policyEventID, "Pinned policy event ID")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for local proof loading")
	addMutationFlags(cmd, &opts.mutation)
	return cmd
}

func newMoleculeGateCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "gate", Short: "Resolve asynchronous molecule gates"}
	cmd.AddCommand(newMoleculeGateRespondCmd())
	return cmd
}

func newMoleculeGateRespondCmd() *cobra.Command {
	var indexDB, repository, policy, policyEventID, decision, detail string
	var timeout time.Duration
	mutation := defaultMutationOptions()
	repository, policy, policyEventID = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), strings.TrimSpace(envutil.Get("MANIFEST_POLICY")), strings.TrimSpace(envutil.Get("MANIFEST_POLICY_EVENT_ID"))
	timeout = 30 * time.Second
	cmd := &cobra.Command{Use: "respond <run> <gate-id>", Short: "Publish a caller-signed human gate decision", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		gateDecision := protocol.GateDecision(strings.ToLower(strings.TrimSpace(decision)))
		if repository == "" || policy == "" || policyEventID == "" || !gateDecision.Valid() {
			return exitError(exitUsage, fmt.Errorf("repository, policy evidence, and --decision approved|rejected are required"))
		}
		indexed := indexedReadOptions{indexDB: indexDB, repoAddr: repository, timeout: timeout}
		if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
		defer cancel()
		store, err := indexsqlite.OpenReadOnly(ctx, indexed.indexDB, indexsqlite.Options{})
		if err != nil {
			return exitError(exitIncomplete, err)
		}
		defer store.Close()
		published, err := (formula.RunService{Store: store, Repository: indexed.repoAddr}).Get(ctx, strings.TrimSpace(args[0]))
		if err != nil || !published.Found {
			return exitError(exitNotFound, fmt.Errorf("molecule run %q was not found", args[0]))
		}
		gateID := strings.TrimSpace(args[1])
		sourceTaskID := ""
		for _, edge := range published.Run.Run.Edges {
			if edge.GateID == gateID {
				if sourceTaskID != "" && sourceTaskID != edge.SourceTaskID {
					return exitError(exitConflict, fmt.Errorf("gate ID maps to multiple source tasks"))
				}
				sourceTaskID = edge.SourceTaskID
			}
		}
		if sourceTaskID == "" {
			return exitError(exitNotFound, fmt.Errorf("gate %s is not part of run", gateID))
		}
		frontier := []string{}
		proof := ""
		err = store.View(ctx, func(tx indexstore.ReadTx) error {
			state, found, err := tx.GateState(ctx, indexstore.GateKey{Repository: indexed.repoAddr, SourceTaskID: sourceTaskID, GateID: gateID}, published.GenerationID)
			if err == nil && found {
				frontier, proof = append([]string(nil), state.Frontier...), state.ProofRevision
			}
			return err
		})
		if err != nil {
			return exitError(exitIncomplete, err)
		}
		response := protocol.GateResponseV1{Schema: protocol.SchemaGateResponseV1, RunID: published.Run.Run.RunID, GateID: gateID, Decision: gateDecision,
			Detail: strings.TrimSpace(detail), ExpectedProofRevision: proof}
		value, err := json.Marshal(response)
		if err != nil {
			return err
		}
		operation := protocol.Operation{Schema: protocol.SchemaOperationV1, Domain: protocol.DomainGate, Op: protocol.OpGateRespond, Repository: indexed.repoAddr,
			TaskID: sourceTaskID, Policy: policy, PolicyEventID: policyEventID, Parents: sortedCLIValues(frontier), Value: value}
		operationEvent, err := nip34.BuildManifestOperationEvent(operation, time.Now().UTC())
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
		if err != nil {
			return err
		}
		if err := signer.SignEvent(ctx, operationEvent); err != nil {
			return err
		}
		command, err := buildAgentCommand("molecule-gate-respond", mutation, map[string]any{"repo_addr": indexed.repoAddr, "operation_event": operationEvent})
		if err != nil {
			return err
		}
		return runAgentCommandWithSchema(cmd, "nostrig.molecule-gate-response.v1", "molecule.gate-respond", command, mutation, nil)
	}}
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index used to bind gate frontier")
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate")
	cmd.Flags().StringVar(&policy, "policy", policy, "Pinned repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", policyEventID, "Pinned policy event ID")
	cmd.Flags().StringVar(&decision, "decision", "", "Gate decision: approved or rejected")
	cmd.Flags().StringVar(&detail, "detail", "", "Optional non-secret audit detail")
	cmd.Flags().DurationVar(&timeout, "timeout", timeout, "Bound for local proof loading")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func loadMoleculeProto(input string) (formula.ProtoV1, error) {
	input = strings.TrimSpace(input)
	if body, err := os.ReadFile(input); err == nil {
		return formula.DecodeProto(body)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return formula.ProtoV1{}, err
	}
	discovery, err := workspace.Discover(cwd)
	if err != nil {
		return formula.ProtoV1{}, fmt.Errorf("discover workspace for proto artifact: %w", err)
	}
	return (formula.FileArtifactStore{Root: filepath.Join(discovery.Root, statepath.CanonicalDir, "protos")}).Get(input)
}

func writeCookedProto(outputPath string, proto formula.ProtoV1) (string, error) {
	if strings.TrimSpace(outputPath) != "" {
		absolute, err := filepath.Abs(outputPath)
		if err != nil {
			return "", err
		}
		if err := formula.WriteProtoAtomic(absolute, proto); err != nil {
			return "", err
		}
		return absolute, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	discovery, err := workspace.Discover(cwd)
	if err != nil {
		return "", fmt.Errorf("discover workspace for proto artifact: %w", err)
	}
	store := formula.FileArtifactStore{Root: filepath.Join(discovery.Root, statepath.CanonicalDir, "protos")}
	return store.Put(proto)
}

func decodeCookEnvelope(body []byte) (moleculeCookEnvelope, error) {
	var envelope moleculeCookEnvelope
	err := json.Unmarshal(body, &envelope)
	return envelope, err
}
