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

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const appResultSchema = "manifest.app-command-result.v1"

type appSourceOptions struct{ repository, policy, policyEventID, originsEventID, previousEventID string }

func defaultAppSourceOptions() appSourceOptions {
	return appSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func addAppSourceFlags(cmd *cobra.Command, o *appSourceOptions) {
	cmd.Flags().StringVar(&o.repository, "repo-addr", o.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&o.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&o.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&o.originsEventID, "origins-event-id", "", "Exact signed origin allowlist revision the URLs were checked against; defaults to the current projected revision")
	cmd.Flags().StringVar(&o.previousEventID, "previous-event-id", "", "App revision this one replaces")
}

func newAppCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "app", Short: "Register, revise, read, and revoke signed third-party app registrations"}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(
		newAppPublishCmd("register", protocol.AppRegistrationRegister, false),
		newAppPublishCmd("update", protocol.AppRegistrationUpdate, true),
		newAppRevokeCmd(), newAppListCmd(), newAppShowCmd(),
	)
	return cmd
}

func newAppPublishCmd(name string, action protocol.AppRegistrationAction, expected bool) *cobra.Command {
	opts := defaultAppSourceOptions()
	var expectedID string
	mutation := defaultMutationOptions()
	index := defaultTeamPolicyIndexOptions()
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
		payload, err := loadAppRegistration(cmd, args[0], &opts, &index, author, action)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return submitAppRegistration(cmd, "app-"+name, payload, expectedID, mutation, signer)
	}}
	addAppSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedID, "expected-event-id", "", "Current indexed app registration event ID")
	// Only the index location is offered here: the repository already comes
	// from --repo-addr above, and two flags naming one repository could
	// disagree.
	cmd.Flags().StringVar(&index.indexDB, "index-db", "", "Read-only SQLite index used to resolve the current origin allowlist revision")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// newAppRevokeCmd builds the tombstone from the projected current revision
// rather than asking the operator to restate it. A revocation may change
// nothing but revoked_at, so restating the record by hand could only introduce
// a difference the protocol would then refuse.
func newAppRevokeCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	var revokedAt int64
	cmd := &cobra.Command{Use: "revoke <app-coordinate>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openAppIndex(cmd, &opts)
		if err != nil {
			return err
		}
		var record indexstore.AppRegistrationRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			key, keyErr := indexstore.AppRegistrationKeyForCoordinate(args[0])
			if keyErr != nil {
				return keyErr
			}
			if key.Repository != repo {
				return fmt.Errorf("app is not anchored in repository %s", repo)
			}
			var e error
			record, found, e = tx.AppRegistration(cmd.Context(), key, generation)
			return e
		})
		store.Close()
		if err != nil {
			return exitError(exitUsage, err)
		}
		if !found {
			return exitError(exitNotFound, fmt.Errorf("app registration not found"))
		}
		if record.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("app registration projection is incomplete"))
		}
		if record.Revoked() {
			return exitError(exitConflict, fmt.Errorf("app registration is already revoked"))
		}
		payload := record.Clone().App
		payload.PreviousEventID = record.EventID
		payload.Action = protocol.AppRegistrationRevoke
		at := revokedAt
		if at <= 0 {
			at = time.Now().UTC().Unix()
		}
		payload.RevokedAt = &at
		payload, err = protocol.CanonicalAppRegistrationV1(payload)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		return submitAppRegistration(cmd, "app-revoke", payload, record.EventID, mutation, signer)
	}}
	addTeamPolicyIndexFlags(cmd, &opts)
	cmd.Flags().Int64Var(&revokedAt, "revoked-at", 0, "Revocation instant; defaults to now")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func submitAppRegistration(cmd *cobra.Command, operation string, payload protocol.AppRegistrationV1, expected string, mutation mutationOptions, signer nip34.Signer) error {
	event, err := nip34.BuildAppRegistrationEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "app_event": event}
	if strings.TrimSpace(expected) != "" {
		params["expected_event_id"] = strings.TrimSpace(expected)
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: appResultSchema, operation: operation, command: command,
		public: []*gonostr.Event{event}, textRow: appTextRow(payload, event.ID.Hex(), ""),
		evidenceIDs: signedEventIDs(event),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "coordinate": payload.AppCoordinate, "id": payload.ID,
		"app_event_id": event.ID.Hex(), "app_event": event,
	})
}

func loadAppRegistration(cmd *cobra.Command, path string, opts *appSourceOptions, index *teamPolicyIndexOptions, author string, action protocol.AppRegistrationAction) (protocol.AppRegistrationV1, error) {
	raw, err := readCommandDocument(cmd, path)
	if err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	var payload protocol.AppRegistrationV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	// Unknown fields are refused, which is also what keeps a client secret out
	// of a registration: `client_secret` names a field this schema does not
	// have, so the document is rejected instead of published with a key the
	// protocol ignores.
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.AppRegistrationV1{}, fmt.Errorf("decode app registration: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return protocol.AppRegistrationV1{}, fmt.Errorf("app registration document must contain one JSON value")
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
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("policy", &payload.Policy, opts.policy); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("policy_event_id", &payload.PolicyEventID, opts.policyEventID); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("origins_event_id", &payload.OriginsEventID, opts.originsEventID); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("previous_event_id", &payload.PreviousEventID, opts.previousEventID); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaAppRegistrationV1
	}
	if action != "" {
		if payload.Action != "" && payload.Action != action {
			return protocol.AppRegistrationV1{}, fmt.Errorf("app registration action disagrees with command")
		}
		payload.Action = action
	}
	if payload.AppCoordinate == "" && author != "" && payload.Repository != "" && payload.ID != "" {
		payload.AppCoordinate, err = protocol.AppRegistrationCoordinate(author, payload.Repository, payload.ID)
		if err != nil {
			return protocol.AppRegistrationV1{}, err
		}
	}
	if payload.OriginsEventID == "" {
		// The pin is required, so an operator who did not state one is offered
		// the current projected allowlist rather than a refusal they would have
		// to resolve by hand.
		pinned, err := currentAppOriginsEventID(cmd, index, payload.Repository)
		if err != nil {
			return protocol.AppRegistrationV1{}, err
		}
		payload.OriginsEventID = pinned
	}
	return protocol.CanonicalAppRegistrationV1(payload)
}

func currentAppOriginsEventID(cmd *cobra.Command, opts *teamPolicyIndexOptions, repository string) (string, error) {
	if strings.TrimSpace(opts.repoAddr) == "" {
		opts.repoAddr = repository
	}
	store, repo, generation, err := openAppIndex(cmd, opts)
	if err != nil {
		return "", err
	}
	defer store.Close()
	var record indexstore.ConversationOriginsRecord
	var found bool
	err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.ConversationOrigins(cmd.Context(), repo, generation)
		return e
	})
	if err != nil {
		return "", err
	}
	if !found || record.Completeness != indexstore.CompletenessComplete {
		return "", fmt.Errorf("repository has no complete signed origin allowlist; publish one with `manifest conversation origins-set` or pass --origins-event-id")
	}
	return record.EventID, nil
}

func newAppListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var includeRevoked bool
	var limit int
	cmd := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if limit < 0 {
			return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
		}
		store, repo, generation, err := openAppIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var records []indexstore.AppRegistrationRecord
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			records, e = tx.ListAppRegistrations(cmd.Context(), generation, indexstore.AppRegistrationQuery{
				Repository: repo, IncludeRevoked: includeRevoked, Limit: limit,
			})
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.app-list.v1", "repository": repo, "apps": records})
		}
		for _, record := range records {
			if _, err = fmt.Fprintln(cmd.OutOrStdout(), appTextRow(record.App, record.EventID, string(record.Completeness))); err != nil {
				return err
			}
		}
		return nil
	}}
	cmd.Flags().BoolVar(&includeRevoked, "include-revoked", false, "Include revoked app registrations")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum app registrations")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newAppShowCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var eventID string
	cmd := &cobra.Command{Use: "show <app-coordinate>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openAppIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var record indexstore.AppRegistrationRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			if eventID != "" {
				record, found, e = tx.AppRegistrationRevision(cmd.Context(), repo, generation, eventID)
				if e == nil && found && record.Coordinate != args[0] {
					return fmt.Errorf("revision %s does not belong to app %s", eventID, args[0])
				}
				return e
			}
			key, keyErr := indexstore.AppRegistrationKeyForCoordinate(args[0])
			if keyErr != nil {
				return keyErr
			}
			record, found, e = tx.AppRegistration(cmd.Context(), key, generation)
			return e
		})
		if err != nil {
			return exitError(exitUsage, err)
		}
		result := map[string]any{"schema": "manifest.app-get.v1", "repository": repo, "coordinate": args[0], "found": found}
		if found {
			result["app"] = record.App
			result["event_id"] = record.EventID
			result["completeness"] = record.Completeness
			if record.Reason != "" {
				result["reason"] = record.Reason
			}
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), result)
		}
		if !found {
			return exitError(exitNotFound, fmt.Errorf("app registration not found"))
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), appTextRow(record.App, record.EventID, string(record.Completeness)))
		return err
	}}
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func openAppIndex(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, string, string, error) {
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

func appTextRow(payload protocol.AppRegistrationV1, eventID, completeness string) string {
	profiles := make([]string, 0, len(payload.ScopeProfiles))
	for _, profile := range payload.ScopeProfiles {
		profiles = append(profiles, string(profile))
	}
	state := "active"
	if payload.Revoked() {
		state = "revoked"
	}
	return fmt.Sprintf("app\t%s\t%s\t%s\t%s\t%s\t%s\t%s", payload.AppCoordinate, eventID, state,
		payload.Name, payload.HomepageURL, strings.Join(profiles, ","), completeness)
}
