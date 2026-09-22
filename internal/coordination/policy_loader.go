// Package coordination resolves immutable repository policy evidence and turns
// it into fail-closed materializer authorization decisions.
package coordination

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var ErrPolicyUnresolved = errors.New("repository policy unresolved")

// ErrPolicyBelowFloor reports a relay-selected current policy older than the
// durable revision floor this workspace has already accepted. It is the
// rollback-resistance sentinel behind ErrPolicyUnresolved: a withholding relay
// set cannot move "current policy" backwards across a TTL expiry once a floor
// has been persisted.
var ErrPolicyBelowFloor = errors.New("repository policy is below the persisted revision floor")

// RepositoryPolicyResolver resolves either the deterministic current policy or
// one exact immutable event revision.
type RepositoryPolicyResolver interface {
	ResolveCurrent(context.Context, string) (ResolvedPolicy, error)
	ResolveRevision(context.Context, string, string) (ResolvedPolicy, error)
}

// ResolvedPolicy is verified policy evidence. EventID and PolicyCoordinate are
// immutable references suitable for journals and authorization records.
type ResolvedPolicy struct {
	Event            gonostr.Event             `json:"event"`
	Policy           protocol.RepositoryPolicy `json:"policy"`
	Repository       string                    `json:"repository"`
	RepositoryOwner  string                    `json:"repository_owner"`
	PolicyCoordinate string                    `json:"policy_coordinate"`
	EventID          string                    `json:"event_id"`
}

// PolicyEventFetcher is the narrow relay client seam used by PolicyLoader.
type PolicyEventFetcher interface {
	Fetch(context.Context, []string, gonostr.Filter) ([]*gonostr.Event, error)
}

// PolicyLoaderOptions configures independent per-relay policy lookup.
type PolicyLoaderOptions struct {
	Fetcher    PolicyEventFetcher
	Relays     []string
	CurrentTTL time.Duration
	Now        func() time.Time
	// Floor persists the newest accepted policy revision across restarts and
	// generation swaps. A nil floor leaves the loader memory-only, which is the
	// behavior every caller that has no index store keeps.
	Floor PolicyFloorStore
}

// PolicyFloorStore is the durable revision-floor seam. IndexstorePolicyFloor
// adapts an indexstore.Store to it.
type PolicyFloorStore interface {
	PolicyRevisionFloor(context.Context, string) (indexstore.PolicyRevisionFloorRecord, bool, error)
	AdvancePolicyRevisionFloor(context.Context, indexstore.PolicyRevisionFloorRecord) (indexstore.PolicyRevisionFloorRecord, error)
}

// IndexstorePolicyFloor adapts an indexstore.Store to the PolicyFloorStore
// seam. The projection methods live on the store's transaction interfaces, so
// the adapter opens one short transaction per call.
type IndexstorePolicyFloor struct {
	Store indexstore.Store
}

func (f IndexstorePolicyFloor) PolicyRevisionFloor(ctx context.Context, repository string) (indexstore.PolicyRevisionFloorRecord, bool, error) {
	var record indexstore.PolicyRevisionFloorRecord
	var found bool
	if f.Store == nil {
		return record, false, nil
	}
	err := f.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.PolicyRevisionFloor(ctx, repository)
		return e
	})
	return record, found, err
}

func (f IndexstorePolicyFloor) AdvancePolicyRevisionFloor(ctx context.Context, candidate indexstore.PolicyRevisionFloorRecord) (indexstore.PolicyRevisionFloorRecord, error) {
	var record indexstore.PolicyRevisionFloorRecord
	if f.Store == nil {
		return record, fmt.Errorf("policy floor store is nil")
	}
	err := f.Store.Write(ctx, func(tx indexstore.WriteTx) error {
		var e error
		record, e = tx.AdvancePolicyRevisionFloor(ctx, candidate)
		return e
	})
	return record, err
}

type currentPolicyCacheEntry struct {
	policy    ResolvedPolicy
	expiresAt time.Time
}

// PolicyLoader verifies owner-signed kind-30910 repository policies. Immutable
// revision results have no expiry; current selections have a bounded TTL.
type PolicyLoader struct {
	fetcher    PolicyEventFetcher
	relays     []string
	currentTTL time.Duration
	now        func() time.Time
	floor      PolicyFloorStore

	mu        sync.RWMutex
	current   map[string]currentPolicyCacheEntry
	revisions map[string]ResolvedPolicy
}

func NewPolicyLoader(options PolicyLoaderOptions) *PolicyLoader {
	fetcher := options.Fetcher
	if fetcher == nil {
		fetcher = nip34.NewClient()
	}
	ttl := options.CurrentTTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	relays := sortedUniqueNonEmpty(options.Relays)
	return &PolicyLoader{
		fetcher: fetcher, relays: relays, currentTTL: ttl, now: now, floor: options.Floor,
		current: make(map[string]currentPolicyCacheEntry), revisions: make(map[string]ResolvedPolicy),
	}
}

func (l *PolicyLoader) ResolveCurrent(ctx context.Context, repository string) (ResolvedPolicy, error) {
	if l == nil {
		return ResolvedPolicy{}, unresolvedError("policy loader is nil")
	}
	if _, err := nip34.ParseRepositoryAddress(repository); err != nil {
		return ResolvedPolicy{}, err
	}
	l.mu.RLock()
	cached, found := l.current[repository]
	l.mu.RUnlock()
	if found && l.now().Before(cached.expiresAt) {
		return cloneResolvedPolicy(cached.policy), nil
	}
	candidates, err := l.fetchCandidates(ctx, repository, "")
	if err != nil {
		return ResolvedPolicy{}, err
	}
	winner := candidates[len(candidates)-1]
	if err := l.applyFloor(ctx, repository, winner); err != nil {
		return ResolvedPolicy{}, err
	}
	now := l.now()
	l.mu.Lock()
	for _, candidate := range candidates {
		l.revisions[revisionCacheKey(repository, candidate.EventID)] = cloneResolvedPolicy(candidate)
	}
	l.current[repository] = currentPolicyCacheEntry{policy: cloneResolvedPolicy(winner), expiresAt: now.Add(l.currentTTL)}
	l.mu.Unlock()
	return cloneResolvedPolicy(winner), nil
}

func (l *PolicyLoader) ResolveRevision(ctx context.Context, repository, policyEventID string) (ResolvedPolicy, error) {
	if l == nil {
		return ResolvedPolicy{}, unresolvedError("policy loader is nil")
	}
	if _, err := nip34.ParseRepositoryAddress(repository); err != nil {
		return ResolvedPolicy{}, err
	}
	id, err := gonostr.IDFromHex(policyEventID)
	if err != nil || id.Hex() != policyEventID {
		return ResolvedPolicy{}, fmt.Errorf("invalid policy event ID %q", policyEventID)
	}
	key := revisionCacheKey(repository, policyEventID)
	l.mu.RLock()
	cached, found := l.revisions[key]
	l.mu.RUnlock()
	if found {
		return cloneResolvedPolicy(cached), nil
	}
	candidates, err := l.fetchCandidates(ctx, repository, policyEventID)
	if err != nil {
		return ResolvedPolicy{}, err
	}
	for _, candidate := range candidates {
		if candidate.EventID == policyEventID {
			l.mu.Lock()
			l.revisions[key] = cloneResolvedPolicy(candidate)
			l.mu.Unlock()
			return cloneResolvedPolicy(candidate), nil
		}
	}
	return ResolvedPolicy{}, unresolvedError("policy revision %s was not returned", policyEventID)
}

func (l *PolicyLoader) fetchCandidates(ctx context.Context, repository, policyEventID string) ([]ResolvedPolicy, error) {
	if ctx == nil {
		return nil, unresolvedError("context is nil")
	}
	if len(l.relays) == 0 {
		return nil, unresolvedError("no policy relays configured")
	}
	coordinate, err := nip34.ParseRepositoryAddress(repository)
	if err != nil {
		return nil, err
	}
	owner, _ := gonostr.PubKeyFromHex(coordinate.Owner)
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		return nil, err
	}
	filter := gonostr.Filter{
		Kinds:   []gonostr.Kind{gonostr.Kind(protocol.KindCollaborationEntity)},
		Authors: []gonostr.PubKey{owner},
		Tags: gonostr.TagMap{
			protocol.TagD:       []string{d},
			protocol.TagAddress: []string{repository},
			protocol.TagTopic:   []string{protocol.EntityPolicy.Topic()},
		},
	}
	if policyEventID != "" {
		id, _ := gonostr.IDFromHex(policyEventID)
		filter.IDs = []gonostr.ID{id}
	}

	seen := make(map[string]struct{})
	candidates := make([]ResolvedPolicy, 0)
	fetchFailures := 0
	for _, relay := range l.relays {
		events, fetchErr := l.fetcher.Fetch(ctx, []string{relay}, filter)
		if fetchErr != nil {
			fetchFailures++
			continue
		}
		for _, event := range events {
			candidate, candidateErr := resolvePolicyCandidate(event, repository, d)
			if candidateErr != nil {
				continue
			}
			if policyEventID != "" && candidate.EventID != policyEventID {
				continue
			}
			if _, duplicate := seen[candidate.EventID]; duplicate {
				continue
			}
			seen[candidate.EventID] = struct{}{}
			candidates = append(candidates, candidate)
		}
	}
	// Current selection is only authoritative when every configured relay query
	// completed. An older permissive candidate from a successful relay must not
	// become an allow while another relay that may hold a newer policy is down.
	if policyEventID == "" && fetchFailures > 0 {
		return nil, unresolvedError("current policy evidence is incomplete; %d of %d relay queries failed", fetchFailures, len(l.relays))
	}
	if len(candidates) == 0 {
		if fetchFailures > 0 {
			return nil, unresolvedError("no valid policy evidence; %d of %d relay queries failed", fetchFailures, len(l.relays))
		}
		return nil, unresolvedError("no valid policy evidence found")
	}
	// Order candidates so the winner is the last element, delegating the NIP-01
	// replaceable tie-break to the shared indexstore.ReplaceableEntityWins (the
	// mirror of web supersedes()). less(i,j) holds when j supersedes i, so the
	// revision that supersedes every other -- later created_at, or lowest event
	// id on an equal created_at -- sorts last and is taken as candidates[len-1].
	// Routing through the shared helper keeps this in lockstep with the indexer
	// fold; do not let it drift back to highest-ID-wins.
	sort.Slice(candidates, func(i, j int) bool {
		return indexstore.ReplaceableEntityWins(
			int64(candidates[i].Event.CreatedAt), candidates[i].EventID,
			int64(candidates[j].Event.CreatedAt), candidates[j].EventID)
	})
	return candidates, nil
}

func resolvePolicyCandidate(event *gonostr.Event, repository, expectedD string) (ResolvedPolicy, error) {
	coordinate, err := nip34.VerifyRepositoryOwnerEvent(event, repository)
	if err != nil {
		return ResolvedPolicy{}, err
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(event)
	if err != nil {
		return ResolvedPolicy{}, err
	}
	if entity.Type != protocol.EntityPolicy || entity.Scope != repository || entity.ID != "current" {
		return ResolvedPolicy{}, fmt.Errorf("policy entity does not match requested repository")
	}
	policy, err := protocol.DecodeRepositoryPolicy(*entity)
	if err != nil {
		return ResolvedPolicy{}, err
	}
	return ResolvedPolicy{
		Event: *cloneEvent(event), Policy: policy, Repository: repository,
		RepositoryOwner:  coordinate.Owner,
		PolicyCoordinate: fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, coordinate.Owner, expectedD),
		EventID:          event.ID.Hex(),
	}, nil
}

func unresolvedError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPolicyUnresolved, fmt.Sprintf(format, args...))
}

// applyFloor refuses a relay-selected current policy that is older than the
// persisted floor and otherwise advances the floor to the winner. It fails
// closed on any floor read or write error: an unverifiable floor is treated the
// same as a stale one.
func (l *PolicyLoader) applyFloor(ctx context.Context, repository string, winner ResolvedPolicy) error {
	if l.floor == nil {
		return nil
	}
	floor, found, err := l.floor.PolicyRevisionFloor(ctx, repository)
	if err != nil {
		return unresolvedError("read policy revision floor: %v", err)
	}
	if found && !resolvedAtOrAboveFloor(floor, winner) {
		return fmt.Errorf("%w: revision %s is below the persisted floor %s: %w",
			ErrPolicyUnresolved, winner.EventID, floor.EventID, ErrPolicyBelowFloor)
	}
	if _, err := l.floor.AdvancePolicyRevisionFloor(ctx, indexstore.PolicyRevisionFloorRecord{
		Repository: repository, CreatedAt: int64(winner.Event.CreatedAt), EventID: winner.EventID,
	}); err != nil {
		return unresolvedError("advance policy revision floor: %v", err)
	}
	return nil
}

func resolvedAtOrAboveFloor(floor indexstore.PolicyRevisionFloorRecord, winner ResolvedPolicy) bool {
	// "At or above the floor" means the winner is the floor revision itself or
	// supersedes it under the NIP-01 replaceable rule (lowest event id wins on an
	// equal created_at). Mirrors indexer.policyFloorAllows via the shared
	// indexstore.ReplaceableEntityWins; the old highest-id ">=" would reject the
	// NIP-01 winner of a same-second pair and wedge policy resolution fail-closed.
	winnerAt := int64(winner.Event.CreatedAt)
	if floor.CreatedAt == winnerAt && floor.EventID == winner.EventID {
		return true
	}
	return indexstore.ReplaceableEntityWins(floor.CreatedAt, floor.EventID, winnerAt, winner.EventID)
}

func revisionCacheKey(repository, eventID string) string { return repository + "\x00" + eventID }

func sortedUniqueNonEmpty(values []string) []string {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			set[value] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func cloneResolvedPolicy(value ResolvedPolicy) ResolvedPolicy {
	value.Event = *cloneEvent(&value.Event)
	value.Policy.Writers = append([]string(nil), value.Policy.Writers...)
	value.Policy.CheckpointPublishers = append([]string(nil), value.Policy.CheckpointPublishers...)
	value.Policy.Coordination.Authorities = append([]string(nil), value.Policy.Coordination.Authorities...)
	return value
}

func cloneEvent(event *gonostr.Event) *gonostr.Event {
	if event == nil {
		return nil
	}
	clone := *event
	clone.Tags = make(gonostr.Tags, len(event.Tags))
	for index, tag := range event.Tags {
		clone.Tags[index] = append(gonostr.Tag(nil), tag...)
	}
	return &clone
}
