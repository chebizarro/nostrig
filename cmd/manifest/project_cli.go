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

const projectResultSchema = "manifest.project-command-result.v1"

// projectSourceOptions are the pins a project document may omit and the CLI
// supplies. A flag fills an absent field; it never overrides one the file
// states, so a signed project always says what its author wrote.
type projectSourceOptions struct {
	repository      string
	team            string
	policy          string
	policyEventID   string
	previousEventID string
	variant         string
}

func defaultProjectSourceOptions() projectSourceOptions {
	return projectSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func addProjectSourceFlags(cmd *cobra.Command, opts *projectSourceOptions) {
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.team, "team", "", "Team coordinate this project is planned under")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&opts.previousEventID, "previous-event-id", "", "Project revision this one replaces")
}

func newProjectCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "project", Short: "Publish and read signed projects, milestones, and their planning state"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(
		newProjectValidateCmd(),
		newProjectCreateCmd(),
		newProjectUpdateCmd(),
		newProjectArchiveCmd(),
		newProjectGetCmd(),
		newProjectListCmd(),
	)
	return cmd
}

func newInitiativeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "initiative", Short: "Publish and read signed initiatives"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newInitiativeCreateCmd(), newInitiativeUpdateCmd(), newInitiativeListCmd())
	return cmd
}

// projectValidationEnvelope is the deterministic report of a local validation.
type projectValidationEnvelope struct {
	Schema     string `json:"schema"`
	Valid      bool   `json:"valid"`
	Repository string `json:"repository,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	Variant    string `json:"variant,omitempty"`
	ID         string `json:"id,omitempty"`
	Status     string `json:"status,omitempty"`
	Health     string `json:"health,omitempty"`
	// Priority, RoadmapRank, and Archived are always rendered. P0 and rank 0 are
	// meaningful values, so omitting them when zero would make the most urgent
	// project and the first one on the roadmap look unset.
	Priority    int32  `json:"priority"`
	RoadmapRank int64  `json:"roadmap_rank"`
	Archived    bool   `json:"archived"`
	Error       string `json:"error,omitempty"`
}

// newProjectValidateCmd canonicalizes a project document without signing it, so
// an author can prove a document is publishable before committing a signature
// or a coordinate to it.
func newProjectValidateCmd() *cobra.Command {
	opts := defaultProjectSourceOptions()
	var author string
	cmd := &cobra.Command{
		Use: "validate <file|->", Short: "Validate and canonicalize a project document", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := loadProject(cmd, args[0], opts, strings.TrimSpace(author))
			envelope := projectValidationEnvelope{Schema: "manifest.project-validation.v1"}
			if err == nil {
				envelope = projectValidationEnvelope{
					Schema: envelope.Schema, Valid: true, Repository: payload.Repository,
					Coordinate: payload.ProjectCoordinate, Variant: string(payload.Variant), ID: payload.ID,
					Status: string(payload.Status), Health: string(payload.Health),
					Priority: payload.Priority, RoadmapRank: payload.RoadmapRank, Archived: payload.Archived(),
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
			_, writeErr := fmt.Fprintln(cmd.OutOrStdout(), projectTextRow(payload, "", ""))
			return writeErr
		},
	}
	addProjectSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&opts.variant, "variant", "", "Project variant: project or milestone")
	cmd.Flags().StringVar(&author, "author", "", "Root author public key used to complete an absent project_coordinate")
	return cmd
}

func newProjectCreateCmd() *cobra.Command {
	return newProjectPublishCmd(projectPublishSpec{
		use: "create <file|->", short: "Publish a caller-signed project or milestone",
		operation: "project-create", requireExpected: false,
		variantFlag: true, allowedVariants: []protocol.ProjectVariant{protocol.ProjectVariantProject, protocol.ProjectVariantMilestone},
	})
}

func newProjectUpdateCmd() *cobra.Command {
	return newProjectPublishCmd(projectPublishSpec{
		use: "update <file|->", short: "Publish a caller-signed successor revision of a project or milestone",
		operation: "project-update", requireExpected: true,
		variantFlag: true, allowedVariants: []protocol.ProjectVariant{protocol.ProjectVariantProject, protocol.ProjectVariantMilestone},
	})
}

func newInitiativeCreateCmd() *cobra.Command {
	return newProjectPublishCmd(projectPublishSpec{
		use: "create <file|->", short: "Publish a caller-signed initiative",
		operation: "initiative-create", requireExpected: false,
		forcedVariant: protocol.ProjectVariantInitiative,
	})
}

func newInitiativeUpdateCmd() *cobra.Command {
	return newProjectPublishCmd(projectPublishSpec{
		use: "update <file|->", short: "Publish a caller-signed successor revision of an initiative",
		operation: "initiative-update", requireExpected: true,
		forcedVariant: protocol.ProjectVariantInitiative,
	})
}

// projectPublishSpec is the per-command shape of the one publication path. The
// commands differ only in which variants they accept and whether they require a
// compare-and-swap token, so they share one implementation rather than four
// copies that could drift on the parts that matter.
type projectPublishSpec struct {
	use             string
	short           string
	operation       string
	requireExpected bool
	variantFlag     bool
	allowedVariants []protocol.ProjectVariant
	forcedVariant   protocol.ProjectVariant
}

func newProjectPublishCmd(spec projectPublishSpec) *cobra.Command {
	opts := defaultProjectSourceOptions()
	var expectedEventID string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: spec.use, Short: spec.short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if spec.requireExpected && strings.TrimSpace(expectedEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--expected-event-id is required when replacing a revision"))
			}
			if spec.forcedVariant != "" {
				opts.variant = string(spec.forcedVariant)
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			payload, err := loadProject(cmd, args[0], opts, author)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := requireAllowedVariant(spec, payload.Variant); err != nil {
				return exitError(exitUsage, err)
			}
			return submitProject(cmd, spec.operation, payload, expectedEventID, mutation, signer)
		},
	}
	addProjectSourceFlags(cmd, &opts)
	if spec.variantFlag {
		cmd.Flags().StringVar(&opts.variant, "variant", "", "Project variant: project or milestone")
	}
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed project event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// newProjectArchiveCmd archives by publishing a full successor.
//
// Archiving is a revision like any other, so the caller supplies the current
// full state and this command sets archived_at on it. Publishing a partial
// "archive intent" would have made the archived project's own content depend on
// whatever the service happened to hold, which is exactly the ambiguity a
// caller-signed entity exists to remove.
func newProjectArchiveCmd() *cobra.Command {
	opts := defaultProjectSourceOptions()
	var expectedEventID string
	var archivedAt int64
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "archive <file|->", Short: "Publish a caller-signed successor that archives a project", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(expectedEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--expected-event-id is required to archive"))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			payload, err := loadProject(cmd, args[0], opts, author)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if payload.Archived() {
				return exitError(exitConflict, fmt.Errorf("project %s is already archived", payload.ProjectCoordinate))
			}
			at := archivedAt
			if at <= 0 {
				at = time.Now().UTC().Unix()
			}
			payload.ArchivedAt = &at
			canonical, err := protocol.CanonicalProjectV1(payload)
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitProject(cmd, "project-archive", canonical, expectedEventID, mutation, signer)
		},
	}
	addProjectSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed project event ID")
	cmd.Flags().Int64Var(&archivedAt, "archived-at", 0, "Archive instant in Unix seconds; defaults to now")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// submitProject signs the entity and submits the command that publishes it.
func submitProject(cmd *cobra.Command, operation string, payload protocol.ProjectV1, expectedEventID string, mutation mutationOptions, signer nip34.Signer) error {
	entityEvent, err := nip34.BuildProjectEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "project_event": entityEvent}
	if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
		params["expected_event_id"] = trimmed
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: projectResultSchema, operation: operation, command: command,
		public:      []*gonostr.Event{entityEvent},
		textRow:     projectTextRow(payload, entityEvent.ID.Hex(), ""),
		evidenceIDs: signedEventIDs(entityEvent),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "coordinate": payload.ProjectCoordinate,
		"variant": string(payload.Variant), "id": payload.ID,
		"entity_event_id": entityEvent.ID.Hex(), "project_event_id": entityEvent.ID.Hex(),
		"project_event": entityEvent,
	})
}

func newProjectGetCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var eventID string
	var allowIncomplete bool
	cmd := &cobra.Command{
		Use: "get <project-coordinate>", Short: "Read one projected project and its evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository), "project": strings.TrimSpace(args[0])}
			if trimmed := strings.TrimSpace(eventID); trimmed != "" {
				params["event_id"] = trimmed
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			event, err := buildAgentCommand("project-get", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "project.get", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to read instead of the current one")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newProjectListCmd() *cobra.Command {
	return newProjectListingCmd("project-list", "project.list", "list", "List projected projects and milestones", true)
}

func newInitiativeListCmd() *cobra.Command {
	return newProjectListingCmd("initiative-list", "initiative.list", "list", "List projected initiatives", false)
}

func newProjectListingCmd(operation, label, use, short string, variantFlag bool) *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var team, parent, variant string
	var includeArchived, allowIncomplete bool
	var limit int
	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			for key, value := range map[string]string{"team": team, "parent": parent, "variant": variant} {
				if trimmed := strings.TrimSpace(value); trimmed != "" {
					params[key] = trimmed
				}
			}
			if includeArchived {
				params["include_archived"] = "true"
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			event, err := buildAgentCommand(operation, opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, label, event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&team, "team", "", "Restrict the listing to one team coordinate")
	cmd.Flags().StringVar(&parent, "parent", "", "Restrict the listing to children of one project coordinate")
	if variantFlag {
		cmd.Flags().StringVar(&variant, "variant", "", "Restrict the listing to one variant")
	}
	cmd.Flags().BoolVar(&includeArchived, "include-archived", false, "Include archived projects")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of projects to return")
	addMutationFlags(cmd, &opts)
	return cmd
}

// projectTextRow is the stable non-JSON row. Its column order is fixed because
// scripts read it positionally.
func projectTextRow(payload protocol.ProjectV1, eventID string, completeness string) string {
	return fmt.Sprintf("project\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%s",
		payload.Variant, payload.ProjectCoordinate, eventID, payload.Status, payload.Health,
		payload.Priority, payload.RoadmapRank, completeness)
}

func requireAllowedVariant(spec projectPublishSpec, variant protocol.ProjectVariant) error {
	if spec.forcedVariant != "" {
		if variant != spec.forcedVariant {
			return fmt.Errorf("this command publishes %s entities, not %s", spec.forcedVariant, variant)
		}
		return nil
	}
	for _, allowed := range spec.allowedVariants {
		if variant == allowed {
			return nil
		}
	}
	return fmt.Errorf("variant %q is not accepted by this command", variant)
}

// loadProject reads a project document, fills the pins the CLI owns, and
// returns it in canonical form. Decoding is strict: an unknown or duplicated
// field is a refusal here rather than a silently dropped intent.
//
// author completes an absent project_coordinate and an absent owner. Both are
// only defaults: a revision signed by a delegated key for a project rooted at
// another author must state its project_coordinate, because guessing it from
// the signer would silently fork the identity every task already names.
func loadProject(cmd *cobra.Command, path string, opts projectSourceOptions, author string) (protocol.ProjectV1, error) {
	raw, err := readProjectSource(cmd, path)
	if err != nil {
		return protocol.ProjectV1{}, err
	}
	var payload protocol.ProjectV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.ProjectV1{}, fmt.Errorf("decode project: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return protocol.ProjectV1{}, fmt.Errorf("project document must contain exactly one JSON document")
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaProjectV1
	}
	variant := string(payload.Variant)
	for _, field := range []struct {
		name  string
		value *string
		flag  string
	}{
		{"variant", &variant, opts.variant},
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
			return protocol.ProjectV1{}, fmt.Errorf("project %s in the file disagrees with the flag", field.name)
		}
	}
	if variant == "" {
		variant = string(protocol.ProjectVariantProject)
	}
	payload.Variant = protocol.ProjectVariant(variant)

	if author != "" && payload.Owner == "" {
		payload.Owner = author
	}
	if payload.ProjectCoordinate == "" {
		if author == "" {
			return protocol.ProjectV1{}, fmt.Errorf("project_coordinate is required when no signer is available to complete it")
		}
		entityType, ok := payload.Variant.EntityType()
		if !ok {
			return protocol.ProjectV1{}, fmt.Errorf("variant must be one of project, initiative, or milestone")
		}
		coordinate, coordinateErr := protocol.ProjectCoordinate(entityType, author, payload.Repository, payload.ID)
		if coordinateErr != nil {
			return protocol.ProjectV1{}, coordinateErr
		}
		payload.ProjectCoordinate = coordinate
	}
	return protocol.CanonicalProjectV1(payload)
}

func readProjectSource(cmd *cobra.Command, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}
