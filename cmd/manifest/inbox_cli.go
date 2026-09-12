package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const inboxResultSchema = "manifest.inbox-command-result.v1"

// newInboxCmd builds the owner-facing inbox surface.
//
// Everything here is one principal acting on their own notifications. There is
// no command to notify somebody else, and no flag that names another owner:
// reading is scoped to the caller by the service, and every mutation is a
// signed statement about the caller's own state.
func newInboxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "inbox",
		Short: "Read and act on your own derived notifications",
	}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newInboxListCmd(),
		newInboxActionCmd(protocol.InboxActionRead),
		newInboxActionCmd(protocol.InboxActionSnooze),
		newInboxActionCmd(protocol.InboxActionDismiss), newInboxDeriveCmd(), newInboxSyncCmd(), newInboxWatchCmd())
	return cmd
}

func newInboxListCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var afterCursor, evaluatedAt string
	var includeRead, includeSnoozed, includeDismissed, allowIncomplete bool
	var limit int
	cmd := &cobra.Command{
		Use: "list", Short: "List your notifications in cursor order", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			if trimmed := strings.TrimSpace(afterCursor); trimmed != "" {
				params["after_cursor"] = trimmed
			}
			if trimmed := strings.TrimSpace(evaluatedAt); trimmed != "" {
				// A snooze expires at an instant, so the answer depends on when
				// it was asked. Pinning it makes two runs comparable.
				instant, err := time.Parse(time.RFC3339, trimmed)
				if err != nil {
					return exitError(exitUsage, fmt.Errorf("--evaluated-at must be an RFC3339 instant"))
				}
				params["evaluated_at"] = strconv.FormatInt(instant.UTC().Unix(), 10)
			}
			for key, value := range map[string]bool{
				"include_read": includeRead, "include_snoozed": includeSnoozed,
				"include_dismissed": includeDismissed, "allow_incomplete": allowIncomplete,
			} {
				if value {
					params[key] = "true"
				}
			}
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			event, err := buildAgentCommand("inbox-list", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "inbox.list", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&afterCursor, "after", "", "Return notifications strictly after this cursor")
	cmd.Flags().StringVar(&evaluatedAt, "evaluated-at", "", "RFC3339 instant snooze expiry is decided against; defaults to now")
	cmd.Flags().BoolVar(&includeRead, "include-read", false, "Include notifications you have already read")
	cmd.Flags().BoolVar(&includeSnoozed, "include-snoozed", false, "Include notifications you have snoozed")
	cmd.Flags().BoolVar(&includeDismissed, "include-dismissed", false, "Include notifications you have dismissed")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of notifications to return")
	addMutationFlags(cmd, &opts)
	return cmd
}

// newInboxActionCmd builds `inbox read`, `inbox snooze`, or `inbox dismiss`.
//
// Each publishes a complete restatement of this principal's state about one
// notification. The entity carries whole state rather than a delta, so a
// successor has to restate what it is not changing -- which is why the flags
// exist to carry a read mark or a snooze forward. The service refuses to guess
// on the caller's behalf, on purpose: preserving a field nobody signed would
// mean publishing bytes nobody wrote.
func newInboxActionCmd(action protocol.InboxActionV1) *cobra.Command {
	opts := defaultViewSourceOptions()
	mutation := defaultMutationOptions()
	var expectedEventID, until, keepReadAt, keepSnoozedUntil string

	use := string(action) + " <idempotency-key>"
	short := map[protocol.InboxActionV1]string{
		protocol.InboxActionRead:    "Mark one notification read",
		protocol.InboxActionSnooze:  "Defer one notification until a chosen instant",
		protocol.InboxActionDismiss: "Dismiss one notification; dismissal is terminal",
	}[action]

	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			owner, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			at := time.Now().UTC().Truncate(time.Second)
			payload, err := buildInboxState(action, args[0], owner, opts, inboxActionFlags{
				at: at, until: until, previousEventID: strings.TrimSpace(expectedEventID),
				keepReadAt: keepReadAt, keepSnoozedUntil: keepSnoozedUntil,
			})
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitInboxState(cmd, "inbox-"+string(action), payload, expectedEventID, at, mutation, signer)
		},
	}
	addViewSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed inbox event ID when replacing one")
	cmd.Flags().StringVar(&keepReadAt, "keep-read-at", "", "Restate an existing read mark as RFC3339; the entity carries whole state")
	if action == protocol.InboxActionSnooze {
		cmd.Flags().StringVar(&until, "until", "", "RFC3339 instant this notification returns")
	} else {
		cmd.Flags().StringVar(&keepSnoozedUntil, "keep-snoozed-until", "", "Restate an existing snooze as RFC3339")
	}
	addMutationFlags(cmd, &mutation)
	return cmd
}

type inboxActionFlags struct {
	at               time.Time
	until            string
	previousEventID  string
	keepReadAt       string
	keepSnoozedUntil string
}

// buildInboxState assembles the complete owner-signed bucket state.
func buildInboxState(action protocol.InboxActionV1, idempotencyKey, owner string, opts viewSourceOptions, flags inboxActionFlags) (protocol.InboxStateV1, error) {
	idempotencyKey = strings.ToLower(strings.TrimSpace(idempotencyKey))
	bucket, err := protocol.InboxItemBucket(idempotencyKey)
	if err != nil {
		return protocol.InboxStateV1{}, err
	}
	repository := strings.TrimSpace(opts.repository)
	if repository == "" {
		return protocol.InboxStateV1{}, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required")
	}
	payload := protocol.InboxStateV1{
		Schema: protocol.SchemaInboxStateV1, Repository: repository, Owner: owner, Bucket: bucket,
		Action: action, Policy: strings.TrimSpace(opts.policy), PolicyEventID: strings.TrimSpace(opts.policyEventID),
		PreviousEventID: flags.previousEventID,
	}
	if payload.Policy == "" || payload.PolicyEventID == "" {
		return protocol.InboxStateV1{}, fmt.Errorf("--policy and --policy-event-id are required to publish inbox state")
	}

	instant := flags.at.UTC().Unix()
	switch action {
	case protocol.InboxActionRead:
		payload.ReadAt = &instant
	case protocol.InboxActionDismiss:
		payload.DismissedAt = &instant
	case protocol.InboxActionSnooze:
		trimmed := strings.TrimSpace(flags.until)
		if trimmed == "" {
			return protocol.InboxStateV1{}, fmt.Errorf("--until is required to snooze a notification")
		}
		parsed, err := time.Parse(time.RFC3339, trimmed)
		if err != nil {
			return protocol.InboxStateV1{}, fmt.Errorf("--until must be an RFC3339 instant")
		}
		until := parsed.UTC().Truncate(time.Second).Unix()
		payload.SnoozedUntil = &until
	default:
		return protocol.InboxStateV1{}, fmt.Errorf("inbox action %q has no command", action)
	}

	// Preserved fields. They belong to revisions this one is not about, so
	// their instants are the ones that were signed then, not now.
	if trimmed := strings.TrimSpace(flags.keepReadAt); trimmed != "" && action != protocol.InboxActionRead {
		parsed, err := time.Parse(time.RFC3339, trimmed)
		if err != nil {
			return protocol.InboxStateV1{}, fmt.Errorf("--keep-read-at must be an RFC3339 instant")
		}
		preserved := parsed.UTC().Truncate(time.Second).Unix()
		payload.ReadAt = &preserved
	}
	if trimmed := strings.TrimSpace(flags.keepSnoozedUntil); trimmed != "" && action != protocol.InboxActionSnooze {
		parsed, err := time.Parse(time.RFC3339, trimmed)
		if err != nil {
			return protocol.InboxStateV1{}, fmt.Errorf("--keep-snoozed-until must be an RFC3339 instant")
		}
		preserved := parsed.UTC().Truncate(time.Second).Unix()
		payload.SnoozedUntil = &preserved
	}

	canonical, err := protocol.CanonicalInboxStateV1(payload)
	if err != nil {
		return protocol.InboxStateV1{}, err
	}
	if err := protocol.ValidateInboxStateInstant(canonical, instant); err != nil {
		return protocol.InboxStateV1{}, err
	}
	if canonical.PreviousEventID == "" {
		if err := protocol.ValidateInboxStateRoot(canonical); err != nil {
			return protocol.InboxStateV1{}, err
		}
	}
	return canonical, nil
}

func submitInboxState(cmd *cobra.Command, operation string, payload protocol.InboxStateV1, expectedEventID string, at time.Time, mutation mutationOptions, signer nip34.Signer) error {
	entityEvent, err := nip34.BuildInboxStateEntityEvent(payload, at)
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "inbox_event": entityEvent}
	if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
		params["expected_event_id"] = trimmed
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	_, idempotencyKey, _ := protocol.ParseInboxBucket(payload.Bucket)
	result := map[string]any{
		"repository": payload.Repository, "owner": payload.Owner, "bucket": payload.Bucket,
		"idempotency_key": idempotencyKey, "action": string(payload.Action),
		"entity_event_id": entityEvent.ID.Hex(), "inbox_event_id": entityEvent.ID.Hex(),
		"inbox_event": entityEvent,
	}
	if payload.ReadAt != nil {
		result["read_at"] = *payload.ReadAt
	}
	if payload.SnoozedUntil != nil {
		result["snoozed_until"] = *payload.SnoozedUntil
	}
	if payload.DismissedAt != nil {
		result["dismissed_at"] = *payload.DismissedAt
	}
	// The text row carries identifiers and instants only. A notification's
	// subject lives in the signed delivery, and printing it here would put task
	// content in a shell history and a terminal scrollback.
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: inboxResultSchema, operation: operation, command: command,
		public: []*gonostr.Event{entityEvent},
		textRow: fmt.Sprintf("inbox\t%s\t%s\t%s\t%d",
			idempotencyKey, payload.Owner, payload.Action, at.UTC().Unix()),
		evidenceIDs: signedEventIDs(entityEvent),
	}, mutation, signer, result)
}
