package taskfabric

import (
	"context"
	"encoding/json"
	gonostr "fiatjaf.com/nostr"
	"fmt"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"strings"
)

type IdentityPublishRequest struct {
	Repository, ExpectedEventID, CommandID, CommandSigner string
	SignedEntity                                          gonostr.Event
}
type IdentityPreparingLedger interface {
	PrepareIdentityAuthoritySet(context.Context, IdentityPublishRequest) (*MutationBundle, error)
	PrepareIdentityBinding(context.Context, IdentityPublishRequest) (*MutationBundle, error)
}
type IdentityStateRepository interface {
	LoadIdentityAuthority(context.Context, string) (indexstore.IdentityAuthorityRecord, bool, error)
	LoadIdentityBinding(context.Context, indexstore.IdentityBindingKey) (indexstore.IdentityBindingRecord, bool, error)
}
type IndexstoreIdentityStateRepository struct{ Store indexstore.Store }

func (r IndexstoreIdentityStateRepository) LoadIdentityAuthority(ctx context.Context, repo string) (v indexstore.IdentityAuthorityRecord, found bool, err error) {
	if r.Store == nil {
		return v, false, fmt.Errorf("identity indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		g, ok, e := tx.ActiveGeneration(ctx, repo)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("repository projection is unavailable")
		}
		v, found, e = tx.IdentityAuthority(ctx, repo, g)
		return e
	})
	return
}
func (r IndexstoreIdentityStateRepository) LoadIdentityBinding(ctx context.Context, key indexstore.IdentityBindingKey) (v indexstore.IdentityBindingRecord, found bool, err error) {
	if r.Store == nil {
		return v, false, fmt.Errorf("identity indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		g, ok, e := tx.ActiveGeneration(ctx, key.Repository)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("repository projection is unavailable")
		}
		v, found, e = tx.IdentityBinding(ctx, key, g)
		return e
	})
	return
}

type IdentityMutationPreparer struct{ State IdentityStateRepository }

func verifyIdentityRequest(r IdentityPublishRequest, typ protocol.EntityType) (*protocol.CollaborationEntity, error) {
	if r.SignedEntity.ID == gonostr.ZeroID || !r.SignedEntity.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&r.SignedEntity)) {
		return nil, fmt.Errorf("identity entity has an invalid NIP-01 identity or signature")
	}
	e, err := protocol.ValidateCollaborationEntityEvent(&r.SignedEntity)
	if err != nil {
		return nil, err
	}
	if e.Type != typ {
		return nil, fmt.Errorf("unexpected identity entity type")
	}
	if strings.TrimSpace(r.Repository) == "" || e.Scope != strings.TrimSpace(r.Repository) {
		return nil, fmt.Errorf("identity repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(r.CommandSigner)) != r.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal entity signer")
	}
	if strings.TrimSpace(r.CommandID) == "" {
		return nil, fmt.Errorf("identity command ID is required")
	}
	return e, nil
}
func (p *IdentityMutationPreparer) PrepareIdentityAuthoritySet(ctx context.Context, r IdentityPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("identity mutation state is unavailable")
	}
	e, err := verifyIdentityRequest(r, protocol.EntityIdentityAuthority)
	if err != nil {
		return nil, err
	}
	v, err := protocol.DecodeIdentityAuthority(*e)
	if err != nil {
		return nil, err
	}
	owner, err := protocol.RepositoryCoordinateOwner(v.Repository)
	if err != nil || r.SignedEntity.PubKey.Hex() != owner {
		return nil, fmt.Errorf("identity authority must be signed by repository owner")
	}
	cur, found, err := p.State.LoadIdentityAuthority(ctx, v.Repository)
	if err != nil {
		return nil, err
	}
	unchanged := found && cur.EventID == r.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(r.ExpectedEventID)
	if !unchanged && ((found && expected != cur.EventID) || (!found && expected != "")) {
		actual := ""
		if found {
			actual = cur.EventID
		}
		return nil, &ConflictError{Resource: "identity-authority:" + v.Repository, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: actual}
	}
	if !unchanged && ((found && v.PreviousEventID != cur.EventID) || (!found && v.PreviousEventID != "")) {
		return nil, &ConflictError{Resource: "identity-authority:" + v.Repository, Reason: "stale_revision"}
	}
	if found && !unchanged {
		if cur.Completeness != indexstore.CompletenessComplete {
			return nil, &ConflictError{Resource: "identity-authority:" + v.Repository, Reason: "stale_projection"}
		}
		if err := protocol.ValidateIdentityAuthoritySuccession(cur.Authority, v); err != nil {
			return nil, err
		}
		if int64(r.SignedEntity.CreatedAt) <= cur.CreatedAt {
			return nil, &ConflictError{Resource: "identity-authority:" + v.Repository, Reason: "stale_timestamp"}
		}
	}
	result, _ := json.Marshal(map[string]any{"repository": v.Repository, "identity_authority_event_id": r.SignedEntity.ID.Hex(), "unchanged": unchanged})
	return &MutationBundle{BundleID: stableMutationID("identity-authority", r.CommandID, r.SignedEntity.ID.Hex()), Repository: v.Repository, ResourceKind: ResourceKindIdentityAuthority, ResourceID: v.Repository, Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&r.SignedEntity), LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(e.Data)}, nil
}
func (p *IdentityMutationPreparer) PrepareIdentityBinding(ctx context.Context, r IdentityPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("identity mutation state is unavailable")
	}
	e, err := verifyIdentityRequest(r, protocol.EntityIdentityBinding)
	if err != nil {
		return nil, err
	}
	v, err := protocol.DecodeIdentityBinding(*e)
	if err != nil {
		return nil, err
	}
	authority, found, err := p.State.LoadIdentityAuthority(ctx, v.Repository)
	if err != nil {
		return nil, err
	}
	if !found || authority.Completeness != indexstore.CompletenessComplete {
		return nil, &ConflictError{Resource: "identity-authority:" + v.Repository, Reason: "identity_authority_incomplete"}
	}
	if v.IdentityAuthorityEventID != authority.EventID {
		return nil, &ConflictError{Resource: "identity-authority:" + v.Repository, Reason: "identity_authority_stale", ExpectedEventID: v.IdentityAuthorityEventID, ActualEventID: authority.EventID}
	}
	if r.SignedEntity.PubKey.Hex() != authority.Authority.AuthorityPubKey {
		return nil, fmt.Errorf("binding signer is not the identity authority")
	}
	key := indexstore.IdentityBindingKey{Repository: v.Repository, SubjectHash: v.SubjectHash}
	cur, bound, err := p.State.LoadIdentityBinding(ctx, key)
	if err != nil {
		return nil, err
	}
	unchanged := bound && cur.EventID == r.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(r.ExpectedEventID)
	if !unchanged && ((bound && expected != cur.EventID) || (!bound && expected != "")) {
		actual := ""
		if bound {
			actual = cur.EventID
		}
		return nil, &ConflictError{Resource: "identity-binding:" + v.SubjectHash, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: actual}
	}
	if !unchanged {
		if !bound && v.Action != protocol.IdentityBindingBind {
			return nil, &ConflictError{Resource: "identity-binding:" + v.SubjectHash, Reason: "identity_absent"}
		}
		if bound {
			if v.PreviousEventID != cur.EventID {
				return nil, &ConflictError{Resource: "identity-binding:" + v.SubjectHash, Reason: "stale_revision"}
			}
			if cur.Completeness != indexstore.CompletenessComplete {
				return nil, &ConflictError{Resource: "identity-binding:" + v.SubjectHash, Reason: "stale_projection"}
			}
			if err := protocol.ValidateIdentityBindingSuccession(cur.Binding, v); err != nil {
				return nil, &ConflictError{Resource: "identity-binding:" + v.SubjectHash, Reason: "identity_transition_invalid"}
			}
			if int64(r.SignedEntity.CreatedAt) <= cur.CreatedAt {
				return nil, &ConflictError{Resource: "identity-binding:" + v.SubjectHash, Reason: "stale_timestamp"}
			}
		}
	}
	result, _ := json.Marshal(map[string]any{"repository": v.Repository, "subject_hash": v.SubjectHash, "identity_binding_event_id": r.SignedEntity.ID.Hex(), "action": v.Action, "unchanged": unchanged})
	return &MutationBundle{BundleID: stableMutationID("identity-binding", r.CommandID, r.SignedEntity.ID.Hex()), Repository: v.Repository, ResourceKind: ResourceKindIdentityBinding, ResourceID: v.SubjectHash, Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&r.SignedEntity), LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(e.Data)}, nil
}
