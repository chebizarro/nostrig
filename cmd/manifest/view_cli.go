package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	viewResultSchema     = "manifest.view-command-result.v1"
	viewValidationSchema = "manifest.view-validation.v1"
)

// viewSourceOptions are the pins a view document may omit and the CLI supplies.
// A flag fills an absent field; it never overrides one the file states, so a
// signed view always says what its author wrote.
type viewSourceOptions struct {
	repository      string
	team            string
	policy          string
	policyEventID   string
	previousEventID string
	timeZone        string
}

func defaultViewSourceOptions() viewSourceOptions {
	return viewSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func addViewSourceFlags(cmd *cobra.Command, opts *viewSourceOptions) {
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.team, "team", "", "Team coordinate a team-scoped view belongs to")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&opts.previousEventID, "previous-event-id", "", "View revision this one replaces")
	cmd.Flags().StringVar(&opts.timeZone, "time-zone", "", "IANA time zone relative date bounds are resolved in")
}

func newViewCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "view", Short: "Publish, read, and run signed saved views: declarative filters over tasks"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newViewValidateCmd(), newViewCreateCmd(), newViewUpdateCmd(), newViewDeleteCmd(),
		newViewGetCmd(), newViewListCmd(), newViewRunCmd(),
		newViewIntentCmd(viewIntentFavorite), newViewIntentCmd(viewIntentSubscribe))
	return cmd
}

const viewIntentResultSchema = "manifest.view-intent-command-result.v1"

// viewIntentKind is which half of a principal's own intent a command sets.
type viewIntentKind string

const (
	viewIntentFavorite  viewIntentKind = "favorite"
	viewIntentSubscribe viewIntentKind = "subscribe"
)

// newViewIntentCmd builds `view favorite` or `view subscribe`.
//
// Both commands publish the same owner-signed entity, because both halves live
// in one replaceable event: one principal has one intent per view. That is also
// why each command carries flags for the other half. The entity is complete
// state rather than a delta, so a successor that omitted the other half would
// clear it -- and the service refuses to guess, on purpose, rather than
// authoring bytes nobody signed. Restating what you already had is the price of
// an artifact a reader can verify without asking a server what it used to say.
func newViewIntentCmd(kind viewIntentKind) *cobra.Command {
	opts := defaultViewSourceOptions()
	mutation := defaultMutationOptions()
	var expectedEventID, viewEventID, slackChannel string
	var disable, keepFavorite, keepSubscriptionEnabled bool

	use := "favorite <view-coordinate>"
	short := "Favorite a saved view for yourself, or --disable to remove it"
	if kind == viewIntentSubscribe {
		use = "subscribe <view-coordinate>"
		short = "Record your own subscription intent for a saved view, or --disable to withdraw it"
	}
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
			if kind == viewIntentSubscribe && !disable && strings.TrimSpace(viewEventID) == "" {
				// A subscription pins the exact revision it subscribed to: a
				// membership delta is only meaningful against one question.
				return exitError(exitUsage, fmt.Errorf("--view-event-id is required to subscribe"))
			}
			if disable && strings.TrimSpace(expectedEventID) == "" {
				// Turning off something that was never on is not a statement
				// anybody made, so a disable always succeeds a revision.
				return exitError(exitUsage, fmt.Errorf("--expected-event-id is required to withdraw an intent"))
			}
			payload, err := buildViewIntent(kind, args[0], owner, opts, viewIntentFlags{
				disable: disable, keepFavorite: keepFavorite, viewEventID: viewEventID,
				slackChannel: slackChannel, previousEventID: strings.TrimSpace(expectedEventID),
				keepSubscriptionEnabled: keepSubscriptionEnabled,
			})
			if err != nil {
				return exitError(exitUsage, err)
			}
			operation := "view-" + string(payload.Action)
			return submitViewIntent(cmd, operation, payload, expectedEventID, mutation, signer)
		},
	}
	addViewSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed intent event ID when replacing one")
	cmd.Flags().BoolVar(&disable, "disable", false, "Withdraw this half of the intent instead of setting it")
	if kind == viewIntentSubscribe {
		cmd.Flags().StringVar(&viewEventID, "view-event-id", "", "Exact view revision this subscription is pinned to")
		cmd.Flags().StringVar(&slackChannel, "slack-channel", "", "Opaque Slack channel reference; omit to subscribe yourself")
		cmd.Flags().BoolVar(&keepFavorite, "favorite", false, "Restate that this view is favorited; the entity carries whole state")
	} else {
		cmd.Flags().StringVar(&viewEventID, "keep-subscription-view-event-id", "", "Restate an existing subscription's pinned view revision")
		cmd.Flags().StringVar(&slackChannel, "keep-subscription-slack-channel", "", "Restate an existing subscription's channel reference")
		cmd.Flags().BoolVar(&keepSubscriptionEnabled, "keep-subscription-enabled", false, "Restate that the existing subscription is enabled rather than withdrawn")
	}
	addMutationFlags(cmd, &mutation)
	return cmd
}

type viewIntentFlags struct {
	disable      bool
	keepFavorite bool
	// keepSubscriptionEnabled restates whether an existing subscription is on.
	// It matters because withdrawing a subscription leaves a disabled one
	// behind -- that is how "never subscribed" and "unsubscribed" stay
	// distinguishable -- so restating it as enabled would be a change.
	keepSubscriptionEnabled bool
	viewEventID             string
	slackChannel            string
	previousEventID         string
}

// buildViewIntent assembles the complete owner-signed intent state.
func buildViewIntent(kind viewIntentKind, coordinate, owner string, opts viewSourceOptions, flags viewIntentFlags) (protocol.ViewUserIntentV1, error) {
	coordinate = strings.TrimSpace(coordinate)
	_, _, _, repository, _, _, err := protocol.ParseSavedViewCoordinate(coordinate)
	if err != nil {
		return protocol.ViewUserIntentV1{}, err
	}
	if flag := strings.TrimSpace(opts.repository); flag != "" && flag != repository {
		return protocol.ViewUserIntentV1{}, fmt.Errorf("saved view %s is not anchored in repository %s", coordinate, flag)
	}
	intentID, err := protocol.ViewUserIntentID(coordinate)
	if err != nil {
		return protocol.ViewUserIntentV1{}, err
	}
	payload := protocol.ViewUserIntentV1{
		Schema: protocol.SchemaViewUserIntentV1, Repository: repository, Owner: owner,
		ViewCoordinate: coordinate, IntentID: intentID,
		Policy: strings.TrimSpace(opts.policy), PolicyEventID: strings.TrimSpace(opts.policyEventID),
		PreviousEventID: flags.previousEventID,
	}
	if payload.Policy == "" || payload.PolicyEventID == "" {
		return protocol.ViewUserIntentV1{}, fmt.Errorf("--policy and --policy-event-id are required to publish an intent")
	}

	subscription := func(enabled bool) (*protocol.ViewSubscriptionV1, error) {
		target := protocol.ViewSubscriptionTargetV1{Type: protocol.ViewTargetPrincipal, Principal: owner}
		if channel := strings.TrimSpace(flags.slackChannel); channel != "" {
			target = protocol.ViewSubscriptionTargetV1{Type: protocol.ViewTargetSlackChannel, ChannelRef: channel}
		}
		pinned := strings.TrimSpace(flags.viewEventID)
		if pinned == "" {
			return nil, fmt.Errorf("a subscription must pin the exact view revision it subscribed to")
		}
		return &protocol.ViewSubscriptionV1{Enabled: enabled, Target: target, ViewEventID: pinned}, nil
	}

	switch kind {
	case viewIntentFavorite:
		payload.Action = protocol.ViewIntentFavorite
		payload.Favorite = true
		if flags.disable {
			payload.Action, payload.Favorite = protocol.ViewIntentUnfavorite, false
		}
		// The subscription half is restated only when the caller says it exists.
		if strings.TrimSpace(flags.viewEventID) != "" {
			existing, err := subscription(flags.keepSubscriptionEnabled)
			if err != nil {
				return protocol.ViewUserIntentV1{}, err
			}
			payload.Subscription = existing
		}
	default:
		payload.Action = protocol.ViewIntentSubscribe
		enabled := true
		if flags.disable {
			payload.Action, enabled = protocol.ViewIntentUnsubscribe, false
		}
		existing, err := subscription(enabled)
		if err != nil {
			return protocol.ViewUserIntentV1{}, err
		}
		payload.Subscription = existing
		payload.Favorite = flags.keepFavorite
	}
	return protocol.CanonicalViewUserIntentV1(payload)
}

// submitViewIntent signs the intent and submits the command that publishes it.
func submitViewIntent(cmd *cobra.Command, operation string, payload protocol.ViewUserIntentV1, expectedEventID string, mutation mutationOptions, signer nip34.Signer) error {
	entityEvent, err := nip34.BuildViewUserIntentEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "intent_event": entityEvent}
	if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
		params["expected_event_id"] = trimmed
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	subscribed := payload.Subscription != nil && payload.Subscription.Enabled
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: viewIntentResultSchema, operation: operation, command: command,
		public: []*gonostr.Event{entityEvent},
		textRow: fmt.Sprintf("view-intent\t%s\t%s\t%s\t%t\t%t",
			payload.ViewCoordinate, payload.Owner, payload.Action, payload.Favorite, subscribed),
		evidenceIDs: signedEventIDs(entityEvent),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "view": payload.ViewCoordinate,
		"owner": payload.Owner, "intent_id": payload.IntentID, "action": string(payload.Action),
		"favorite": payload.Favorite, "subscribed": subscribed,
		"entity_event_id": entityEvent.ID.Hex(), "intent_event_id": entityEvent.ID.Hex(),
		"intent_event": entityEvent,
	})
}

// viewValidationEnvelope is the deterministic report of a local validation.
type viewValidationEnvelope struct {
	Schema     string `json:"schema"`
	Valid      bool   `json:"valid"`
	Repository string `json:"repository,omitempty"`
	Scope      string `json:"scope,omitempty"`
	ScopeToken string `json:"scope_token,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	ID         string `json:"id,omitempty"`
	Owner      string `json:"owner,omitempty"`
	Action     string `json:"action,omitempty"`
	Name       string `json:"name,omitempty"`
	TimeZone   string `json:"time_zone,omitempty"`
	// FilterDigest is the stable identity of the question. Two views with one
	// digest ask the same thing, which is what makes a shared copy checkable.
	FilterDigest string `json:"filter_digest,omitempty"`
	Deleted      bool   `json:"deleted"`
	Error        string `json:"error,omitempty"`
}

// newViewValidateCmd canonicalizes a view document without signing it, so an
// author can prove an AST is publishable before committing a signature or a
// coordinate to it.
func newViewValidateCmd() *cobra.Command {
	opts := defaultViewSourceOptions()
	var author string
	cmd := &cobra.Command{
		Use: "validate <file|->", Short: "Validate and canonicalize a saved view document", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := loadSavedView(cmd, args[0], opts, strings.TrimSpace(author), "")
			envelope := viewValidationEnvelope{Schema: viewValidationSchema}
			if err == nil {
				digest, _ := protocol.SavedViewPayloadDigest(payload)
				envelope = viewValidationEnvelope{
					Schema: envelope.Schema, Valid: true, Repository: payload.Repository,
					Scope: string(payload.Scope), ScopeToken: payload.ScopeToken,
					Coordinate: payload.ViewCoordinate, ID: payload.ID, Owner: payload.Owner,
					Action: string(payload.Action), Name: payload.Name, TimeZone: payload.TimeZone,
					FilterDigest: digest, Deleted: payload.Deleted(),
				}
			}
			if err != nil {
				envelope.Error = err.Error()
				if agentJSON(cmd) {
					_ = writeJSON(cmd.OutOrStdout(), envelope)
				}
				return exitError(exitConflict, err)
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, writeErr := fmt.Fprintln(cmd.OutOrStdout(), viewTextRow(payload, "", ""))
			return writeErr
		},
	}
	addViewSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&author, "author", "", "Root author public key used to complete an absent view_coordinate")
	return cmd
}

// newViewCreateCmd publishes a root revision.
//
// One command opens all three scopes, and it chooses the method from the scope
// the document signs: a personal view is `view/create` and a shared one is
// `view/share`. They stay two methods -- and therefore two grant scopes --
// because saving your own filter and deciding what a team looks at are
// different acts; what they share is the command an author types.
func newViewCreateCmd() *cobra.Command {
	opts := defaultViewSourceOptions()
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "create <file|->", Short: "Publish a caller-signed saved view", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			payload, err := loadSavedView(cmd, args[0], opts, author, "")
			if err != nil {
				return exitError(exitUsage, err)
			}
			operation := "view-create"
			if payload.Action == protocol.SavedViewActionShare {
				operation = "view-share"
			}
			return submitSavedView(cmd, operation, payload, "", mutation, signer)
		},
	}
	addViewSourceFlags(cmd, &opts)
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newViewUpdateCmd() *cobra.Command {
	opts := defaultViewSourceOptions()
	var expectedEventID string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "update <file|->", Short: "Publish a caller-signed successor revision of a saved view", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(expectedEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--expected-event-id is required when replacing a revision"))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			if strings.TrimSpace(opts.previousEventID) == "" {
				opts.previousEventID = strings.TrimSpace(expectedEventID)
			}
			payload, err := loadSavedView(cmd, args[0], opts, author, protocol.SavedViewActionUpdate)
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitSavedView(cmd, "view-update", payload, expectedEventID, mutation, signer)
		},
	}
	addViewSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed view event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// newViewDeleteCmd publishes a terminal tombstone.
//
// The tombstone restates the identity rather than referring to it, because the
// wire form is complete state rather than a delta: every field it carries is
// derived from the coordinate except the policy revision it pins and the label
// it keeps. Deletion is terminal and irreversible, so the identity is spent
// afterwards and recreating means a new stable id.
func newViewDeleteCmd() *cobra.Command {
	opts := defaultViewSourceOptions()
	var expectedEventID, name string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "delete <view-coordinate>", Short: "Publish a caller-signed tombstone for a saved view", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(expectedEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--expected-event-id is required to delete a view"))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			if _, err := publicKeyFromSigner(cmd.Context(), signer); err != nil {
				return err
			}
			payload, err := savedViewTombstone(strings.TrimSpace(args[0]), opts, strings.TrimSpace(expectedEventID), strings.TrimSpace(name))
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitSavedView(cmd, "view-delete", payload, expectedEventID, mutation, signer)
		},
	}
	addViewSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed view event ID")
	cmd.Flags().StringVar(&name, "name", "", "Label the tombstone keeps; defaults to the view id")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// savedViewTombstone builds a terminal revision from the coordinate alone.
func savedViewTombstone(coordinate string, opts viewSourceOptions, expectedEventID, name string) (protocol.SavedViewV1, error) {
	owner, scope, scopeToken, repository, team, id, err := protocol.ParseSavedViewCoordinate(coordinate)
	if err != nil {
		return protocol.SavedViewV1{}, err
	}
	if flag := strings.TrimSpace(opts.repository); flag != "" && flag != repository {
		return protocol.SavedViewV1{}, fmt.Errorf("saved view %s is not anchored in repository %s", coordinate, flag)
	}
	visibility, _ := scope.Visibility()
	if name == "" {
		name = id
	}
	payload := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: repository, Scope: scope,
		ScopeToken: scopeToken, ID: id, Team: team, ViewCoordinate: coordinate,
		Action: protocol.SavedViewActionDelete, Owner: owner, Visibility: visibility,
		Policy: strings.TrimSpace(opts.policy), PolicyEventID: strings.TrimSpace(opts.policyEventID),
		PreviousEventID: expectedEventID, Name: name,
		TimeZone: strings.TrimSpace(opts.timeZone),
	}
	if payload.TimeZone == "" {
		// A tombstone resolves no dates, but the field is required by the
		// schema, so it takes the one zone that means "no local calendar".
		payload.TimeZone = "UTC"
	}
	if payload.Policy == "" {
		return protocol.SavedViewV1{}, fmt.Errorf("--policy is required to delete a view")
	}
	if payload.PolicyEventID == "" {
		return protocol.SavedViewV1{}, fmt.Errorf("--policy-event-id is required to delete a view")
	}
	return protocol.CanonicalSavedViewV1(payload)
}

// submitSavedView signs the entity and submits the command that publishes it.
func submitSavedView(cmd *cobra.Command, operation string, payload protocol.SavedViewV1, expectedEventID string, mutation mutationOptions, signer nip34.Signer) error {
	entityEvent, err := nip34.BuildSavedViewEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "view_event": entityEvent}
	if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
		params["expected_event_id"] = trimmed
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: viewResultSchema, operation: operation, command: command,
		public:      []*gonostr.Event{entityEvent},
		textRow:     viewTextRow(payload, entityEvent.ID.Hex(), ""),
		evidenceIDs: signedEventIDs(entityEvent),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "coordinate": payload.ViewCoordinate,
		"id": payload.ID, "scope": string(payload.Scope), "owner": payload.Owner,
		"action": string(payload.Action), "name": payload.Name, "deleted": payload.Deleted(),
		"entity_event_id": entityEvent.ID.Hex(), "view_event_id": entityEvent.ID.Hex(),
		"view_event": entityEvent,
	})
}

// newViewGetCmd reads one projected view from the local index.
func newViewGetCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var eventID string
	var includeDeleted, allowIncomplete bool
	cmd := &cobra.Command{
		Use: "get <view-coordinate>", Short: "Read one projected saved view and its evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository), "view": strings.TrimSpace(args[0])}
			if trimmed := strings.TrimSpace(eventID); trimmed != "" {
				params["event_id"] = trimmed
			}
			if includeDeleted {
				params["include_deleted"] = "true"
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			event, err := buildAgentCommand("view-get", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "view.get", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to read instead of the current one")
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include a deleted view's tombstone")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newViewListCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var scope, team, owner string
	var includeDeleted, allowIncomplete bool
	var limit int
	cmd := &cobra.Command{
		Use: "list", Short: "List the saved views this caller may see", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			for key, value := range map[string]string{"scope": scope, "team": team, "owner": owner} {
				if trimmed := strings.TrimSpace(value); trimmed != "" {
					params[key] = trimmed
				}
			}
			if includeDeleted {
				params["include_deleted"] = "true"
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			event, err := buildAgentCommand("view-list", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "view.list", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&scope, "scope", "", "Restrict to one scope: personal, team, or repository")
	cmd.Flags().StringVar(&team, "team", "", "Restrict to one team's views")
	cmd.Flags().StringVar(&owner, "owner", "", "Restrict to one owner's views")
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include tombstones")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of views to return")
	addMutationFlags(cmd, &opts)
	return cmd
}

// newViewRunCmd evaluates one view against the local index.
//
// --reference is the honesty switch. It runs the same evaluation a relay-direct
// client runs: no compiled query, no index assistance beyond the materialized
// task state itself. A view that answers differently with and without it would
// mean the browser and the server disagree about what the view says, so the two
// paths are checkable from the command line rather than only in a test.
func newViewRunCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var eventID, evaluationAt string
	var allowIncomplete, reference bool
	var limit int
	cmd := &cobra.Command{
		Use: "run <view-coordinate>", Short: "Evaluate a saved view against the local index and report its evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository), "view": strings.TrimSpace(args[0])}
			if trimmed := strings.TrimSpace(eventID); trimmed != "" {
				params["event_id"] = trimmed
			}
			if trimmed := strings.TrimSpace(evaluationAt); trimmed != "" {
				if _, err := time.Parse(time.RFC3339, trimmed); err != nil {
					return exitError(exitUsage, fmt.Errorf("--evaluation-at must be an RFC 3339 instant"))
				}
				params["evaluation_at"] = trimmed
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			if reference {
				params["reference"] = "true"
			}
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			event, err := buildAgentCommand("view-run", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "view.run", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to run instead of the current one")
	cmd.Flags().StringVar(&evaluationAt, "evaluation-at", "", "RFC 3339 instant relative dates resolve against; defaults to now")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Return proven matches plus unsettled task IDs instead of refusing")
	cmd.Flags().BoolVar(&reference, "reference", false, "Evaluate with the pure reference path a relay-direct client uses")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of matches to return")
	addMutationFlags(cmd, &opts)
	return cmd
}

// viewTextRow is the stable non-JSON row. Its column order is fixed because
// scripts read it positionally.
func viewTextRow(payload protocol.SavedViewV1, eventID, completeness string) string {
	return fmt.Sprintf("view\t%s\t%s\t%s\t%s\t%s\t%s",
		payload.ViewCoordinate, eventID, payload.Scope, payload.Owner, payload.Name, completeness)
}

// loadSavedView reads a view document, fills the pins the CLI owns, and returns
// it in canonical form. Decoding is strict: an unknown or duplicated field is a
// refusal here rather than a silently dropped intent.
//
// author completes an absent view_coordinate and an absent owner. Both are only
// defaults: a revision signed by a delegated key for a view rooted at another
// author must state its view_coordinate, because guessing it from the signer
// would silently fork the identity every intent already names.
func loadSavedView(cmd *cobra.Command, path string, opts viewSourceOptions, author string, action protocol.SavedViewRevisionAction) (protocol.SavedViewV1, error) {
	raw, err := readSavedViewSource(cmd, path)
	if err != nil {
		return protocol.SavedViewV1{}, err
	}
	var payload protocol.SavedViewV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.SavedViewV1{}, fmt.Errorf("decode saved view: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return protocol.SavedViewV1{}, fmt.Errorf("saved view document must contain exactly one JSON document")
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaSavedViewV1
	}
	if payload.Scope == "" {
		payload.Scope = protocol.ViewScopePersonal
	}
	if payload.Visibility == "" {
		if visibility, ok := payload.Scope.Visibility(); ok {
			payload.Visibility = visibility
		}
	}

	for _, field := range []struct {
		name  string
		value *string
		flag  string
	}{
		{"repository", &payload.Repository, opts.repository},
		{"team", &payload.Team, opts.team},
		{"policy", &payload.Policy, opts.policy},
		{"policy_event_id", &payload.PolicyEventID, opts.policyEventID},
		{"previous_event_id", &payload.PreviousEventID, opts.previousEventID},
		{"time_zone", &payload.TimeZone, opts.timeZone},
	} {
		flag := strings.TrimSpace(field.flag)
		if *field.value == "" {
			*field.value = flag
			continue
		}
		if flag != "" && flag != *field.value {
			return protocol.SavedViewV1{}, fmt.Errorf("saved view %s in the file disagrees with the flag", field.name)
		}
	}

	if payload.ScopeToken == "" {
		token, tokenErr := protocol.SavedViewScopeToken(payload.Scope, payload.Repository, payload.Team)
		if tokenErr != nil {
			return protocol.SavedViewV1{}, tokenErr
		}
		payload.ScopeToken = token
	}
	if author != "" && payload.Owner == "" {
		payload.Owner = author
	}
	if payload.ViewCoordinate == "" {
		if payload.Owner == "" {
			return protocol.SavedViewV1{}, fmt.Errorf("view_coordinate is required when no signer is available to complete it")
		}
		coordinate, coordinateErr := protocol.SavedViewCoordinate(payload.Owner, payload.Scope, payload.ScopeToken, payload.ID)
		if coordinateErr != nil {
			return protocol.SavedViewV1{}, coordinateErr
		}
		payload.ViewCoordinate = coordinate
	}

	// The command names the transition. An absent action is completed from the
	// scope -- a personal view is created, a shared one is shared -- and a
	// document naming a different one is refused rather than published under the
	// wrong authority.
	wanted := action
	if wanted == "" {
		wanted = protocol.SavedViewActionCreate
		if payload.Scope != protocol.ViewScopePersonal {
			wanted = protocol.SavedViewActionShare
		}
		if payload.PreviousEventID != "" {
			wanted = protocol.SavedViewActionUpdate
		}
	}
	if payload.Action == "" {
		payload.Action = wanted
	} else if payload.Action != wanted {
		return protocol.SavedViewV1{}, fmt.Errorf("saved view action %q in the file disagrees with this command's %q", payload.Action, wanted)
	}
	return protocol.CanonicalSavedViewV1(payload)
}

func readSavedViewSource(cmd *cobra.Command, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}
