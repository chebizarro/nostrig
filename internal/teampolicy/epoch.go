package teampolicy

import (
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// RecipientSet is the authorized key set one epoch key may be delivered to.
// It carries no key material: only the public keys that are allowed to receive
// the epoch key, and the commitment a rotation must publish for them.
type RecipientSet struct {
	Team       string
	Epoch      uint64
	Recipients []string
	Digest     string
	Count      uint32
}

// RecipientsFromSnapshot computes the recipient set for the next epoch of one
// team from projected grant state at instant. Every active unexpired principal
// receives the key, as does each of their still-certified device keys.
//
// It reads only the projection, so the same inputs produce the same recipient
// set on every client that rebuilds the same events.
func RecipientsFromSnapshot(snapshot indexstore.TeamPolicySnapshot, team string, epoch uint64, at int64) RecipientSet {
	var keys []string
	for _, record := range snapshot.RoleGrants {
		if record.Key.Team != team || record.State != protocol.RoleGrantActive {
			continue
		}
		if record.ExpiresAt != nil && *record.ExpiresAt <= at {
			continue
		}
		keys = append(keys, record.Key.Principal)
		if record.DelegatedKey != "" && record.ExpiresAt != nil && *record.ExpiresAt > at {
			keys = append(keys, record.DelegatedKey)
		}
	}
	recipients := indexstore.SortedUniqueStrings(keys)
	return RecipientSet{
		Team: team, Epoch: epoch, Recipients: recipients,
		Digest: protocol.TeamKeyRecipientDigest(epoch, recipients),
		Count:  uint32(len(recipients)),
	}
}

// RecipientsFromProjection computes the same set from an in-memory fold, which
// is what an ingest path already holds.
func RecipientsFromProjection(projection Projection, epoch uint64) RecipientSet {
	recipients := indexstore.SortedUniqueStrings(projection.PendingRecipients)
	return RecipientSet{
		Team: projection.Team, Epoch: epoch, Recipients: recipients,
		Digest: protocol.TeamKeyRecipientDigest(epoch, recipients),
		Count:  uint32(len(recipients)),
	}
}

// NextEpoch is the epoch a rotation must commit to succeed the current one.
func NextEpoch(projection Projection) uint64 { return projection.Epoch + 1 }

// Excludes reports whether a key is absent from the recipient set. It is the
// direct statement a removal test asserts: the removed member is not addressed
// by the next epoch's distribution.
func (s RecipientSet) Excludes(key string) bool {
	for _, recipient := range s.Recipients {
		if recipient == key {
			return false
		}
	}
	return true
}
