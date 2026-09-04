package nostr

import (
	"context"
	"fmt"
	"strconv"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// BuildIntakeRequestEntityEvent constructs an unsigned typed kind-30910 intake
// request.
//
// The caller signs it, and the caller is the requester -- which is the whole
// reason this family exists. An outside contributor holds no grant and has no
// relationship with the coordination service, so their request has to be a
// self-contained signed artifact they can publish themselves. Nothing here
// consults an allowlist or a difficulty setting: whether the repository admits
// the submission is derived from owner-signed policy when it is read, and a
// submission that fails that test is quarantined rather than refused
// construction.
//
// The submitter is declared up front rather than discovered after signing.
// Whether a self-asserted requester is really the signer is a rule only the
// public key can settle, and finding out afterwards would mean discovering a
// misattributed request after spending a signature -- or, under proof of work,
// after spending the work.
func BuildIntakeRequestEntityEvent(payload protocol.IntakeRequestV1, submitter string, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildIntakeRequestEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build intake request entity: %w", err)
	}
	return BuildManifestCollaborationEntityEventAs(entity, submitter, at)
}

// BuildIntakeConfigurationEntityEvent constructs an unsigned typed kind-30910
// intake configuration. It must be signed by the repository owner; the owner is
// part of the repository coordinate, so a configuration signed by anybody else
// is refused structurally rather than by consulting an index.
func BuildIntakeConfigurationEntityEvent(payload protocol.IntakeConfigurationV1, at time.Time) (*gonostr.Event, error) {
	entity, err := protocol.BuildIntakeConfigurationEntity(payload)
	if err != nil {
		return nil, fmt.Errorf("build intake configuration entity: %w", err)
	}
	// The owner is not a parameter, because it is not a choice: a kind-30617
	// coordinate names its owner, so the only key that could validly sign this
	// configuration is already determined by the repository it configures.
	owner, err := protocol.RepositoryCoordinateOwner(payload.Repository)
	if err != nil {
		return nil, fmt.Errorf("intake configuration repository: %w", err)
	}
	return BuildManifestCollaborationEntityEventAs(entity, owner, at)
}

// BuildIntakeDecisionEvent constructs the unsigned kind-1900 operation for one
// triage decision. The caller signs and submits it; authorization is resolved
// from signed grants, never from having built the event.
func BuildIntakeDecisionEvent(op protocol.OperationName, decision protocol.IntakeDecisionV1, policy, policyEventID, grantEventID string, parents []string, at time.Time) (*gonostr.Event, error) {
	operation, err := protocol.BuildIntakeDecisionOperation(op, decision, policy, policyEventID, grantEventID, parents, at.UTC().Unix())
	if err != nil {
		return nil, fmt.Errorf("build intake decision operation: %w", err)
	}
	if op == protocol.OpTriageWithdraw {
		submitter, _, _, err := protocol.ParseIntakeRequestCoordinate(decision.Intake)
		if err != nil {
			return nil, fmt.Errorf("build intake withdrawal author: %w", err)
		}
		return buildManifestOperationEventAs(operation, submitter, at)
	}
	return BuildManifestOperationEvent(operation, at)
}

// GrindIntakeProofOfWork attaches a NIP-13 commitment to an unsigned event and
// grinds the nonce until the event ID carries at least targetBits leading zero
// bits.
//
// It grinds before signing, which is safe because the event ID commits to the
// serialized event and not to the signature. Nothing is signed, persisted, or
// published here, so a cancelled grind leaves no artifact behind at all -- the
// caller simply never got an event.
//
// The author's public key must already be set, and this is not a formality: the
// serialization the ID hashes includes the public key, so grinding against an
// empty one and signing afterwards would silently destroy every bit of work
// just earned. Refusing is the only outcome that cannot waste somebody's
// electricity and then quarantine their request for having no work.
//
// The committed target is written into the tag rather than inferred from the
// result. A commitment that merely reported the difficulty a miner happened to
// reach would let luck stand in for intent, and the admission evaluator would
// have nothing to compare against.
func GrindIntakeProofOfWork(ctx context.Context, event *gonostr.Event, targetBits int) (int, error) {
	if event == nil {
		return 0, fmt.Errorf("event is nil")
	}
	if targetBits <= 0 || targetBits > protocol.MaxIntakeDifficultyBits {
		return 0, fmt.Errorf("proof-of-work target must be 1..%d bits", protocol.MaxIntakeDifficultyBits)
	}
	if event.PubKey == gonostr.ZeroPK {
		return 0, fmt.Errorf("proof-of-work must be ground against the author's public key, which is not set")
	}
	if event.CreatedAt == 0 {
		return 0, fmt.Errorf("proof-of-work must be ground against the event's created_at, which is not set")
	}
	target := strconv.Itoa(targetBits)
	tags := make(gonostr.Tags, 0, len(event.Tags)+1)
	for _, tag := range event.Tags {
		if len(tag) >= 1 && tag[0] == protocol.TagNonce {
			continue
		}
		tags = append(tags, tag)
	}
	nonceIndex := len(tags)
	tags = append(tags, gonostr.Tag{protocol.TagNonce, "0", target})
	event.Tags = tags

	for nonce := uint64(0); ; nonce++ {
		if nonce%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		event.Tags[nonceIndex][1] = strconv.FormatUint(nonce, 10)
		id := event.GetID()
		observed, err := protocol.IntakeDifficultyBits(id.Hex())
		if err != nil {
			return 0, err
		}
		if observed >= targetBits {
			return observed, nil
		}
		if nonce == ^uint64(0) {
			return 0, fmt.Errorf("exhausted the nonce space without reaching %d bits", targetBits)
		}
	}
}
