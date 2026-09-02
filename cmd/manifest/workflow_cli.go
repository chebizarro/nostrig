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
	cmd.AddCommand(newWorkflowValidateCmd(), newWorkflowPublishCmd(), newWorkflowGetCmd(), newWorkflowListCmd())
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

func newWorkflowGetCmd() *cobra.Command {
	var repository, team, scope string
	var allowIncomplete bool
	opts := defaultMutationOptions()
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	cmd := &cobra.Command{
		Use: "get", Short: "Read the effective workflow configuration for a repository or team", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			if trimmed := strings.TrimSpace(team); trimmed != "" {
				params["team"] = trimmed
			}
			if trimmed := strings.TrimSpace(scope); trimmed != "" {
				params["scope"] = trimmed
			}
			if allowIncomplete {
				params["allow_incomplete"] = strconv.FormatBool(true)
			}
			event, err := buildAgentCommand("workflow-get", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "workflow.get", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&team, "team", "", "Team coordinate; omit for the repository configuration")
	cmd.Flags().StringVar(&scope, "scope", "", "Exact workflow scope coordinate")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Allow qualified incomplete projection evidence")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newWorkflowListCmd() *cobra.Command {
	var repository, team string
	var allowIncomplete bool
	var limit int
	opts := defaultMutationOptions()
	repository = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	cmd := &cobra.Command{
		Use: "list", Short: "List projected workflow configurations for a repository", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			if trimmed := strings.TrimSpace(team); trimmed != "" {
				params["team"] = trimmed
			}
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			if allowIncomplete {
				params["allow_incomplete"] = strconv.FormatBool(true)
			}
			event, err := buildAgentCommand("workflow-list", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "workflow.list", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&team, "team", "", "Restrict the listing to one team coordinate")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of configurations to return")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Allow qualified incomplete projection evidence")
	addMutationFlags(cmd, &opts)
	return cmd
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
