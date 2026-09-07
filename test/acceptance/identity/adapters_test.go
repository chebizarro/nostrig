package identity

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// The adapters between the daemon and the coordinator.
//
// They stand in for the ones in cmd/manifest, which are in package main and
// cannot be imported. What they are NOT is a second copy of the daemon's
// decision logic: the daemon here is the real one, and these only build and
// publish the signed events it asks for, with the same nip34 builders and the
// same protocol payloads the shipped adapters use.
//
// The difference that matters, and the reason this journey exists: `Publish`
// here puts the event through the REAL indexer, and `Materialized` reads the
// REAL projection back. The unit tier's equivalents return a boolean the test
// set by hand.

// bindingPublisher signs an identity binding through the NIP-46 authority seam
// and indexes it.
type bindingPublisher struct {
	f         *fixture
	published []identitydaemon.Artifact
	// publishRefusesUntil lets a test hold an artifact in the journal so a
	// restart has something to resume.
	stall bool
}

func (p *bindingPublisher) Prepare(ctx context.Context, binding protocol.IdentityBindingV1) (identitydaemon.Artifact, error) {
	event, err := nip34.BuildIdentityBindingEntityEvent(binding, p.f.at.Add(10*time.Second))
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	// The authority signs, and only through the seam. The daemon has no key.
	if err = p.f.authority.SignEvent(ctx, event); err != nil {
		return identitydaemon.Artifact{}, err
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	return identitydaemon.Artifact{
		Operation: "identity/bind", InnerEventJSON: raw, GiftWrapEventJSON: append([]byte(nil), raw...),
		RequestEventID: event.ID.Hex(), PublishedEventID: event.ID.Hex(),
		Recipient: event.PubKey.Hex(), CorrelationID: event.ID.Hex(),
	}, nil
}

func (p *bindingPublisher) Publish(_ context.Context, artifact identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	// The bytes are copied before retention so a later assertion compares what
	// was actually sent rather than a slice somebody reused.
	stored := artifact
	stored.InnerEventJSON = append([]byte(nil), artifact.InnerEventJSON...)
	stored.GiftWrapEventJSON = append([]byte(nil), artifact.GiftWrapEventJSON...)
	p.published = append(p.published, stored)
	if p.stall {
		return identitydaemon.PublishResult{}, errors.New("relay unreachable")
	}
	var event gonostr.Event
	if err := json.Unmarshal(artifact.InnerEventJSON, &event); err != nil {
		return identitydaemon.PublishResult{}, err
	}
	p.f.ingest(&event)
	return identitydaemon.PublishResult{Acknowledged: true, AckEventID: artifact.PublishedEventID, OperationID: artifact.CorrelationID}, nil
}

// Materialized asks the PROJECTION, never a flag. This is the whole difference
// between this journey and the unit tier.
func (p *bindingPublisher) Materialized(ctx context.Context, binding protocol.IdentityBindingV1, _ string) (bool, error) {
	pub, found, err := bindingResolver{f: p.f}.ResolveBinding(ctx, binding.Issuer, binding.SubjectHash)
	return found && pub == binding.PubKey, err
}

// bindingResolver reads the projected identity binding exactly as the shipped
// manifestSCIMBindingResolver does: active generation, complete evidence,
// matching issuer, and not unbound.
type bindingResolver struct{ f *fixture }

func (r bindingResolver) ResolveBinding(ctx context.Context, issuer, hash string) (string, bool, error) {
	var record indexstore.IdentityBindingRecord
	var found bool
	err := r.f.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, active, err := tx.ActiveGeneration(ctx, r.f.repository)
		if err != nil {
			return err
		}
		if !active {
			return errors.New("identity binding projection has no active generation")
		}
		record, found, err = tx.IdentityBinding(ctx, indexstore.IdentityBindingKey{
			Repository: r.f.repository, SubjectHash: hash,
		}, generation)
		return err
	})
	if err != nil || !found ||
		record.Completeness != indexstore.CompletenessComplete ||
		record.Binding.Issuer != issuer ||
		record.Binding.Action == protocol.IdentityBindingUnbind {
		return "", false, err
	}
	return record.Binding.PubKey, true, nil
}

// scimProvisioner turns a daemon-decided SCIMChange into signed security
// operations and indexes them.
//
// The private-team rotation is built the way the shipped adapter builds it: the
// recipient set is DERIVED from the projection through
// teampolicy.RecipientsFromSnapshot, never chosen here. That is what makes the
// jfn exclusion assertion a property of signed state rather than of this test.
type scimProvisioner struct {
	f         *fixture
	changes   []identitydaemon.SCIMChange
	published []identitydaemon.Artifact
	stall     bool
}

// scimBundle is what one prepared SCIM step carries: the primary security
// operation, and for a private team the rotation plus one sealed delivery per
// derived recipient.
type scimBundle struct {
	Primary    json.RawMessage   `json:"primary"`
	Rotation   json.RawMessage   `json:"rotation,omitempty"`
	Deliveries []json.RawMessage `json:"deliveries,omitempty"`
}

func (p *scimProvisioner) Prepare(ctx context.Context, change identitydaemon.SCIMChange) (identitydaemon.SCIMPrepared, error) {
	p.changes = append(p.changes, change)
	snapshot := p.f.snapshot()
	at := p.f.at.Add(time.Duration(20+len(p.changes)) * time.Second)

	parents := securityParents(snapshot, p.f.team)
	var payload protocol.SecurityOperationPayload
	operation := "grant-issue"
	if change.Kind == identitydaemon.SCIMGrantIssue {
		payload = protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: change.Team, Principal: change.Principal,
			Roles: change.Roles, RepositoryScopes: change.RepositoryScopes,
			ProjectScopes: change.ProjectScopes, MethodScopes: change.MethodScopes,
		}
	} else {
		operation = "grant-revoke"
		parents = indexstore.SortedUniqueStrings(append(parents, change.GrantID))
		payload = protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: change.Team,
			GrantID: change.GrantID, Reason: "SCIM deprovision",
		}
	}
	primary, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: p.f.policy, PolicyEventID: acceptancePolicyEventID, Team: change.Team,
		Parents: parents, Payload: payload,
	}, at)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	if err = p.f.authority.SignEvent(ctx, primary); err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	primaryJSON, err := json.Marshal(primary)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	bundle := scimBundle{Primary: primaryJSON}
	target := identitydaemon.SCIMTarget{
		Kind: change.Kind, Team: change.Team, Principal: change.Principal, GrantID: change.GrantID,
	}
	if change.Kind == identitydaemon.SCIMGrantIssue {
		target.GrantID = primary.ID.Hex()
	}

	// A private team rotates its epoch on every membership change. The recipient
	// set is derived from the projection PLUS the delta this operation makes,
	// because the operation is not indexed yet.
	if teamIsPrivate(snapshot, p.f.team) {
		rotation, deliveries, rotationID, err := p.buildRotation(ctx, snapshot, change, at, primary.ID.Hex())
		if err != nil {
			return identitydaemon.SCIMPrepared{}, err
		}
		bundle.Rotation, bundle.Deliveries = rotation, deliveries
		target.RotationEventID = rotationID
	}
	body, err := json.Marshal(bundle)
	if err != nil {
		return identitydaemon.SCIMPrepared{}, err
	}
	return identitydaemon.SCIMPrepared{
		Artifact: identitydaemon.Artifact{
			Operation: operation, InnerEventJSON: body, GiftWrapEventJSON: append([]byte(nil), body...),
			RequestEventID: primary.ID.Hex(), PublishedEventID: primary.ID.Hex(),
			Recipient: primary.PubKey.Hex(), CorrelationID: primary.ID.Hex(),
		},
		Target: target,
	}, nil
}

func (p *scimProvisioner) buildRotation(ctx context.Context, snapshot indexstore.TeamPolicySnapshot, change identitydaemon.SCIMChange, at time.Time, primaryID string) (json.RawMessage, []json.RawMessage, string, error) {
	epoch := currentEpoch(snapshot, p.f.team) + 1
	// RecipientsFromSnapshot is the production derivation. The delta is applied
	// to its answer rather than replacing it, so the set still comes from signed
	// state for everybody except the principal this very operation changes.
	derived := teampolicy.RecipientsFromSnapshot(snapshot, p.f.team, epoch, at.Add(24*time.Hour).Unix())
	recipients := map[string]bool{}
	for _, recipient := range derived.Recipients {
		recipients[recipient] = true
	}
	if change.Kind == identitydaemon.SCIMGrantIssue {
		recipients[change.Principal] = true
	} else {
		delete(recipients, change.Principal)
	}
	ordered := make([]string, 0, len(recipients))
	for recipient := range recipients {
		ordered = append(ordered, recipient)
	}
	sort.Strings(ordered)
	if len(ordered) == 0 {
		return nil, nil, "", errors.New("a private team rotation requires at least one authorized recipient")
	}
	p.f.grantRotationSeen = ordered

	previous := currentRotationEventID(snapshot, p.f.team)
	parents := indexstore.SortedUniqueStrings(append([]string{primaryID}, previous))
	rotation, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: p.f.policy, PolicyEventID: acceptancePolicyEventID, Team: p.f.team, Parents: parents,
		Payload: protocol.TeamKeyRotationV1{
			Schema: protocol.SchemaTeamKeyRotationV1, Team: p.f.team, Epoch: epoch,
			PreviousRotationEventID: previous, Reason: protocol.RotationMembershipChange,
			RecipientDigest: protocol.TeamKeyRecipientDigest(epoch, ordered),
			RecipientCount:  uint32(len(ordered)),
		},
	}, at.Add(time.Second))
	if err != nil {
		return nil, nil, "", err
	}
	if err = p.f.authority.SignEvent(ctx, rotation); err != nil {
		return nil, nil, "", err
	}
	distributor, err := nip34.NewTeamKeyDistributor(p.f.authoritySigner)
	if err != nil {
		return nil, nil, "", err
	}
	key, err := nip34.GenerateTeamEpochKey()
	if err != nil {
		return nil, nil, "", err
	}
	result, err := distributor.Distribute(ctx, nip34.TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: ordered, Key: key,
		At: at.Add(2 * time.Second), NotAfter: at.Add(time.Hour),
	})
	if err != nil {
		return nil, nil, "", err
	}
	p.f.recordEpoch(epoch, key, result.Deliveries)
	rotationJSON, err := json.Marshal(rotation)
	if err != nil {
		return nil, nil, "", err
	}
	deliveries := make([]json.RawMessage, 0, len(result.Deliveries))
	for _, delivery := range result.Deliveries {
		raw, err := json.Marshal(delivery.GiftWrap)
		if err != nil {
			return nil, nil, "", err
		}
		deliveries = append(deliveries, raw)
	}
	return rotationJSON, deliveries, rotation.ID.Hex(), nil
}

func (p *scimProvisioner) Publish(_ context.Context, artifact identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	stored := artifact
	stored.InnerEventJSON = append([]byte(nil), artifact.InnerEventJSON...)
	stored.GiftWrapEventJSON = append([]byte(nil), artifact.GiftWrapEventJSON...)
	p.published = append(p.published, stored)
	if p.stall {
		return identitydaemon.PublishResult{}, errors.New("relay unreachable")
	}
	var bundle scimBundle
	if err := json.Unmarshal(artifact.InnerEventJSON, &bundle); err != nil {
		return identitydaemon.PublishResult{}, err
	}
	for _, raw := range append([]json.RawMessage{bundle.Primary}, bundle.Rotation) {
		if len(raw) == 0 {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			return identitydaemon.PublishResult{}, err
		}
		p.f.ingest(&event)
	}
	return identitydaemon.PublishResult{Acknowledged: true, AckEventID: artifact.PublishedEventID, OperationID: artifact.CorrelationID}, nil
}

// Materialized asks the projection whether the grant this target names actually
// exists in the state the coordinator authorizes against.
func (p *scimProvisioner) Materialized(_ context.Context, target identitydaemon.SCIMTarget) (bool, error) {
	record, found := p.f.grantForPrincipal(target.Principal)
	if target.Kind == identitydaemon.SCIMGrantIssue {
		return found && record.State == protocol.RoleGrantActive, nil
	}
	return !found || record.State != protocol.RoleGrantActive, nil
}

// --- projection readers -----------------------------------------------------

func securityParents(snapshot indexstore.TeamPolicySnapshot, team string) []string {
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == team {
			return indexstore.SortedUniqueStrings(append([]string(nil), record.Frontier...))
		}
	}
	return nil
}

func teamIsPrivate(snapshot indexstore.TeamPolicySnapshot, team string) bool {
	for _, record := range snapshot.Teams {
		if record.Key.Coordinate == team {
			return record.Team.Visibility == protocol.VisibilityPrivate
		}
	}
	return false
}

func currentEpoch(snapshot indexstore.TeamPolicySnapshot, team string) uint64 {
	var epoch uint64
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == team && record.Epoch > epoch {
			epoch = record.Epoch
		}
	}
	return epoch
}

func currentRotationEventID(snapshot indexstore.TeamPolicySnapshot, team string) string {
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == team {
			return record.EpochRotationEventID
		}
	}
	return ""
}
