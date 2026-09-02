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
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	DefaultSubscriptionBuffer = 256
	MaxSubscriptionBuffer     = 4096
	DefaultRetryBase          = time.Second
	DefaultRetryMax           = time.Minute
	DefaultStableRecovery     = 30 * time.Second
	DefaultHeartbeatInterval  = 5 * time.Second
)

type Config struct {
	Repository          string
	Relays              []string
	IndexPath           string
	MaxEvents           int
	SubscriptionBuffer  int
	RetryBase           time.Duration
	RetryMax            time.Duration
	StableRecovery      time.Duration
	HeartbeatInterval   time.Duration
	ProtocolVersion     string
	MaterializerVersion string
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

	queries, err := liveQueries(config.Repository)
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
	for _, relay := range config.Relays {
		for _, query := range queries {
			relay, query := relay, query
			workers.Add(1)
			go func() {
				defer workers.Done()
				runWorker(ctx, idx, status, config, relay, query, now, after, jitter)
			}()
		}
	}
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
	workers.Wait()
	<-heartbeatDone
	return ctx.Err()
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

func liveQueries(repository string) ([]indexer.FilterSet, error) {
	operations, err := indexer.OperationFilters(repository, indexer.QueryBounds{})
	if err != nil {
		return nil, err
	}
	checkpoints, err := indexer.CheckpointFilters(repository, indexer.QueryBounds{})
	if err != nil {
		return nil, err
	}
	entities, err := indexer.CollaborationEntityFilters(repository, []protocol.EntityType{
		protocol.EntityMemorySnapshot, protocol.EntityFormula, protocol.EntityMoleculeRun,
		// A repository-scoped workflow configuration carries the repository as
		// its own scope tag, so it is bootstrapped here. A team-scoped one tags
		// its team coordinate instead and needs the caller to name that scope
		// through WorkflowConfigurationEntityFilters.
		protocol.EntityWorkflowConfiguration,
	}, indexer.QueryBounds{})
	if err != nil {
		return nil, err
	}
	return []indexer.FilterSet{operations, checkpoints, entities}, nil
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
