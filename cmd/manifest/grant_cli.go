package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

const grantResultSchema = "manifest.grant-command-result.v1"

func newGrantCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "grant", Short: "Issue, delegate, revoke, and inspect signed grants"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newGrantIssueCmd(), newGrantDelegateCmd(), newGrantRevokeCmd(), newGrantRotateKeyCmd(), newGrantListCmd(), newGrantCheckCmd())
	return cmd
}

// grantScopeFlags are the capability inputs shared by issue and delegate.
type grantScopeFlags struct {
	roles            []string
	repositoryScopes []string
	projectScopes    []string
	taskScopes       []string
	methodScopes     []string
	workerIdentity   string
	reviewerIdentity string
	delegatedKey     string
	expiresIn        time.Duration
}

func addGrantScopeFlags(cmd *cobra.Command, flags *grantScopeFlags) {
	cmd.Flags().StringArrayVar(&flags.roles, "role", nil, "Signed role to grant (repeatable)")
	cmd.Flags().StringArrayVar(&flags.repositoryScopes, "repository-scope", nil, "Repository coordinate in scope (repeatable)")
	cmd.Flags().StringArrayVar(&flags.projectScopes, "project-scope", nil, "Project entity coordinate in scope (repeatable)")
	cmd.Flags().StringArrayVar(&flags.taskScopes, "task-scope", nil, "Task ID in scope (repeatable)")
	cmd.Flags().StringArrayVar(&flags.methodScopes, "method-scope", nil, "Canonical registry method name in scope (repeatable)")
	cmd.Flags().StringVar(&flags.workerIdentity, "worker-identity", "", "Worker identity this grant is bound to")
	cmd.Flags().StringVar(&flags.reviewerIdentity, "reviewer-identity", "", "Reviewer identity this grant is bound to")
	cmd.Flags().StringVar(&flags.delegatedKey, "delegated-key", "", "Short-lived device key certified by this grant")
	cmd.Flags().DurationVar(&flags.expiresIn, "expires-in", 0, "Lifetime of the grant; required with --delegated-key")
}

func (f grantScopeFlags) resolve(repository string, at time.Time) ([]protocol.GrantRole, []string, []string, []string, []string, *int64, error) {
	roles, err := parseGrantRoles(f.roles)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	repositories := cleanScopeList(f.repositoryScopes)
	if len(repositories) == 0 {
		repositories = []string{repository}
	}
	methods := cleanScopeList(f.methodScopes)
	if err := validateMethodScopes(methods); err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	var expires *int64
	if f.expiresIn > 0 {
		value := at.Add(f.expiresIn).Unix()
		expires = &value
	}
	if strings.TrimSpace(f.delegatedKey) != "" && expires == nil {
		return nil, nil, nil, nil, nil, nil, exitError(exitUsage, fmt.Errorf("--delegated-key requires --expires-in"))
	}
	return roles, repositories, cleanScopeList(f.projectScopes), cleanScopeList(f.taskScopes), methods, expires, nil
}

// grantWorkflow is the shared plumbing every signing grant command uses: read
// current evidence, build the operation against the current frontier, and when
// the team is private, rotate and distribute in the same command.
type grantWorkflow struct {
	index      teamPolicyIndexOptions
	mutation   mutationOptions
	team       string
	policy     string
	policyEvID string
}

func addGrantWorkflowFlags(cmd *cobra.Command, workflow *grantWorkflow) {
	cmd.Flags().StringVar(&workflow.team, "team", "", "Team coordinate")
	cmd.Flags().StringVar(&workflow.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&workflow.policyEvID, "policy-event-id", "", "Exact repository policy revision")
	addTeamPolicyIndexFlags(cmd, &workflow.index)
	addMutationFlags(cmd, &workflow.mutation)
}

func (w *grantWorkflow) prepare(cmd *cobra.Command) (teamPolicyEvidence, nip34.Signer, string, error) {
	team, err := requireTeamCoordinate(w.team)
	if err != nil {
		return teamPolicyEvidence{}, nil, "", err
	}
	w.team = team
	if strings.TrimSpace(w.policy) == "" || strings.TrimSpace(w.policyEvID) == "" {
		return teamPolicyEvidence{}, nil, "", exitError(exitUsage, fmt.Errorf("--policy and --policy-event-id are required"))
	}
	anchor, err := protocol.TeamAnchorRepository(team)
	if err != nil {
		return teamPolicyEvidence{}, nil, "", exitError(exitUsage, err)
	}
	if w.index.repoAddr == "" {
		w.index.repoAddr = anchor
	}
	store, service, err := openTeamPolicyIndex(cmd, &w.index)
	if err != nil {
		return teamPolicyEvidence{}, nil, "", err
	}
	defer store.Close()
	if w.index.repoAddr != anchor {
		return teamPolicyEvidence{}, nil, "", exitError(exitUsage, fmt.Errorf("team is anchored in %s, not %s", anchor, w.index.repoAddr))
	}
	evidence, err := loadTeamPolicyEvidence(cmd.Context(), service, anchor, team, w.index.allowIncomplete)
	if err != nil {
		return teamPolicyEvidence{}, nil, "", err
	}
	signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
	if err != nil {
		return teamPolicyEvidence{}, nil, "", err
	}
	return evidence, signer, anchor, nil
}

func (w *grantWorkflow) request(payload protocol.SecurityOperationPayload, parents ...string) nip34.SecurityOperationRequest {
	sorted := append([]string(nil), parents...)
	sort.Strings(sorted)
	return nip34.SecurityOperationRequest{
		Policy: strings.TrimSpace(w.policy), PolicyEventID: strings.TrimSpace(w.policyEvID),
		Team: w.team, Parents: sorted, Payload: payload,
	}
}

// rotationPlan is the private-team half of a membership change: a rotation
// committing the new recipient set plus one encrypted delivery per recipient.
type rotationPlan struct {
	rotation   *gonostr.Event
	deliveries []*gonostr.Event
	epoch      uint64
	recipients int
}

// buildRotation generates the epoch key transiently, commits to the recipient
// set, and encrypts one delivery per recipient. The key exists only inside this
// function: it is never placed in params, output, or an error.
func (w *grantWorkflow) buildRotation(ctx context.Context, signer nip34.Signer, evidence teamPolicyEvidence, delta recipientDelta, at time.Time, primaryParents []string) (*rotationPlan, error) {
	recipients := evidence.plannedRecipients(delta, at.Unix())
	if len(recipients) == 0 {
		return nil, exitError(exitConflict, fmt.Errorf("a private team rotation requires at least one authorized recipient"))
	}
	epoch := evidence.security.Epoch + 1
	// The rotation extends the epoch it succeeds, so the previous rotation is a
	// causal parent as well as a named predecessor.
	causal := append([]string(nil), primaryParents...)
	if evidence.security.EpochRotationEventID != "" {
		causal = append(causal, evidence.security.EpochRotationEventID)
	}
	primaryParents = indexstore.SortedUniqueStrings(causal)
	rotationEvent, err := nip34.BuildSecurityOperationEvent(w.request(protocol.TeamKeyRotationV1{
		Schema: protocol.SchemaTeamKeyRotationV1, Team: w.team, Epoch: epoch,
		PreviousRotationEventID: evidence.security.EpochRotationEventID,
		Reason:                  protocol.RotationMembershipChange,
		RecipientDigest:         protocol.TeamKeyRecipientDigest(epoch, recipients),
		RecipientCount:          uint32(len(recipients)),
	}, primaryParents...), at)
	if err != nil {
		return nil, exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(ctx, signer, rotationEvent); err != nil {
		return nil, err
	}
	encryptor, ok := signer.(nip34.NIP44Encryptor)
	if !ok {
		// A bunker without NIP-44 cannot distribute an epoch key. Saying so
		// names the missing capability instead of silently falling back to a
		// local key, which would move custody without the operator knowing.
		return nil, exitError(exitRejected, fmt.Errorf("configured signer does not support NIP-44 encryption; epoch distribution requires it"))
	}
	distributor, err := nip34.NewTeamKeyDistributor(encryptor)
	if err != nil {
		return nil, err
	}
	epochKey, err := nip34.GenerateTeamEpochKey()
	if err != nil {
		return nil, err
	}
	delivery, err := distributor.Distribute(ctx, nip34.TeamKeyDistributionRequest{
		Rotation: rotationEvent, Recipients: recipients, Key: epochKey,
		At: at, NotAfter: at.Add(time.Hour),
	})
	if err != nil {
		return nil, exitError(exitConflict, err)
	}
	plan := &rotationPlan{rotation: rotationEvent, epoch: epoch, recipients: len(recipients)}
	for _, item := range delivery.Deliveries {
		plan.deliveries = append(plan.deliveries, item.GiftWrap)
	}
	return plan, nil
}

func (w *grantWorkflow) submit(cmd *cobra.Command, operation string, signer nip34.Signer, repository string,
	primary *gonostr.Event, extra map[string]any, plan *rotationPlan, textRow string, result map[string]any) error {
	params := map[string]any{"repo_addr": repository, "team": w.team, "security_event": primary}
	for key, value := range extra {
		params[key] = value
	}
	public := []*gonostr.Event{primary}
	evidence := []*gonostr.Event{primary}
	if event, ok := extra["grant_event"].(*gonostr.Event); ok {
		public, evidence = append(public, event), append(evidence, event)
	}
	if event, ok := extra["grant_snapshot_event"].(*gonostr.Event); ok {
		public, evidence = append(public, event), append(evidence, event)
	}
	deliveries := []*gonostr.Event(nil)
	if plan != nil {
		// A rotation that accompanies a membership change is a second signed
		// operation; when the primary event is itself the rotation, only its
		// deliveries travel with it.
		if plan.rotation.ID != primary.ID {
			params["rotation_event"] = plan.rotation
			public, evidence = append(public, plan.rotation), append(evidence, plan.rotation)
		}
		deliveries = plan.deliveries
		result["rotation_event_id"] = plan.rotation.ID.Hex()
		result["epoch"] = plan.epoch
		result["distribution_count"] = len(plan.deliveries)
	}
	if len(deliveries) != 0 {
		params["distribution_events"] = deliveries
		// Gift wraps are publishable envelopes, so they are listed among the
		// public events; their inner rumor is never rendered anywhere.
		public = append(public, deliveries...)
	}
	command, err := buildAgentCommand(operation, w.mutation, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: grantResultSchema, operation: operation, command: command,
		public: public, textRow: textRow, evidenceIDs: signedEventIDs(evidence...),
	}, w.mutation, signer, result)
}

func newGrantIssueCmd() *cobra.Command {
	workflow := grantWorkflow{index: defaultTeamPolicyIndexOptions(), mutation: defaultMutationOptions()}
	scope := grantScopeFlags{}
	var principal string
	cmd := &cobra.Command{
		Use: "issue", Short: "Issue a caller-signed security/grant for one principal", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			evidence, signer, repository, err := workflow.prepare(cmd)
			if err != nil {
				return err
			}
			if strings.TrimSpace(principal) == "" {
				return exitError(exitUsage, fmt.Errorf("--principal is required"))
			}
			at := time.Now().UTC()
			roles, repositories, projects, tasks, methods, expires, err := scope.resolve(repository, at)
			if err != nil {
				return err
			}
			parents := evidence.securityParents()
			grantSchema := protocol.SchemaSecurityGrantV1
			if len(tasks) != 0 {
				grantSchema = protocol.SchemaSecurityGrantV2
			}
			grantEvent, err := nip34.BuildSecurityOperationEvent(workflow.request(protocol.SecurityGrantOperationV1{
				Schema: grantSchema, Team: workflow.team, Principal: strings.ToLower(strings.TrimSpace(principal)),
				Roles: roles, RepositoryScopes: repositories, ProjectScopes: projects, TaskScopes: tasks, MethodScopes: methods,
				WorkerIdentity: strings.TrimSpace(scope.workerIdentity), ReviewerIdentity: strings.TrimSpace(scope.reviewerIdentity),
				DelegatedKey: strings.ToLower(strings.TrimSpace(scope.delegatedKey)), ExpiresAt: expires,
			}, parents...), at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, grantEvent); err != nil {
				return err
			}
			var plan *rotationPlan
			if evidence.teamFound && evidence.team.Team.Visibility == protocol.VisibilityPrivate {
				plan, err = workflow.buildRotation(cmd.Context(), signer, evidence, recipientDelta{
					addPrincipal: strings.ToLower(strings.TrimSpace(principal)), addDelegatedKey: strings.ToLower(strings.TrimSpace(scope.delegatedKey)),
				}, at, []string{grantEvent.ID.Hex()})
				if err != nil {
					return err
				}
			}
			return workflow.submit(cmd, "grant-issue", signer, repository, grantEvent, nil, plan,
				fmt.Sprintf("grant\tissue\t%s\t%s\t%s", workflow.team, principal, grantEvent.ID.Hex()),
				map[string]any{"team": workflow.team, "principal": principal, "operation": string(protocol.OpSecurityGrant), "operation_id": grantEvent.ID.Hex()})
		},
	}
	cmd.Flags().StringVar(&principal, "principal", "", "Principal public key receiving the grant")
	addGrantScopeFlags(cmd, &scope)
	addGrantWorkflowFlags(cmd, &workflow)
	return cmd
}

func newGrantDelegateCmd() *cobra.Command {
	workflow := grantWorkflow{index: defaultTeamPolicyIndexOptions(), mutation: defaultMutationOptions()}
	scope := grantScopeFlags{}
	var principal, parentGrantID string
	cmd := &cobra.Command{
		Use: "delegate", Short: "Propose a narrowed delegation from a grant this signer already holds", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			evidence, signer, repository, err := workflow.prepare(cmd)
			if err != nil {
				return err
			}
			if strings.TrimSpace(principal) == "" || strings.TrimSpace(parentGrantID) == "" {
				return exitError(exitUsage, fmt.Errorf("--principal and --parent-grant-id are required"))
			}
			at := time.Now().UTC()
			roles, repositories, projects, tasks, methods, expires, err := scope.resolve(repository, at)
			if err != nil {
				return err
			}
			parents := indexstore.SortedUniqueStrings(append(evidence.securityParents(), strings.TrimSpace(parentGrantID)))
			delegateSchema := protocol.SchemaSecurityDelegateV1
			if len(tasks) != 0 {
				delegateSchema = protocol.SchemaSecurityDelegateV2
			}
			delegateEvent, err := nip34.BuildSecurityOperationEvent(workflow.request(protocol.SecurityDelegateOperationV1{
				Schema: delegateSchema, Team: workflow.team,
				ParentGrantID: strings.TrimSpace(parentGrantID), Principal: strings.ToLower(strings.TrimSpace(principal)),
				Roles: roles, RepositoryScopes: repositories, ProjectScopes: projects, TaskScopes: tasks, MethodScopes: methods,
				WorkerIdentity: strings.TrimSpace(scope.workerIdentity), ReviewerIdentity: strings.TrimSpace(scope.reviewerIdentity),
				DelegatedKey: strings.ToLower(strings.TrimSpace(scope.delegatedKey)), ExpiresAt: expires,
			}, parents...), at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, delegateEvent); err != nil {
				return err
			}
			// A proposal alone activates nothing; the coordination authority
			// commits it. This command therefore publishes only the proposal,
			// and `grant issue --parent-grant-id` commits it afterwards.
			return workflow.submit(cmd, "grant-delegate", signer, repository, delegateEvent, nil, nil,
				fmt.Sprintf("grant\tdelegate\t%s\t%s\t%s", workflow.team, principal, delegateEvent.ID.Hex()),
				map[string]any{"team": workflow.team, "principal": principal, "parent_grant_id": parentGrantID,
					"operation": string(protocol.OpSecurityDelegate), "operation_id": delegateEvent.ID.Hex()})
		},
	}
	cmd.Flags().StringVar(&principal, "principal", "", "Principal public key the delegation proposes")
	cmd.Flags().StringVar(&parentGrantID, "parent-grant-id", "", "Grant this signer already holds")
	addGrantScopeFlags(cmd, &scope)
	addGrantWorkflowFlags(cmd, &workflow)
	return cmd
}

func newGrantRevokeCmd() *cobra.Command {
	workflow := grantWorkflow{index: defaultTeamPolicyIndexOptions(), mutation: defaultMutationOptions()}
	var grantID, reason string
	cmd := &cobra.Command{
		Use: "revoke", Short: "Terminally revoke one grant and rotate a private team's epoch", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			evidence, signer, repository, err := workflow.prepare(cmd)
			if err != nil {
				return err
			}
			if strings.TrimSpace(grantID) == "" {
				return exitError(exitUsage, fmt.Errorf("--grant-id is required"))
			}
			revoked := ""
			for _, grant := range evidence.grants {
				if grant.GrantID == strings.TrimSpace(grantID) {
					revoked = grant.Principal
					break
				}
			}
			if revoked == "" {
				return exitError(exitNotFound, fmt.Errorf("grant %s is not indexed for this team", grantID))
			}
			at := time.Now().UTC()
			parents := indexstore.SortedUniqueStrings(append(evidence.securityParents(), strings.TrimSpace(grantID)))
			revokeEvent, err := nip34.BuildSecurityOperationEvent(workflow.request(protocol.SecurityRevokeOperationV1{
				Schema: protocol.SchemaSecurityRevokeV1, Team: workflow.team,
				GrantID: strings.TrimSpace(grantID), Reason: strings.TrimSpace(reason),
			}, parents...), at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, revokeEvent); err != nil {
				return err
			}
			var plan *rotationPlan
			if evidence.teamFound && evidence.team.Team.Visibility == protocol.VisibilityPrivate {
				plan, err = workflow.buildRotation(cmd.Context(), signer, evidence, recipientDelta{removePrincipal: revoked}, at, []string{revokeEvent.ID.Hex()})
				if err != nil {
					return err
				}
			}
			return workflow.submit(cmd, "grant-revoke", signer, repository, revokeEvent, nil, plan,
				fmt.Sprintf("grant\trevoke\t%s\t%s\t%s", workflow.team, revoked, revokeEvent.ID.Hex()),
				map[string]any{"team": workflow.team, "principal": revoked, "grant_id": grantID,
					"operation": string(protocol.OpSecurityRevoke), "operation_id": revokeEvent.ID.Hex()})
		},
	}
	cmd.Flags().StringVar(&grantID, "grant-id", "", "Grant event ID to revoke")
	cmd.Flags().StringVar(&reason, "reason", "", "Bounded human-readable reason")
	addGrantWorkflowFlags(cmd, &workflow)
	return cmd
}

func newGrantRotateKeyCmd() *cobra.Command {
	workflow := grantWorkflow{index: defaultTeamPolicyIndexOptions(), mutation: defaultMutationOptions()}
	var reason string
	cmd := &cobra.Command{
		Use: "rotate-key", Short: "Rotate a private team's group-key epoch and distribute the new key", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			evidence, signer, repository, err := workflow.prepare(cmd)
			if err != nil {
				return err
			}
			rotationReason := protocol.SecurityRotationReason(strings.TrimSpace(reason))
			if rotationReason == "" {
				rotationReason = protocol.RotationManualRecovery
			}
			if !rotationReason.Valid() {
				return exitError(exitUsage, fmt.Errorf("unknown rotation reason %q", reason))
			}
			at := time.Now().UTC()
			recipients := evidence.plannedRecipients(recipientDelta{}, at.Unix())
			if len(recipients) == 0 {
				return exitError(exitConflict, fmt.Errorf("a rotation requires at least one authorized recipient"))
			}
			epoch := evidence.security.Epoch + 1
			rotationEvent, err := nip34.BuildSecurityOperationEvent(workflow.request(protocol.TeamKeyRotationV1{
				Schema: protocol.SchemaTeamKeyRotationV1, Team: workflow.team, Epoch: epoch,
				PreviousRotationEventID: evidence.security.EpochRotationEventID, Reason: rotationReason,
				RecipientDigest: protocol.TeamKeyRecipientDigest(epoch, recipients),
				RecipientCount:  uint32(len(recipients)),
			}, rotationParents(evidence)...), at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, rotationEvent); err != nil {
				return err
			}
			encryptor, ok := signer.(nip34.NIP44Encryptor)
			if !ok {
				return exitError(exitRejected, fmt.Errorf("configured signer does not support NIP-44 encryption; epoch distribution requires it"))
			}
			distributor, err := nip34.NewTeamKeyDistributor(encryptor)
			if err != nil {
				return err
			}
			epochKey, err := nip34.GenerateTeamEpochKey()
			if err != nil {
				return err
			}
			delivery, err := distributor.Distribute(cmd.Context(), nip34.TeamKeyDistributionRequest{
				Rotation: rotationEvent, Recipients: recipients, Key: epochKey, At: at, NotAfter: at.Add(time.Hour),
			})
			if err != nil {
				return exitError(exitConflict, err)
			}
			wraps := make([]*gonostr.Event, 0, len(delivery.Deliveries))
			for _, item := range delivery.Deliveries {
				wraps = append(wraps, item.GiftWrap)
			}
			plan := &rotationPlan{rotation: rotationEvent, deliveries: wraps, epoch: epoch, recipients: len(recipients)}
			return workflow.submit(cmd, "grant-rotate-key", signer, repository, rotationEvent, nil, plan,
				fmt.Sprintf("rotation\t%s\t%d\t%s\t%d", workflow.team, epoch, rotationEvent.ID.Hex(), len(wraps)),
				grantRotationResult(workflow.team, plan, delivery.Commitment))
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "Rotation reason: membership-change, delegated-key-change, or manual-recovery")
	addGrantWorkflowFlags(cmd, &workflow)
	return cmd
}

// rotationParents names the team's security frontier plus the rotation this one
// succeeds, which the protocol requires as a causal parent.
func rotationParents(evidence teamPolicyEvidence) []string {
	parents := evidence.securityParents()
	if evidence.security.EpochRotationEventID != "" {
		parents = append(parents, evidence.security.EpochRotationEventID)
	}
	return indexstore.SortedUniqueStrings(parents)
}

// grantRotationResult renders a rotation without naming a single key byte: the
// commitment and the delivery count are what a reader needs, and are all it may
// have.
func grantRotationResult(team string, plan *rotationPlan, commitment string) map[string]any {
	return map[string]any{
		"team": team, "operation": string(protocol.OpSecurityKeyRotate),
		"operation_id": plan.rotation.ID.Hex(), "rotation_event_id": plan.rotation.ID.Hex(),
		"epoch": plan.epoch, "distribution_count": len(plan.deliveries),
		"distribution_commitment": commitment,
	}
}

func newGrantListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var team, principal, delegatedKey, state string
	cmd := &cobra.Command{
		Use: "list", Short: "List reduced grants from the local active index", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, service, err := openTeamPolicyIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			query := indexstore.RoleGrantQuery{
				Repository: opts.repoAddr, Team: strings.TrimSpace(team), Principal: strings.ToLower(strings.TrimSpace(principal)),
				DelegatedKey: strings.ToLower(strings.TrimSpace(delegatedKey)), State: protocol.RoleGrantState(strings.TrimSpace(state)),
			}
			if query.State != "" && !query.State.Valid() {
				return exitError(exitUsage, fmt.Errorf("invalid grant state %q", state))
			}
			result, err := service.ListGrants(cmd.Context(), opts.repoAddr, query)
			if err != nil {
				return err
			}
			if err := requireTeamPolicyReadEvidence(result.ReadEvidence, opts.allowIncomplete); err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), struct {
					Schema string `json:"schema"`
					teampolicy.GrantListResult
				}{"manifest.grant-list.v1", result})
			}
			return writeTeamPolicyEvidenceHeader(cmd, result.ReadEvidence, func() error {
				for _, item := range result.Grants {
					roles := make([]string, 0, len(item.Roles))
					for _, role := range item.Roles {
						roles = append(roles, string(role))
					}
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "grant\t%s\t%s\t%s\t%s\t%d\t%s\n",
						item.Team, item.Principal, item.State, strings.Join(roles, ","), item.DelegationDepth, item.GrantID); err != nil {
						return err
					}
				}
				for _, item := range result.Security {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "rotation\t%s\t%d\t%s\t%t\t%s\n",
						item.Team, item.Epoch, item.EpochRotationEventID, item.RotationRequired, item.Completeness); err != nil {
						return err
					}
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Team coordinate")
	cmd.Flags().StringVar(&principal, "principal", "", "Principal public key")
	cmd.Flags().StringVar(&delegatedKey, "delegated-key", "", "Delegated device key")
	cmd.Flags().StringVar(&state, "state", "", "Exact grant state: active or revoked")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newGrantCheckCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var signer, team, project, method, workerIdentity, reviewerIdentity, grantRef string
	var at int64
	cmd := &cobra.Command{
		Use: "check", Short: "Resolve effective permission for one signer from the local active index", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(signer) == "" {
				return exitError(exitUsage, fmt.Errorf("--signer is required"))
			}
			store, service, err := openTeamPolicyIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			instant := at
			if instant <= 0 {
				instant = time.Now().UTC().Unix()
			}
			result, err := service.Check(cmd.Context(), teampolicy.PermissionRequest{
				Repository: opts.repoAddr, Signer: strings.ToLower(strings.TrimSpace(signer)), CommandAt: instant,
				// `grant check` predicts a live dispatch, so it asks the live
				// question: a --at outside the skew window is refused for skew
				// exactly as the command it is predicting would be.
				Check: teampolicy.AuthorityCheckDispatchLive,
				Team:  strings.TrimSpace(team), Project: strings.TrimSpace(project), Method: strings.TrimSpace(method),
				WorkerIdentity: strings.TrimSpace(workerIdentity), ReviewerIdentity: strings.TrimSpace(reviewerIdentity),
				GrantReference: strings.TrimSpace(grantRef),
			}, teampolicy.ResolverOptions{})
			if err != nil {
				return err
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), struct {
					Schema string `json:"schema"`
					teampolicy.GrantCheckResult
				}{"manifest.grant-check.v1", result}); err != nil {
					return err
				}
			} else {
				roles := make([]string, 0, len(result.Decision.EffectiveRoles))
				for _, role := range result.Decision.EffectiveRoles {
					roles = append(roles, string(role))
				}
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "grant\tcheck\t%s\t%s\t%s\t%s\t%s\n",
					result.Decision.Resolution, result.Decision.Team, result.Decision.RootPrincipal,
					strings.Join(roles, ","), result.Decision.Reason); err != nil {
					return err
				}
			}
			switch result.Decision.Resolution {
			case indexstore.AuthorizationAllowed:
				return nil
			case indexstore.AuthorizationDenied:
				return exitError(exitRejected, fmt.Errorf("permission denied: %s", result.Decision.Detail))
			default:
				if opts.allowIncomplete {
					return nil
				}
				return exitError(exitIncomplete, fmt.Errorf("permission is unresolved: %s", result.Decision.Detail))
			}
		},
	}
	cmd.Flags().StringVar(&signer, "signer", "", "Public key whose effective permission is resolved")
	cmd.Flags().StringVar(&team, "team", "", "Team coordinate")
	cmd.Flags().StringVar(&project, "project", "", "Project entity coordinate")
	cmd.Flags().StringVar(&method, "method", "", "Canonical registry method name")
	cmd.Flags().StringVar(&workerIdentity, "worker-identity", "", "Worker identity asserted by the command")
	cmd.Flags().StringVar(&reviewerIdentity, "reviewer-identity", "", "Reviewer identity asserted by the command")
	cmd.Flags().StringVar(&grantRef, "grant", "", "Grant event ID the signer claims")
	cmd.Flags().Int64Var(&at, "at", 0, "Command instant in Unix seconds; defaults to now")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}
