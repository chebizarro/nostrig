package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable retention conflict reasons.
const (
	// RetentionConflictStalePolicy means the record pins a retention-policy
	// revision other than the current one. The plan it records was proved under
	// windows the owner has since replaced, so the events it names may no longer
	// be ones the current policy admits.
	RetentionConflictStalePolicy = "stale_retention_policy"
	// RetentionConflictStaleFrontier means another compaction record landed
	// between the caller's plan and its publication. Extending a frontier the
	// caller has not seen would publish a record whose pruned set may overlap one
	// it does not know about.
	RetentionConflictStaleFrontier = "stale_compaction_frontier"
	// RetentionConflictAlreadyPruned means the record names events an accepted
	// record already pruned.
	RetentionConflictAlreadyPruned = "already_pruned"
	// RetentionConflictNoPolicy means the repository has no signed retention
	// policy, so nothing authorizes deleting anything.
	RetentionConflictNoPolicy = "no_retention_policy"
)

// RetentionPolicyPublishRequest carries one owner-signed retention window table.
type RetentionPolicyPublishRequest struct {
	Repository      string
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// CompactionRecordPublishRequest carries one owner-signed compaction record
// unchanged. The service never authors one: a statement that history was
// destroyed is a claim about something an operator did, and it is signed by
// them.
type CompactionRecordPublishRequest struct {
	Repository string
	// ExpectedFrontierDigest is the compaction frontier the caller believes it
	// is extending: a digest over the accepted records it planned against.
	ExpectedFrontierDigest string
	SignedOperation        gonostr.Event
	CommandID              string
	CommandSigner          string
}

// RetentionPreparingLedger is the optional preparation seam.
type RetentionPreparingLedger interface {
	PrepareRetentionPolicySet(context.Context, RetentionPolicyPublishRequest) (*MutationBundle, error)
	PrepareCompactionRecord(context.Context, CompactionRecordPublishRequest) (*MutationBundle, error)
}

// RetentionStateRepository reads the state a retention mutation is judged
// against.
type RetentionStateRepository interface {
	LoadRetentionPolicy(ctx context.Context, repository string) (indexstore.RetentionPolicyRecord, bool, error)
	LoadCompactionFrontier(ctx context.Context, repository string) (CompactionFrontier, error)
}

// CompactionFrontier is what this workspace has accepted so far: the record
// event IDs and the union of everything they pruned.
type CompactionFrontier struct {
	RecordEventIDs []string        `json:"record_event_ids"`
	PrunedEvents   map[string]bool `json:"-"`
}

// Digest is the frontier's stable identity, over the accepted record IDs in
// canonical order. It is the value a caller pins to say which compaction history
// it planned against.
func (f CompactionFrontier) Digest() string {
	ids := append([]string(nil), f.RecordEventIDs...)
	sort.Strings(ids)
	return protocol.FrontierDigest(ids)
}

// IndexstoreRetentionStateRepository reads retention state from the same index
// the indexer writes.
type IndexstoreRetentionStateRepository struct{ Store indexstore.Store }

var _ RetentionStateRepository = IndexstoreRetentionStateRepository{}

func (r IndexstoreRetentionStateRepository) LoadRetentionPolicy(ctx context.Context, repository string) (record indexstore.RetentionPolicyRecord, found bool, err error) {
	if r.Store == nil {
		return record, false, fmt.Errorf("retention indexstore is unavailable")
	}
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("repository projection is unavailable")
		}
		record, found, e = tx.RetentionPolicy(ctx, repository, generation)
		return e
	})
	return
}

// LoadCompactionFrontier reads the accepted compaction records straight from the
// retained corpus.
//
// There is no projection table to read instead, deliberately: the signed records
// ARE the state, and a derived copy would be a second answer to "what has been
// pruned" that could disagree with the first about events nobody can inspect any
// more.
func (r IndexstoreRetentionStateRepository) LoadCompactionFrontier(ctx context.Context, repository string) (CompactionFrontier, error) {
	if r.Store == nil {
		return CompactionFrontier{}, fmt.Errorf("retention indexstore is unavailable")
	}
	frontier := CompactionFrontier{PrunedEvents: map[string]bool{}}
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		inputs, e := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{
			Repository:         repository,
			OperationSelectors: []string{string(protocol.OpRetentionCompact)},
		})
		if e != nil {
			return e
		}
		for _, input := range inputs {
			// Only records this workspace authorized count toward the frontier. An
			// unauthorized record is not part of the compaction history, so a
			// caller must not have to have seen one to publish.
			if input.Authorization.Resolution != indexstore.AuthorizationAllowed ||
				input.Authorization.Decision.Outcome != materializer.AuthorizationAllow {
				continue
			}
			var event gonostr.Event
			if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
				return fmt.Errorf("decode compaction record %s: %w", input.Event.EventID, err)
			}
			operation, err := protocol.ValidateOperationEvent(&event)
			if err != nil || operation.Domain != protocol.DomainRetention {
				continue
			}
			payload, err := protocol.DecodeCompactionRecord(*operation)
			if err != nil {
				return fmt.Errorf("decode compaction record %s: %w", input.Event.EventID, err)
			}
			frontier.RecordEventIDs = append(frontier.RecordEventIDs, input.Event.EventID)
			for _, pruned := range payload.PrunedEvents {
				frontier.PrunedEvents[pruned] = true
			}
		}
		return nil
	})
	sort.Strings(frontier.RecordEventIDs)
	return frontier, err
}

// RetentionMutationPreparer stages retention-domain mutations.
type RetentionMutationPreparer struct{ State RetentionStateRepository }

var _ RetentionPreparingLedger = (*RetentionMutationPreparer)(nil)

// PrepareRetentionPolicySet validates one owner-signed retention window table
// and stages it for durable publication.
func (p *RetentionMutationPreparer) PrepareRetentionPolicySet(ctx context.Context, request RetentionPolicyPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("retention mutation state is unavailable")
	}
	if request.SignedEntity.ID == gonostr.ZeroID || !request.SignedEntity.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&request.SignedEntity)) {
		return nil, fmt.Errorf("retention policy has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&request.SignedEntity)
	if err != nil {
		return nil, err
	}
	if entity.Type != protocol.EntityRetentionPolicy {
		return nil, fmt.Errorf("expected retention policy entity")
	}
	payload, err := protocol.DecodeRetentionPolicy(*entity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("retention policy repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal retention policy signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("retention policy command ID is required")
	}
	current, found, err := p.State.LoadRetentionPolicy(ctx, repository)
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
		return nil, &ConflictError{Resource: "retention-policy:" + repository, Reason: "stale_projection", ExpectedEventID: expected, ActualEventID: actual}
	}
	if found && !unchanged && int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
		return nil, &ConflictError{Resource: "retention-policy:" + repository, Reason: "stale_timestamp"}
	}
	result, _ := json.Marshal(map[string]any{
		"repository": repository, "retention_policy_event_id": request.SignedEntity.ID.Hex(),
		"windows": payload.Windows, "unchanged": unchanged,
	})
	bundle := &MutationBundle{
		BundleID:   stableMutationID("retention-policy", request.CommandID, request.SignedEntity.ID.Hex()),
		Repository: repository, ResourceKind: ResourceKindRetentionPolicy, ResourceID: repository,
		Unchanged: unchanged, EntityEvent: cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult: result, ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// PrepareCompactionRecord validates one owner-signed compaction record and
// stages it for durable publication.
//
// It deliberately does NOT re-prove that the record's pruned events are safe to
// delete. That proof is a fold of the whole corpus, and it belongs where the
// deletion happens -- on every reader that applies the record, against that
// reader's own history -- rather than once, here, on whichever node happened to
// receive the command. What this checks is the things a coordinator is the right
// place to check: that the record is well-formed and owner-signed, that it was
// planned against the retention policy that is current now, and that it does not
// silently overlap a compaction the caller had not seen.
func (p *RetentionMutationPreparer) PrepareCompactionRecord(ctx context.Context, request CompactionRecordPublishRequest) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("retention mutation state is unavailable")
	}
	operation, payload, err := validateCompactionRecordOperation(request.SignedOperation)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || operation.Repository != repository || payload.Repository != repository {
		return nil, fmt.Errorf("compaction record repository mismatch")
	}
	if strings.ToLower(strings.TrimSpace(request.CommandSigner)) != request.SignedOperation.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal compaction record signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("compaction record command ID is required")
	}

	// A compaction with no signed policy behind it is refused loudly rather than
	// accepted as a record of something nobody authorized.
	policy, found, err := p.State.LoadRetentionPolicy(ctx, repository)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &ConflictError{Resource: "compaction:" + repository, Reason: RetentionConflictNoPolicy}
	}
	if payload.RetentionPolicyEventID != policy.EventID {
		return nil, &ConflictError{
			Resource: "compaction:" + repository, Reason: RetentionConflictStalePolicy,
			ExpectedEventID: payload.RetentionPolicyEventID, ActualEventID: policy.EventID,
		}
	}

	frontier, err := p.State.LoadCompactionFrontier(ctx, repository)
	if err != nil {
		return nil, err
	}
	observed := frontier.Digest()
	if expected := strings.TrimSpace(request.ExpectedFrontierDigest); expected != "" && expected != observed {
		return nil, &ConflictError{
			Resource: "compaction:" + repository, Reason: RetentionConflictStaleFrontier,
			ExpectedEventID: expected, ActualEventID: observed,
		}
	}
	// Two records naming the same event would have a reader count one deletion
	// twice, and would let a replayed record be published again as if it were new
	// work. Overlap is refused rather than merged.
	for _, pruned := range payload.PrunedEvents {
		if frontier.PrunedEvents[pruned] {
			return nil, &ConflictError{
				Resource: "compaction:" + repository, Reason: RetentionConflictAlreadyPruned,
				ActualEventID: pruned,
			}
		}
	}

	eventID := request.SignedOperation.ID.Hex()
	result, _ := json.Marshal(map[string]any{
		"repository": repository, "compaction_event_id": eventID,
		"pruned_event_count": len(payload.PrunedEvents),
		"basis_checkpoints":  payload.BasisCheckpoints,
		"projection_digest":  payload.ProjectionDigest,
	})
	bundle := &MutationBundle{
		BundleID:     stableMutationID("compaction", request.CommandID, eventID),
		Repository:   repository,
		ResourceKind: ResourceKindCompaction,
		ResourceID:   repository,
		Operations: []PreparedOperation{{
			Event:          cloneBundleEvent(request.SignedOperation),
			Authorization:  compactionRecordAuthorization(),
			LogicalOrdinal: 0,
		}},
		LegacyResult: result,
	}
	return cloneMutationBundle(bundle), nil
}

// validateCompactionRecordOperation proves a submitted event is a structurally
// valid, correctly identified, caller-signed compaction record before any state
// is consulted.
func validateCompactionRecordOperation(event gonostr.Event) (*protocol.Operation, protocol.CompactionRecordV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.CompactionRecordV1{}, fmt.Errorf("compaction record has an invalid NIP-01 identity or signature")
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return nil, protocol.CompactionRecordV1{}, err
	}
	if operation.Domain != protocol.DomainRetention || operation.Op != protocol.OpRetentionCompact {
		return nil, protocol.CompactionRecordV1{}, fmt.Errorf("expected a retention/compact operation")
	}
	payload, err := protocol.DecodeCompactionRecord(*operation)
	if err != nil {
		return nil, protocol.CompactionRecordV1{}, err
	}
	return operation, payload, nil
}

// compactionRecordAuthorization is the frozen decision the bundle carries. The
// indexer re-derives its own owner-only decision on ingest; this is the
// preparation-time record of what the coordinator admitted, never a substitute
// for that independent check.
func compactionRecordAuthorization() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{
		Outcome:      materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
	}
}

func (h *Handler) dispatchRetentionPolicyQuery(ctx context.Context, params map[string]any) (any, error) {
	if h == nil || h.Retention == nil {
		return nil, fmt.Errorf("retention index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	record, found, err := h.Retention.LoadRetentionPolicy(ctx, repository)
	if err != nil {
		return nil, err
	}
	if !found {
		// Absent is reported as absent, never as an empty window table. A caller
		// that read "no windows" as "a window of zero days" would conclude the
		// whole corpus is prunable, which is the exact inversion of what an absent
		// policy means: keep everything, forever.
		return map[string]any{"repository": repository, "found": false, "windows": []protocol.RetentionWindowV1{}}, nil
	}
	if record.Completeness != indexstore.CompletenessComplete {
		return nil, fmt.Errorf("retention policy projection is incomplete")
	}
	return record, nil
}
