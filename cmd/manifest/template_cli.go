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
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

const (
	templateResultSchema = "manifest.template-command-result.v1"
	templateReadSchema   = "manifest.template-get.v1"
	templateListSchema   = "manifest.template-list.v1"
)

// templateSourceOptions are the pins a template file may omit and the CLI
// supplies. A flag fills an absent field; it never overrides one the file
// states, so a signed template always says what its author wrote.
type templateSourceOptions struct {
	repository      string
	team            string
	policy          string
	policyEventID   string
	previousEventID string
}

func addTemplateSourceFlags(cmd *cobra.Command, opts *templateSourceOptions) {
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.team, "team", "", "Team coordinate this template belongs to; omit for the repository scope")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&opts.previousEventID, "previous-event-id", "", "Template revision this one replaces")
}

func defaultTemplateSourceOptions() templateSourceOptions {
	return templateSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func newTemplateCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "template", Short: "Publish and read signed issue, project, and intake-form templates"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newTemplateCreateCmd(), newTemplateUpdateCmd(), newTemplateGetCmd(), newTemplateListCmd())
	return cmd
}

// create and update are one method with one grant scope. They differ only in
// whether an expected revision is required, which is a property of the command
// rather than of the capability: a second method name would be a second thing
// to grant for one ability.
func newTemplateCreateCmd() *cobra.Command {
	return newTemplatePublishCmd("create", "Publish a first signed template revision", false)
}

func newTemplateUpdateCmd() *cobra.Command {
	return newTemplatePublishCmd("update", "Publish a successor revision of an existing template", true)
}

func newTemplatePublishCmd(use, short string, requireExpected bool) *cobra.Command {
	opts := defaultTemplateSourceOptions()
	var expectedEventID string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: use + " <file|->", Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := loadTemplateDocument(cmd, args[0], opts)
			if err != nil {
				return exitError(exitUsage, err)
			}
			expected := strings.TrimSpace(expectedEventID)
			if requireExpected {
				if expected == "" {
					return exitError(exitUsage, fmt.Errorf("--expected-event-id is required when replacing a template revision"))
				}
				if payload.PreviousEventID == "" {
					// The two are separate claims -- optimistic concurrency and
					// lineage -- and the coordinator checks both. Defaulting one
					// from the other here would hide a caller who believed they
					// were extending a different revision.
					return exitError(exitUsage, fmt.Errorf("a successor revision must state previous_event_id"))
				}
			} else if expected != "" {
				return exitError(exitUsage, fmt.Errorf("--expected-event-id names a revision to replace; use `template update`"))
			}
			scope, err := payload.Scope()
			if err != nil {
				return exitError(exitUsage, err)
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			entityEvent, err := nip34.BuildTemplateEntityEvent(payload, time.Now().UTC())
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
			coordinate, err := protocol.TemplateCoordinate(author, scope, payload.TemplateID)
			if err != nil {
				return exitError(exitUsage, err)
			}
			reference, err := protocol.BuildTemplateTaskReferenceV1(coordinate, entityEvent.ID.Hex())
			if err != nil {
				return exitError(exitUsage, err)
			}
			params := map[string]any{"repo_addr": payload.Repository, "template_event": entityEvent}
			if expected != "" {
				params["expected_event_id"] = expected
			}
			command, err := buildAgentCommand("template-publish", mutation, params)
			if err != nil {
				return err
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: templateResultSchema, operation: "template-publish", command: command,
				public:      []*gonostr.Event{entityEvent},
				textRow:     fmt.Sprintf("template\t%s\t%s\t%s\t%s", scope, payload.TemplateID, coordinate, entityEvent.ID.Hex()),
				evidenceIDs: signedEventIDs(entityEvent),
			}, mutation, signer, map[string]any{
				"repository": payload.Repository, "scope": scope, "template_id": payload.TemplateID,
				"variant": string(payload.Variant), "coordinate": coordinate,
				"entity_event_id": entityEvent.ID.Hex(), "template_event_id": entityEvent.ID.Hex(),
				// The exact provenance token a task created from this revision
				// records. It is rendered here so no client assembles one by
				// hand and gets the encoding wrong.
				"template_reference": reference,
				"template_event":     entityEvent,
			})
		},
	}
	addTemplateSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed template event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// templateSummary is the projected template a reader needs.
type templateSummary struct {
	Scope             string                     `json:"scope"`
	Team              string                     `json:"team,omitempty"`
	TemplateID        string                     `json:"template_id"`
	Variant           protocol.TemplateVariantV1 `json:"variant"`
	Coordinate        string                     `json:"coordinate"`
	EventID           string                     `json:"event_id"`
	PreviousEventID   string                     `json:"previous_event_id,omitempty"`
	Author            string                     `json:"author"`
	CreatedAt         int64                      `json:"created_at"`
	Name              string                     `json:"name"`
	Recurring         bool                       `json:"recurring,omitempty"`
	Completeness      string                     `json:"completeness"`
	Reason            string                     `json:"reason,omitempty"`
	TemplateReference string                     `json:"template_reference"`
	Template          protocol.TemplateV1        `json:"definition"`
}

type templateReadEnvelope struct {
	Schema     string           `json:"schema"`
	Repository string           `json:"repository"`
	Scope      string           `json:"scope"`
	TemplateID string           `json:"template_id,omitempty"`
	Found      bool             `json:"found"`
	Template   *templateSummary `json:"template,omitempty"`
}

type templateListEnvelope struct {
	Schema     string            `json:"schema"`
	Repository string            `json:"repository"`
	Templates  []templateSummary `json:"templates"`
}

func newTemplateSummary(view taskfabric.TemplateView) templateSummary {
	return templateSummary{
		Scope: view.Scope, Team: view.Team, TemplateID: view.TemplateID, Variant: view.Variant,
		Coordinate: view.Coordinate, EventID: view.EventID, PreviousEventID: view.PreviousEventID,
		Author: view.Author, CreatedAt: view.CreatedAt, Name: view.Name, Recurring: view.Recurring,
		Completeness: string(view.Completeness), Reason: string(view.Reason),
		TemplateReference: view.TemplateReference, Template: view.Template,
	}
}

func templateSummaryRow(summary templateSummary) string {
	recurring := "-"
	if summary.Recurring {
		recurring = "recurring"
	}
	return fmt.Sprintf("template\t%s\t%s\t%s\t%s\t%s\t%s\n",
		summary.Scope, summary.TemplateID, summary.Variant, summary.EventID, recurring, summary.Completeness)
}

// openTemplateIndex opens the local read-only index and a resolver over it.
func openTemplateIndex(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, *taskfabric.TemplateQueryResolver, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, nil, err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, nil, exitError(exitIncomplete, fmt.Errorf("open template index: %w", err))
	}
	return store, &taskfabric.TemplateQueryResolver{
		State: taskfabric.IndexstoreTemplateStateRepository{Store: store},
	}, nil
}

func newTemplateGetCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team, eventID string
	cmd := &cobra.Command{
		Use: "get <template-id>", Short: "Read one projected template", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, resolver, err := openTemplateIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			scope := strings.TrimSpace(team)
			if scope == "" {
				scope = opts.repoAddr
			}
			var result taskfabric.TemplateReadResult
			if trimmed := strings.TrimSpace(eventID); trimmed != "" {
				// An exact revision read is a different question from "what is
				// current", and it answers through a different method so no
				// caller reaches the current one by omission.
				result, err = resolver.GetRevision(cmd.Context(), opts.repoAddr, trimmed)
			} else {
				if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
					return exitError(exitUsage, fmt.Errorf("a template id or --event-id is required"))
				}
				result, err = resolver.Get(cmd.Context(), opts.repoAddr, scope, strings.TrimSpace(args[0]))
			}
			if err != nil {
				return err
			}
			envelope := templateReadEnvelope{
				Schema: templateReadSchema, Repository: result.Repository, Scope: result.Scope,
				TemplateID: result.TemplateID, Found: result.Found,
			}
			if result.Found {
				summary := newTemplateSummary(result.Template)
				envelope.Template = &summary
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else if envelope.Template != nil {
				if _, err := fmt.Fprint(cmd.OutOrStdout(), templateSummaryRow(*envelope.Template)); err != nil {
					return err
				}
			}
			if !result.Found {
				return exitError(exitNotFound, fmt.Errorf("no template is projected for that identity"))
			}
			if envelope.Template.Completeness != string(indexstore.CompletenessComplete) && !opts.allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("template evidence is %s: %s",
					envelope.Template.Completeness, envelope.Template.Reason))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Team coordinate; omit for repository-scoped templates")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to read instead of the current one")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newTemplateListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team, variant string
	var recurring bool
	var limit int
	cmd := &cobra.Command{
		Use: "list", Short: "List projected templates for a repository", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			if trimmed := strings.TrimSpace(variant); trimmed != "" && !protocol.TemplateVariantV1(trimmed).Valid() {
				return exitError(exitUsage, fmt.Errorf("unknown template variant %q", trimmed))
			}
			store, resolver, err := openTemplateIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result, err := resolver.List(cmd.Context(), indexstore.TemplateQuery{
				Repository: opts.repoAddr, Team: strings.TrimSpace(team),
				Variant: protocol.TemplateVariantV1(strings.TrimSpace(variant)), Recurring: recurring, Limit: limit,
			})
			if err != nil {
				return err
			}
			envelope := templateListEnvelope{
				Schema: templateListSchema, Repository: opts.repoAddr,
				Templates: make([]templateSummary, 0, len(result.Templates)),
			}
			incomplete := false
			for _, view := range result.Templates {
				summary := newTemplateSummary(view)
				if summary.Completeness != string(indexstore.CompletenessComplete) {
					incomplete = true
				}
				envelope.Templates = append(envelope.Templates, summary)
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else {
				for _, summary := range envelope.Templates {
					if _, err := fmt.Fprint(cmd.OutOrStdout(), templateSummaryRow(summary)); err != nil {
						return err
					}
				}
			}
			if incomplete && !opts.allowIncomplete {
				return exitError(exitIncomplete, fmt.Errorf("template projection evidence is incomplete"))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Restrict the listing to one team coordinate")
	cmd.Flags().StringVar(&variant, "variant", "", "Restrict the listing to issue, project, or intake-form templates")
	cmd.Flags().BoolVar(&recurring, "recurring", false, "Restrict the listing to templates that define an enabled recurrence")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of templates to return")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

// loadTemplateDocument reads a template document, fills the pins the CLI owns,
// and returns it in canonical form. Decoding is strict: an unknown or duplicated
// field is a refusal here rather than a silently dropped intent.
func loadTemplateDocument(cmd *cobra.Command, path string, opts templateSourceOptions) (protocol.TemplateV1, error) {
	raw, err := readTemplateSource(cmd, path)
	if err != nil {
		return protocol.TemplateV1{}, err
	}
	var payload protocol.TemplateV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.TemplateV1{}, fmt.Errorf("decode template: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return protocol.TemplateV1{}, fmt.Errorf("template must contain exactly one JSON document")
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaTemplateV1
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
			return protocol.TemplateV1{}, fmt.Errorf("template %s in the file disagrees with the flag", field.name)
		}
	}
	return protocol.CanonicalTemplateV1(payload)
}

func readTemplateSource(cmd *cobra.Command, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}
