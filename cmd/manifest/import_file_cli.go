package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/importbatch"
	"github.com/chebizarro/nostrig/internal/importinterchange"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

type fileImportEnvelope struct {
	Schema string                      `json:"schema"`
	Plan   importinterchange.ExactPlan `json:"plan"`
	Report beads.ImportReport          `json:"report"`
}

func newFileImportCmd() *cobra.Command {
	indexed := indexedReadOptions{timeout: indexedReadTimeout}
	mutation := defaultMutationOptions()
	var format, mappingPath, journalPath, policy, policyEventID, owner string
	cmd := &cobra.Command{Use: "file <path>", Short: "Import canonical interchange or mapped CSV through signed batch operations", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
			return err
		}
		if mutation.noWait {
			return exitError(exitUsage, fmt.Errorf("--no-wait is not supported for imports"))
		}
		if indexed.repoAddr == "" || strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr, --policy, and --policy-event-id are required"))
		}
		if owner == "" {
			parts := strings.SplitN(indexed.repoAddr, ":", 3)
			if len(parts) != 3 {
				return exitError(exitUsage, fmt.Errorf("--owner is required when repository author cannot be derived"))
			}
			owner = strings.ToLower(parts[1])
		}
		mappingFile, err := os.Open(mappingPath)
		if err != nil {
			return fmt.Errorf("open mapping: %w", err)
		}
		mapping, err := importinterchange.DecodeMapping(mappingFile)
		_ = mappingFile.Close()
		if err != nil {
			return err
		}
		vendorFormat := strings.HasPrefix(strings.ToLower(strings.TrimSpace(format)), "linear-") || strings.ToLower(strings.TrimSpace(format)) == "jira-json"
		if vendorFormat {
			// Import configuration cannot grant attachment origins. Only the
			// complete materialized signed conversation-origins policy can.
			mapping.AttachmentOrigins = []string{}
			if err := withIndexedStore(cmd, &indexed, func(ctx context.Context, store indexstore.Store) error {
				return store.View(ctx, func(tx indexstore.ReadTx) error {
					generation, found, err := tx.ActiveGeneration(ctx, indexed.repoAddr)
					if err != nil || !found {
						return err
					}
					origins, found, err := tx.ConversationOrigins(ctx, indexed.repoAddr, generation)
					if err != nil {
						return err
					}
					if found && origins.Completeness == indexstore.CompletenessComplete {
						mapping.AttachmentOrigins = append([]string(nil), origins.Origins.Origins...)
					}
					return nil
				})
			}); err != nil {
				return err
			}
		}
		raw, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		inputFormat := strings.ToLower(strings.TrimSpace(format))
		asanaGzip := inputFormat == "asana-json" && len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b
		if !asanaGzip {
			if err := importinterchange.ValidUTF8(raw); err != nil {
				return err
			}
		}
		var doc importinterchange.Document
		var vendor *importinterchange.VendorResult
		switch strings.ToLower(strings.TrimSpace(format)) {
		case "interchange":
			doc, err = importinterchange.Decode(strings.NewReader(string(raw)))
		case "csv":
			doc, err = importinterchange.DecodeCSV(strings.NewReader(string(raw)), args[0], mapping)
		case "linear-csv", "linear-json", "jira-json", "asana-json", "shortcut-json":
			result, decodeErr := importinterchange.DecodeVendor(strings.ToLower(strings.TrimSpace(format)), strings.NewReader(string(raw)), args[0], mapping)
			err = decodeErr
			if decodeErr == nil {
				vendor = &result
				doc = result.Document
			}
		default:
			return exitError(exitUsage, fmt.Errorf("--format must be interchange, csv, linear-csv, linear-json, jira-json, asana-json, or shortcut-json"))
		}
		if err != nil {
			return err
		}
		return executeInterchangeDocument(cmd, &indexed, mutation, doc, mapping, args[0], journalPath, policy, policyEventID, owner, vendor, "manifest.import-file.v1")
	}}
	cmd.Flags().StringVar(&format, "format", "", "Input format: interchange, csv, linear-csv, linear-json, jira-json, asana-json, or shortcut-json")
	cmd.Flags().StringVar(&mappingPath, "mapping", "", "State mapping and optional CSV column mapping JSON (required)")
	cmd.Flags().StringVar(&journalPath, "journal", "", "Operational resume journal path")
	cmd.Flags().StringVar(&indexed.repoAddr, "repo-addr", indexed.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&indexed.indexDB, "index-db", indexed.indexDB, "Read-only SQLite index used for preflight; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&indexed.timeout, "index-timeout", indexed.timeout, "Bound for indexed preflight reads")
	cmd.Flags().StringVar(&policy, "policy", "", "Current repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Current signed policy event ID")
	cmd.Flags().StringVar(&owner, "owner", "", "Repository memory owner; defaults to repository coordinate author")
	addMutationFlags(cmd, &mutation)
	_ = cmd.MarkFlagRequired("format")
	_ = cmd.MarkFlagRequired("mapping")
	return cmd
}

func executeInterchangeDocument(cmd *cobra.Command, indexed *indexedReadOptions, mutation mutationOptions, doc importinterchange.Document, mapping importinterchange.Mapping,
	sourceName, journalPath, policy, policyEventID, owner string, vendor *importinterchange.VendorResult, schema string) error {
	prepared, err := importinterchange.Prepare(cmd.Context(), doc, mapping, sourceName, beads.DefaultInterchangeLimits())
	if err != nil {
		return err
	}
	defer prepared.Scanned.Close()
	if vendor != nil {
		importinterchange.AttachVendorPlan(&prepared, *vendor)
	}
	return withIndexedStore(cmd, indexed, func(ctx context.Context, store indexstore.Store) error {
		plan, err := beads.PlanImport(ctx, beads.IndexExportSource{Store: store}, prepared.Scanned, beads.ImportPlanOptions{Repository: indexed.repoAddr, Policy: policy, PolicyEventID: policyEventID, Owner: owner, Limits: beads.DefaultInterchangeLimits(), Now: func() time.Time { return time.Now().UTC() }})
		if err != nil {
			return err
		}
		importinterchange.BindPlan(&plan, prepared)
		client, err := newInterchangeClient(cmd, mutation, policy, policyEventID)
		if err != nil {
			return err
		}
		var executor beads.ImportExecutor = client
		if journalPath != "" {
			journal, e := importbatch.OpenJournal(journalPath, indexed.repoAddr, plan.BatchID)
			if e != nil {
				return e
			}
			defer journal.Close()
			executor = &importbatch.JournaledExecutor{Inner: client, Journal: journal}
		}
		report, executeErr := beads.ExecuteImport(ctx, plan, executor, mutation.dryRun)
		if writeErr := writeJSON(cmd.OutOrStdout(), fileImportEnvelope{Schema: schema, Plan: prepared.Exact, Report: report}); writeErr != nil {
			return writeErr
		}
		if executeErr != nil {
			return executeErr
		}
		if !plan.Executable || !report.Executable {
			return exitError(exitIncomplete, fmt.Errorf("import preflight failed"))
		}
		if report.Counts.Rejected != 0 || report.Counts.Blocked != 0 {
			return exitError(exitRejected, fmt.Errorf("import completed with rejected or blocked records"))
		}
		return nil
	})
}
