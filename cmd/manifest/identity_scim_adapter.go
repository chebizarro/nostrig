package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

type manifestSCIMBindingResolver struct {
	store      indexstore.Store
	repository string
}

func (r manifestSCIMBindingResolver) ResolveBinding(ctx context.Context, issuer, hash string) (string, bool, error) {
	var record indexstore.IdentityBindingRecord
	var found bool
	err := r.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, active, err := tx.ActiveGeneration(ctx, r.repository)
		if err != nil {
			return err
		}
		if !active {
			return errors.New("identity binding projection has no active generation")
		}
		record, found, err = tx.IdentityBinding(ctx, indexstore.IdentityBindingKey{Repository: r.repository, SubjectHash: hash}, generation)
		return err
	})
	if err != nil || !found || record.Completeness != indexstore.CompletenessComplete || record.Binding.Issuer != issuer || record.Binding.Action == protocol.IdentityBindingUnbind {
		return "", false, err
	}
	return record.Binding.PubKey, true, nil
}

type manifestSCIMProvisioner struct {
	signer                            nip34.Signer
	runtime                           *cliapp.Runtime
	recipient                         string
	relays                            []string
	timeout                           time.Duration
	store                             indexstore.Store
	repository, policy, policyEventID string
}

func (p *manifestSCIMProvisioner) Prepare(ctx context.Context, change identitydaemon.SCIMChange) (identitydaemon.SCIMPrepared, error) {
	service := teampolicy.ReadService{Store: p.store, Repository: p.repository}
	evidence, err := loadTeamPolicyEvidence(ctx, service, p.repository, change.Team, false)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	workflow := grantWorkflow{team: change.Team, policy: p.policy, policyEvID: p.policyEventID}
	at := time.Now().UTC()
	parents := evidence.securityParents()
	var primary *gonostr.Event
	operation := "grant-issue"
	var plan *rotationPlan
	if change.Kind == identitydaemon.SCIMGrantIssue {
		for _, grant := range evidence.grants {
			if grant.Principal == change.Principal && grant.State == protocol.RoleGrantActive {
				return identitydaemon.SCIMPrepared{}, errors.New("an active non-SCIM grant already occupies this team principal")
			}
		}
		primary, err = nip34.BuildSecurityOperationEvent(workflow.request(protocol.SecurityGrantOperationV1{Schema: protocol.SchemaSecurityGrantV1, Team: change.Team, Principal: change.Principal, Roles: change.Roles, RepositoryScopes: change.RepositoryScopes, ProjectScopes: change.ProjectScopes, MethodScopes: change.MethodScopes}, parents...), at)
		if err == nil {
			err = signTeamPolicyEvent(ctx, p.signer, primary)
		}
		if err == nil && evidence.teamFound && evidence.team.Team.Visibility == protocol.VisibilityPrivate {
			plan, err = workflow.buildRotation(ctx, p.signer, evidence, recipientDelta{addPrincipal: change.Principal}, at, []string{primary.ID.Hex()})
		}
	} else {
		operation = "grant-revoke"
		parents = indexstore.SortedUniqueStrings(append(parents, change.GrantID))
		primary, err = nip34.BuildSecurityOperationEvent(workflow.request(protocol.SecurityRevokeOperationV1{Schema: protocol.SchemaSecurityRevokeV1, Team: change.Team, GrantID: change.GrantID, Reason: "SCIM deprovision"}, parents...), at)
		if err == nil {
			err = signTeamPolicyEvent(ctx, p.signer, primary)
		}
		if err == nil && evidence.teamFound && evidence.team.Team.Visibility == protocol.VisibilityPrivate {
			plan, err = workflow.buildRotation(ctx, p.signer, evidence, recipientDelta{removePrincipal: change.Principal}, at, []string{primary.ID.Hex()})
		}
	}
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	params := map[string]any{"repo_addr": p.repository, "team": change.Team, "security_event": primary}
	public := []*gonostr.Event{primary}
	target := identitydaemon.SCIMTarget{Kind: change.Kind, Team: change.Team, Principal: change.Principal, GrantID: change.GrantID}
	if change.Kind == identitydaemon.SCIMGrantIssue {
		target.GrantID = primary.ID.Hex()
	}
	if plan != nil {
		params["rotation_event"] = plan.rotation
		params["distribution_events"] = plan.deliveries
		public = append(public, plan.rotation)
		public = append(public, plan.deliveries...)
		target.RotationEventID = plan.rotation.ID.Hex()
	}
	command, err := cliapp.BuildMutationCommand(operation, p.recipient, params, at)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	prepared, err := p.runtime.PrepareSignedMutationTransport(ctx, cliapp.MutationRequest{CLIOperation: operation, Recipient: p.recipient, EvidenceIDs: signedEventIDs(public...)}, command, p.signer)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	return identitydaemon.SCIMPrepared{Artifact: identitydaemon.Artifact{Operation: operation, InnerEventJSON: prepared.InnerEventJSON(), GiftWrapEventJSON: prepared.GiftWrapEventJSON(), RequestEventID: prepared.RequestEventID(), PublishedEventID: prepared.PublishedEventID(), Recipient: prepared.Recipient(), CorrelationID: prepared.CorrelationID()}, Target: target}, nil
}
func (p *manifestSCIMProvisioner) Publish(ctx context.Context, a identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	prepared, err := cliapp.RestorePreparedMutation(a.InnerEventJSON, a.GiftWrapEventJSON, a.RequestEventID, a.PublishedEventID, a.Recipient, a.CorrelationID)
	if err != nil {
		return identitydaemon.PublishResult{}, err
	}
	if a.Operation != "grant-issue" && a.Operation != "grant-revoke" {
		return identitydaemon.PublishResult{}, errors.New("stored SCIM artifact operation is invalid")
	}
	result, err := p.runtime.ExecutePreparedMutation(ctx, cliapp.MutationRequest{CLIOperation: a.Operation, Recipient: p.recipient, Relays: p.relays, Timeout: p.timeout}, prepared, p.signer)
	var payload struct {
		OperationID string `json:"operation_id"`
	}
	_ = json.Unmarshal(result.Result, &payload)
	return identitydaemon.PublishResult{Acknowledged: result.Acknowledged, AckEventID: result.ResponseEventID, OperationID: payload.OperationID}, err
}
func (p *manifestSCIMProvisioner) Materialized(ctx context.Context, target identitydaemon.SCIMTarget) (bool, error) {
	service := teampolicy.ReadService{Store: p.store, Repository: p.repository}
	result, err := service.ListGrants(ctx, p.repository, indexstore.RoleGrantQuery{Repository: p.repository, Team: target.Team})
	if err != nil {
		return false, err
	}
	found := false
	for _, grant := range result.Grants {
		if grant.GrantID == target.GrantID && grant.Principal == target.Principal {
			if target.Kind == identitydaemon.SCIMGrantIssue {
				found = grant.State == protocol.RoleGrantActive
			} else {
				found = grant.State == protocol.RoleGrantRevoked
			}
			break
		}
	}
	if !found {
		return false, nil
	}
	if target.RotationEventID != "" {
		team, err := service.GetTeam(ctx, p.repository, target.Team)
		if err != nil {
			return false, err
		}
		if team.Security == nil || team.Security.EpochRotationEventID != target.RotationEventID {
			return false, nil
		}
	}
	return true, nil
}
