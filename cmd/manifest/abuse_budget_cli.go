package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const abuseBudgetResultSchema = "manifest.abuse-budget-command-result.v1"

func newAbuseBudgetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "abuse-budget",
		Short: "Publish and display the signed ceilings on high-cost operations",
		Long: "An abuse budget is signed state the repository owner controls, not local\n" +
			"configuration: every coordinator honours the same ceiling. An operation with no\n" +
			"declared ceiling is not enforced -- absence is not a limit of zero.",
	}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(newAbuseBudgetSetCmd(), newAbuseBudgetShowCmd())
	return cmd
}

func newAbuseBudgetSetCmd() *cobra.Command {
	mutation := defaultMutationOptions()
	var expected string
	cmd := &cobra.Command{
		Use:   "set <file|->",
		Short: "Publish an owner-signed abuse budget",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := readCommandDocument(cmd, args[0])
			if err != nil {
				return err
			}
			var payload protocol.AbuseBudgetV1
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&payload); err != nil {
				return exitError(exitUsage, fmt.Errorf("decode abuse budget: %w", err))
			}
			var extra any
			if err := decoder.Decode(&extra); err != io.EOF {
				return exitError(exitUsage, fmt.Errorf("abuse budget document must contain one JSON value"))
			}
			payload, err = protocol.CanonicalAbuseBudgetV1(payload)
			if err != nil {
				return exitError(exitUsage, err)
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			event, err := nip34.BuildAbuseBudgetEntityEvent(payload, time.Now().UTC())
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
				return err
			}
			params := map[string]any{"repo_addr": payload.Repository, "abuse_budget_event": event}
			if strings.TrimSpace(expected) != "" {
				params["expected_event_id"] = strings.TrimSpace(expected)
			}
			command, err := buildAgentCommand("abuse-budget-set", mutation, params)
			if err != nil {
				return err
			}
			text := fmt.Sprintf("abuse-budget\t%s\t%s\t%d", payload.Repository, event.ID.Hex(), len(payload.Limits))
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: abuseBudgetResultSchema, operation: "abuse-budget-set", command: command,
				public: []*gonostr.Event{event}, textRow: text, evidenceIDs: signedEventIDs(event),
			}, mutation, signer, map[string]any{
				"repository": payload.Repository, "abuse_budget_event_id": event.ID.Hex(), "limits": payload.Limits,
			})
		},
	}
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current indexed abuse budget event ID; omit only for the first revision")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newAbuseBudgetShowCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var buckets bool
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Display the signed ceilings and, with --buckets, this machine's spend",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, repo, generation, err := openCustomerIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			var record indexstore.AbuseBudgetRecord
			var found bool
			err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
				var e error
				record, found, e = tx.AbuseBudget(cmd.Context(), repo, generation)
				return e
			})
			if err != nil {
				return err
			}
			// The signed ceiling and this machine's spend are reported separately
			// and labelled as such, because they are different kinds of fact: one
			// is the repository's shared limit, the other is local bookkeeping that
			// two machines are expected to disagree about.
			var spend []abuseBudgetSpendRow
			if buckets {
				spend = readAbuseBudgetSpend(cmd, store, repo)
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"schema": "manifest.abuse-budget-show.v1", "repository": repo, "found": found,
					"abuse_budget_event_id": record.EventID, "limits": record.AbuseBudget.Limits,
					"completeness": record.Completeness, "local_spend": spend,
				})
			}
			if !found {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "no signed abuse budget: no operation is limited for %s\n", repo); err != nil {
					return err
				}
				return nil
			}
			if record.Completeness != indexstore.CompletenessComplete {
				return exitError(exitIncomplete, fmt.Errorf("abuse budget projection is incomplete"))
			}
			for _, limit := range record.AbuseBudget.Limits {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%d/hour\tburst=%d\n", limit.Operation, limit.PerHour, limit.Burst); err != nil {
					return err
				}
			}
			for _, row := range spend {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "local-spend\t%s\ttokens=%.2f\n", row.Operation, row.Tokens); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&buckets, "buckets", false, "Also report this machine's local token buckets")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

type abuseBudgetSpendRow struct {
	Operation string  `json:"operation"`
	Tokens    float64 `json:"tokens"`
	PerHour   int64   `json:"per_hour"`
	Burst     int64   `json:"burst"`
}

// readAbuseBudgetSpend reports local bucket levels. A missing or unreadable
// bucket document is reported as no rows rather than as an error: the spend is
// diagnostics, and failing a read of the ceiling because the local bookkeeping
// is absent would be the wrong failure.
func readAbuseBudgetSpend(cmd *cobra.Command, store indexstore.Store, repository string) []abuseBudgetSpendRow {
	guard, err := workspaceAbuseGuard(store)
	if err != nil || guard == nil {
		return nil
	}
	rows := make([]abuseBudgetSpendRow, 0)
	for _, record := range guard.Snapshot() {
		if record.Repository != repository {
			continue
		}
		rows = append(rows, abuseBudgetSpendRow{
			Operation: string(record.Operation), Tokens: record.Tokens,
			PerHour: record.PerHour, Burst: record.Burst,
		})
	}
	return rows
}
