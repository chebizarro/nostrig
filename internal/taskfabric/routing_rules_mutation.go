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

type RoutingRulesPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

type RoutingRulesPreparingLedger interface {
	PrepareRoutingRulesSet(context.Context, RoutingRulesPublishRequest) (*MutationBundle, error)
}

type RoutingRulesStateRepository interface {
	LoadRoutingRules(context.Context, string) (indexstore.RoutingRulesRecord, bool, error)
}

type IndexstoreRoutingRulesStateRepository struct{ Store indexstore.Store }

func (r IndexstoreRoutingRulesStateRepository) LoadRoutingRules(ctx context.Context, repository string) (record indexstore.RoutingRulesRecord, found bool, err error) {
	if r.Store == nil {
		return record, false, fmt.Errorf("routing rules indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("repository projection is unavailable")
		}
		record, found, e = tx.RoutingRules(ctx, repository, generation)
		return e
	})
	return
}

type RoutingRulesMutationPreparer struct{ State RoutingRulesStateRepository }

var _ RoutingRulesPreparingLedger = (*RoutingRulesMutationPreparer)(nil)

func (p *RoutingRulesMutationPreparer) PrepareRoutingRulesSet(ctx context.Context, request RoutingRulesPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("routing rules mutation state is unavailable")
	}
	if request.SignedEntity.ID == gonostr.ZeroID || !request.SignedEntity.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&request.SignedEntity)) {
		return nil, fmt.Errorf("routing rules have an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&request.SignedEntity)
	if err != nil {
		return nil, err
	}
	if entity.Type != protocol.EntityRoutingRules {
		return nil, fmt.Errorf("expected routing rules entity")
	}
	payload, err := protocol.DecodeRoutingRules(*entity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("routing rules repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal routing rules signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("routing rules command ID is required")
	}
	current, found, err := p.State.LoadRoutingRules(ctx, repository)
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
		return nil, &ConflictError{Resource: "routing-rules:" + repository, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: actual}
	}
	if found && !unchanged && int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
		return nil, &ConflictError{Resource: "routing-rules:" + repository, Reason: "stale_timestamp"}
	}
	result, _ := json.Marshal(map[string]any{"repository": repository, "routing_rules_event_id": request.SignedEntity.ID.Hex(), "rules": payload.Rules, "unchanged": unchanged})
	bundle := &MutationBundle{BundleID: stableMutationID("routing-rules", request.CommandID, request.SignedEntity.ID.Hex()), Repository: repository, ResourceKind: ResourceKindRoutingRules, ResourceID: repository, Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&request.SignedEntity), LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data)}
	return cloneMutationBundle(bundle), nil
}

func (h *Handler) dispatchRoutingRulesQuery(ctx context.Context, params map[string]any) (any, error) {
	if h == nil || h.RoutingRules == nil {
		return nil, fmt.Errorf("routing rules index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	record, found, err := h.RoutingRules.LoadRoutingRules(ctx, repository)
	if err != nil {
		return nil, err
	}
	if !found {
		return map[string]any{"repository": repository, "found": false, "rules": []protocol.RoutingRuleV1{}}, nil
	}
	if record.Completeness != indexstore.CompletenessComplete {
		return nil, fmt.Errorf("routing rules projection is incomplete")
	}
	return record, nil
}
