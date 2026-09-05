package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const customerResultSchema = "manifest.customer-command-result.v1"

type customerSourceOptions struct{ repository, policy, policyEventID, previousEventID string }

func defaultCustomerSourceOptions() customerSourceOptions {
	return customerSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}
func addCustomerSourceFlags(cmd *cobra.Command, o *customerSourceOptions) {
	cmd.Flags().StringVar(&o.repository, "repo-addr", o.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&o.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&o.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&o.previousEventID, "previous-event-id", "", "Customer revision this one replaces")
}

func newCustomerCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "customer", Short: "Publish and read signed customer directory entities"}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(newCustomerValidateCmd(), newCustomerPublishCmd("create", protocol.CustomerActionCreate, false), newCustomerPublishCmd("update", protocol.CustomerActionUpdate, true), newCustomerArchiveCmd(), newCustomerGetCmd(), newCustomerListCmd(), newCustomerLinkCmd("link", protocol.CustomerActionLinkRequest), newCustomerLinkCmd("unlink", protocol.CustomerActionUnlinkRequest), newCustomerReportCmd())
	return cmd
}

func newCustomerValidateCmd() *cobra.Command {
	opts := defaultCustomerSourceOptions()
	var author string
	cmd := &cobra.Command{Use: "validate <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		payload, err := loadCustomer(cmd, args[0], opts, strings.TrimSpace(author), "")
		result := map[string]any{"schema": "manifest.customer-validation.v1", "valid": err == nil}
		if err != nil {
			result["error"] = err.Error()
		} else {
			result["customer"] = payload
		}
		if agentJSON(cmd) {
			_ = writeJSON(cmd.OutOrStdout(), result)
		}
		if err != nil {
			return exitError(exitConflict, err)
		}
		if !agentJSON(cmd) {
			_, err = fmt.Fprintln(cmd.OutOrStdout(), customerTextRow(payload, "", ""))
		}
		return err
	}}
	addCustomerSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&author, "author", "", "Root author public key used to fill an absent coordinate")
	return cmd
}

func newCustomerPublishCmd(name string, action protocol.CustomerAction, expected bool) *cobra.Command {
	opts := defaultCustomerSourceOptions()
	var expectedID string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{Use: name + " <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if expected && strings.TrimSpace(expectedID) == "" {
			return exitError(exitUsage, fmt.Errorf("--expected-event-id is required"))
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		author, err := publicKeyFromSigner(cmd.Context(), signer)
		if err != nil {
			return err
		}
		payload, err := loadCustomer(cmd, args[0], opts, author, action)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return submitCustomer(cmd, "customer-"+name, payload, expectedID, mutation, signer)
	}}
	addCustomerSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedID, "expected-event-id", "", "Current indexed customer event ID")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newCustomerArchiveCmd() *cobra.Command {
	opts := defaultCustomerSourceOptions()
	var expectedID string
	var archivedAt int64
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{Use: "archive <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(expectedID) == "" {
			return exitError(exitUsage, fmt.Errorf("--expected-event-id is required"))
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		author, err := publicKeyFromSigner(cmd.Context(), signer)
		if err != nil {
			return err
		}
		payload, err := loadCustomer(cmd, args[0], opts, author, protocol.CustomerActionArchive)
		if err != nil {
			return exitError(exitUsage, err)
		}
		at := archivedAt
		if at <= 0 {
			at = time.Now().UTC().Unix()
		}
		payload.ArchivedAt = &at
		payload, err = protocol.CanonicalCustomerV1(payload)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return submitCustomer(cmd, "customer-archive", payload, expectedID, mutation, signer)
	}}
	addCustomerSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedID, "expected-event-id", "", "Current indexed customer event ID")
	cmd.Flags().Int64Var(&archivedAt, "archived-at", 0, "Archive instant; defaults to now")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func submitCustomer(cmd *cobra.Command, operation string, payload protocol.CustomerV1, expected string, mutation mutationOptions, signer nip34.Signer) error {
	event, err := nip34.BuildCustomerEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "customer_event": event}
	if strings.TrimSpace(expected) != "" {
		params["expected_event_id"] = strings.TrimSpace(expected)
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: customerResultSchema, operation: operation, command: command, public: []*gonostr.Event{event}, textRow: customerTextRow(payload, event.ID.Hex(), ""), evidenceIDs: signedEventIDs(event)}, mutation, signer, map[string]any{"repository": payload.Repository, "coordinate": payload.CustomerCoordinate, "id": payload.ID, "customer_event_id": event.ID.Hex(), "customer_event": event})
}

func loadCustomer(cmd *cobra.Command, path string, opts customerSourceOptions, author string, action protocol.CustomerAction) (protocol.CustomerV1, error) {
	raw, err := readCommandDocument(cmd, path)
	if err != nil {
		return protocol.CustomerV1{}, err
	}
	var payload protocol.CustomerV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.CustomerV1{}, fmt.Errorf("decode customer: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return protocol.CustomerV1{}, fmt.Errorf("customer document must contain one JSON value")
	}
	fill := func(name string, target *string, value string) error {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil
		}
		if *target != "" && *target != value {
			return fmt.Errorf("%s disagrees with flag", name)
		}
		*target = value
		return nil
	}
	if err := fill("repository", &payload.Repository, opts.repository); err != nil {
		return protocol.CustomerV1{}, err
	}
	if err := fill("policy", &payload.Policy, opts.policy); err != nil {
		return protocol.CustomerV1{}, err
	}
	if err := fill("policy_event_id", &payload.PolicyEventID, opts.policyEventID); err != nil {
		return protocol.CustomerV1{}, err
	}
	if err := fill("previous_event_id", &payload.PreviousEventID, opts.previousEventID); err != nil {
		return protocol.CustomerV1{}, err
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaCustomerV1
	}
	if action != "" {
		if payload.Action != "" && payload.Action != action {
			return protocol.CustomerV1{}, fmt.Errorf("customer action disagrees with command")
		}
		payload.Action = action
	}
	if payload.CustomerCoordinate == "" && author != "" && payload.Repository != "" && payload.ID != "" {
		payload.CustomerCoordinate, err = protocol.CustomerCoordinate(author, payload.Repository, payload.ID)
		if err != nil {
			return protocol.CustomerV1{}, err
		}
	}
	return protocol.CanonicalCustomerV1(payload)
}

func newCustomerGetCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var eventID string
	cmd := &cobra.Command{Use: "get <customer-coordinate>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var record indexstore.CustomerRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			if eventID != "" {
				record, found, e = tx.CustomerRevision(cmd.Context(), repo, generation, eventID)
			} else {
				key, kerr := indexstore.CustomerKeyForCoordinate(args[0])
				if kerr != nil {
					return kerr
				}
				record, found, e = tx.Customer(cmd.Context(), key, generation)
			}
			return e
		})
		if err != nil {
			return err
		}
		result := map[string]any{"schema": "manifest.customer-get.v1", "repository": repo, "coordinate": args[0], "found": found}
		if found {
			result["customer"] = record.Customer
			result["event_id"] = record.EventID
			result["completeness"] = record.Completeness
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), result)
		}
		if !found {
			return exitError(exitNotFound, fmt.Errorf("customer not found"))
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), customerTextRow(record.Customer, record.EventID, string(record.Completeness)))
		return err
	}}
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newCustomerListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var tier, kind, ref string
	var archived bool
	var limit int
	cmd := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if limit < 0 {
			return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
		}
		requestKind := protocol.CustomerRequestKind(kind)
		if requestKind != "" && !requestKind.Valid() {
			return exitError(exitUsage, fmt.Errorf("--request-kind must be task or intake"))
		}
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var records []indexstore.CustomerRecord
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			records, e = tx.ListCustomers(cmd.Context(), generation, indexstore.CustomerQuery{Repository: repo, Tier: strings.TrimSpace(tier), RequestKind: requestKind, RequestRef: strings.TrimSpace(ref), IncludeArchived: archived, Limit: limit})
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.customer-list.v1", "repository": repo, "customers": records})
		}
		for _, record := range records {
			if _, err = fmt.Fprintln(cmd.OutOrStdout(), customerTextRow(record.Customer, record.EventID, string(record.Completeness))); err != nil {
				return err
			}
		}
		return nil
	}}
	cmd.Flags().StringVar(&tier, "tier", "", "Restrict by tier")
	cmd.Flags().StringVar(&kind, "request-kind", "", "Restrict by task or intake link")
	cmd.Flags().StringVar(&ref, "request-ref", "", "Restrict by request reference")
	cmd.Flags().BoolVar(&archived, "include-archived", false, "Include archived customers")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum customers")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newCustomerLinkCmd(name string, action protocol.CustomerAction) *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{Use: name + " <customer-coordinate> <task|intake> <reference>", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		kind := protocol.CustomerRequestKind(args[1])
		if !kind.Valid() {
			return exitError(exitUsage, fmt.Errorf("request kind must be task or intake"))
		}
		store, repo, generation, err := openCustomerIndex(cmd, &opts)
		if err != nil {
			return err
		}
		var record indexstore.CustomerRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			key, e := indexstore.CustomerKeyForCoordinate(args[0])
			if e != nil {
				return e
			}
			if key.Repository != repo {
				return fmt.Errorf("customer is not anchored in repository %s", repo)
			}
			record, found, e = tx.Customer(cmd.Context(), key, generation)
			return e
		})
		store.Close()
		if err != nil {
			return err
		}
		if !found {
			return exitError(exitNotFound, fmt.Errorf("customer not found"))
		}
		if record.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("customer projection is incomplete"))
		}
		payload := record.Customer
		payload.PreviousEventID = record.EventID
		payload.Action = action
		link := protocol.CustomerRequestLinkV1{Kind: kind, Ref: strings.TrimSpace(args[2])}
		links := append([]protocol.CustomerRequestLinkV1(nil), payload.RequestLinks...)
		index := -1
		for i, candidate := range links {
			if candidate == link {
				index = i
				break
			}
		}
		if action == protocol.CustomerActionLinkRequest {
			if index >= 0 {
				return exitError(exitConflict, fmt.Errorf("request is already linked"))
			}
			links = append(links, link)
		} else {
			if index < 0 {
				return exitError(exitNotFound, fmt.Errorf("request link not found"))
			}
			links = append(links[:index], links[index+1:]...)
		}
		sort.Slice(links, func(i, j int) bool {
			if links[i].Kind != links[j].Kind {
				return links[i].Kind < links[j].Kind
			}
			return links[i].Ref < links[j].Ref
		})
		payload.RequestLinks = links
		payload, err = protocol.CanonicalCustomerV1(payload)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		return submitCustomer(cmd, "customer-"+name+"-request", payload, record.EventID, mutation, signer)
	}}
	addTeamPolicyIndexFlags(cmd, &opts)
	addMutationFlags(cmd, &mutation)
	return cmd
}

func openCustomerIndex(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, string, string, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, "", "", err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, "", "", exitError(exitIncomplete, err)
	}
	var generation string
	var ok bool
	err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
		var e error
		generation, ok, e = tx.ActiveGeneration(cmd.Context(), opts.repoAddr)
		return e
	})
	if err != nil || !ok {
		store.Close()
		return nil, "", "", exitError(exitIncomplete, fmt.Errorf("repository has no active projection generation"))
	}
	return store, opts.repoAddr, generation, nil
}

func customerTextRow(payload protocol.CustomerV1, eventID, completeness string) string {
	return fmt.Sprintf("customer\t%s\t%s\t%s\t%s\t%d\t%s", payload.CustomerCoordinate, eventID, payload.Tier, payload.Name, len(payload.RequestLinks), completeness)
}
