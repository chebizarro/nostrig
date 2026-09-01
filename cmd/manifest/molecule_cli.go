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

	"github.com/chebizarro/nostrig/internal/formula"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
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
	cmd.AddCommand(newMoleculeCookCmd())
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
