package cliapp

import (
	"context"
	"fmt"
	"strings"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// EpochCustodian is the narrow custody capability a sealing command needs.
//
// It is an interface here rather than the concrete *epochcustody.Custodian so
// that the sealing rules can be tested without a workspace, a signer, or a
// relay -- and so that cliapp does not have to depend on the custody package to
// state what sealing requires.
type EpochCustodian interface {
	// ResolveLatest returns the newest epoch key this workspace holds for a
	// team, and the epoch it belongs to.
	ResolveLatest(ctx context.Context, team string) (nip34.TeamEpochKey, uint64, error)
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
func SealMemoryPayload(ctx context.Context, custodian EpochCustodian, repository string,
	payload protocol.MemoryAppendPayload) (protocol.MemoryAppendPayload, uint64, error) {

	if !payload.Sensitivity.RequiresSealing() {
		return payload, 0, nil
	}
	if custodian == nil {
		return payload, 0, Usage("epoch_custody_required",
			fmt.Errorf("sensitivity %q seals content and requires epoch-key custody; run manifest grant sync-keys",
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

	key, epoch, err := custodian.ResolveLatest(ctx, team)
	if err != nil {
		return payload, 0, Conflict("epoch_key_not_held",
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
