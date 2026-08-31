package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chebizarro/nostrig/internal/formula"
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
	var outputPath string
	cmd := &cobra.Command{
		Use: "cook <file|formula-coordinate>", Short: "Cook a local formula into a deterministic reusable proto", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.HasPrefix(strings.TrimSpace(args[0]), "30910:") {
				return exitError(exitIncomplete, fmt.Errorf("published formula coordinate resolution is unavailable until formula indexing is configured"))
			}
			source, bindings, resolver, err := loadFormulaSource(cmd.Context(), cmd.InOrStdin(), args[0], opts)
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
