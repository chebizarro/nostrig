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

type AbuseBudgetPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

type AbuseBudgetPreparingLedger interface {
	PrepareAbuseBudgetSet(context.Context, AbuseBudgetPublishRequest) (*MutationBundle, error)
}

type AbuseBudgetStateRepository interface {
	LoadAbuseBudget(context.Context, string) (indexstore.AbuseBudgetRecord, bool, error)
}

type IndexstoreAbuseBudgetStateRepository struct{ Store indexstore.Store }

func (r IndexstoreAbuseBudgetStateRepository) LoadAbuseBudget(ctx context.Context, repository string) (record indexstore.AbuseBudgetRecord, found bool, err error) {
	if r.Store == nil {
		return record, false, fmt.Errorf("abuse budget indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("repository projection is unavailable")
		}
		record, found, e = tx.AbuseBudget(ctx, repository, generation)
		return e
	})
	return
}

type AbuseBudgetMutationPreparer struct{ State AbuseBudgetStateRepository }

var _ AbuseBudgetPreparingLedger = (*AbuseBudgetMutationPreparer)(nil)

// PrepareAbuseBudgetSet validates one owner-signed ceiling table and stages it
// for durable publication.
//
// Publishing a budget is deliberately NOT itself budgeted. A ceiling that could
// rate-limit its own replacement would let an owner who set a limit too low lock
// themselves out of raising it, which turns an operational mistake into an
// unrecoverable one.
func (p *AbuseBudgetMutationPreparer) PrepareAbuseBudgetSet(ctx context.Context, request AbuseBudgetPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("abuse budget mutation state is unavailable")
	}
	if request.SignedEntity.ID == gonostr.ZeroID || !request.SignedEntity.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&request.SignedEntity)) {
		return nil, fmt.Errorf("abuse budget has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&request.SignedEntity)
	if err != nil {
		return nil, err
	}
	if entity.Type != protocol.EntityAbuseBudget {
		return nil, fmt.Errorf("expected abuse budget entity")
	}
	payload, err := protocol.DecodeAbuseBudget(*entity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("abuse budget repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal abuse budget signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("abuse budget command ID is required")
	}
	current, found, err := p.State.LoadAbuseBudget(ctx, repository)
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
		return nil, &ConflictError{Resource: "abuse-budget:" + repository, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: actual}
	}
	if found && !unchanged && int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
		return nil, &ConflictError{Resource: "abuse-budget:" + repository, Reason: "stale_timestamp"}
	}
	result, _ := json.Marshal(map[string]any{
		"repository": repository, "abuse_budget_event_id": request.SignedEntity.ID.Hex(),
		"limits": payload.Limits, "unchanged": unchanged,
	})
	bundle := &MutationBundle{
		BundleID:   stableMutationID("abuse-budget", request.CommandID, request.SignedEntity.ID.Hex()),
		Repository: repository, ResourceKind: ResourceKindAbuseBudget, ResourceID: repository,
		Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

func (h *Handler) dispatchAbuseBudgetQuery(ctx context.Context, params map[string]any) (any, error) {
	if h == nil || h.AbuseBudgets == nil {
		return nil, fmt.Errorf("abuse budget index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	record, found, err := h.AbuseBudgets.LoadAbuseBudget(ctx, repository)
	if err != nil {
		return nil, err
	}
	if !found {
		// Absent is reported as absent, never as an empty ceiling table. A caller
		// that read "no limits" as "a budget of zero" would refuse everything.
		return map[string]any{"repository": repository, "found": false, "limits": []protocol.AbuseBudgetLimitV1{}}, nil
	}
	if record.Completeness != indexstore.CompletenessComplete {
		return nil, fmt.Errorf("abuse budget projection is incomplete")
	}
	return record, nil
}
