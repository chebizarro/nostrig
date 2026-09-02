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
	"github.com/chebizarro/nostrig/internal/project"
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
		newProjectRollupCmd(),
		newProjectHealthCmd(),
		newProjectMembershipCmd("add-task <project-coordinate> <task-id>", "Add one task to a project", "project-add-task", true),
		newProjectMembershipCmd("remove-task <project-coordinate> <task-id>", "Remove one task from a project", "project-remove-task", false),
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

// openProjectIndex opens the local read-only index and a resolver over it.
func openProjectIndex(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, *project.Resolver, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, nil, err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, nil, exitError(exitIncomplete, fmt.Errorf("open project index: %w", err))
	}
	resolver, err := project.NewResolver(store)
	if err != nil {
		store.Close()
		return nil, nil, err
	}
	return store, resolver, nil
}

// projectReadEnvelope is the stable JSON shape of a local project read.
type projectReadEnvelope struct {
	Schema       string                 `json:"schema"`
	Repository   string                 `json:"repository"`
	Coordinate   string                 `json:"coordinate"`
	Found        bool                   `json:"found"`
	Resolution   string                 `json:"resolution"`
	Generation   string                 `json:"generation,omitempty"`
	Completeness string                 `json:"completeness"`
	Health       protocol.ProjectHealth `json:"health,omitempty"`
	Reason       string                 `json:"reason,omitempty"`
	Detail       string                 `json:"detail,omitempty"`
	Project      *protocol.ProjectV1    `json:"project,omitempty"`
	EventID      string                 `json:"event_id,omitempty"`
}

type projectListEnvelope struct {
	Schema     string             `json:"schema"`
	Repository string             `json:"repository"`
	Projects   []projectListEntry `json:"projects"`
}

// projectListEntry is one row of a listing: the signed project plus the
// evidence the row rests on.
type projectListEntry struct {
	Coordinate   string             `json:"coordinate"`
	EventID      string             `json:"event_id"`
	Author       string             `json:"author"`
	CreatedAt    int64              `json:"created_at"`
	Completeness string             `json:"completeness"`
	Reason       string             `json:"reason,omitempty"`
	Project      protocol.ProjectV1 `json:"project"`
}

func newProjectGetCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var eventID string
	cmd := &cobra.Command{
		Use: "get <project-coordinate>", Short: "Read one projected project and its evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, resolver, err := openProjectIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			request := project.ResolutionRequest{
				Repository: opts.repoAddr, Coordinate: strings.TrimSpace(args[0]),
				EventID: strings.TrimSpace(eventID), RequireComplete: !opts.allowIncomplete,
			}
			var decision project.ResolutionDecision
			if request.EventID != "" {
				decision, err = resolver.ResolveRevision(cmd.Context(), request)
			} else {
				decision, err = resolver.ResolveCurrent(cmd.Context(), request)
			}
			if err != nil {
				return err
			}
			envelope := projectReadEnvelope{
				Schema: "manifest.project-get.v1", Repository: decision.Repository, Coordinate: decision.Coordinate,
				Found: decision.Found, Resolution: string(decision.Resolution), Generation: decision.Evidence.Generation,
				Completeness: string(decision.Evidence.RecordCompleteness), Health: decision.Health,
				Reason: string(decision.Evidence.Reason), Detail: decision.Evidence.Detail,
			}
			if decision.Found {
				payload := decision.Project
				envelope.Project, envelope.EventID = &payload, decision.EventID
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else if decision.Found {
				row := projectTextRow(decision.Project, decision.EventID, string(decision.Evidence.RecordCompleteness))
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), row); err != nil {
					return err
				}
			}
			return projectReadExit(decision, opts.allowIncomplete)
		},
	}
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to read instead of the current one")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

// projectReadExit maps one resolution onto the native exit table: unresolved
// evidence is exit 7, an absent project is not-found, and a project that
// resolved is success.
func projectReadExit(decision project.ResolutionDecision, allowIncomplete bool) error {
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		return nil
	case indexstore.AuthorizationDenied:
		return exitError(exitNotFound, fmt.Errorf("no project is projected for %s", decision.Coordinate))
	default:
		if allowIncomplete {
			return nil
		}
		return exitError(exitIncomplete, fmt.Errorf("project evidence is %s: %s %s",
			decision.Evidence.RecordCompleteness, decision.Evidence.Reason, decision.Evidence.Detail))
	}
}

func newProjectListCmd() *cobra.Command {
	return newProjectListingCmd("list", "List projected projects and milestones", true, "")
}

func newInitiativeListCmd() *cobra.Command {
	return newProjectListingCmd("list", "List projected initiatives", false, protocol.ProjectVariantInitiative)
}

// newProjectListingCmd builds one listing over the local index. The initiative
// listing fixes its variant by construction rather than by a caller-supplied
// filter that could disagree with the command it was typed under.
func newProjectListingCmd(use, short string, variantFlag bool, forcedVariant protocol.ProjectVariant) *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team, parent, variant string
	var includeArchived bool
	var limit int
	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			selected := protocol.ProjectVariant(strings.TrimSpace(variant))
			if forcedVariant != "" {
				selected = forcedVariant
			}
			if selected != "" && !selected.Valid() {
				return exitError(exitUsage, fmt.Errorf("variant must be one of project, initiative, or milestone"))
			}
			store, resolver, err := openProjectIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			records, err := resolver.List(cmd.Context(), indexstore.ProjectQuery{
				Repository: opts.repoAddr, Variant: selected, Team: strings.TrimSpace(team),
				Parent: strings.TrimSpace(parent), IncludeArchived: includeArchived, Limit: limit,
			})
			if err != nil {
				return err
			}
			envelope := projectListEnvelope{
				Schema: "manifest.project-list.v1", Repository: opts.repoAddr,
				Projects: make([]projectListEntry, 0, len(records)),
			}
			incomplete := false
			for _, record := range records {
				if record.Completeness != indexstore.CompletenessComplete {
					incomplete = true
				}
				envelope.Projects = append(envelope.Projects, projectListEntry{
					Coordinate: record.Coordinate, EventID: record.EventID, Author: record.Author,
					CreatedAt: record.CreatedAt, Completeness: string(record.Completeness),
					Reason: string(record.Reason), Project: record.Project,
				})
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else {
				for _, entry := range envelope.Projects {
					if _, err := fmt.Fprintln(cmd.OutOrStdout(),
						projectTextRow(entry.Project, entry.EventID, entry.Completeness)); err != nil {
						return err
					}
				}
			}
			if incomplete && !opts.allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("project projection evidence is incomplete"))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Restrict the listing to one team coordinate")
	cmd.Flags().StringVar(&parent, "parent", "", "Restrict the listing to children of one project coordinate")
	if variantFlag {
		cmd.Flags().StringVar(&variant, "variant", "", "Restrict the listing to one variant")
	}
	cmd.Flags().BoolVar(&includeArchived, "include-archived", false, "Include archived projects")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of projects to return")
	addTeamPolicyIndexFlags(cmd, &opts)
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

const (
	projectMembershipResultSchema = "manifest.project-membership-result.v1"
	projectHealthResultSchema     = "manifest.project-health-command-result.v1"
)

// newProjectMembershipCmd builds the add-task and remove-task commands. A
// membership change is an ordinary signed task mutation, so it travels the same
// coordinated path every other task write does.
func newProjectMembershipCmd(use, short, operation string, add bool) *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var baseEventID, expectedProjectEventID string
	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if strings.TrimSpace(baseEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--base-event-id is required; a membership change is based on the task's current revision"))
			}
			params := map[string]any{
				"repo_addr": strings.TrimSpace(repository),
				"project":   strings.TrimSpace(args[0]),
				"task_id":   strings.TrimSpace(args[1]),
				// base_event_id is the task's revision, not the project's: two
				// people moving one task at once must conflict on the task.
				"base_event_id": strings.TrimSpace(baseEventID),
			}
			if trimmed := strings.TrimSpace(expectedProjectEventID); trimmed != "" {
				params["expected_project_event_id"] = trimmed
			}
			event, err := buildAgentCommand(operation, opts, params)
			if err != nil {
				return err
			}
			label := "project.remove-task"
			if add {
				label = "project.add-task"
			}
			return runAgentCommand(cmd, label, event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Current task revision this change is based on")
	cmd.Flags().StringVar(&expectedProjectEventID, "expected-project-event-id", "", "Project revision the caller was looking at")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newProjectHealthCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "health", Short: "Report and read a project's signed health stream"}
	cmd.AddCommand(newProjectHealthAddCmd(), newProjectHealthListCmd())
	return cmd
}

// newProjectHealthAddCmd signs one health update and submits it.
//
// The causal parents are the project's current health frontier, read locally
// before signing. Signing against the frontier is what places the update after
// the current head rather than beside it, which is the whole reason health is a
// stream.
func newProjectHealthAddCmd() *cobra.Command {
	index := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	var policy, policyEventID, narrative string
	cmd := &cobra.Command{
		Use: "add <project-coordinate> <on-track|at-risk|off-track>", Short: "Publish a caller-signed project health update", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			coordinate := strings.TrimSpace(args[0])
			health := protocol.ProjectHealth(strings.TrimSpace(args[1]))
			if !health.Valid() {
				return exitError(exitUsage, fmt.Errorf("health must be on-track, at-risk, or off-track"))
			}
			if strings.TrimSpace(narrative) == "" {
				return exitError(exitUsage, fmt.Errorf("--narrative is required; a health change nobody explained is a colour nobody can act on"))
			}
			store, resolver, err := openProjectIndex(cmd, &index)
			if err != nil {
				return err
			}
			defer store.Close()
			request := project.ResolutionRequest{Repository: index.repoAddr, Coordinate: coordinate, RequireComplete: !index.allowIncomplete}
			decision, err := resolver.ResolveCurrent(cmd.Context(), request)
			if err != nil {
				return err
			}
			if decision.Resolution != indexstore.AuthorizationAllowed || !decision.Found {
				return projectReadExit(decision, index.allowIncomplete)
			}
			_, fold, err := resolver.ListHealth(cmd.Context(), request)
			if err != nil {
				return err
			}
			parents := append([]string(nil), fold.Frontier...)
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			at := time.Now().UTC()
			value, err := json.Marshal(protocol.ProjectHealthAppendV1{
				Schema: protocol.SchemaProjectHealthAppendV1, Project: coordinate,
				ProjectEventID: decision.EventID, Health: health, Narrative: strings.TrimSpace(narrative),
				RecordedAt: at.Unix(), PreviousFrontierDigest: protocol.FrontierDigest(parents),
			})
			if err != nil {
				return err
			}
			operationEvent, err := nip34.BuildManifestOperationEvent(protocol.Operation{
				Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth,
				Op: protocol.OpProjectHealthAppend, Repository: decision.Project.Repository,
				Policy:        firstNonEmpty(policy, decision.Project.Policy),
				PolicyEventID: firstNonEmpty(policyEventID, decision.Project.PolicyEventID),
				Targets:       []string{coordinate}, Parents: parents, Value: value,
			}, at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, operationEvent); err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			params := map[string]any{
				"repo_addr": decision.Project.Repository, "health_event": operationEvent,
				"expected_frontier_digest": fold.FrontierDigest,
			}
			command, err := buildAgentCommand("project-health-add", mutation, params)
			if err != nil {
				return err
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: projectHealthResultSchema, operation: "project-health-add", command: command,
				public:      []*gonostr.Event{operationEvent},
				textRow:     projectHealthTextRow(coordinate, operationEvent.ID.Hex(), at.Unix(), health, author),
				evidenceIDs: signedEventIDs(operationEvent),
			}, mutation, signer, map[string]any{
				"project": coordinate, "operation_id": operationEvent.ID.Hex(),
				"health": string(health), "recorded_at": at.Unix(), "author": author,
				"health_event": operationEvent,
			})
		},
	}
	addTeamPolicyIndexFlags(cmd, &index)
	cmd.Flags().StringVar(&policy, "policy", "", "Repository policy coordinate; defaults to the project's own pin")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Exact policy revision; defaults to the project's own pin")
	cmd.Flags().StringVar(&narrative, "narrative", "", "Required explanation of the health change")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// projectHealthListEnvelope is the stable JSON shape of a local health read.
type projectHealthListEnvelope struct {
	Schema     string                                   `json:"schema"`
	Repository string                                   `json:"repository"`
	Project    string                                   `json:"project"`
	Updates    []projectHealthEntry                     `json:"updates"`
	Fold       indexstore.ProjectHealthProjectionRecord `json:"fold"`
}

type projectHealthEntry struct {
	EventID      string                 `json:"event_id"`
	Author       string                 `json:"author"`
	RecordedAt   int64                  `json:"recorded_at"`
	Health       protocol.ProjectHealth `json:"health"`
	Narrative    string                 `json:"narrative"`
	Disposition  string                 `json:"disposition"`
	Completeness string                 `json:"completeness"`
}

func newProjectHealthListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var limit int
	cmd := &cobra.Command{
		Use: "list <project-coordinate>", Short: "Read a project's ordered health history", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			store, resolver, err := openProjectIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			coordinate := strings.TrimSpace(args[0])
			updates, fold, err := resolver.ListHealth(cmd.Context(), project.ResolutionRequest{
				Repository: opts.repoAddr, Coordinate: coordinate, Limit: limit,
			})
			if err != nil {
				return err
			}
			envelope := projectHealthListEnvelope{
				Schema: "manifest.project-health-list.v1", Repository: opts.repoAddr, Project: coordinate,
				Updates: make([]projectHealthEntry, 0, len(updates)), Fold: fold,
			}
			for _, update := range updates {
				envelope.Updates = append(envelope.Updates, projectHealthEntry{
					EventID: update.EventID, Author: update.Author, RecordedAt: update.CreatedAt,
					Health: update.Health, Narrative: update.Narrative,
					Disposition: string(update.Disposition), Completeness: string(update.Completeness),
				})
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else {
				for _, entry := range envelope.Updates {
					if _, err := fmt.Fprintln(cmd.OutOrStdout(),
						projectHealthTextRow(coordinate, entry.EventID, entry.RecordedAt, entry.Health, entry.Author)); err != nil {
						return err
					}
				}
			}
			if fold.Completeness != "" && fold.Completeness != indexstore.CompletenessComplete && !opts.allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("project health evidence is %s: %s", fold.Completeness, fold.Reason))
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of updates to return")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func projectHealthTextRow(project, eventID string, recordedAt int64, health protocol.ProjectHealth, author string) string {
	return fmt.Sprintf("project-health\t%s\t%s\t%d\t%s\t%s", project, eventID, recordedAt, health, author)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
