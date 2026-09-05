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

const (
	CustomerConflictStaleProjection = "stale_projection"
	CustomerConflictStaleRevision   = "stale_revision"
	CustomerConflictStaleTimestamp  = "stale_timestamp"
	CustomerConflictAlreadyExists   = "customer_already_exists"
	CustomerConflictAbsent          = "customer_absent"
	CustomerConflictArchived        = "customer_archived"
	CustomerConflictIdentity        = "customer_identity_conflict"
)

type CustomerEntityPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

type CustomerPreparingLedger interface {
	PrepareCustomerCreate(context.Context, CustomerEntityPublishRequest) (*MutationBundle, error)
	PrepareCustomerUpdate(context.Context, CustomerEntityPublishRequest) (*MutationBundle, error)
	PrepareCustomerArchive(context.Context, CustomerEntityPublishRequest) (*MutationBundle, error)
	PrepareCustomerLinkRequest(context.Context, CustomerEntityPublishRequest) (*MutationBundle, error)
	PrepareCustomerUnlinkRequest(context.Context, CustomerEntityPublishRequest) (*MutationBundle, error)
}

type CustomerRevision struct {
	Coordinate   string
	EventID      string
	CreatedAt    int64
	Customer     protocol.CustomerV1
	Completeness indexstore.Completeness
}

type CustomerStateRepository interface {
	LoadCustomer(context.Context, string, string) (CustomerRevision, bool, error)
	CustomerRequestExists(context.Context, string, protocol.CustomerRequestLinkV1) (bool, error)
}

type IndexstoreCustomerStateRepository struct{ Store indexstore.Store }

func (r IndexstoreCustomerStateRepository) LoadCustomer(ctx context.Context, repository, coordinate string) (CustomerRevision, bool, error) {
	if r.Store == nil {
		return CustomerRevision{}, false, fmt.Errorf("customer indexstore is unavailable")
	}
	key, err := indexstore.CustomerKeyForCoordinate(coordinate)
	if err != nil {
		return CustomerRevision{}, false, err
	}
	if key.Repository != repository {
		return CustomerRevision{}, false, fmt.Errorf("customer repository mismatch")
	}
	var record indexstore.CustomerRecord
	var found bool
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Customer(ctx, key, generation)
		return e
	})
	if err != nil || !found {
		return CustomerRevision{}, false, err
	}
	return CustomerRevision{Coordinate: record.Coordinate, EventID: record.EventID, CreatedAt: record.CreatedAt, Customer: record.Customer, Completeness: record.Completeness}, true, nil
}

func (r IndexstoreCustomerStateRepository) CustomerRequestExists(ctx context.Context, repository string, link protocol.CustomerRequestLinkV1) (bool, error) {
	if r.Store == nil {
		return false, fmt.Errorf("customer indexstore is unavailable")
	}
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		switch link.Kind {
		case protocol.CustomerRequestTask:
			_, found, e = tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: link.Ref}, generation)
		case protocol.CustomerRequestIntake:
			key, keyErr := indexstore.IntakeRequestKeyForCoordinate(link.Ref)
			if keyErr != nil {
				return keyErr
			}
			_, found, e = tx.IntakeTriage(ctx, key, generation)
		default:
			return fmt.Errorf("unknown customer request kind %q", link.Kind)
		}
		return e
	})
	return found, err
}

type CustomerMutationPreparer struct{ State CustomerStateRepository }

var _ CustomerPreparingLedger = (*CustomerMutationPreparer)(nil)

func (p *CustomerMutationPreparer) PrepareCustomerCreate(ctx context.Context, r CustomerEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, r, protocol.CustomerActionCreate)
}
func (p *CustomerMutationPreparer) PrepareCustomerUpdate(ctx context.Context, r CustomerEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, r, protocol.CustomerActionUpdate)
}
func (p *CustomerMutationPreparer) PrepareCustomerArchive(ctx context.Context, r CustomerEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, r, protocol.CustomerActionArchive)
}
func (p *CustomerMutationPreparer) PrepareCustomerLinkRequest(ctx context.Context, r CustomerEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, r, protocol.CustomerActionLinkRequest)
}
func (p *CustomerMutationPreparer) PrepareCustomerUnlinkRequest(ctx context.Context, r CustomerEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, r, protocol.CustomerActionUnlinkRequest)
}

func (p *CustomerMutationPreparer) prepare(ctx context.Context, request CustomerEntityPublishRequest, action protocol.CustomerAction) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("customer mutation state is unavailable")
	}
	entity, payload, err := validateCustomerEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	if payload.Action != action {
		return nil, fmt.Errorf("customer action %s does not match method action %s", payload.Action, action)
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("customer repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal customer signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("customer command ID is required")
	}
	current, found, err := p.State.LoadCustomer(ctx, repository, payload.CustomerCoordinate)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := false
	if found && current.Coordinate != payload.CustomerCoordinate {
		return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictIdentity, ActualEventID: current.EventID}
	}
	switch {
	case found && current.EventID == submitted:
		unchanged = true
	case action == protocol.CustomerActionCreate:
		if found {
			return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictAlreadyExists, ActualEventID: current.EventID}
		}
		if expected != "" || payload.PreviousEventID != "" {
			return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictStaleProjection, ExpectedEventID: expected}
		}
		coordinate, e := protocol.CustomerCoordinate(signer, payload.Repository, payload.ID)
		if e != nil {
			return nil, e
		}
		if coordinate != payload.CustomerCoordinate {
			return nil, fmt.Errorf("a customer create must claim its signer's root coordinate")
		}
	default:
		if !found {
			return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictAbsent, ExpectedEventID: expected}
		}
		if current.Completeness != indexstore.CompletenessComplete {
			return nil, fmt.Errorf("customer projection is incomplete")
		}
		if current.Customer.Archived() {
			return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictArchived, ActualEventID: current.EventID}
		}
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictStaleProjection, ExpectedEventID: expected, ActualEventID: current.EventID}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictStaleRevision, ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: CustomerConflictStaleTimestamp}
		}
		if err := protocol.ValidateCustomerRevisionSuccession(current.Customer, payload); err != nil {
			return nil, err
		}
		if action == protocol.CustomerActionLinkRequest {
			var linked protocol.CustomerRequestLinkV1
			old := make(map[protocol.CustomerRequestLinkV1]struct{}, len(current.Customer.RequestLinks))
			for _, link := range current.Customer.RequestLinks {
				old[link] = struct{}{}
			}
			for _, link := range payload.RequestLinks {
				if _, ok := old[link]; !ok {
					linked = link
					break
				}
			}
			exists, lookupErr := p.State.CustomerRequestExists(ctx, repository, linked)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if !exists {
				return nil, &ConflictError{Resource: "customer:" + payload.CustomerCoordinate, Reason: "request_absent"}
			}
		}
	}
	result, _ := json.Marshal(map[string]any{"repository": repository, "coordinate": payload.CustomerCoordinate, "id": payload.ID, "customer_event_id": submitted, "operation": string(action), "unchanged": unchanged, "archived": payload.Archived(), "request_links": payload.RequestLinks})
	bundle := &MutationBundle{BundleID: stableMutationID("customer", string(action), request.CommandID, payload.CustomerCoordinate, submitted), Repository: repository, ResourceKind: ResourceKindCustomer, ResourceID: payload.CustomerCoordinate, Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&request.SignedEntity), LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data)}
	return cloneMutationBundle(bundle), nil
}

func validateCustomerEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.CustomerV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.CustomerV1{}, fmt.Errorf("customer has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.CustomerV1{}, err
	}
	if entity.Type != protocol.EntityCustomer {
		return nil, protocol.CustomerV1{}, fmt.Errorf("expected a customer entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeCustomer(*entity)
	return entity, payload, err
}

func requireCustomerMethodAction(method string, action protocol.CustomerAction) error {
	want := map[string]protocol.CustomerAction{"customer/create": protocol.CustomerActionCreate, "customer/update": protocol.CustomerActionUpdate, "customer/archive": protocol.CustomerActionArchive, "customer/link-request": protocol.CustomerActionLinkRequest, "customer/unlink-request": protocol.CustomerActionUnlinkRequest}[method]
	if want == "" || action != want {
		return fmt.Errorf("%s requires customer action %s, got %s", method, want, action)
	}
	return nil
}
