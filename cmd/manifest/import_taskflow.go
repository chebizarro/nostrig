package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	beadscompat "github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/envutil"
	taskflowimport "github.com/chebizarro/nostrig/internal/taskflow"
	"github.com/spf13/cobra"
)

func newImportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Run one-time imports into the canonical Nostrig ledger",
	}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON output")
	cmd.AddCommand(newTaskFlowImportCmd(), newMemoryJSONLImportCmd(), newBeadsInterchangeImportCmd(), newFileImportCmd(), newGitHubImportCmd(), newGitLabImportCmd(), newImportListBatchesCmd(), newImportRevertCmd(), newImportStatusCmd(), newImportReverseCmd())
	return cmd
}

func newMemoryJSONLImportCmd() *cobra.Command {
	var source, batchID, repoAddr, policy, policyEventID, owner string
	opts := defaultMutationOptions()
	repoAddr = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	cmd := &cobra.Command{
		Use: "memories", Short: "Import frozen Beads memory records through durable ContextVM mutations",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(batchID) == "" || strings.TrimSpace(repoAddr) == "" || strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--batch-id, --repo-addr, --policy, and --policy-event-id are required"))
			}
			path := strings.TrimSpace(source)
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				path = filepath.Join(path, ".beads", "issues.jsonl")
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			importOwner := strings.ToLower(strings.TrimSpace(owner))
			if importOwner == "" {
				parts := strings.SplitN(repoAddr, ":", 3)
				if len(parts) != 3 {
					return exitError(exitUsage, fmt.Errorf("--owner is required when repository author cannot be derived"))
				}
				importOwner = strings.ToLower(parts[1])
			}
			scanner := bufio.NewScanner(file)
			line := 0
			for scanner.Scan() {
				line++
				raw := append(json.RawMessage(nil), scanner.Bytes()...)
				if len(strings.TrimSpace(string(raw))) == 0 {
					continue
				}
				var discriminator struct {
					RecordType string `json:"_type"`
				}
				if err := json.Unmarshal(raw, &discriminator); err != nil {
					return fmt.Errorf("decode %s line %d: %w", path, line, err)
				}
				if discriminator.RecordType != "memory" {
					continue
				}
				document, err := beadscompat.ParseMemoryDocument(raw)
				if err != nil {
					return fmt.Errorf("decode %s line %d: %w", path, line, err)
				}
				context := beadscompat.MemoryImportContext{Repository: repoAddr, Owner: importOwner, Policy: policy, PolicyEventID: policyEventID, BatchID: batchID}
				payload, err := beadscompat.MemoryImportIntent(document, context)
				if err != nil {
					return fmt.Errorf("prepare %s line %d: %w", path, line, err)
				}
				metadata, _ := context.ImportMetadata(document.Key)
				remember := memoryRememberOptions{key: payload.Key, scope: string(payload.Scope), owner: payload.Owner,
					sensitivity: string(payload.Sensitivity), repoAddr: repoAddr, policy: policy, policyEventID: policyEventID, mutation: opts}
				if err := runMemoryRemember(cmd, remember, document.Value, metadata); err != nil {
					return fmt.Errorf("import memory %s: %w", document.Key, err)
				}
			}
			return scanner.Err()
		},
	}
	cmd.Flags().StringVar(&source, "source", ".", "Beads directory or issues.jsonl path")
	cmd.Flags().StringVar(&batchID, "batch-id", "", "Stable import batch identifier")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", repoAddr, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&policy, "policy", "", "Current repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Current signed policy event ID")
	cmd.Flags().StringVar(&owner, "owner", "", "Repository memory owner; defaults to repository coordinate author")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newTaskFlowImportCmd() *cobra.Command {
	var source, statePath, reportPath, canonicalAuthor string
	var relays []string
	var signing signingOptions

	cmd := &cobra.Command{
		Use:   "taskflow",
		Short: "Import PROJECTS.md and tasks/*-tasks.md once, then retire TaskFlow",
		RunE: func(cmd *cobra.Command, args []string) error {
			signer, _, err := signerFromOptions(cmd.Context(), signing, !signing.dryRun)
			if err != nil {
				return err
			}
			author := strings.ToLower(strings.TrimSpace(canonicalAuthor))
			if signer != nil {
				signerAuthor, err := publicKeyFromSigner(cmd.Context(), signer)
				if err != nil {
					return err
				}
				if author != "" && author != strings.ToLower(signerAuthor) {
					return fmt.Errorf("--canonical-author does not match signer pubkey")
				}
				author = strings.ToLower(signerAuthor)
			}
			if author == "" {
				return fmt.Errorf("--canonical-author is required when no signer is configured")
			}
			report, err := taskflowimport.Run(cmd.Context(), taskflowimport.Options{
				Source: source, StatePath: statePath, CanonicalAuthor: author,
				Relays: relaysWithEnv(relays), Signer: signer, DryRun: signing.dryRun,
			})
			if err != nil {
				return err
			}
			data, err := json.MarshalIndent(report, "", "  ")
			if err != nil {
				return err
			}
			data = append(data, '\n')
			if strings.TrimSpace(reportPath) != "" {
				path, err := filepath.Abs(reportPath)
				if err != nil {
					return err
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(path, data, 0o644); err != nil {
					return err
				}
			}
			_, err = cmd.OutOrStdout().Write(data)
			return err
		},
	}
	cmd.Flags().StringVar(&source, "source", ".", "TaskFlow directory containing PROJECTS.md and tasks/")
	cmd.Flags().StringVar(&statePath, "state", "", "Idempotency state file (default: <source>/.manifest/taskflow-import-state.json; existing .nostrig state is reused)")
	cmd.Flags().StringVar(&reportPath, "report", "", "Also write the migration report JSON to this path")
	cmd.Flags().StringVar(&canonicalAuthor, "canonical-author", "", "Canonical ledger author pubkey; defaults to signer pubkey")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay websocket URL(s) to publish to (repeatable); falls back to NOSTR_RELAY/NOSTR_RELAYS")
	addSigningFlags(cmd, &signing)
	return cmd
}
