package nostr

import (
	"encoding/json"
	"fmt"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// BuildOrganizationEntityEvent constructs an unsigned typed kind-30910
// organization entity. Signing is owned by the caller: organization and team
// snapshots are owner-authored, so the service must never author one.
func BuildOrganizationEntityEvent(payload protocol.OrganizationTeamV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildOrganizationEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build organization entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildTeamEntityEvent constructs an unsigned typed kind-30910 team entity.
func BuildTeamEntityEvent(payload protocol.OrganizationTeamV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildTeamEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build team entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// BuildRoleGrantSnapshotEvent constructs an unsigned typed kind-30910 role-grant
// snapshot. Only the coordination epoch authority may sign one.
func BuildRoleGrantSnapshotEvent(payload protocol.RoleGrantSnapshotV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildRoleGrantSnapshotEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build role grant snapshot entity: %w", err)
	}
	return BuildManifestCollaborationEntityEvent(entity, at)
}

// SecurityOperationRequest carries the envelope pins a typed security operation
// needs. The repository is derived from the team coordinate rather than passed
// in, so an operation can never pin a repository that does not anchor its team.
type SecurityOperationRequest struct {
	Policy        string
	PolicyEventID string
	Team          string
	Parents       []string
	Grant         string
	Payload       protocol.SecurityOperationPayload
}

// BuildSecurityOperationEvent constructs an unsigned, structurally valid
// kind-1900 security operation. Key distribution is refused here because it is
// an inner rumor that exists only inside NIP-59 delivery; publishing one would
// place an epoch-key envelope on a public relay.
func BuildSecurityOperationEvent(request SecurityOperationRequest, at time.Time) (*gonostr.Event, error) {
	if request.Payload == nil {
		return nil, fmt.Errorf("security operation payload is required")
	}
	if request.Payload.SecurityOperation() == protocol.OpSecurityKeyDistribute {
		return nil, fmt.Errorf("security/key-distribute is an inner rumor and must be built with BuildTeamKeyDistributionRumor")
	}
	return buildSecurityOperation(request, at)
}

// BuildTeamKeyDistributionRumor constructs the unsigned inner kind-1900
// key-distribution event delivered exclusively through NIP-59 gift wrap. The
// epoch key appears only as the payload's NIP-44 ciphertext.
func BuildTeamKeyDistributionRumor(request SecurityOperationRequest, at time.Time) (*gonostr.Event, error) {
	if request.Payload == nil {
		return nil, fmt.Errorf("security operation payload is required")
	}
	if request.Payload.SecurityOperation() != protocol.OpSecurityKeyDistribute {
		return nil, fmt.Errorf("key distribution rumor requires a %s payload", protocol.OpSecurityKeyDistribute)
	}
	return buildSecurityOperation(request, at)
}

func buildSecurityOperation(request SecurityOperationRequest, at time.Time) (*gonostr.Event, error) {
	if request.Payload.TeamCoordinate() != request.Team {
		return nil, fmt.Errorf("security operation payload team does not match the request team")
	}
	repository, err := protocol.TeamAnchorRepository(request.Team)
	if err != nil {
		return nil, fmt.Errorf("security operation team: %w", err)
	}
	value, err := json.Marshal(request.Payload)
	if err != nil {
		return nil, fmt.Errorf("encode security operation value: %w", err)
	}
	operation := protocol.Operation{
		Schema:        protocol.SchemaOperationV1,
		Domain:        protocol.DomainSecurity,
		Op:            request.Payload.SecurityOperation(),
		Repository:    repository,
		Targets:       []string{request.Team},
		Policy:        request.Policy,
		PolicyEventID: request.PolicyEventID,
		Parents:       request.Parents,
		Grant:         request.Grant,
		Value:         value,
	}
	return BuildManifestOperationEvent(operation, at)
}
