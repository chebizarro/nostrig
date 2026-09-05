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

const conversationResultSchema = "manifest.conversation-command-result.v1"

func newConversationCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "conversation", Short: "Publish and display signed request conversation references"}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(newConversationOriginsSetCmd(), newConversationLinkCmd(), newConversationUnlinkCmd(), newConversationListCmd())
	return cmd
}

func newConversationOriginsSetCmd() *cobra.Command {
	mutation := defaultMutationOptions()
	var expected string
	cmd := &cobra.Command{Use: "origins-set <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := readCommandDocument(cmd, args[0])
		if err != nil {
			return err
		}
		var payload protocol.ConversationOriginsV1
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			return exitError(exitUsage, fmt.Errorf("decode conversation origins: %w", err))
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			return exitError(exitUsage, fmt.Errorf("conversation origins document must contain one JSON value"))
		}
		payload, err = protocol.CanonicalConversationOriginsV1(payload)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		event, err := nip34.BuildConversationOriginsEntityEvent(payload, time.Now().UTC())
		if err != nil {
			return exitError(exitUsage, err)
		}
		if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
			return err
		}
		params := map[string]any{"repo_addr": payload.Repository, "origins_event": event}
		if strings.TrimSpace(expected) != "" {
			params["expected_event_id"] = strings.TrimSpace(expected)
		}
		command, err := buildAgentCommand("conversation-origins-set", mutation, params)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("conversation-origins\t%s\t%s\t%d", payload.Repository, event.ID.Hex(), len(payload.Origins))
		return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: conversationResultSchema, operation: "conversation-origins-set", command: command, public: []*gonostr.Event{event}, textRow: text, evidenceIDs: signedEventIDs(event)}, mutation, signer, map[string]any{"repository": payload.Repository, "origins_event_id": event.ID.Hex(), "origins": payload.Origins})
	}}
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current indexed origins event ID; omit only for the first revision")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newConversationLinkCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	var referenceKind, label, rawURL, customerCoordinate string
	cmd := &cobra.Command{Use: "link <task|intake> <target>", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		kind := protocol.ConversationTargetKind(strings.TrimSpace(args[0]))
		if !kind.Valid() {
			return exitError(exitUsage, fmt.Errorf("target kind must be task or intake"))
		}
		reference, err := protocol.CanonicalConversationReferenceV1(protocol.ConversationReferenceV1{Kind: protocol.ConversationKind(strings.TrimSpace(referenceKind)), Label: label, URL: rawURL})
		if err != nil {
			return exitError(exitUsage, err)
		}
		referenceID, _ := protocol.ConversationReferenceID(reference)
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		key := indexstore.ConversationTargetKey{Repository: repo, Kind: kind, Target: strings.TrimSpace(args[1])}
		var projection indexstore.ConversationProjectionRecord
		var projectionFound bool
		var origins indexstore.ConversationOriginsRecord
		var originsFound bool
		var customer indexstore.CustomerRecord
		var customerFound bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			projection, projectionFound, e = tx.ConversationProjection(cmd.Context(), key, generation)
			if e != nil {
				return e
			}
			origins, originsFound, e = tx.ConversationOrigins(cmd.Context(), repo, generation)
			if e != nil {
				return e
			}
			if kind == protocol.ConversationTargetTask {
				customerKey, parseErr := indexstore.CustomerKeyForCoordinate(strings.TrimSpace(customerCoordinate))
				if parseErr != nil {
					return parseErr
				}
				customer, customerFound, e = tx.Customer(cmd.Context(), customerKey, generation)
			}
			return e
		})
		if err != nil {
			return exitError(exitUsage, err)
		}
		if !originsFound || origins.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("conversation origins projection is unavailable"))
		}
		if !protocol.ConversationOriginAllowed(origins.Origins, reference.URL) {
			return exitError(exitConflict, fmt.Errorf("conversation URL origin is not allowed"))
		}
		parents := []string(nil)
		frontierDigest := protocol.FrontierDigest(nil)
		if projectionFound {
			if projection.Completeness != indexstore.CompletenessComplete {
				return exitError(exitIncomplete, fmt.Errorf("conversation projection is incomplete"))
			}
			parents = append(parents, projection.Frontier...)
			frontierDigest = projection.FrontierDigest
			for _, existing := range projection.References {
				if existing.ReferenceID == referenceID {
					return exitError(exitConflict, fmt.Errorf("conversation URL is already linked"))
				}
			}
		}
		payload := protocol.ConversationMutationV1{Schema: protocol.SchemaConversationMutationV1, TargetKind: kind, Target: key.Target, ReferenceID: referenceID, Reference: &reference, Origins: mustConversationOriginsCoordinate(repo), OriginsEventID: origins.EventID, PreviousFrontierDigest: frontierDigest}
		if kind == protocol.ConversationTargetTask {
			if !customerFound || customer.Completeness != indexstore.CompletenessComplete || customer.Customer.Archived() {
				return exitError(exitNotFound, fmt.Errorf("active customer not found"))
			}
			linked := false
			for _, request := range customer.Customer.RequestLinks {
				if request.Kind == protocol.CustomerRequestTask && request.Ref == key.Target {
					linked = true
					break
				}
			}
			if !linked {
				return exitError(exitConflict, fmt.Errorf("task is not linked to customer"))
			}
			payload.Customer, payload.CustomerEventID = customer.Coordinate, customer.EventID
		}
		return submitConversationMutation(cmd, protocol.OpConversationLink, payload, origins.Origins.Policy, origins.Origins.PolicyEventID, parents, mutation)
	}}
	cmd.Flags().StringVar(&referenceKind, "kind", "", "Reference kind: email, slack, or url")
	cmd.Flags().StringVar(&label, "label", "", "Display label")
	cmd.Flags().StringVar(&rawURL, "url", "", "HTTPS permalink")
	cmd.Flags().StringVar(&customerCoordinate, "customer", "", "Current customer coordinate required for task targets")
	addTeamPolicyIndexFlags(cmd, &opts)
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newConversationUnlinkCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{Use: "unlink <task|intake> <target> <url>", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		kind := protocol.ConversationTargetKind(strings.TrimSpace(args[0]))
		if !kind.Valid() {
			return exitError(exitUsage, fmt.Errorf("target kind must be task or intake"))
		}
		normalized, err := protocol.NormalizeConversationURL(args[2])
		if err != nil {
			return exitError(exitUsage, err)
		}
		referenceID, _ := protocol.ConversationReferenceID(protocol.ConversationReferenceV1{Kind: protocol.ConversationKindURL, Label: "unlink", URL: normalized})
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		key := indexstore.ConversationTargetKey{Repository: repo, Kind: kind, Target: strings.TrimSpace(args[1])}
		var projection indexstore.ConversationProjectionRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			projection, found, e = tx.ConversationProjection(cmd.Context(), key, generation)
			return e
		})
		if err != nil {
			return err
		}
		if !found || projection.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("conversation projection is unavailable"))
		}
		linked := false
		for _, reference := range projection.References {
			if reference.ReferenceID == referenceID {
				linked = true
				break
			}
		}
		if !linked {
			return exitError(exitNotFound, fmt.Errorf("conversation URL is not linked"))
		}
		payload := protocol.ConversationMutationV1{Schema: protocol.SchemaConversationMutationV1, TargetKind: kind, Target: key.Target, ReferenceID: referenceID, PreviousFrontierDigest: projection.FrontierDigest}
		return submitConversationMutation(cmd, protocol.OpConversationUnlink, payload, "", "", projection.Frontier, mutation)
	}}
	addTeamPolicyIndexFlags(cmd, &opts)
	addMutationFlags(cmd, &mutation)
	return cmd
}

func submitConversationMutation(cmd *cobra.Command, op protocol.OperationName, payload protocol.ConversationMutationV1, policy, policyEventID string, parents []string, mutation mutationOptions) error {
	operation, err := protocol.BuildConversationOperation(op, mustConversationRepository(payload), policy, policyEventID, parents, payload)
	if err != nil {
		return exitError(exitUsage, err)
	}
	event, err := nip34.BuildManifestOperationEvent(operation, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
	if err != nil {
		return err
	}
	if err := signer.SignEvent(cmd.Context(), event); err != nil {
		return err
	}
	operationName := strings.ReplaceAll(string(op), "/", "-")
	params := map[string]any{"repo_addr": operation.Repository, "conversation_event": event, "expected_frontier_digest": payload.PreviousFrontierDigest}
	command, err := buildAgentCommand(operationName, mutation, params)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("conversation\t%s\t%s\t%s\t%s", payload.TargetKind, payload.Target, payload.ReferenceID, event.ID.Hex())
	return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: conversationResultSchema, operation: operationName, command: command, public: []*gonostr.Event{event}, textRow: text, evidenceIDs: signedEventIDs(event)}, mutation, signer, map[string]any{"repository": operation.Repository, "target_kind": payload.TargetKind, "target": payload.Target, "reference_id": payload.ReferenceID, "conversation_event_id": event.ID.Hex(), "conversation_event": event})
}

func newConversationListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{Use: "list <task|intake> <target>", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		kind := protocol.ConversationTargetKind(strings.TrimSpace(args[0]))
		if !kind.Valid() {
			return exitError(exitUsage, fmt.Errorf("target kind must be task or intake"))
		}
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		key := indexstore.ConversationTargetKey{Repository: repo, Kind: kind, Target: strings.TrimSpace(args[1])}
		var projection indexstore.ConversationProjectionRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			projection, found, e = tx.ConversationProjection(cmd.Context(), key, generation)
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.conversation-list.v1", "repository": repo, "target_kind": kind, "target": key.Target, "references": projection.References, "found": found, "completeness": projection.Completeness})
		}
		if !found {
			return nil
		}
		if projection.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("conversation projection is incomplete"))
		}
		for _, reference := range projection.References {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", reference.ReferenceID, reference.Reference.Kind, reference.Reference.Label, reference.Reference.URL); err != nil {
				return err
			}
		}
		return nil
	}}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func mustConversationOriginsCoordinate(repository string) string {
	coordinate, err := protocol.ConversationOriginsCoordinate(repository)
	if err != nil {
		panic(err)
	}
	return coordinate
}

func mustConversationRepository(payload protocol.ConversationMutationV1) string {
	if payload.Origins != "" {
		_, repository, err := protocol.ParseConversationOriginsCoordinate(payload.Origins)
		if err == nil {
			return repository
		}
	}
	if payload.TargetKind == protocol.ConversationTargetIntake {
		_, repository, _, err := protocol.ParseIntakeRequestCoordinate(payload.Target)
		if err == nil {
			return repository
		}
	}
	return ""
}
