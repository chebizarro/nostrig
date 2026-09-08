package cliapp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// The construction of signed security operations, extracted from cmd/manifest.
//
// It lived in package main, which meant the only code that could exercise it was
// cmd/manifest's own tests: the identity acceptance journey had to build its own
// equivalent events and compare the two by parsing source. Two implementations
// that agree because a test says they agree is exactly the arrangement that
// stops being true quietly.
//
// Nothing here renders, parses a flag, or chooses an exit code. Errors carry a
// classified kind, and the native command's exit table maps them onto the same
// numeric codes the inline versions returned.

// SecurityEvidence is the indexed state a signing command must read before it
// can build correct parents, epochs, and recipient sets.
type SecurityEvidence struct {
	Repository string
	Team       teampolicy.PublishedTeam
	TeamFound  bool
	Security   teampolicy.TeamSecurityState
	Grants     []teampolicy.PublishedGrant
	Evidence   teampolicy.ReadEvidence
}

// LoadSecurityEvidence reads the team, its security state, and its grants.
//
// Unless the caller allows incomplete evidence, anything short of complete
// evidence, or a forked epoch, is refused: signing against either would produce
// an operation the reducer has to hold as unresolved.
func LoadSecurityEvidence(ctx context.Context, service teampolicy.ReadService, repository, team string, allowIncomplete bool) (SecurityEvidence, error) {
	out := SecurityEvidence{Repository: repository}
	teamResult, err := service.GetTeam(ctx, repository, team)
	if err != nil {
		return out, err
	}
	out.Team, out.TeamFound, out.Evidence = teamResult.Team, teamResult.Found, teamResult.ReadEvidence
	if teamResult.Security != nil {
		out.Security = *teamResult.Security
	}
	grants, err := service.ListGrants(ctx, repository, indexstore.RoleGrantQuery{Repository: repository, Team: team})
	if err != nil {
		return out, err
	}
	out.Grants = grants.Grants
	if !allowIncomplete {
		if out.Evidence.Completeness != indexstore.CompletenessComplete {
			return out, Incomplete("team_policy_evidence_incomplete",
				"reindex the repository or pass --allow-incomplete to read partial evidence",
				fmt.Errorf("team policy evidence is %s: %s", out.Evidence.Completeness, out.Evidence.Reason))
		}
		if len(out.Security.EpochForkHeads) > 1 {
			return out, Conflict(ReasonTeamKeyEpochForked,
				fmt.Errorf("team key epoch is forked; resolve it before signing"))
		}
	}
	return out, nil
}

// SecurityParents returns the causal parents a new security operation must
// name: the team's current security frontier. Signing against a stale frontier
// would create a branch the reducer then has to hold as unresolved.
func (e SecurityEvidence) SecurityParents() []string {
	parents := append([]string(nil), e.Security.Frontier...)
	sort.Strings(parents)
	return parents
}

// RecipientDelta describes how one operation changes the authorized key set.
type RecipientDelta struct {
	AddPrincipal    string
	AddDelegatedKey string
	RemovePrincipal string
}

// PlannedRecipients derives the recipient set the next epoch must commit to.
//
// It mirrors the reducer's rule over indexed grants plus this command's own
// change. If it were ever wrong, the reducer would refuse the rotation for a
// recipient-digest mismatch rather than distributing to the wrong set.
func (e SecurityEvidence) PlannedRecipients(delta RecipientDelta, at int64) []string {
	keys := []string{}
	for _, grant := range e.Grants {
		if grant.State != protocol.RoleGrantActive || grant.Principal == delta.RemovePrincipal {
			continue
		}
		if grant.ExpiresAt != nil && *grant.ExpiresAt <= at {
			continue
		}
		keys = append(keys, grant.Principal)
		if grant.DelegatedKey != "" && grant.ExpiresAt != nil && *grant.ExpiresAt > at {
			keys = append(keys, grant.DelegatedKey)
		}
	}
	if delta.AddPrincipal != "" {
		keys = append(keys, delta.AddPrincipal)
	}
	if delta.AddDelegatedKey != "" {
		keys = append(keys, delta.AddDelegatedKey)
	}
	return indexstore.SortedUniqueStrings(keys)
}

// SecurityWorkflow is the shared plumbing every signing security command uses:
// the team it operates on and the exact policy revision it commits against.
type SecurityWorkflow struct {
	Team          string
	Policy        string
	PolicyEventID string
}

// Request builds one security operation request against this workflow's policy
// revision, with parents in a stable order.
func (w SecurityWorkflow) Request(payload protocol.SecurityOperationPayload, parents ...string) nip34.SecurityOperationRequest {
	sorted := append([]string(nil), parents...)
	sort.Strings(sorted)
	return nip34.SecurityOperationRequest{
		Policy: strings.TrimSpace(w.Policy), PolicyEventID: strings.TrimSpace(w.PolicyEventID),
		Team: w.Team, Parents: sorted, Payload: payload,
	}
}

// RotationPlan is the private-team half of a membership change: a rotation
// committing the new recipient set plus one encrypted delivery per recipient.
type RotationPlan struct {
	Rotation   *gonostr.Event
	Deliveries []*gonostr.Event
	Epoch      uint64
	Recipients int
}

// BuildRotation generates the epoch key transiently, commits to the recipient
// set, and encrypts one delivery per recipient. The key exists only inside this
// function: it is never placed in params, output, or an error.
func (w SecurityWorkflow) BuildRotation(ctx context.Context, signer nip34.Signer, evidence SecurityEvidence, delta RecipientDelta, at time.Time, primaryParents []string) (*RotationPlan, error) {
	recipients := evidence.PlannedRecipients(delta, at.Unix())
	if len(recipients) == 0 {
		return nil, Usage(ReasonRotationWithoutRecipients, fmt.Errorf("a private team rotation requires at least one authorized recipient"))
	}
	epoch := evidence.Security.Epoch + 1
	// The rotation extends the epoch it succeeds, so the previous rotation is a
	// causal parent as well as a named predecessor.
	causal := append([]string(nil), primaryParents...)
	if evidence.Security.EpochRotationEventID != "" {
		causal = append(causal, evidence.Security.EpochRotationEventID)
	}
	primaryParents = indexstore.SortedUniqueStrings(causal)
	rotationEvent, err := nip34.BuildSecurityOperationEvent(w.Request(protocol.TeamKeyRotationV1{
		Schema: protocol.SchemaTeamKeyRotationV1, Team: w.Team, Epoch: epoch,
		PreviousRotationEventID: evidence.Security.EpochRotationEventID,
		Reason:                  protocol.RotationMembershipChange,
		RecipientDigest:         protocol.TeamKeyRecipientDigest(epoch, recipients),
		RecipientCount:          uint32(len(recipients)),
	}, primaryParents...), at)
	if err != nil {
		return nil, Usage("rotation_event_invalid", err)
	}
	if err := SignSecurityEvent(ctx, signer, rotationEvent); err != nil {
		return nil, err
	}
	encryptor, ok := signer.(nip34.NIP44Encryptor)
	if !ok {
		// A bunker without NIP-44 cannot distribute an epoch key. Saying so
		// names the missing capability instead of silently falling back to a
		// local key, which would move custody without the operator knowing.
		return nil, Rejected("signer_without_nip44", fmt.Errorf("configured signer does not support NIP-44 encryption; epoch distribution requires it"))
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
		At: at, NotAfter: at.Add(nip34.DefaultTeamKeyDistributionNotAfter),
	})
	if err != nil {
		return nil, Internal(ReasonEpochDistributionFailed, err)
	}
	plan := &RotationPlan{Rotation: rotationEvent, Epoch: epoch, Recipients: len(recipients)}
	for _, item := range delivery.Deliveries {
		plan.Deliveries = append(plan.Deliveries, item.GiftWrap)
	}
	return plan, nil
}

// SignedEventIDs returns the submitted evidence IDs in a stable order.
func SignedEventIDs(events ...*gonostr.Event) []string {
	ids := []string{}
	for _, event := range events {
		if event != nil {
			ids = append(ids, event.ID.Hex())
		}
	}
	return ids
}

// SignSecurityEvent signs through the caller's signer and refuses an event the
// signer left without a valid NIP-01 identity.
func SignSecurityEvent(ctx context.Context, signer nip34.Signer, event *gonostr.Event) error {
	if err := signer.SignEvent(ctx, event); err != nil {
		return err
	}
	if event.ID == gonostr.ZeroID {
		return errors.New("signer did not produce a valid event identity")
	}
	return nil
}
