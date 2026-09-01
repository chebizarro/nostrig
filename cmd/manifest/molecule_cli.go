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

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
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
	cmd.AddCommand(newMoleculeCookCmd(), newMoleculePourCmd(), newMoleculeShowCmd())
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
	var allocateDisplayIDs bool
	mutation := defaultMutationOptions()
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	policy = strings.TrimSpace(envutil.Get("MANIFEST_POLICY"))
	policyEventID = strings.TrimSpace(envutil.Get("MANIFEST_POLICY_EVENT_ID"))
	mode = string(protocol.MoleculeModePersistent)
	cmd := &cobra.Command{Use: "pour <proto-file|proto-digest>", Short: "Instantiate a persistent molecule through the durable task pipeline", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if repository == "" || instanceKey == "" || policy == "" || policyEventID == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr, --instance-key, --policy, and --policy-event-id are required"))
		}
		if protocol.MoleculeMode(mode) != protocol.MoleculeModePersistent {
			return exitError(exitUsage, fmt.Errorf("wisp execution is reserved for the next work item"))
		}
		if ttlSeconds != 0 {
			return exitError(exitUsage, fmt.Errorf("persistent molecule pour forbids --ttl-seconds"))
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
	cmd.Flags().StringVar(&mode, "mode", mode, "Molecule mode (persistent only in this work item)")
	cmd.Flags().Int64Var(&ttlSeconds, "ttl-seconds", 0, "Reserved bounded wisp TTL")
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
