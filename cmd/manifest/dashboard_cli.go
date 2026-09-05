package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/analytics"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const dashboardResultSchema = "manifest.dashboard-command-result.v1"

// newDashboardCmd groups the dashboard surface: signed questions, derived
// answers. A dashboard entity stores which questions to ask; `render` derives
// every widget at one shared evidence frontier, in one transaction, and never
// stores a result.
func newDashboardCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "dashboard", Short: "Publish, read, and render signed dashboards: stored questions, derived answers"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newDashboardCreateCmd(), newDashboardUpdateCmd(), newDashboardDeleteCmd(),
		newDashboardListCmd(), newDashboardShowCmd(), newDashboardRenderCmd())
	return cmd
}

type dashboardSourceOptions struct {
	repository      string
	team            string
	policy          string
	policyEventID   string
	previousEventID string
}

func defaultDashboardSourceOptions() dashboardSourceOptions {
	return dashboardSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func addDashboardSourceFlags(cmd *cobra.Command, opts *dashboardSourceOptions) {
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.team, "team", "", "Team coordinate a team-scoped dashboard belongs to")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&opts.previousEventID, "previous-event-id", "", "Dashboard revision this one replaces")
}

// loadDashboard reads one dashboard document, completes what the flags and
// the signer supply, and canonicalizes it. A field present in both the file
// and a flag must agree; nothing is silently overridden.
func loadDashboard(cmd *cobra.Command, path string, opts dashboardSourceOptions, author string, action protocol.DashboardRevisionAction) (protocol.DashboardV1, error) {
	raw, err := readSavedViewSource(cmd, path)
	if err != nil {
		return protocol.DashboardV1{}, err
	}
	var payload protocol.DashboardV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.DashboardV1{}, fmt.Errorf("decode dashboard: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return protocol.DashboardV1{}, fmt.Errorf("dashboard document must contain exactly one JSON document")
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaDashboardV1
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
	} {
		flag := strings.TrimSpace(field.flag)
		if *field.value == "" {
			*field.value = flag
			continue
		}
		if flag != "" && flag != *field.value {
			return protocol.DashboardV1{}, fmt.Errorf("dashboard %s in the file disagrees with the flag", field.name)
		}
	}
	if payload.ScopeToken == "" {
		token, tokenErr := protocol.DashboardScopeToken(payload.Scope, payload.Repository, payload.Team)
		if tokenErr != nil {
			return protocol.DashboardV1{}, tokenErr
		}
		payload.ScopeToken = token
	}
	if author != "" && payload.Owner == "" {
		payload.Owner = author
	}
	if payload.DashboardCoordinate == "" {
		if payload.Owner == "" {
			return protocol.DashboardV1{}, fmt.Errorf("dashboard_coordinate is required when no signer is available to complete it")
		}
		coordinate, coordinateErr := protocol.DashboardCoordinate(payload.Owner, payload.Scope, payload.ScopeToken, payload.ID)
		if coordinateErr != nil {
			return protocol.DashboardV1{}, coordinateErr
		}
		payload.DashboardCoordinate = coordinate
	}
	if action != "" {
		if payload.Action == "" {
			payload.Action = action
		} else if payload.Action != action {
			return protocol.DashboardV1{}, fmt.Errorf("dashboard action %q disagrees with the command", payload.Action)
		}
	}
	if payload.Action == "" {
		payload.Action = protocol.DashboardActionCreate
	}
	return protocol.CanonicalDashboardV1(payload)
}

// submitDashboard signs the entity and submits the command that publishes it.
func submitDashboard(cmd *cobra.Command, operation string, payload protocol.DashboardV1, expectedEventID string, mutation mutationOptions, signer nip34.Signer) error {
	entityEvent, err := nip34.BuildDashboardEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "dashboard_event": entityEvent}
	if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
		params["expected_event_id"] = trimmed
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: dashboardResultSchema, operation: operation, command: command,
		public: []*gonostr.Event{entityEvent},
		textRow: fmt.Sprintf("dashboard\t%s\t%s\t%s\t%s\t%d\t%t",
			payload.DashboardCoordinate, entityEvent.ID.Hex(), payload.Scope, payload.Name, len(payload.Widgets), payload.Deleted()),
		evidenceIDs: signedEventIDs(entityEvent),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "coordinate": payload.DashboardCoordinate,
		"id": payload.ID, "scope": string(payload.Scope), "owner": payload.Owner,
		"action": string(payload.Action), "name": payload.Name, "widgets": len(payload.Widgets),
		"deleted": payload.Deleted(), "entity_event_id": entityEvent.ID.Hex(),
		"dashboard_event_id": entityEvent.ID.Hex(), "dashboard_event": entityEvent,
	})
}

func newDashboardCreateCmd() *cobra.Command {
	opts := defaultDashboardSourceOptions()
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "create <file|->", Short: "Publish a caller-signed dashboard", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			payload, err := loadDashboard(cmd, args[0], opts, author, protocol.DashboardActionCreate)
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitDashboard(cmd, "dashboard-create", payload, "", mutation, signer)
		},
	}
	addDashboardSourceFlags(cmd, &opts)
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newDashboardUpdateCmd() *cobra.Command {
	opts := defaultDashboardSourceOptions()
	var expectedEventID string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "update <file|->", Short: "Publish a caller-signed successor revision of a dashboard", Args: cobra.ExactArgs(1),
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
			payload, err := loadDashboard(cmd, args[0], opts, author, protocol.DashboardActionUpdate)
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitDashboard(cmd, "dashboard-update", payload, expectedEventID, mutation, signer)
		},
	}
	addDashboardSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed dashboard event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newDashboardDeleteCmd() *cobra.Command {
	opts := defaultDashboardSourceOptions()
	var expectedEventID, name string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "delete <dashboard-coordinate>", Short: "Publish a caller-signed tombstone for a dashboard", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(expectedEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--expected-event-id is required to delete a dashboard"))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			if _, err := publicKeyFromSigner(cmd.Context(), signer); err != nil {
				return err
			}
			payload, err := dashboardTombstone(strings.TrimSpace(args[0]), opts, strings.TrimSpace(expectedEventID), strings.TrimSpace(name))
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitDashboard(cmd, "dashboard-delete", payload, expectedEventID, mutation, signer)
		},
	}
	addDashboardSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed dashboard event ID")
	cmd.Flags().StringVar(&name, "name", "", "Label the tombstone keeps; defaults to the dashboard id")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// dashboardTombstone builds a terminal revision from the coordinate alone.
func dashboardTombstone(coordinate string, opts dashboardSourceOptions, expectedEventID, name string) (protocol.DashboardV1, error) {
	owner, scope, scopeToken, repository, team, id, err := protocol.ParseDashboardCoordinate(coordinate)
	if err != nil {
		return protocol.DashboardV1{}, err
	}
	if flag := strings.TrimSpace(opts.repository); flag != "" && flag != repository {
		return protocol.DashboardV1{}, fmt.Errorf("dashboard %s is not anchored in repository %s", coordinate, flag)
	}
	visibility, _ := scope.Visibility()
	if name == "" {
		name = id
	}
	payload := protocol.DashboardV1{
		Schema: protocol.SchemaDashboardV1, Repository: repository, Scope: scope,
		ScopeToken: scopeToken, ID: id, Team: team, DashboardCoordinate: coordinate,
		Action: protocol.DashboardActionDelete, Owner: owner, Visibility: visibility,
		Policy: strings.TrimSpace(opts.policy), PolicyEventID: strings.TrimSpace(opts.policyEventID),
		PreviousEventID: expectedEventID, Name: name,
	}
	if payload.Policy == "" || payload.PolicyEventID == "" {
		return protocol.DashboardV1{}, fmt.Errorf("--policy and --policy-event-id are required to delete a dashboard")
	}
	return protocol.CanonicalDashboardV1(payload)
}

func newDashboardListCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var scope, team, owner string
	var includeDeleted bool
	var limit int
	cmd := &cobra.Command{
		Use: "list", Short: "List the dashboards this caller may see", Args: cobra.NoArgs,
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
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			event, err := buildAgentCommand("dashboard-list", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "dashboard.list", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&scope, "scope", "", "Restrict to one scope: personal, team, or repository")
	cmd.Flags().StringVar(&team, "team", "", "Restrict to one team's dashboards")
	cmd.Flags().StringVar(&owner, "owner", "", "Restrict to one owner's dashboards")
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include tombstones")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of dashboards to return")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newDashboardShowCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var eventID string
	var includeDeleted bool
	cmd := &cobra.Command{
		Use: "show <dashboard-coordinate>", Short: "Read one projected dashboard and its evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository), "dashboard": strings.TrimSpace(args[0])}
			if trimmed := strings.TrimSpace(eventID); trimmed != "" {
				params["event_id"] = trimmed
			}
			if includeDeleted {
				params["include_deleted"] = "true"
			}
			event, err := buildAgentCommand("dashboard-get", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "dashboard.get", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to read instead of the current one")
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include a deleted dashboard's tombstone")
	addMutationFlags(cmd, &opts)
	return cmd
}

// newDashboardRenderCmd derives EVERY widget of one dashboard at ONE shared
// evidence frontier, in one transaction, from the local index. Nothing is
// stored: the dashboard is the question, this is the answer, and rerunning it
// over the same corpus at the same frontier reproduces the same figures.
func newDashboardRenderCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var window, at string
	cmd := &cobra.Command{
		Use: "render <dashboard-coordinate> [--window <from>..<to>]", Args: cobra.ExactArgs(1),
		Short: "Derive every widget at one shared evidence frontier",
		RunE: func(cmd *cobra.Command, args []string) error {
			request := analytics.DashboardRenderRequest{EvaluatedAt: time.Now().UTC().Unix()}
			if trimmed := strings.TrimSpace(window); trimmed != "" {
				from, to, err := analytics.ParseWindow(trimmed)
				if err != nil {
					return exitError(exitUsage, err)
				}
				request.WindowFrom, request.WindowTo = from, to
			}
			if trimmed := strings.TrimSpace(at); trimmed != "" {
				instant, err := time.Parse(time.RFC3339, trimmed)
				if err != nil {
					return exitError(exitUsage, fmt.Errorf("--at must be RFC3339: %v", err))
				}
				request.EvaluatedAt = instant.Unix()
			}
			store, repo, generation, err := openCustomerIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			request.Repository = repo

			key, err := indexstore.DashboardKeyForCoordinate(strings.TrimSpace(args[0]))
			if err != nil {
				return exitError(exitUsage, err)
			}
			var record indexstore.DashboardRecord
			var found bool
			if err := store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
				var e error
				record, found, e = tx.Dashboard(cmd.Context(), key, generation)
				return e
			}); err != nil {
				return err
			}
			if !found {
				return exitError(exitIncomplete, fmt.Errorf("dashboard %s is not projected in this repository", args[0]))
			}
			request.Dashboard, request.DashboardEventID = record.Dashboard, record.EventID

			render, err := analytics.RenderDashboard(cmd.Context(), store, request)
			if err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), render)
			}
			out := cmd.OutOrStdout()
			if _, err := fmt.Fprintf(out, "dashboard\t%s\t%s\nrevision\t%s\ncompleteness\t%s\n",
				render.Name, render.Dashboard, render.DashboardEventID, render.Completeness); err != nil {
				return err
			}
			for _, widget := range render.Widgets {
				if _, err := fmt.Fprintf(out, "widget\t%s\t%s\t%s\t%s\t%s\n",
					widget.ID, widget.Title, widget.Chart, widget.Kind, widget.Completeness); err != nil {
					return err
				}
				for _, reason := range widget.CompletenessReasons {
					if _, err := fmt.Fprintf(out, "  reason\t%s\n", reason); err != nil {
						return err
					}
				}
				if err := writeDashboardWidgetTable(out, widget); err != nil {
					return err
				}
			}
			_, err = fmt.Fprintf(out, "frontier\t%s\n", render.EvidenceFrontierDigest)
			return err
		},
	}
	cmd.Flags().StringVar(&window, "window", "", "Window override for widgets that store none, as <from>..<to>")
	cmd.Flags().StringVar(&at, "at", "", "RFC3339 instant saved-view widgets evaluate at; defaults to now")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

// writeDashboardWidgetTable prints one widget's derived answer as rows.
func writeDashboardWidgetTable(out io.Writer, widget analytics.DashboardWidgetResult) error {
	row := func(format string, args ...any) error {
		_, err := fmt.Fprintf(out, "  "+format+"\n", args...)
		return err
	}
	switch {
	case widget.Refused != "":
		return row("refused\t%s", widget.Refused)
	case widget.Series != nil:
		for _, bucket := range widget.Series.Totals.Buckets {
			a := bucket.Aggregate
			if err := row("%d..%d\ttasks=%d points=%d samples=%d sum_seconds=%d added=%d removed=%d",
				bucket.From, bucket.To, a.Tasks, a.Points, a.Samples, a.SumSeconds, a.PointsAdded, a.PointsRemoved); err != nil {
				return err
			}
		}
		return row("facts\t%s", widget.Series.FactsDigest)
	case widget.Velocity != nil:
		for _, point := range widget.Velocity.Points {
			state := "open"
			if point.Closed {
				state = "closed"
			}
			if err := row("%d\t%s\t%s\tinitial=%d/%dpt completed=%d/%dpt",
				point.Sequence, point.Name, state,
				point.InitialScope.Tasks, point.InitialScope.Points,
				point.CompletedScope.Tasks, point.CompletedScope.Points); err != nil {
				return err
			}
		}
		return row("facts\t%s", widget.Velocity.FactsDigest)
	case widget.Burnup != nil:
		for _, bucket := range widget.Burnup.Buckets {
			if err := row("%d..%d\tscope=%d/%dpt completed=%d/%dpt remaining=%d/%dpt",
				bucket.From, bucket.To, bucket.ScopeTasks, bucket.ScopePoints,
				bucket.CompletedTasks, bucket.CompletedPoints, bucket.RemainingTasks, bucket.RemainingPoints); err != nil {
				return err
			}
		}
		return row("facts\t%s", widget.Burnup.FactsDigest)
	case widget.ProjectTrend != nil:
		for _, sample := range widget.ProjectTrend.Samples {
			if err := row("%d..%d\ttasks=%d done=%d ppm=%d complete=%t",
				sample.From, sample.To, sample.Tasks.TotalCount, sample.Tasks.CompletedCount,
				sample.Tasks.ProgressPPM, sample.Complete); err != nil {
				return err
			}
		}
		return row("facts\t%s", widget.ProjectTrend.FactsDigest)
	case widget.ViewCount != nil:
		return row("count\t%d\tview_revision\t%s", *widget.ViewCount, widget.ViewEventID)
	default:
		for _, taskID := range widget.ViewRows {
			if err := row("task\t%s", taskID); err != nil {
				return err
			}
		}
		if widget.ViewRowsTruncated {
			if err := row("truncated\ttrue"); err != nil {
				return err
			}
		}
		return row("view_revision\t%s", widget.ViewEventID)
	}
}
