package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	notificationPreferencesResultSchema     = "manifest.notification-preferences-command-result.v1"
	notificationPreferencesValidationSchema = "manifest.notification-preferences-validation.v1"
	notificationPreferencesPlaintextWarning = "WARNING: task subscriptions, project follows, and mutes are published in plaintext; set --coordinator to seal them. This will become a refusal."
)

var sealNotificationInterests = nip34.SealNotificationInterestsWithEncrypter

// newNotifyPrefsCmd builds the owner-facing preference surface.
//
// A preference document is one principal's own statement about what they want
// to be told. There is no command here that sets somebody else's, and no flag
// that names another owner: the owner is whoever signs.
func newNotifyPrefsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notify-prefs",
		Short: "Read and publish your own notification preferences",
	}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newNotifyPrefsGetCmd(), newNotifyPrefsSetCmd(), newNotifyPrefsValidateCmd())
	return cmd
}

func newNotifyPrefsGetCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var eventID string
	var allowIncomplete bool
	cmd := &cobra.Command{
		Use: "get", Short: "Show the preferences that govern you, published or default", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			if trimmed := strings.TrimSpace(eventID); trimmed != "" {
				params["event_id"] = trimmed
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			event, err := buildAgentCommand("notify-prefs-get", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "notify-prefs.get", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Read one exact retained revision instead of the current one")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	addMutationFlags(cmd, &opts)
	return cmd
}

// newNotifyPrefsSetCmd publishes a complete preference document.
//
// The document is a file rather than a pile of flags because the entity is
// whole state: routes, mutes, subscriptions, follows, and schedules all travel
// together, and a revision that omitted one would clear it. Flags supply the
// pins a document has no business hard-coding -- the repository it is for, the
// policy revision it was written under, the revision it replaces -- and never
// override a value the file already states.
func newNotifyPrefsSetCmd() *cobra.Command {
	opts := defaultViewSourceOptions()
	mutation := defaultMutationOptions()
	var expectedEventID string
	var coordinator string
	var indexDB string
	cmd := &cobra.Command{
		Use: "set <file|->", Short: "Publish your complete notification preference document", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			requireCoordinator, err := envBoolStrict("NOTIFY_PREFS_REQUIRE_COORDINATOR", false)
			if err != nil {
				return err
			}
			coordinator = strings.TrimSpace(coordinator)
			if coordinator == "" && requireCoordinator {
				return cliapp.Usage(cliapp.ReasonNotificationPrefsPlaintextRefused,
					fmt.Errorf("--coordinator is required when NOTIFY_PREFS_REQUIRE_COORDINATOR is true"))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			owner, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			payload, err := loadNotificationPreferences(cmd, args[0], owner, opts, strings.TrimSpace(expectedEventID))
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := validateNotificationPreferenceWrite(cmd, payload, owner, coordinator, indexDB); err != nil {
				return err
			}
			if coordinator == "" {
				if _, err := fmt.Fprintln(cmd.ErrOrStderr(), notificationPreferencesPlaintextWarning); err != nil {
					return err
				}
			}
			if coordinator != "" && (len(payload.Mutes) != 0 || len(payload.TaskSubscriptions) != 0 || len(payload.ProjectFollows) != 0) {
				encrypter, ok := signer.(nip34.NotificationInterestEncrypter)
				if !ok {
					return fmt.Errorf("notification preference signer does not support NIP-44 encryption")
				}
				payload, err = sealNotificationInterests(cmd.Context(), encrypter, coordinator, nip34.NotificationPreferencesBinding{
					Owner: payload.Owner, Repository: payload.Repository, Recipient: coordinator,
				}, payload)
				if err != nil {
					return exitError(exitUsage, err)
				}
			}
			return submitNotificationPreferences(cmd, payload, expectedEventID, mutation, signer)
		},
	}
	addViewSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed preference event ID when replacing one")
	cmd.Flags().StringVar(&coordinator, "coordinator", "", "Policy-pinned coordinator public key (hex) used to seal interest fields")
	cmd.Flags().StringVar(&indexDB, "index-db", "", "Read-only SQLite index used to authorize notification interests and verify the coordinator")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// newNotifyPrefsValidateCmd canonicalizes a document without signing it, so an
// author can prove a set of routes and mutes is publishable before committing a
// signature to it.
func newNotifyPrefsValidateCmd() *cobra.Command {
	opts := defaultViewSourceOptions()
	var owner string
	cmd := &cobra.Command{
		Use: "validate <file|->", Short: "Validate and canonicalize a preference document", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := loadNotificationPreferences(cmd, args[0], strings.TrimSpace(owner), opts, "")
			envelope := notificationPreferencesValidation{Schema: notificationPreferencesValidationSchema}
			if err == nil {
				digest, _ := protocol.NotificationPreferencesDigest(payload)
				envelope = notificationPreferencesValidation{
					Schema: envelope.Schema, Valid: true, Repository: payload.Repository,
					Owner: payload.Owner, Enabled: payload.Enabled, Digest: digest,
					Routes: len(payload.Routes), Mutes: len(payload.Mutes),
					TaskSubscriptions: len(payload.TaskSubscriptions), ProjectFollows: len(payload.ProjectFollows),
				}
			}
			if err != nil {
				envelope.Error = err.Error()
				if agentJSON(cmd) {
					_ = writeJSON(cmd.OutOrStdout(), envelope)
					return exitError(exitUsage, err)
				}
				return exitError(exitUsage, err)
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "notify-prefs\t%s\t%s\t%t\t%d\t%d\n",
				envelope.Owner, envelope.Repository, envelope.Enabled, envelope.Routes, envelope.Mutes)
			return err
		},
	}
	addViewSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&owner, "owner", "", "Owner the document is validated for; defaults to unset")
	return cmd
}

type notificationPreferencesValidation struct {
	Schema            string `json:"schema"`
	Valid             bool   `json:"valid"`
	Repository        string `json:"repository,omitempty"`
	Owner             string `json:"owner,omitempty"`
	Enabled           bool   `json:"enabled"`
	Digest            string `json:"digest,omitempty"`
	Routes            int    `json:"routes"`
	Mutes             int    `json:"mutes"`
	TaskSubscriptions int    `json:"task_subscriptions"`
	ProjectFollows    int    `json:"project_follows"`
	Error             string `json:"error,omitempty"`
}

// loadNotificationPreferences decodes a strict preference document.
//
// Unknown fields are refused rather than ignored: a typo in a route or a mute
// would otherwise publish a document that silently means something other than
// what its author wrote, and they would not find out until a notification did
// or did not arrive.
func loadNotificationPreferences(cmd *cobra.Command, path, owner string, opts viewSourceOptions, previousEventID string) (protocol.NotificationPreferencesV1, error) {
	raw, err := readCommandDocument(cmd, path)
	if err != nil {
		return protocol.NotificationPreferencesV1{}, err
	}
	var payload protocol.NotificationPreferencesV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("decode notification preferences: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification preferences document must contain exactly one JSON object")
	}

	if payload.Schema == "" {
		payload.Schema = protocol.SchemaNotificationPreferencesV1
	}
	if payload.Action == "" {
		payload.Action = protocol.NotificationPreferenceActionSet
	}
	// A flag fills an absent field; it never overrides one the file states, so
	// a signed document always says what its author wrote.
	fill := func(current *string, flag string) {
		if strings.TrimSpace(*current) == "" {
			*current = strings.TrimSpace(flag)
		}
	}
	fill(&payload.Repository, opts.repository)
	fill(&payload.Policy, opts.policy)
	fill(&payload.PolicyEventID, opts.policyEventID)
	fill(&payload.Owner, owner)
	if previousEventID != "" && strings.TrimSpace(payload.PreviousEventID) == "" {
		payload.PreviousEventID = previousEventID
	}
	if owner != "" && payload.Owner != owner {
		// The signer is the owner. A document naming somebody else would be a
		// statement about what they want, made by a person who is not them.
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("notification preferences owner %s is not the signer %s", payload.Owner, owner)
	}
	if payload.Policy == "" || payload.PolicyEventID == "" {
		return protocol.NotificationPreferencesV1{}, fmt.Errorf("--policy and --policy-event-id are required to publish preferences")
	}
	return protocol.CanonicalNotificationPreferencesV1(payload)
}

// readCommandDocument reads a document from a path or standard input.
func readCommandDocument(cmd *cobra.Command, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}

func validateNotificationPreferenceWrite(cmd *cobra.Command, payload protocol.NotificationPreferencesV1, writer, coordinator, indexDB string) error {
	requiresIndex := coordinator != "" || len(payload.TaskSubscriptions) != 0 || len(payload.ProjectFollows) != 0
	if !requiresIndex {
		for _, mute := range payload.Mutes {
			if mute.SubjectType == protocol.NotificationMuteTask || mute.SubjectType == protocol.NotificationMuteProject {
				requiresIndex = true
				break
			}
		}
	}
	if !requiresIndex {
		return nil
	}
	indexed := indexedReadOptions{indexDB: indexDB, repoAddr: payload.Repository, timeout: indexedReadTimeout}
	return withIndexedStore(cmd, &indexed, func(ctx context.Context, store indexstore.Store) error {
		if err := cliapp.ValidateNotificationInterests(ctx, store, payload.Repository, writer,
			payload.TaskSubscriptions, payload.ProjectFollows, payload.Mutes, time.Now().UTC()); err != nil {
			return err
		}
		return cliapp.ValidateNotificationPrefsCoordinator(ctx, store, payload.Repository,
			payload.Policy, payload.PolicyEventID, coordinator)
	})
}

func submitNotificationPreferences(cmd *cobra.Command, payload protocol.NotificationPreferencesV1, expectedEventID string, mutation mutationOptions, signer nip34.Signer) error {
	entityEvent, err := nip34.BuildNotificationPreferencesEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "preference_event": entityEvent}
	if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
		params["expected_event_id"] = trimmed
	}
	command, err := buildAgentCommand("notify-prefs-set", mutation, params)
	if err != nil {
		return err
	}
	digest, _ := protocol.NotificationPreferencesDigest(payload)
	// Counts, never contents: a route's opaque target is an adapter reference
	// its owner chose, and echoing it into a terminal is not the CLI's business.
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: notificationPreferencesResultSchema, operation: "notify-prefs-set", command: command,
		public: []*gonostr.Event{entityEvent},
		textRow: fmt.Sprintf("notify-prefs\t%s\t%s\t%t\t%d\t%d\t%d\t%d",
			payload.Owner, payload.Repository, payload.Enabled, len(payload.Routes), len(payload.Mutes),
			len(payload.TaskSubscriptions), len(payload.ProjectFollows)),
		evidenceIDs: signedEventIDs(entityEvent),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "owner": payload.Owner, "action": string(payload.Action),
		"enabled": payload.Enabled, "digest": digest,
		"routes": len(payload.Routes), "mutes": len(payload.Mutes),
		"task_subscriptions": len(payload.TaskSubscriptions), "project_follows": len(payload.ProjectFollows),
		"entity_event_id": entityEvent.ID.Hex(), "preferences_event_id": entityEvent.ID.Hex(),
		"preference_event": entityEvent,
	})
}
