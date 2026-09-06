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

const teamResultSchema = "manifest.team-command-result.v1"

func newTeamCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "team", Short: "Publish and read signed team state"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newTeamPublishCmd(), newTeamListCmd(), newTeamGetCmd(), newTeamAuditCmd())
	return cmd
}

func newTeamPublishCmd() *cobra.Command {
	var teamID, displayName, organization, parent, visibility, policy, policyEventID, expectedEventID string
	var epochRotationEventID string
	var epoch uint64
	var repositoryScopes, projectScopes []string
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "publish", Short: "Publish an exact owner-signed team entity", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if strings.TrimSpace(teamID) == "" || strings.TrimSpace(displayName) == "" || strings.TrimSpace(organization) == "" {
				return exitError(exitUsage, fmt.Errorf("--id, --display-name, and --organization are required"))
			}
			if strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--policy and --policy-event-id are required"))
			}
			resolvedParent := strings.TrimSpace(parent)
			if resolvedParent == "" {
				resolvedParent = strings.TrimSpace(organization)
			}
			payload := protocol.OrganizationTeamV1{
				Schema: protocol.SchemaOrganizationTeamV1, ID: strings.TrimSpace(teamID),
				DisplayName: strings.TrimSpace(displayName), AuthorityRepository: repository,
				Organization: strings.TrimSpace(organization), Parent: resolvedParent,
				Visibility:       protocol.OrganizationVisibility(strings.TrimSpace(visibility)),
				RepositoryScopes: cleanScopeList(append([]string{repository}, repositoryScopes...)),
				ProjectScopes:    cleanScopeList(projectScopes),
				Policy:           strings.TrimSpace(policy), PolicyEventID: strings.TrimSpace(policyEventID),
			}
			if payload.Visibility == protocol.VisibilityPrivate {
				// A private team's epoch reference is what makes the membership
				// change effective, so it is required rather than defaulted.
				if epoch == 0 || strings.TrimSpace(epochRotationEventID) == "" {
					return exitError(exitUsage, fmt.Errorf("--epoch and --epoch-rotation-event-id are required for a private team"))
				}
				payload.CurrentGroupKeyEpoch = &protocol.TeamGroupKeyEpochRef{
					Epoch: epoch, RotationEventID: strings.TrimSpace(epochRotationEventID),
				}
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			entityEvent, err := nip34.BuildTeamEntityEvent(payload, time.Now().UTC())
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
			coordinate, err := protocol.EntityCoordinate(protocol.EntityTeam, author, payload.Organization, payload.ID)
			if err != nil {
				return exitError(exitUsage, err)
			}
			params := map[string]any{"repo_addr": repository, "team_event": entityEvent}
			if strings.TrimSpace(expectedEventID) != "" {
				params["expected_event_id"] = strings.TrimSpace(expectedEventID)
			}
			command, err := buildAgentCommand("team-publish", mutation, params)
			if err != nil {
				return err
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: teamResultSchema, operation: "team-publish", command: command,
				public:      []*gonostr.Event{entityEvent},
				textRow:     fmt.Sprintf("team\t%s\t%s\t%s\t%s", payload.ID, coordinate, payload.Visibility, entityEvent.ID.Hex()),
				evidenceIDs: signedEventIDs(entityEvent),
			}, mutation, signer, map[string]any{
				"team": payload.ID, "coordinate": coordinate, "visibility": string(payload.Visibility),
				"team_event_id": entityEvent.ID.Hex(), "team_event": entityEvent,
			})
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&teamID, "id", "", "Canonical lowercase team identifier")
	cmd.Flags().StringVar(&displayName, "display-name", "", "Human-readable team name")
	cmd.Flags().StringVar(&organization, "organization", "", "Owning organization coordinate")
	cmd.Flags().StringVar(&parent, "parent", "", "Parent organization or team coordinate; defaults to --organization")
	cmd.Flags().StringVar(&visibility, "visibility", string(protocol.VisibilityPublic), "Team visibility: public or private")
	cmd.Flags().StringVar(&policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().Uint64Var(&epoch, "epoch", 0, "Current group-key epoch for a private team")
	cmd.Flags().StringVar(&epochRotationEventID, "epoch-rotation-event-id", "", "Rotation event that committed the current epoch")
	cmd.Flags().StringArrayVar(&repositoryScopes, "repository-scope", nil, "Additional repository coordinate in scope (repeatable)")
	cmd.Flags().StringArrayVar(&projectScopes, "project-scope", nil, "Project entity coordinate in scope (repeatable)")
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed team event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func newTeamListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var organization, parent string
	cmd := &cobra.Command{
		Use: "list", Short: "List teams from the local active index", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, service, err := openTeamPolicyIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result, err := service.ListTeams(cmd.Context(), opts.repoAddr, strings.TrimSpace(organization), strings.TrimSpace(parent))
			if err != nil {
				return err
			}
			if err := requireTeamPolicyReadEvidence(result.ReadEvidence, opts.allowIncomplete); err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), struct {
					Schema string `json:"schema"`
					teampolicy.TeamListResult
				}{"manifest.team-list.v1", result})
			}
			return writeTeamPolicyEvidenceHeader(cmd, result.ReadEvidence, func() error {
				for _, item := range result.Teams {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "team\t%s\t%s\t%s\t%d\t%s\t%s\n",
						item.Team.ID, item.Coordinate, item.Team.Visibility, item.HierarchyDepth, item.EventID, item.Completeness); err != nil {
						return err
					}
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&organization, "organization", "", "Owning organization coordinate")
	cmd.Flags().StringVar(&parent, "parent", "", "Exact parent coordinate")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newTeamAuditCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team string
	cmd := &cobra.Command{
		Use: "audit", Short: "Derive who can currently see what from signed grants at the active frontier", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, service, err := openTeamPolicyIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result, err := service.AuditVisibility(cmd.Context(), opts.repoAddr, strings.TrimSpace(team), time.Now().UTC())
			if err != nil {
				return err
			}
			if err := requireTeamPolicyReadEvidence(result.ReadEvidence, opts.allowIncomplete); err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), struct {
					Schema string `json:"schema"`
					teampolicy.VisibilityAudit
				}{"manifest.team-visibility-audit.v1", result})
			}
			return writeTeamPolicyEvidenceHeader(cmd, result.ReadEvidence, func() error {
				for _, security := range result.Security {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "frontier\t%s\t%s\t%d\t%s\n", security.Team, security.FrontierDigest, security.Epoch, security.EpochRotationEventID); err != nil {
						return err
					}
				}
				for _, grant := range result.Grants {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "visibility\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", grant.Team, grant.Principal, grant.GrantID, strings.Join(grant.RepositoryScopes, ","), strings.Join(grant.ProjectScopes, ","), strings.Join(grant.TaskScopes, ","), strings.Join(grant.MethodScopes, ",")); err != nil {
						return err
					}
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Restrict the derivation to one team coordinate")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newTeamGetCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{
		Use: "get <team-coordinate>", Short: "Read one team and its epoch state from the local active index", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, service, err := openTeamPolicyIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			result, err := service.GetTeam(cmd.Context(), opts.repoAddr, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			if err := requireTeamPolicyReadEvidence(result.ReadEvidence, opts.allowIncomplete); err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), struct {
					Schema string `json:"schema"`
					teampolicy.TeamReadResult
				}{"manifest.team-get.v1", result})
			}
			if !result.Found {
				return exitError(exitNotFound, fmt.Errorf("team %s is not indexed", args[0]))
			}
			return writeTeamPolicyEvidenceHeader(cmd, result.ReadEvidence, func() error {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "team\t%s\t%s\t%s\t%d\t%s\t%s\n",
					result.Team.Team.ID, result.Team.Coordinate, result.Team.Team.Visibility,
					result.Team.HierarchyDepth, result.Team.EventID, result.Team.Completeness); err != nil {
					return err
				}
				if result.Security == nil {
					return nil
				}
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "rotation\t%s\t%d\t%s\t%t\t%s\n",
					result.Security.Team, result.Security.Epoch, result.Security.EpochRotationEventID,
					result.Security.RotationRequired, result.Security.Completeness)
				return err
			})
		},
	}
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}
