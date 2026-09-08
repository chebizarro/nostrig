// Package identityadapter is the seam between the identity daemon and the
// ContextVM coordinator: it turns a decision the daemon has made into signed
// events, wraps them for transport, and reports back what the projection
// actually says.
//
// It used to live in cmd/manifest, which is package main. That had one concrete
// consequence: the enterprise identity acceptance journey could not import the
// adapters the shipped binary runs, so it supplied its own, and the two were
// held together by a test that parsed both files and compared the Build* calls
// each one made. A source-level comparison cannot see a wrong parent, a missing
// signature, or a rotation built against a stale epoch -- only that a function
// with the right name was called somewhere.
//
// Moving the adapters here makes the journey drive the shipped code. The daemon
// owns the decisions, this package owns their construction, and only the last
// step -- putting a wrapped command on a relay and waiting for the answer -- is
// a seam, because a hermetic journey has no relay. Everything above it, up to
// and including the gift-wrapped ContextVM envelope, is the code cmd/manifest
// runs.
package identityadapter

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

// Transport publishes one prepared ContextVM artifact and reports the
// coordinator's answer.
//
// This is the only part of the adapter a caller may replace, and it is a seam
// for a specific reason: it is the single step that requires a live relay. The
// signed events, their parents, the epoch they commit to, and the NIP-59
// envelope around them are all built above this line and are therefore the same
// whether the caller is the shipped daemon or a hermetic journey.
type Transport interface {
	Execute(ctx context.Context, request cliapp.MutationRequest, prepared cliapp.PreparedMutation, signer nip34.Signer) (cliapp.MutationResult, error)
}

// RelayTransport is the shipped transport: publish the gift wrap to the
// configured relays and wait for the correlated response.
type RelayTransport struct{ Runtime *cliapp.Runtime }

func (t RelayTransport) Execute(ctx context.Context, request cliapp.MutationRequest, prepared cliapp.PreparedMutation, signer nip34.Signer) (cliapp.MutationResult, error) {
	return t.Runtime.ExecutePreparedMutation(ctx, request, prepared, signer)
}

// Config is the wiring both identity adapters share.
type Config struct {
	// Signer is the identity authority, reached through NIP-46 in production.
	// The adapters never hold key material of their own.
	Signer nip34.Signer
	// Runtime prepares transport: it signs and NIP-59 wraps, and opens no
	// connection. Publication happens through Transport.
	Runtime   *cliapp.Runtime
	Transport Transport
	Recipient string
	Relays    []string
	Timeout   time.Duration
	// Now defaults to the wall clock. It exists so a journey can build events
	// at the same instants its projected state was built at; a wall-clock
	// event in a fixture dated years earlier is refused for skew by the very
	// resolver the journey is asserting against.
	Now func() time.Time
}

func (c Config) now() time.Time {
	if c.Now == nil {
		return time.Now().UTC()
	}
	return c.Now().UTC()
}

func (c Config) transport() Transport {
	if c.Transport != nil {
		return c.Transport
	}
	return RelayTransport{Runtime: c.Runtime}
}

// publish restores the journaled artifact, republishes exactly those bytes, and
// reads the coordinator's operation ID back out of the acknowledgement.
//
// Restoring rather than rebuilding is the whole point of the journal: a daemon
// that re-signed after a crash would be issuing a second authorization for work
// that may already have landed.
func (c Config) restore(artifact identitydaemon.Artifact) (cliapp.PreparedMutation, error) {
	return cliapp.RestorePreparedMutation(artifact.InnerEventJSON, artifact.GiftWrapEventJSON,
		artifact.RequestEventID, artifact.PublishedEventID, artifact.Recipient, artifact.CorrelationID)
}

func (c Config) publish(ctx context.Context, operation string, prepared cliapp.PreparedMutation) (identitydaemon.PublishResult, error) {
	result, err := c.transport().Execute(ctx, cliapp.MutationRequest{
		CLIOperation: operation, Recipient: c.Recipient, Relays: c.Relays, Timeout: c.Timeout,
	}, prepared, c.Signer)
	var payload struct {
		OperationID string `json:"operation_id"`
	}
	_ = json.Unmarshal(result.Result, &payload)
	return identitydaemon.PublishResult{Acknowledged: result.Acknowledged, AckEventID: result.ResponseEventID, OperationID: payload.OperationID}, err
}

// prepareArtifact wraps one built command for ContextVM transport.
func (c Config) prepareArtifact(ctx context.Context, operation string, command *gonostr.Event, evidenceIDs []string) (identitydaemon.Artifact, error) {
	prepared, err := c.Runtime.PrepareSignedMutationTransport(ctx, cliapp.MutationRequest{
		CLIOperation: operation, Recipient: c.Recipient, EvidenceIDs: evidenceIDs,
	}, command, c.Signer)
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	return identitydaemon.Artifact{
		Operation: operation, InnerEventJSON: prepared.InnerEventJSON(), GiftWrapEventJSON: prepared.GiftWrapEventJSON(),
		RequestEventID: prepared.RequestEventID(), PublishedEventID: prepared.PublishedEventID(),
		Recipient: prepared.Recipient(), CorrelationID: prepared.CorrelationID(),
	}, nil
}

// --- identity bindings ------------------------------------------------------

// BindingPublisher signs an identity binding through the authority seam and
// submits it to the coordinator.
type BindingPublisher struct {
	config     Config
	index      indexstore.Store
	generation string
}

var _ identitydaemon.Publisher = (*BindingPublisher)(nil)

// NewBindingPublisher builds the publisher the identity daemon drives.
//
// generation is the index generation the daemon started against, because a
// binding that materialized under a superseded generation is not one the
// coordinator would read.
func NewBindingPublisher(config Config, index indexstore.Store, generation string) *BindingPublisher {
	return &BindingPublisher{config: config, index: index, generation: generation}
}

func (p *BindingPublisher) Prepare(ctx context.Context, binding protocol.IdentityBindingV1) (identitydaemon.Artifact, error) {
	event, err := nip34.BuildIdentityBindingEntityEvent(binding, p.config.now())
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	if err = cliapp.SignSecurityEvent(ctx, p.config.Signer, event); err != nil {
		return identitydaemon.Artifact{}, err
	}
	command, err := cliapp.BuildMutationCommand("identity-bind", p.config.Recipient,
		map[string]any{"repo_addr": binding.Repository, "identity_binding_event": event}, p.config.now())
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	return p.config.prepareArtifact(ctx, "identity-bind", command, nil)
}

func (p *BindingPublisher) Publish(ctx context.Context, artifact identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	prepared, err := p.config.restore(artifact)
	if err != nil {
		return identitydaemon.PublishResult{}, err
	}
	return p.config.publish(ctx, "identity-bind", prepared)
}

// Materialized asks the projection, never the publisher's own memory: the
// binding counts as real when the record the coordinator would read carries the
// bound action and the proven key.
func (p *BindingPublisher) Materialized(ctx context.Context, binding protocol.IdentityBindingV1, _ string) (bool, error) {
	var record indexstore.IdentityBindingRecord
	var found bool
	err := p.index.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.IdentityBinding(ctx, indexstore.IdentityBindingKey{
			Repository: binding.Repository, SubjectHash: binding.SubjectHash,
		}, p.generation)
		return e
	})
	return found && record.Binding.PubKey == binding.PubKey && record.Binding.Action == protocol.IdentityBindingBind, err
}

// BindingResolver reads a projected identity binding for the SCIM service.
//
// It refuses anything short of complete evidence under the active generation,
// an issuer other than the one asked for, or a subject that has been unbound.
// Each of those would otherwise let a grant be issued to a key the signed state
// does not currently bind.
type BindingResolver struct {
	Store      indexstore.Store
	Repository string
}

var _ identitydaemon.SCIMBindingResolver = BindingResolver{}

func (r BindingResolver) ResolveBinding(ctx context.Context, issuer, hash string) (string, bool, error) {
	var record indexstore.IdentityBindingRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, active, err := tx.ActiveGeneration(ctx, r.Repository)
		if err != nil {
			return err
		}
		if !active {
			return errors.New("identity binding projection has no active generation")
		}
		record, found, err = tx.IdentityBinding(ctx, indexstore.IdentityBindingKey{Repository: r.Repository, SubjectHash: hash}, generation)
		return err
	})
	if err != nil || !found || record.Completeness != indexstore.CompletenessComplete ||
		record.Binding.Issuer != issuer || record.Binding.Action == protocol.IdentityBindingUnbind {
		return "", false, err
	}
	return record.Binding.PubKey, true, nil
}

// --- SCIM provisioning ------------------------------------------------------

// SCIMProvisioner turns a daemon-decided SCIM change into signed security
// operations: the grant or revocation itself, and for a private team the epoch
// rotation and sealed deliveries that membership change requires.
type SCIMProvisioner struct {
	config                            Config
	store                             indexstore.Store
	repository, policy, policyEventID string
}

var _ identitydaemon.SCIMProvisioner = (*SCIMProvisioner)(nil)

func NewSCIMProvisioner(config Config, store indexstore.Store, repository, policy, policyEventID string) *SCIMProvisioner {
	return &SCIMProvisioner{config: config, store: store, repository: repository, policy: policy, policyEventID: policyEventID}
}

func (p *SCIMProvisioner) Prepare(ctx context.Context, change identitydaemon.SCIMChange) (identitydaemon.SCIMPrepared, error) {
	service := teampolicy.ReadService{Store: p.store, Repository: p.repository}
	evidence, err := cliapp.LoadSecurityEvidence(ctx, service, p.repository, change.Team, false)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	workflow := cliapp.SecurityWorkflow{Team: change.Team, Policy: p.policy, PolicyEventID: p.policyEventID}
	at := p.config.now()
	parents := evidence.SecurityParents()
	var primary *gonostr.Event
	operation := "grant-issue"
	var plan *cliapp.RotationPlan
	if change.Kind == identitydaemon.SCIMGrantIssue {
		for _, grant := range evidence.Grants {
			if grant.Principal == change.Principal && grant.State == protocol.RoleGrantActive {
				return identitydaemon.SCIMPrepared{}, errors.New("an active non-SCIM grant already occupies this team principal")
			}
		}
		primary, err = nip34.BuildSecurityOperationEvent(workflow.Request(protocol.SecurityGrantOperationV1{Schema: protocol.SchemaSecurityGrantV1, Team: change.Team, Principal: change.Principal, Roles: change.Roles, RepositoryScopes: change.RepositoryScopes, ProjectScopes: change.ProjectScopes, MethodScopes: change.MethodScopes}, parents...), at)
		if err == nil {
			err = cliapp.SignSecurityEvent(ctx, p.config.Signer, primary)
		}
		if err == nil && evidence.TeamFound && evidence.Team.Team.Visibility == protocol.VisibilityPrivate {
			plan, err = workflow.BuildRotation(ctx, p.config.Signer, evidence, cliapp.RecipientDelta{AddPrincipal: change.Principal}, at, []string{primary.ID.Hex()})
		}
	} else {
		operation = "grant-revoke"
		parents = indexstore.SortedUniqueStrings(append(parents, change.GrantID))
		primary, err = nip34.BuildSecurityOperationEvent(workflow.Request(protocol.SecurityRevokeOperationV1{Schema: protocol.SchemaSecurityRevokeV1, Team: change.Team, GrantID: change.GrantID, Reason: "SCIM deprovision"}, parents...), at)
		if err == nil {
			err = cliapp.SignSecurityEvent(ctx, p.config.Signer, primary)
		}
		if err == nil && evidence.TeamFound && evidence.Team.Team.Visibility == protocol.VisibilityPrivate {
			plan, err = workflow.BuildRotation(ctx, p.config.Signer, evidence, cliapp.RecipientDelta{RemovePrincipal: change.Principal}, at, []string{primary.ID.Hex()})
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
		params["rotation_event"] = plan.Rotation
		params["distribution_events"] = plan.Deliveries
		public = append(public, plan.Rotation)
		public = append(public, plan.Deliveries...)
		target.RotationEventID = plan.Rotation.ID.Hex()
	}
	command, err := cliapp.BuildMutationCommand(operation, p.config.Recipient, params, at)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	artifact, err := p.config.prepareArtifact(ctx, operation, command, cliapp.SignedEventIDs(public...))
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	return identitydaemon.SCIMPrepared{Artifact: artifact, Target: target}, nil
}

func (p *SCIMProvisioner) Publish(ctx context.Context, artifact identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	prepared, err := p.config.restore(artifact)
	if err != nil {
		return identitydaemon.PublishResult{}, err
	}
	if artifact.Operation != "grant-issue" && artifact.Operation != "grant-revoke" {
		return identitydaemon.PublishResult{}, errors.New("stored SCIM artifact operation is invalid")
	}
	return p.config.publish(ctx, artifact.Operation, prepared)
}

// Materialized asks the projection whether the grant this target names is in
// the state the coordinator would authorize against, and -- when the operation
// carried a rotation -- whether the team's epoch actually advanced to it.
func (p *SCIMProvisioner) Materialized(ctx context.Context, target identitydaemon.SCIMTarget) (bool, error) {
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
