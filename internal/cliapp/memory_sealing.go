package cliapp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/epochcustody"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// EpochCustodian is the narrow custody capability a sealing command needs.
//
// It is an interface here rather than the concrete *epochcustody.Custodian so
// that the sealing rules can be tested without a workspace, a signer, or a
// relay. The package is still imported, but only for its sentinel errors:
// classifying "stale" apart from "not held" is the difference between telling
// an operator to sync and telling it that it was never a member, and that
// distinction should not be re-derived from message text.
type EpochCustodian interface {
	// ResolveLatest returns the newest epoch key this workspace holds for a
	// team, and the epoch it belongs to, provided that epoch is not older than
	// currentEpoch -- the epoch the team's signed state commits to.
	ResolveLatest(ctx context.Context, team string, currentEpoch uint64) (nip34.TeamEpochKey, uint64, error)
}

// TeamEpochSource reports the epoch a team's signed state currently commits to.
//
// It is the half of the sealing decision custody cannot make. Custody knows
// what this workspace HOLDS; only the team-policy projection knows what the
// team HAS, and those two numbers diverge the moment somebody else rotates the
// key and this workspace has not synced.
type TeamEpochSource interface {
	CurrentTeamEpoch(ctx context.Context, repository, team string) (uint64, error)
}

// IndexedTeamEpochs answers from the local projection of signed team-policy
// events, which is the only authority a client has for the team's epoch short
// of re-reading every rotation from a relay.
//
// It reads through LoadSecurityEvidence rather than the store directly, so it
// inherits that function's two refusals: incomplete evidence is not treated as
// "epoch 0", and a forked epoch is refused outright rather than resolved by
// picking a head. Both would otherwise turn into a confidently wrong number,
// and a confidently wrong number here seals content under the wrong key.
type IndexedTeamEpochs struct {
	Service teampolicy.ReadService
	// AllowIncomplete carries the operator's explicit --allow-incomplete
	// through. It is off by default: sealing against partial evidence is the
	// case this type exists to prevent.
	AllowIncomplete bool
}

// CurrentTeamEpoch returns the epoch the team's reduced security state names.
//
// Zero is returned only alongside an error, or when the team's signed state
// genuinely names no rotation. ResolveLatest treats zero as unverified and
// refuses, so a team that has never rotated cannot be sealed for -- which is
// correct: with no rotation there is no epoch key, and any key this workspace
// holds for it came from state this client cannot see.
func (s IndexedTeamEpochs) CurrentTeamEpoch(ctx context.Context, repository, team string) (uint64, error) {
	evidence, err := LoadSecurityEvidence(ctx, s.Service, repository, team, s.AllowIncomplete)
	if err != nil {
		return 0, err
	}
	return evidence.Security.Epoch, nil
}

// SealMemoryPayload converts a plaintext memory append into a sealed one.
//
// It is the whole of what nostrig-4tlr left unbuilt on the write side. The
// sealing primitives and the protocol rules both landed; what was missing was a
// caller that held a key. This is that caller, and it is deliberately the only
// one: every path that writes a sealed memory from this CLI goes through here,
// so the rules below cannot be satisfied by one command and skipped by another.
//
// The order of operations is load-bearing. The memory key and memory ID are
// computed by the caller BEFORE this runs, because the binding sealed inside
// the plaintext names the memory ID, and the memory ID is derived from
// (repository, scope, scope_ref, owner, key) -- never from title or body. That
// is what makes it safe to clear the plaintext afterwards: removing title,
// body, and tags cannot move the record's identity.
func SealMemoryPayload(ctx context.Context, custodian EpochCustodian, epochs TeamEpochSource,
	repository string, payload protocol.MemoryAppendPayload) (protocol.MemoryAppendPayload, uint64, error) {

	if !payload.Sensitivity.RequiresSealing() {
		return payload, 0, nil
	}
	if custodian == nil {
		return payload, 0, Usage("epoch_custody_required",
			fmt.Errorf("sensitivity %q seals content and requires epoch-key custody; run manifest grant sync-keys",
				payload.Sensitivity))
	}
	// Refused rather than defaulted to "unverified". A caller with no way to
	// read the team's epoch is a caller that cannot tell a current key from a
	// superseded one, and the whole failure this guard exists for is invisible
	// at the moment it happens.
	if epochs == nil {
		return payload, 0, Usage("team_epoch_source_required",
			fmt.Errorf("sensitivity %q seals content and requires the team's current epoch from the local index",
				payload.Sensitivity))
	}
	// Every one of these is also enforced by the protocol validator. They are
	// restated here because the validator's rejection arrives after the payload
	// has been signed and sent, and because a caller who is told "scope must be
	// team" before a key is touched learns something it can act on.
	if payload.Scope != protocol.MemoryScopeTeam {
		return payload, 0, Usage("sealed_memory_scope",
			fmt.Errorf("sensitivity %q requires --scope team; %q scope has no epoch key to seal under",
				payload.Sensitivity, payload.Scope))
	}
	team := strings.TrimSpace(payload.ScopeRef)
	if team == "" {
		return payload, 0, Usage("sealed_memory_team_required",
			fmt.Errorf("sensitivity %q requires --team, the canonical kind-30910 team coordinate", payload.Sensitivity))
	}
	// An auto key is "auto-" + sha256 of the very title and body being sealed,
	// published in the clear. An attacker with a guess at the content could
	// confirm it against the public key. Sealed memories must name themselves.
	if protocol.IsAutoMemoryKey(payload.Key) {
		return payload, 0, Usage("sealed_memory_key_required",
			fmt.Errorf("sensitivity %q requires an explicit --key; an auto key is a public digest of the plaintext it hides",
				payload.Sensitivity))
	}
	if strings.TrimSpace(payload.MemoryID) == "" {
		return payload, 0, Usage("sealed_memory_id_required",
			fmt.Errorf("sealing requires the memory identity to be derived first"))
	}

	// The team's epoch is read BEFORE the key is touched, so a workspace that
	// is behind learns it is behind without a key ever being reopened into
	// memory.
	currentEpoch, err := epochs.CurrentTeamEpoch(ctx, repository, team)
	if err != nil {
		return payload, 0, err
	}

	key, epoch, err := custodian.ResolveLatest(ctx, team, currentEpoch)
	if err != nil {
		// A stale hold is a different fact from an absent one and gets a
		// different remediation: the first is fixed by syncing, the second may
		// mean this workspace was never a recipient at all. Collapsing them
		// would send a non-member to run a command that cannot help it.
		if errors.Is(err, epochcustody.ErrStaleEpoch) {
			return payload, 0, Outcome(ErrorConflict, ReasonEpochKeyStale,
				"run `manifest grant sync-keys` to take custody of the team's current epoch key", err)
		}
		if errors.Is(err, epochcustody.ErrEpochUnverified) {
			return payload, 0, Incomplete("team_epoch_unverified",
				"reindex the repository so the team's rotations are projected locally", err)
		}
		return payload, 0, Rejected(ReasonEpochKeyNotHeld,
			fmt.Errorf("this workspace holds no epoch key for %s; run manifest grant sync-keys: %w", team, err))
	}

	sealed, err := nip34.SealMemoryContent(key, nip34.MemoryContentBinding{
		Repository: repository, MemoryID: payload.MemoryID, Team: team, Epoch: epoch,
	}, payload.Title, payload.Body, payload.Tags)
	if err != nil {
		return payload, 0, Outcome(ErrorInternal, "seal_memory_failed", "", err)
	}

	// Absent, not empty. The protocol treats `"title": ""` as a rejection
	// rather than a loophole, and the wire form of a sealed memory carries no
	// title, body, or tags key at all.
	payload.Title = ""
	payload.Body = ""
	payload.Tags = nil
	payload.Sealed = &sealed
	return payload, epoch, nil
}
