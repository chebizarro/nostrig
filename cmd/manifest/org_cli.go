package main

import (
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

const orgResultSchema = "manifest.org-command-result.v1"

func newOrgCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "org", Short: "Publish and read signed organization state"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newOrgPublishCmd(), newOrgListCmd(), newOrgGetCmd())
	return cmd
}

func newOrgPublishCmd() *cobra.Command {
	var organizationID, displayName, policy, policyEventID, expectedEventID string
	var repositoryScopes, projectScopes []string
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "publish", Short: "Publish an exact owner-signed organization entity", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if strings.TrimSpace(organizationID) == "" || strings.TrimSpace(displayName) == "" {
				return exitError(exitUsage, fmt.Errorf("--id and --display-name are required"))
			}
			if strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--policy and --policy-event-id are required"))
			}
			scopes := cleanScopeList(append([]string{repository}, repositoryScopes...))
			payload := protocol.OrganizationTeamV1{
				Schema: protocol.SchemaOrganizationTeamV1, ID: strings.TrimSpace(organizationID),
				DisplayName: strings.TrimSpace(displayName), AuthorityRepository: repository,
				Visibility: protocol.VisibilityPublic, RepositoryScopes: scopes,
				ProjectScopes: cleanScopeList(projectScopes),
				Policy:        strings.TrimSpace(policy), PolicyEventID: strings.TrimSpace(policyEventID),
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			entityEvent, err := nip34.BuildOrganizationEntityEvent(payload, time.Now().UTC())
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
			coordinate, err := protocol.EntityCoordinate(protocol.EntityOrganization, author, repository, payload.ID)
			if err != nil {
				return exitError(exitUsage, err)
			}
			params := map[string]any{"repo_addr": repository, "organization_event": entityEvent}
			if strings.TrimSpace(expectedEventID) != "" {
				params["expected_event_id"] = strings.TrimSpace(expectedEventID)
			}
			command, err := buildAgentCommand("org-publish", mutation, params)
			if err != nil {
				return err
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: orgResultSchema, operation: "org-publish", command: command,
				public:      []*gonostr.Event{entityEvent},
				textRow:     fmt.Sprintf("org\t%s\t%s\t%s", payload.ID, coordinate, entityEvent.ID.Hex()),
				evidenceIDs: signedEventIDs(entityEvent),
			}, mutation, signer, map[string]any{
				"organization": payload.ID, "coordinate": coordinate,
				"organization_event_id": entityEvent.ID.Hex(), "organization_event": entityEvent,
			})
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&organizationID, "id", "", "Canonical lowercase organization identifier")
	cmd.Flags().StringVar(&displayName, "display-name", "", "Human-readable organization name")
	cmd.Flags().StringVar(&policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringArrayVar(&repositoryScopes, "repository-scope", nil, "Additional repository coordinate in scope (repeatable)")
	cmd.Flags().StringArrayVar(&projectScopes, "project-scope", nil, "Project entity coordinate in scope (repeatable)")
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed organization event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newOrgListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{
		Use: "list", Short: "List organizations from the local active index", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, service, err := openTeamPolicyIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result, err := service.ListOrganizations(cmd.Context(), opts.repoAddr)
			if err != nil {
				return err
			}
			if err := requireTeamPolicyReadEvidence(result.ReadEvidence, opts.allowIncomplete); err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), struct {
					Schema string `json:"schema"`
					teampolicy.OrganizationListResult
				}{"manifest.org-list.v1", result})
			}
			return writeTeamPolicyEvidenceHeader(cmd, result.ReadEvidence, func() error {
				for _, item := range result.Organizations {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "org\t%s\t%s\t%s\t%s\t%s\n",
						item.Organization.ID, item.Coordinate, item.Organization.Visibility, item.EventID, item.Author); err != nil {
						return err
					}
				}
				return nil
			})
		},
	}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newOrgGetCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{
		Use: "get <organization-coordinate>", Short: "Read one organization from the local active index", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, service, err := openTeamPolicyIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result, err := service.GetOrganization(cmd.Context(), opts.repoAddr, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			if err := requireTeamPolicyReadEvidence(result.ReadEvidence, opts.allowIncomplete); err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), struct {
					Schema string `json:"schema"`
					teampolicy.OrganizationReadResult
				}{"manifest.org-get.v1", result})
			}
			if !result.Found {
				return exitError(exitNotFound, fmt.Errorf("organization %s is not indexed", args[0]))
			}
			return writeTeamPolicyEvidenceHeader(cmd, result.ReadEvidence, func() error {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "org\t%s\t%s\t%s\t%s\t%s\n",
					result.Organization.Organization.ID, result.Organization.Coordinate,
					result.Organization.Organization.Visibility, result.Organization.EventID, result.Organization.Author)
				return err
			})
		},
	}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}
