package localdaemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

const (
	DefaultSubscriptionBuffer = 256
	MaxSubscriptionBuffer     = 4096
	DefaultRetryBase          = time.Second
	DefaultRetryMax           = time.Minute
	DefaultStableRecovery     = 30 * time.Second
	DefaultHeartbeatInterval  = 5 * time.Second
	// DefaultScopeDiscoveryInterval is how often the daemon re-plans its entity
	// subscriptions from the org/team coordinates its projections have proven.
	// It is slow on purpose: a new team is rare, and the cost of noticing one a
	// minute late is bounded, while a tight loop would read the index store
	// continuously for an answer that almost never changes.
	DefaultScopeDiscoveryInterval = time.Minute
)

type Config struct {
	Repository         string
	Relays             []string
	IndexPath          string
	MaxEvents          int
	SubscriptionBuffer int
	RetryBase          time.Duration
	RetryMax           time.Duration
	StableRecovery     time.Duration
	HeartbeatInterval  time.Duration
	// ScopeDiscoveryInterval is how often the live subscription set is re-planned
	// against newly discovered organization and team coordinates.
	ScopeDiscoveryInterval time.Duration
	ProtocolVersion        string
	MaterializerVersion    string
}

type Dependencies struct {
	Store      indexstore.Store
	Relay      indexer.RelaySource
	Authorizer indexer.Authorizer
	Status     *Status
	Now        func() time.Time
	Jitter     func(time.Duration) time.Duration
	After      func(time.Duration) <-chan time.Time
	CloseStore bool
	CloseRelay bool
}

func Run(ctx context.Context, config Config, dependencies Dependencies) (runErr error) {
	if ctx == nil {
		return fmt.Errorf("context is nil")
	}
	config, err := normalizeConfig(config)
	if err != nil {
		return err
	}
	if dependencies.Store == nil {
		return fmt.Errorf("index store is required")
	}
	if dependencies.Relay == nil {
		return fmt.Errorf("relay source is required")
	}
	if dependencies.CloseStore {
		defer func() { runErr = errors.Join(runErr, dependencies.Store.Close()) }()
	}
	if dependencies.CloseRelay {
		closer, ok := dependencies.Relay.(io.Closer)
		if !ok {
			return fmt.Errorf("relay source ownership requested but source is not closable")
		}
		defer func() { runErr = errors.Join(runErr, closer.Close()) }()
	}
	now := dependencies.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	after := dependencies.After
	if after == nil {
		after = time.After
	}
	jitter := dependencies.Jitter
	if jitter == nil {
		jitter = defaultJitter
	}
	status := dependencies.Status
	if status == nil {
		status = NewStatus(StatusConfig{Repository: config.Repository, IndexPath: config.IndexPath, Now: now}, dependencies.Store)
	}

	queries, err := liveQueries(config.Repository, indexer.EntityScopes{})
	if err != nil {
		return err
	}
	for _, relay := range config.Relays {
		for _, query := range queries {
			status.RegisterSession(relay, query)
		}
	}
	_, err = localindex.Refresh(ctx, localindex.Config{
		Repository: config.Repository, Relays: config.Relays, IndexPath: config.IndexPath,
		MaxEvents: config.MaxEvents, ProtocolVersion: config.ProtocolVersion,
		MaterializerVersion: config.MaterializerVersion, AllowIncomplete: true,
	}, localindex.Dependencies{
		Store: dependencies.Store, Relay: dependencies.Relay, Authorizer: dependencies.Authorizer, Now: now,
	})
	if err != nil {
		return err
	}
	status.SetInitialRefreshComplete()
	if err := status.Refresh(ctx); err != nil {
		return err
	}

	observed, err := NewObservedSource(dependencies.Relay, status)
	if err != nil {
		return err
	}
	idx, err := indexer.New(dependencies.Store, dependencies.Authorizer, observed, indexer.Options{
		MaxBackfillEvents: config.MaxEvents, SubscriptionBufferSize: config.SubscriptionBuffer,
		Materializer: materializer.Config{ProtocolVersion: config.ProtocolVersion, MaterializerVersion: config.MaterializerVersion},
	})
	if err != nil {
		return err
	}

	var workers sync.WaitGroup
	supervisor := &scopeSupervisor{
		idx: idx, status: status, config: config, now: now, after: after, jitter: jitter,
		workers: &workers, running: map[string]bool{},
	}
	supervisorDone := make(chan struct{})
	go func() {
		defer close(supervisorDone)
		supervisor.run(ctx)
	}()
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(config.HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				status.Beat()
			}
		}
	}()

	<-ctx.Done()
	// The supervisor is the only producer of workers, so joining it before
	// waiting on them is what makes the wait a wait rather than a race.
	<-supervisorDone
	workers.Wait()
	<-heartbeatDone
	return ctx.Err()
}

// scopeSupervisor keeps the live subscription set equal to the query plan for
// the scopes the workspace has proven so far.
//
// It re-plans rather than planning once because scope discovery is not a
// startup event: a team created after the daemon started arrives on the
// organization-anchored subscription, and its grants are anchored at a
// coordinate no running subscription names. Planning once would leave that
// team's authorization evidence unreachable until the next restart, which is
// the same silence this issue is about, only later.
type scopeSupervisor struct {
	idx    *indexer.Indexer
	status *Status
	config Config
	now    func() time.Time
	after  func(time.Duration) <-chan time.Time
	jitter func(time.Duration) time.Duration

	workers *sync.WaitGroup
	running map[string]bool
}

func (s *scopeSupervisor) run(ctx context.Context) {
	ticker := time.NewTicker(s.config.ScopeDiscoveryInterval)
	defer ticker.Stop()
	for {
		// The repository-anchored queries are startable with no discovery at
		// all, so a failed read -- or a discovered scope the plan refuses --
		// narrows the round rather than skipping it and leaving the daemon with
		// no subscriptions. One corrupt team coordinate must not be able to
		// silence the operation and checkpoint streams.
		scopes, err := s.idx.DiscoverEntityScopes(ctx, s.config.Repository)
		if err != nil {
			scopes = indexer.EntityScopes{}
		}
		if reconcileErr := s.reconcile(ctx, scopes); reconcileErr != nil {
			_ = s.reconcile(ctx, indexer.EntityScopes{})
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// reconcile starts a worker for every planned query not already running.
// Queries are never stopped: a scope only leaves the plan when its projection
// is gone, and tearing a subscription down on that basis would discard
// resumption evidence for a coordinate that may reappear in the next round.
func (s *scopeSupervisor) reconcile(ctx context.Context, scopes indexer.EntityScopes) error {
	queries, err := liveQueries(s.config.Repository, scopes)
	if err != nil {
		return err
	}
	for _, relay := range s.config.Relays {
		for _, query := range queries {
			key := relay + "\n" + string(query.Stream) + "\n" + query.Digest
			if s.running[key] {
				continue
			}
			s.running[key] = true
			s.status.RegisterSession(relay, query)
			relay, query := relay, query
			s.workers.Add(1)
			go func() {
				defer s.workers.Done()
				runWorker(ctx, s.idx, s.status, s.config, relay, query, s.now, s.after, s.jitter)
			}()
		}
	}
	return nil
}

func runWorker(
	ctx context.Context,
	idx *indexer.Indexer,
	status *Status,
	config Config,
	relay string,
	query indexer.FilterSet,
	now func() time.Time,
	after func(time.Duration) <-chan time.Time,
	jitter func(time.Duration) time.Duration,
) {
	attempt := 0
	for {
		if ctx.Err() != nil {
			status.Stopped(relay, query)
			return
		}
		status.AttemptStarted(relay, query, attempt)
		result, _ := idx.RecoverAndSubscribe(ctx, indexer.RepositoryStream{
			Repository: config.Repository, Relay: relay, Query: query, UpperBound: now().UTC().Unix(),
		})
		status.AttemptFinished(relay, query, result)
		_ = status.Refresh(context.WithoutCancel(ctx))
		if ctx.Err() != nil {
			status.Stopped(relay, query)
			return
		}
		if stableSession(result, config.StableRecovery) {
			attempt = 0
		}
		attempt++
		delay := retryDelay(config.RetryBase, config.RetryMax, attempt, jitter)
		next := now().UTC().Add(delay)
		status.RetryScheduled(relay, query, attempt, next)
		select {
		case <-ctx.Done():
			status.Stopped(relay, query)
			return
		case <-after(delay):
		}
	}
}

func retryDelay(base, maximum time.Duration, attempt int, jitter func(time.Duration) time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := base
	for step := 1; step < attempt && delay < maximum; step++ {
		if delay > maximum/2 {
			delay = maximum
			break
		}
		delay *= 2
	}
	if delay > maximum {
		delay = maximum
	}
	candidate := jitter(delay)
	minimum, upper := delay*8/10, delay*12/10
	if candidate < minimum {
		candidate = minimum
	}
	if candidate > upper {
		candidate = upper
	}
	if candidate > maximum {
		candidate = maximum
	}
	return candidate
}

func defaultJitter(delay time.Duration) time.Duration {
	factor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(delay) * factor)
}

func stableSession(result indexer.SubscriptionResult, minimum time.Duration) bool {
	if result.Backfill.Coverage.NetworkState != indexstore.CompletenessComplete || result.Backfill.Session.CompletedAt.IsZero() || result.Session.CompletedAt.IsZero() {
		return false
	}
	return result.Session.CompletedAt.Sub(result.Backfill.Session.CompletedAt) >= minimum
}

// liveQueries is the daemon's whole live subscription set for one repository at
// one set of discovered scopes.
//
// The entity half is scope-anchored, not repository-anchored: a team entity
// tags its organization and a role grant tags its team, so the coordinates the
// workspace has already proven are what make that evidence reachable at all.
// Passing an empty scope set is the honest starting position of a fresh
// workspace, and yields exactly the repository-anchored queries.
func liveQueries(repository string, scopes indexer.EntityScopes) ([]indexer.FilterSet, error) {
	operations, err := indexer.OperationFilters(repository, indexer.QueryBounds{})
	if err != nil {
		return nil, err
	}
	checkpoints, err := indexer.CheckpointFilters(repository, indexer.QueryBounds{})
	if err != nil {
		return nil, err
	}
	entities, err := indexer.EntityQueryPlan(repository, scopes, indexer.QueryBounds{})
	if err != nil {
		return nil, err
	}
	return append([]indexer.FilterSet{operations, checkpoints}, entities...), nil
}

func normalizeConfig(config Config) (Config, error) {
	coordinate, err := nip34.ParseRepositoryAddress(strings.TrimSpace(config.Repository))
	if err != nil {
		return Config{}, err
	}
	config.Repository = nip34.RepoAddress(coordinate.Owner, coordinate.RepoID)
	seen := map[string]struct{}{}
	config.Relays = append([]string(nil), config.Relays...)
	for index, relay := range config.Relays {
		relay = strings.TrimSpace(relay)
		parsed, parseErr := url.Parse(relay)
		canonical := gonostr.NormalizeURL(relay)
		if parseErr != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Host == "" || canonical == "" {
			return Config{}, fmt.Errorf("invalid relay URL %q", relay)
		}
		relay = canonical
		if _, duplicate := seen[relay]; duplicate {
			config.Relays[index] = ""
			continue
		}
		seen[relay] = struct{}{}
		config.Relays[index] = relay
	}
	config.Relays = compactStrings(config.Relays)
	sort.Strings(config.Relays)
	if len(config.Relays) == 0 || len(config.Relays) > 16 {
		return Config{}, fmt.Errorf("one to sixteen relays are required")
	}
	if config.MaxEvents <= 0 {
		config.MaxEvents = localindex.DefaultMaxEvents
	}
	if config.SubscriptionBuffer == 0 {
		config.SubscriptionBuffer = DefaultSubscriptionBuffer
	}
	if config.SubscriptionBuffer < 1 || config.SubscriptionBuffer > MaxSubscriptionBuffer {
		return Config{}, fmt.Errorf("subscription buffer must be between 1 and %d", MaxSubscriptionBuffer)
	}
	if config.RetryBase == 0 {
		config.RetryBase = DefaultRetryBase
	}
	if config.RetryMax == 0 {
		config.RetryMax = DefaultRetryMax
	}
	if config.RetryBase <= 0 || config.RetryMax < config.RetryBase {
		return Config{}, fmt.Errorf("retry durations must be positive and retry max must not be below retry base")
	}
	if config.StableRecovery <= 0 {
		config.StableRecovery = DefaultStableRecovery
	}
	if config.HeartbeatInterval <= 0 {
		config.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if config.ScopeDiscoveryInterval <= 0 {
		config.ScopeDiscoveryInterval = DefaultScopeDiscoveryInterval
	}
	if config.ProtocolVersion == "" {
		config.ProtocolVersion = localindex.DefaultProtocolVersion
	}
	if config.MaterializerVersion == "" {
		config.MaterializerVersion = localindex.DefaultMaterializerVersion
	}
	return config, nil
}

func compactStrings(values []string) []string {
	output := values[:0]
	for _, value := range values {
		if value != "" {
			output = append(output, value)
		}
	}
	return output
}
