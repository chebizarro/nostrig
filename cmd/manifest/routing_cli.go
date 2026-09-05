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

	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const routingResultSchema = "manifest.routing-command-result.v1"

func newRoutingCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "routing", Short: "Publish, display, and dry-run the signed ordered routing table"}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(newRoutingRulesSetCmd(), newRoutingRulesShowCmd(), newRoutingTestCmd())
	return cmd
}

func newRoutingRulesSetCmd() *cobra.Command {
	mutation := defaultMutationOptions()
	var expected string
	cmd := &cobra.Command{Use: "rules-set <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := readCommandDocument(cmd, args[0])
		if err != nil {
			return err
		}
		var payload protocol.RoutingRulesV1
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			return exitError(exitUsage, fmt.Errorf("decode routing rules: %w", err))
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			return exitError(exitUsage, fmt.Errorf("routing rules document must contain one JSON value"))
		}
		payload, err = protocol.CanonicalRoutingRulesV1(payload)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		event, err := nip34.BuildRoutingRulesEntityEvent(payload, time.Now().UTC())
		if err != nil {
			return exitError(exitUsage, err)
		}
		if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
			return err
		}
		params := map[string]any{"repo_addr": payload.Repository, "routing_rules_event": event}
		if strings.TrimSpace(expected) != "" {
			params["expected_event_id"] = strings.TrimSpace(expected)
		}
		command, err := buildAgentCommand("routing-rules-set", mutation, params)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("routing-rules\t%s\t%s\t%d", payload.Repository, event.ID.Hex(), len(payload.Rules))
		return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: routingResultSchema, operation: "routing-rules-set", command: command, public: []*gonostr.Event{event}, textRow: text, evidenceIDs: signedEventIDs(event)}, mutation, signer, map[string]any{"repository": payload.Repository, "routing_rules_event_id": event.ID.Hex(), "rules": payload.Rules})
	}}
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current indexed routing rules event ID; omit only for the first revision")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newRoutingRulesShowCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{Use: "rules-show", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var record indexstore.RoutingRulesRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			record, found, e = tx.RoutingRules(cmd.Context(), repo, generation)
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.routing-rules-show.v1", "repository": repo, "found": found, "routing_rules_event_id": record.EventID, "rules": record.RoutingRules.Rules, "completeness": record.Completeness})
		}
		if !found {
			return nil
		}
		if record.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("routing rules projection is incomplete"))
		}
		for _, rule := range record.RoutingRules.Rules {
			owner := rule.Route.Team
			if rule.Route.OwnerType == protocol.RoutingOwnerPrincipal {
				owner = rule.Route.Principal
			}
			disabled := ""
			if rule.Disabled {
				disabled = "\tdisabled"
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s%s\n", rule.ID, rule.Route.Queue, rule.Route.OwnerType, owner, disabled); err != nil {
				return err
			}
		}
		return nil
	}}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

// newRoutingTestCmd is the dry run: it answers exactly the question the
// automation planner would answer for one request, through the same shared
// snapshot loader and pure decision, and signs nothing.
func newRoutingTestCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var request string
	cmd := &cobra.Command{Use: "test --request <intake-coordinate>", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(request) == "" {
			return exitError(exitUsage, fmt.Errorf("--request is required"))
		}
		store, repo, _, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		// The dry run states what the rules say; grant evidence is deliberately
		// stubbed as eligible so the answer is about routing, not about which
		// principal happens to be asking.
		evidence := developmentautomation.RepositoryEvidence{Complete: true, Repository: repo, GrantState: "ACTIVE", GrantMethods: []string{"triage/route"}}
		snapshot, err := developmentautomation.LoadRoutingSnapshot(cmd.Context(), store, repo, strings.TrimSpace(request), evidence)
		if err != nil {
			return err
		}
		decision, err := developmentautomation.PlanIntakeRouting(cmd.Context(), snapshot)
		if err != nil {
			return err
		}
		result := map[string]any{"schema": "manifest.routing-test.v1", "repository": repo, "request": strings.TrimSpace(request)}
		if decision.Action != nil && decision.Action.Routing != nil {
			routing := decision.Action.Routing
			rule, _ := protocol.RoutingRuleForID(snapshot.Rules.RoutingRules, routing.RuleID)
			result["rule_id"] = routing.RuleID
			result["queue"] = routing.Queue
			result["reason"] = routing.Reason
			result["owner_type"] = rule.Route.OwnerType
			result["team"] = rule.Route.Team
			result["principal"] = rule.Route.Principal
			result["rules_event_id"] = routing.RulesEventID
		} else {
			result["suppression"] = string(decision.Suppression)
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), result)
		}
		if decision.Action != nil && decision.Action.Routing != nil {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "rule %s would route %s to queue %s (%s)\n", result["rule_id"], request, result["queue"], result["reason"])
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "no route: %s\n", decision.Suppression)
		return err
	}}
	cmd.Flags().StringVar(&request, "request", "", "Intake request coordinate to dry-run")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}
