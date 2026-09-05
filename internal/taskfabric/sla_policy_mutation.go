package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type SLAPolicyPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

type SLAPolicyPreparingLedger interface {
	PrepareSLAPolicySet(context.Context, SLAPolicyPublishRequest) (*MutationBundle, error)
}

type SLAPolicyStateRepository interface {
	LoadSLAPolicy(context.Context, string) (indexstore.SLAPolicyRecord, bool, error)
}

type IndexstoreSLAPolicyStateRepository struct{ Store indexstore.Store }

func (r IndexstoreSLAPolicyStateRepository) LoadSLAPolicy(ctx context.Context, repository string) (record indexstore.SLAPolicyRecord, found bool, err error) {
	if r.Store == nil {
		return record, false, fmt.Errorf("sla policy indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("repository projection is unavailable")
		}
		record, found, e = tx.SLAPolicy(ctx, repository, generation)
		return e
	})
	return
}

type SLAPolicyMutationPreparer struct{ State SLAPolicyStateRepository }

var _ SLAPolicyPreparingLedger = (*SLAPolicyMutationPreparer)(nil)

func (p *SLAPolicyMutationPreparer) PrepareSLAPolicySet(ctx context.Context, request SLAPolicyPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("sla policy mutation state is unavailable")
	}
	if request.SignedEntity.ID == gonostr.ZeroID || !request.SignedEntity.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&request.SignedEntity)) {
		return nil, fmt.Errorf("sla policy has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&request.SignedEntity)
	if err != nil {
		return nil, err
	}
	if entity.Type != protocol.EntitySLAPolicy {
		return nil, fmt.Errorf("expected sla policy entity")
	}
	payload, err := protocol.DecodeSLAPolicy(*entity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("sla policy repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal sla policy signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("sla policy command ID is required")
	}
	current, found, err := p.State.LoadSLAPolicy(ctx, repository)
	if err != nil {
		return nil, err
	}
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := found && current.EventID == request.SignedEntity.ID.Hex()
	if !unchanged && ((found && expected != current.EventID) || (!found && expected != "")) {
		actual := ""
		if found {
			actual = current.EventID
		}
		return nil, &ConflictError{Resource: "sla-policy:" + repository, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: actual}
	}
	if found && !unchanged && int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
		return nil, &ConflictError{Resource: "sla-policy:" + repository, Reason: "stale_timestamp"}
	}
	result, _ := json.Marshal(map[string]any{"repository": repository, "sla_policy_event_id": request.SignedEntity.ID.Hex(), "tiers": payload.Tiers, "unchanged": unchanged})
	bundle := &MutationBundle{BundleID: stableMutationID("sla-policy", request.CommandID, request.SignedEntity.ID.Hex()), Repository: repository, ResourceKind: ResourceKindSLAPolicy, ResourceID: repository, Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&request.SignedEntity), LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data)}
	return cloneMutationBundle(bundle), nil
}

func (h *Handler) dispatchSLAPolicyQuery(ctx context.Context, params map[string]any) (any, error) {
	if h == nil || h.SLAPolicies == nil {
		return nil, fmt.Errorf("sla policy index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	record, found, err := h.SLAPolicies.LoadSLAPolicy(ctx, repository)
	if err != nil {
		return nil, err
	}
	if !found {
		return map[string]any{"repository": repository, "found": false, "tiers": []protocol.SLATierTargetV1{}}, nil
	}
	if record.Completeness != indexstore.CompletenessComplete {
		return nil, fmt.Errorf("sla policy projection is incomplete")
	}
	return record, nil
}
