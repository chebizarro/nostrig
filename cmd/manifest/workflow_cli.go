package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workflow"
)

const (
	workflowResultSchema     = "manifest.workflow-command-result.v1"
	workflowValidationSchema = "manifest.workflow-validation.v1"
)

// workflowSourceOptions are the pins a configuration file may omit and the CLI
// supplies. A flag fills an absent field; it never overrides one the file
// states, so a signed configuration always says what its author wrote.
type workflowSourceOptions struct {
	repository      string
	team            string
	policy          string
	policyEventID   string
	previousEventID string
}

func addWorkflowSourceFlags(cmd *cobra.Command, opts *workflowSourceOptions) {
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.team, "team", "", "Team coordinate this configuration governs; omit for the repository default")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&opts.previousEventID, "previous-event-id", "", "Configuration revision this one replaces")
}

func defaultWorkflowSourceOptions() workflowSourceOptions {
	return workflowSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func newWorkflowCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "workflow", Short: "Publish and read signed workflow configuration"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newWorkflowValidateCmd(), newWorkflowPublishCmd(), newWorkflowGetCmd(), newWorkflowListCmd(), newWorkflowCheckTransitionCmd())
	return cmd
}

// workflowValidationEnvelope is the deterministic report of a local validation.
type workflowValidationEnvelope struct {
	Schema         string `json:"schema"`
	Valid          bool   `json:"valid"`
	Repository     string `json:"repository,omitempty"`
	Team           string `json:"team,omitempty"`
	Scope          string `json:"scope,omitempty"`
	InitialStateID string `json:"initial_state_id,omitempty"`
	States         int    `json:"states"`
	Transitions    int    `json:"transitions"`
	Labels         int    `json:"labels"`
	LabelGroups    int    `json:"label_groups"`
	Error          string `json:"error,omitempty"`
}

func newWorkflowValidateCmd() *cobra.Command {
	opts := defaultWorkflowSourceOptions()
	cmd := &cobra.Command{
		Use: "validate <file|->", Short: "Validate and canonicalize a workflow configuration file", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configuration, err := loadWorkflowConfiguration(cmd, args[0], opts)
			envelope := workflowValidationEnvelope{Schema: workflowValidationSchema}
			if err == nil {
				scope, scopeErr := configuration.Scope()
				if scopeErr != nil {
					err = scopeErr
				} else {
					envelope = workflowValidationEnvelope{
						Schema: workflowValidationSchema, Valid: true,
						Repository: configuration.Repository, Team: configuration.Team, Scope: scope,
						InitialStateID: configuration.InitialStateID, States: len(configuration.States),
						Transitions: len(configuration.Transitions), Labels: len(configuration.Labels),
						LabelGroups: len(configuration.LabelGroups),
					}
				}
			}
			if err != nil {
				envelope.Error = err.Error()
				if agentJSON(cmd) {
					_ = writeJSON(cmd.OutOrStdout(), envelope)
					return exitError(exitConflict, err)
				}
				return exitError(exitConflict, err)
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, writeErr := fmt.Fprintf(cmd.OutOrStdout(), "workflow\t%s\t%s\t%d\t%d\t%d\n",
				envelope.Scope, envelope.InitialStateID, envelope.States, envelope.Transitions, envelope.Labels)
			return writeErr
		},
	}
	addWorkflowSourceFlags(cmd, &opts)
	return cmd
}

func newWorkflowPublishCmd() *cobra.Command {
	opts := defaultWorkflowSourceOptions()
	var expectedEventID string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "publish <file|->", Short: "Publish an exact caller-signed workflow configuration", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configuration, err := loadWorkflowConfiguration(cmd, args[0], opts)
			if err != nil {
				return exitError(exitUsage, err)
			}
			scope, err := configuration.Scope()
			if err != nil {
				return exitError(exitUsage, err)
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			entityEvent, err := nip34.BuildWorkflowConfigurationEntityEvent(configuration, time.Now().UTC())
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			coordinate, err := protocol.WorkflowConfigurationCoordinate(author, scope)
			if err != nil {
				return exitError(exitUsage, err)
			}
			params := map[string]any{"repo_addr": configuration.Repository, "workflow_event": entityEvent}
			if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
				params["expected_event_id"] = trimmed
			}
			command, err := buildAgentCommand("workflow-publish", mutation, params)
			if err != nil {
				return err
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: workflowResultSchema, operation: "workflow-publish", command: command,
				public:      []*gonostr.Event{entityEvent},
				textRow:     fmt.Sprintf("workflow\t%s\t%s\t%s", scope, coordinate, entityEvent.ID.Hex()),
				evidenceIDs: signedEventIDs(entityEvent),
			}, mutation, signer, map[string]any{
				"repository": configuration.Repository, "scope": scope, "coordinate": coordinate,
				"entity_event_id": entityEvent.ID.Hex(), "workflow_event_id": entityEvent.ID.Hex(),
				"workflow_event": entityEvent,
			})
		},
	}
	addWorkflowSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed workflow event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// workflowReadEnvelope is the stable JSON shape of a local workflow read.
type workflowReadEnvelope struct {
	Schema        string                        `json:"schema"`
	Repository    string                        `json:"repository"`
	Scope         string                        `json:"scope"`
	Team          string                        `json:"team,omitempty"`
	Found         bool                          `json:"found"`
	Resolution    string                        `json:"resolution"`
	Generation    string                        `json:"generation,omitempty"`
	Completeness  string                        `json:"completeness"`
	Reason        string                        `json:"reason,omitempty"`
	Detail        string                        `json:"detail,omitempty"`
	Configuration *workflowConfigurationSummary `json:"configuration,omitempty"`
}

type workflowListEnvelope struct {
	Schema         string                         `json:"schema"`
	Repository     string                         `json:"repository"`
	Configurations []workflowConfigurationSummary `json:"configurations"`
}

// workflowConfigurationSummary is the projected configuration a reader needs
// without the whole definition body.
type workflowConfigurationSummary struct {
	Scope           string                           `json:"scope"`
	Team            string                           `json:"team,omitempty"`
	Coordinate      string                           `json:"coordinate"`
	EventID         string                           `json:"event_id"`
	PreviousEventID string                           `json:"previous_event_id,omitempty"`
	Author          string                           `json:"author"`
	CreatedAt       int64                            `json:"created_at"`
	InitialStateID  string                           `json:"initial_state_id"`
	States          int                              `json:"states"`
	Transitions     int                              `json:"transitions"`
	Labels          int                              `json:"labels"`
	LabelGroups     int                              `json:"label_groups"`
	Completeness    string                           `json:"completeness"`
	Reason          string                           `json:"reason,omitempty"`
	Configuration   protocol.WorkflowConfigurationV1 `json:"definition"`
}

func newWorkflowConfigurationSummary(record indexstore.WorkflowConfigurationRecord) workflowConfigurationSummary {
	clone := record.Clone()
	return workflowConfigurationSummary{
		Scope: clone.Key.Scope, Team: clone.Configuration.Team, Coordinate: clone.Coordinate,
		EventID: clone.EventID, PreviousEventID: clone.PreviousEventID, Author: clone.Author,
		CreatedAt: clone.CreatedAt, InitialStateID: clone.Configuration.InitialStateID,
		States: len(clone.Configuration.States), Transitions: len(clone.Configuration.Transitions),
		Labels: len(clone.Configuration.Labels), LabelGroups: len(clone.Configuration.LabelGroups),
		Completeness: string(clone.Completeness), Reason: string(clone.Reason), Configuration: clone.Configuration,
	}
}

// openWorkflowIndex opens the local read-only index and a resolver over it.
func openWorkflowIndex(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, *workflow.Resolver, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, nil, err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, nil, exitError(exitIncomplete, fmt.Errorf("open workflow index: %w", err))
	}
	resolver, err := workflow.NewResolver(store)
	if err != nil {
		store.Close()
		return nil, nil, err
	}
	return store, resolver, nil
}

func newWorkflowGetCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team, eventID string
	cmd := &cobra.Command{
		Use: "get", Short: "Read the effective workflow configuration for a repository or team", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, resolver, err := openWorkflowIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			request := workflow.ResolutionRequest{
				Repository: opts.repoAddr, Team: strings.TrimSpace(team),
				EventID: strings.TrimSpace(eventID), RequireComplete: !opts.allowIncomplete,
			}
			var decision workflow.ResolutionDecision
			if request.EventID != "" {
				decision, err = resolver.ResolveRevision(cmd.Context(), request)
			} else {
				decision, err = resolver.ResolveCurrent(cmd.Context(), request)
			}
			if err != nil {
				return err
			}
			envelope := workflowReadEnvelope{
				Schema: "manifest.workflow-get.v1", Repository: decision.Repository, Scope: decision.Scope,
				Team: decision.Team, Found: decision.Found, Resolution: string(decision.Resolution),
				Generation: decision.Generation, Completeness: string(decision.Completeness),
				Reason: string(decision.Reason), Detail: decision.Detail,
			}
			if decision.Found {
				summary := newWorkflowConfigurationSummary(decision.Record)
				envelope.Configuration = &summary
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else if decision.Found {
				summary := newWorkflowConfigurationSummary(decision.Record)
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "workflow\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n",
					summary.Scope, summary.EventID, summary.PreviousEventID, summary.States,
					summary.Transitions, summary.Labels, summary.Completeness); err != nil {
					return err
				}
			}
			return workflowReadExit(decision, opts.allowIncomplete)
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Team coordinate; omit for the repository configuration")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to read instead of the current one")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newWorkflowListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team string
	var limit int
	cmd := &cobra.Command{
		Use: "list", Short: "List projected workflow configurations for a repository", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			store, resolver, err := openWorkflowIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			records, err := resolver.List(cmd.Context(), indexstore.WorkflowConfigurationQuery{
				Repository: opts.repoAddr, Team: strings.TrimSpace(team), Limit: limit,
			})
			if err != nil {
				return err
			}
			envelope := workflowListEnvelope{
				Schema: "manifest.workflow-list.v1", Repository: opts.repoAddr,
				Configurations: make([]workflowConfigurationSummary, 0, len(records)),
			}
			incomplete := false
			for _, record := range records {
				summary := newWorkflowConfigurationSummary(record)
				if record.Completeness != indexstore.CompletenessComplete {
					incomplete = true
				}
				envelope.Configurations = append(envelope.Configurations, summary)
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else {
				for _, summary := range envelope.Configurations {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "workflow\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n",
						summary.Scope, summary.EventID, summary.PreviousEventID, summary.States,
						summary.Transitions, summary.Labels, summary.Completeness); err != nil {
						return err
					}
				}
			}
			if incomplete && !opts.allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("workflow projection evidence is incomplete"))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Restrict the listing to one team coordinate")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of configurations to return")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

// newWorkflowCheckTransitionCmd asks the coordinator whether one transition
// would be accepted, and why. It publishes nothing: the answer comes from the
// same configuration and the same rules the mutation would be judged by, so an
// allowed check is not a promise but it is the same decision.
func newWorkflowCheckTransitionCmd() *cobra.Command {
	var repository, team, fromState string
	opts := defaultMutationOptions()
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	cmd := &cobra.Command{
		Use: "check-transition <task-id> --to-state <state-id>", Short: "Explain whether a workflow transition is legal", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			toState, err := cmd.Flags().GetString("to-state")
			if err != nil {
				return err
			}
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if strings.TrimSpace(toState) == "" {
				return exitError(exitUsage, fmt.Errorf("--to-state is required"))
			}
			params := map[string]any{
				"repo_addr":   strings.TrimSpace(repository),
				"task_id":     strings.TrimSpace(args[0]),
				"to_state_id": strings.TrimSpace(toState),
			}
			if trimmed := strings.TrimSpace(team); trimmed != "" {
				params["team"] = trimmed
			}
			if trimmed := strings.TrimSpace(fromState); trimmed != "" {
				params["from_state_id"] = trimmed
			}
			event, err := buildAgentCommand("workflow-check-transition", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "workflow.check-transition", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().String("to-state", "", "Configured destination state identifier")
	cmd.Flags().StringVar(&fromState, "from-state", "", "Override the source state when the task predates the configuration")
	cmd.Flags().StringVar(&team, "team", "", "Team coordinate; omit for the repository configuration")
	addMutationFlags(cmd, &opts)
	return cmd
}

// workflowReadExit maps one resolution onto the native exit table: unresolved
// evidence is exit 7, an absent configuration is not-found, and a scope that
// resolved is success.
func workflowReadExit(decision workflow.ResolutionDecision, allowIncomplete bool) error {
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		return nil
	case indexstore.AuthorizationDenied:
		return exitError(exitNotFound, fmt.Errorf("no workflow configuration is projected for %s", decision.Scope))
	default:
		if allowIncomplete {
			return nil
		}
		return exitError(exitIncomplete, fmt.Errorf("workflow evidence is %s: %s %s", decision.Completeness, decision.Reason, decision.Detail))
	}
}

// loadWorkflowConfiguration reads a configuration document, fills the pins the
// CLI owns, and returns it in canonical form. Decoding is strict: an unknown or
// duplicated field is a refusal here rather than a silently dropped intent.
func loadWorkflowConfiguration(cmd *cobra.Command, path string, opts workflowSourceOptions) (protocol.WorkflowConfigurationV1, error) {
	raw, err := readWorkflowSource(cmd, path)
	if err != nil {
		return protocol.WorkflowConfigurationV1{}, err
	}
	var configuration protocol.WorkflowConfigurationV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configuration); err != nil {
		return protocol.WorkflowConfigurationV1{}, fmt.Errorf("decode workflow configuration: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return protocol.WorkflowConfigurationV1{}, fmt.Errorf("workflow configuration must contain exactly one JSON document")
	}
	if configuration.Schema == "" {
		configuration.Schema = protocol.SchemaWorkflowConfigurationV1
	}
	for _, field := range []struct {
		name  string
		value *string
		flag  string
	}{
		{"repository", &configuration.Repository, opts.repository},
		{"team", &configuration.Team, opts.team},
		{"policy", &configuration.Policy, opts.policy},
		{"policy_event_id", &configuration.PolicyEventID, opts.policyEventID},
		{"previous_event_id", &configuration.PreviousEventID, opts.previousEventID},
	} {
		flag := strings.TrimSpace(field.flag)
		if *field.value == "" {
			*field.value = flag
			continue
		}
		if flag != "" && flag != *field.value {
			return protocol.WorkflowConfigurationV1{}, fmt.Errorf("workflow configuration %s in the file disagrees with the flag", field.name)
		}
	}
	return protocol.CanonicalWorkflowConfigurationV1(configuration)
}

func readWorkflowSource(cmd *cobra.Command, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}
