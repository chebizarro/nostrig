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

// WorkflowEntityPublishRequest carries one caller-signed workflow-configuration
// entity unchanged. The service never authors a configuration: which states
// exist and who may move between them is a statement by an identified
// authority, so it is signed by that authority on the wire.
type WorkflowEntityPublishRequest struct {
	Repository string
	// ExpectedEventID is the current projected revision the caller believes it
	// is replacing. It is the optimistic-concurrency token; the payload's own
	// previous_event_id is the lineage claim, and both must agree with the
	// projection.
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// WorkflowConfigurationPreparingLedger is the optional preparation seam.
type WorkflowConfigurationPreparingLedger interface {
	PrepareWorkflowPublish(context.Context, WorkflowEntityPublishRequest) (*MutationBundle, error)
}

// WorkflowConfigurationStateRepository reads the projected configuration
// evidence a publication or query needs. The generation-scoped projection that
// satisfies it is owned by the indexer workstream; this package only states
// what it needs to read.
type WorkflowConfigurationStateRepository interface {
	LoadWorkflowConfiguration(ctx context.Context, repository, scope string) (indexstore.WorkflowConfigurationRecord, bool, error)
	ListWorkflowConfigurations(ctx context.Context, query indexstore.WorkflowConfigurationQuery) ([]indexstore.WorkflowConfigurationRecord, error)
}

// IndexstoreWorkflowConfigurationStateRepository reads projected configuration
// from the same index the indexer writes, always from the active generation and
// always inside one transaction snapshot.
type IndexstoreWorkflowConfigurationStateRepository struct{ Store indexstore.Store }

func (r IndexstoreWorkflowConfigurationStateRepository) LoadWorkflowConfiguration(ctx context.Context, repository, scope string) (indexstore.WorkflowConfigurationRecord, bool, error) {
	if r.Store == nil {
		return indexstore.WorkflowConfigurationRecord{}, false, fmt.Errorf("workflow configuration indexstore is unavailable")
	}
	var record indexstore.WorkflowConfigurationRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.WorkflowConfiguration(ctx, indexstore.WorkflowConfigurationKey{Repository: repository, Scope: scope}, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreWorkflowConfigurationStateRepository) ListWorkflowConfigurations(ctx context.Context, query indexstore.WorkflowConfigurationQuery) ([]indexstore.WorkflowConfigurationRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("workflow configuration indexstore is unavailable")
	}
	records := []indexstore.WorkflowConfigurationRecord{}
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListWorkflowConfigurations(ctx, generation, query)
		return e
	})
	return records, err
}

// WorkflowConfigurationMutationPreparer verifies caller-signed workflow
// configuration and assembles an immutable publication plan. It never signs,
// rewrites, or reorders a caller's bytes.
type WorkflowConfigurationMutationPreparer struct {
	State WorkflowConfigurationStateRepository
}

var _ WorkflowConfigurationPreparingLedger = (*WorkflowConfigurationMutationPreparer)(nil)

// PrepareWorkflowPublish validates one signed configuration against the current
// projection and returns the bundle that publishes it byte-for-byte.
//
// Three separate claims are checked, and all three must hold: the caller's
// expected revision must be the projected one (optimistic concurrency), the
// payload's previous_event_id must name the same revision (lineage), and the
// new revision must preserve every identity earlier revisions already gave
// meaning to (succession). Re-submitting the identical event is Unchanged, so a
// retried command is idempotent rather than a conflict.
func (p *WorkflowConfigurationMutationPreparer) PrepareWorkflowPublish(ctx context.Context, request WorkflowEntityPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("workflow configuration mutation state is unavailable")
	}
	entity, payload, coordinate, scope, err := validateWorkflowConfigurationEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("workflow configuration repository mismatch")
	}
	if signer := strings.ToLower(strings.TrimSpace(request.CommandSigner)); signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal workflow configuration signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("workflow configuration command ID is required")
	}

	current, found, err := p.State.LoadWorkflowConfiguration(ctx, repository, scope)
	if err != nil {
		return nil, err
	}
	expected := strings.TrimSpace(request.ExpectedEventID)
	submitted := request.SignedEntity.ID.Hex()
	unchanged := false
	switch {
	case !found:
		if expected != "" {
			return nil, &ConflictError{Resource: workflowConflictResource(scope), Reason: "stale_projection", ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			// A predecessor the projection has never seen cannot be verified,
			// and admitting it would let an unverifiable lineage claim through.
			return nil, &ConflictError{Resource: workflowConflictResource(scope), Reason: "unknown_previous_revision", ExpectedEventID: payload.PreviousEventID}
		}
	case current.EventID == submitted:
		unchanged = true
	default:
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{Resource: workflowConflictResource(scope), Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: current.EventID}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{Resource: workflowConflictResource(scope), Reason: "stale_revision", ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			// Replaceable events resolve by created_at. A revision stamped at or
			// before the one it replaces would never win, so publishing it would
			// report success for a change no reader will ever see.
			return nil, &ConflictError{Resource: workflowConflictResource(scope), Reason: "stale_timestamp",
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt), ActualEventID: fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt))}
		}
		if err := protocol.ValidateWorkflowRevisionSuccession(current.Configuration, payload); err != nil {
			return nil, err
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("workflow-configuration", request.CommandID, scope, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindWorkflowConfiguration,
		ResourceID:             scope,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           workflowConfigurationResult(payload, scope, coordinate, submitted, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// validateWorkflowConfigurationEntity proves a submitted event is a
// structurally valid, correctly identified, caller-signed workflow
// configuration before any state is consulted.
func validateWorkflowConfigurationEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.WorkflowConfigurationV1, string, string, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.WorkflowConfigurationV1{}, "", "", fmt.Errorf("workflow configuration has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.WorkflowConfigurationV1{}, "", "", err
	}
	if entity.Type != protocol.EntityWorkflowConfiguration {
		return nil, protocol.WorkflowConfigurationV1{}, "", "", fmt.Errorf("expected a workflow configuration entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeWorkflowConfiguration(*entity)
	if err != nil {
		return nil, protocol.WorkflowConfigurationV1{}, "", "", err
	}
	scope, err := payload.Scope()
	if err != nil {
		return nil, protocol.WorkflowConfigurationV1{}, "", "", err
	}
	coordinate, err := protocol.WorkflowConfigurationCoordinate(event.PubKey.Hex(), scope)
	if err != nil {
		return nil, protocol.WorkflowConfigurationV1{}, "", "", err
	}
	return entity, payload, coordinate, scope, nil
}

func workflowConflictResource(scope string) string { return "workflow:" + scope }

func workflowConfigurationResult(payload protocol.WorkflowConfigurationV1, scope, coordinate, eventID string, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "scope": scope, "coordinate": coordinate,
		"entity_event_id": eventID, "workflow_event_id": eventID, "unchanged": unchanged,
		"initial_state_id": payload.InitialStateID,
		"states":           len(payload.States), "transitions": len(payload.Transitions),
		"labels": len(payload.Labels), "label_groups": len(payload.LabelGroups),
	}
	if payload.Team != "" {
		result["team"] = payload.Team
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
