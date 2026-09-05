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

const slaResultSchema = "manifest.sla-command-result.v1"

func newSLACmd() *cobra.Command {
	cmd := &cobra.Command{Use: "sla", Short: "Publish and display the signed per-tier customer SLA policy"}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(newSLAPolicySetCmd(), newSLAPolicyShowCmd())
	return cmd
}

func newSLAPolicySetCmd() *cobra.Command {
	mutation := defaultMutationOptions()
	var expected string
	cmd := &cobra.Command{Use: "policy-set <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := readCommandDocument(cmd, args[0])
		if err != nil {
			return err
		}
		var payload protocol.SLAPolicyV1
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			return exitError(exitUsage, fmt.Errorf("decode sla policy: %w", err))
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			return exitError(exitUsage, fmt.Errorf("sla policy document must contain one JSON value"))
		}
		payload, err = protocol.CanonicalSLAPolicyV1(payload)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		event, err := nip34.BuildSLAPolicyEntityEvent(payload, time.Now().UTC())
		if err != nil {
			return exitError(exitUsage, err)
		}
		if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
			return err
		}
		params := map[string]any{"repo_addr": payload.Repository, "sla_policy_event": event}
		if strings.TrimSpace(expected) != "" {
			params["expected_event_id"] = strings.TrimSpace(expected)
		}
		command, err := buildAgentCommand("sla-policy-set", mutation, params)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("sla-policy\t%s\t%s\t%d", payload.Repository, event.ID.Hex(), len(payload.Tiers))
		return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: slaResultSchema, operation: "sla-policy-set", command: command, public: []*gonostr.Event{event}, textRow: text, evidenceIDs: signedEventIDs(event)}, mutation, signer, map[string]any{"repository": payload.Repository, "sla_policy_event_id": event.ID.Hex(), "tiers": payload.Tiers})
	}}
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current indexed sla policy event ID; omit only for the first revision")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newSLAPolicyShowCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{Use: "policy-show", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var record indexstore.SLAPolicyRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			record, found, e = tx.SLAPolicy(cmd.Context(), repo, generation)
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.sla-policy-show.v1", "repository": repo, "found": found, "sla_policy_event_id": record.EventID, "tiers": record.SLAPolicy.Tiers, "completeness": record.Completeness})
		}
		if !found {
			return nil
		}
		if record.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("sla policy projection is incomplete"))
		}
		for _, tier := range record.SLAPolicy.Tiers {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%d\t%d\n", tier.Tier, tier.ResponseSeconds, tier.ResolutionSeconds); err != nil {
				return err
			}
		}
		return nil
	}}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}
