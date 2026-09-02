package localindex

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// Dependencies are injected so refresh is deterministic and portable in tests.
type Dependencies struct {
	Store         indexstore.Store
	Relay         indexer.RelaySource
	Authorizer    indexer.Authorizer
	Now           func() time.Time
	FTS5Available bool
	FTS5Enabled   bool
	Compatibility func(context.Context) (CompatibilityReport, error)
}

// Refresh performs one bounded verified V3 refresh and atomic rebuild. The
// compatibility callback runs only after complete coverage and activation.
func Refresh(ctx context.Context, config Config, dependencies Dependencies) (report SyncReport, err error) {
	if ctx == nil {
		return SyncReport{}, fmt.Errorf("context is nil")
	}
	if dependencies.Store == nil {
		return SyncReport{}, fmt.Errorf("index store is required")
	}
	if dependencies.Relay == nil {
		return SyncReport{}, fmt.Errorf("relay source is required")
	}
	config, err = normalizeConfig(config)
	if err != nil {
		return SyncReport{}, err
	}
	now := dependencies.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	started := now().UTC()
	if config.UpperBound == 0 {
		config.UpperBound = started.Unix()
	}
	report = SyncReport{
		Schema: ReportSchemaV1, Repository: config.Repository, IndexPath: config.IndexPath,
		UpperBound: config.UpperBound, StartedAt: started,
		FTS5Available: dependencies.FTS5Available, FTS5Enabled: dependencies.FTS5Enabled,
		Compatibility: CompatibilityReport{State: CompatibilityNotRequested}, Scans: []ScanReport{},
	}
	defer func() { report.CompletedAt = now().UTC() }()

	report.IndexSchemaVersion, err = dependencies.Store.SchemaVersion(ctx)
	if err != nil {
		return report, err
	}
	report.PreviousGeneration, err = activeGeneration(ctx, dependencies.Store, config.Repository)
	if err != nil {
		return report, err
	}
	idx, err := indexer.New(dependencies.Store, dependencies.Authorizer, dependencies.Relay, indexer.Options{
		MaxBackfillEvents: config.MaxEvents,
		Materializer:      materializer.Config{ProtocolVersion: config.ProtocolVersion, MaterializerVersion: config.MaterializerVersion},
	})
	if err != nil {
		return report, err
	}

	bounds := indexer.QueryBounds{Until: &config.UpperBound}
	operations, err := indexer.OperationFilters(config.Repository, bounds)
	if err != nil {
		return report, err
	}
	checkpoints, err := indexer.CheckpointFilters(config.Repository, bounds)
	if err != nil {
		return report, err
	}
	entities, err := indexer.EntityQueryPlan(config.Repository, indexer.EntityScopes{}, bounds)
	if err != nil {
		return report, err
	}

	executed := map[string]bool{}
	var scanErr error
	scan := func(queries []indexer.FilterSet) error {
		for _, relay := range config.Relays {
			for _, query := range queries {
				if contextErr := ctx.Err(); contextErr != nil {
					report.Incomplete = true
					return contextErr
				}
				stream := indexer.RepositoryStream{
					Repository: config.Repository, Relay: relay, Query: query,
					UpperBound:     config.UpperBound,
					ScanGeneration: fmt.Sprintf("sync-%d", config.UpperBound),
				}
				result, scanError := idx.BackfillStream(ctx, stream)
				report.Scans = append(report.Scans, summarizeScan(result, relay, query, scanError))
				scanErr = errors.Join(scanErr, scanError)
			}
		}
		for _, query := range queries {
			executed[queryKey(query)] = true
		}
		return nil
	}

	if err := scan(append([]indexer.FilterSet{operations, checkpoints}, entities...)); err != nil {
		return report, err
	}

	// A collaboration entity's `a` tag is its own scope, and only an
	// organization's is the repository: a team is anchored at its organization
	// and a role grant at its team. A fresh workspace cannot name those
	// coordinates before it has read them, so the entity plan is replanned from
	// what the previous round actually landed until it stops growing. The loop
	// is bounded by the anchor chain's depth, not by a deadline.
	for round := 1; round < indexer.EntityBootstrapRounds; round++ {
		scopes, scopeErr := idx.DiscoverEntityScopes(ctx, config.Repository)
		if scopeErr != nil {
			return report, errors.Join(scanErr, scopeErr)
		}
		planned, planErr := indexer.EntityQueryPlan(config.Repository, scopes, bounds)
		if planErr != nil {
			return report, errors.Join(scanErr, planErr)
		}
		// The report carries the last discovery, not the last one that added a
		// query: a round that found the scopes already covered still found them,
		// and reporting nothing there would misrepresent a settled bootstrap as
		// one that never discovered anything.
		report.EntityScopes = scopes
		fresh := make([]indexer.FilterSet, 0, len(planned))
		for _, query := range planned {
			if !executed[queryKey(query)] {
				fresh = append(fresh, query)
			}
		}
		if len(fresh) == 0 {
			break
		}
		if err := scan(fresh); err != nil {
			return report, err
		}
	}

	report.Rebuild, err = idx.RebuildRepository(ctx, config.Repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto})
	if err != nil {
		report.Incomplete = true
		return report, errors.Join(scanErr, err)
	}
	report.ActiveGeneration, err = activeGeneration(ctx, dependencies.Store, config.Repository)
	if err != nil {
		return report, err
	}
	report.Coverage, err = idx.Coverage(ctx, config.Repository)
	if err != nil {
		return report, err
	}
	report.Incomplete = scanErr != nil || report.Coverage.State != indexstore.CompletenessComplete || len(report.Coverage.OpenGaps) != 0
	if report.Incomplete {
		report.Compatibility.State = CompatibilityNotUpdatedIncomplete
		incompleteErr := errors.Join(indexstore.ErrHistoryIncomplete, scanErr)
		if config.AllowIncomplete {
			return report, nil
		}
		return report, incompleteErr
	}

	if dependencies.Compatibility != nil {
		compatibility, compatibilityErr := dependencies.Compatibility(ctx)
		if compatibilityErr != nil {
			report.Compatibility = CompatibilityReport{State: CompatibilityFailed, Error: compatibilityErr.Error()}
			return report, compatibilityErr
		}
		compatibility.State = CompatibilityUpdated
		report.Compatibility = compatibility
	}
	return report, nil
}

// queryKey identifies one planned query by the same pair its cursor and
// coverage evidence are keyed on, so a replanned round re-scans only what the
// previous rounds had no coordinate for.
func queryKey(query indexer.FilterSet) string {
	return string(query.Stream) + "\n" + query.Digest
}

func summarizeScan(scan indexer.ScanResult, relay string, query indexer.FilterSet, scanErr error) ScanReport {
	outcomes := make(map[indexer.IngestStatus]int)
	for _, result := range scan.Results {
		outcomes[result.Status]++
	}
	report := ScanReport{
		Relay: relay, Stream: query.Stream, FilterDigest: query.Digest,
		ScanGeneration: scan.Session.ScanGeneration, LowerBound: scan.Session.LowerBound, UpperBound: scan.Session.UpperBound,
		EventCount: len(scan.Results), Outcomes: outcomes, Cursor: scan.Cursor, Coverage: scan.Coverage,
		Truncated: scan.Session.Truncated, Reason: scan.Session.Reason,
	}
	if report.ScanGeneration == "" {
		report.ScanGeneration = scan.Cursor.ScanGeneration
	}
	if scanErr != nil {
		report.Error = scanErr.Error()
	}
	return report
}

func activeGeneration(ctx context.Context, store indexstore.Store, repository string) (string, error) {
	var generation string
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var found bool
		var err error
		generation, found, err = tx.ActiveGeneration(ctx, repository)
		if err != nil || found {
			return err
		}
		generation = ""
		return nil
	})
	return generation, err
}

func normalizeConfig(config Config) (Config, error) {
	coordinate, err := nip34.ParseRepositoryAddress(strings.TrimSpace(config.Repository))
	if err != nil {
		return Config{}, err
	}
	config.Repository = nip34.RepoAddress(coordinate.Owner, coordinate.RepoID)
	seen := map[string]struct{}{}
	relays := make([]string, 0, len(config.Relays))
	for _, relay := range config.Relays {
		relay = strings.TrimSpace(relay)
		parsed, parseErr := url.Parse(relay)
		if parseErr != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Host == "" {
			return Config{}, fmt.Errorf("invalid relay URL %q", relay)
		}
		if _, duplicate := seen[relay]; duplicate {
			continue
		}
		seen[relay] = struct{}{}
		relays = append(relays, relay)
	}
	if len(relays) == 0 || len(relays) > 16 {
		return Config{}, fmt.Errorf("one to sixteen relays are required")
	}
	sort.Strings(relays)
	config.Relays = relays
	if config.MaxEvents <= 0 {
		config.MaxEvents = DefaultMaxEvents
	}
	if config.ProtocolVersion == "" {
		config.ProtocolVersion = DefaultProtocolVersion
	}
	if config.MaterializerVersion == "" {
		config.MaterializerVersion = DefaultMaterializerVersion
	}
	if config.UpperBound < 0 {
		return Config{}, fmt.Errorf("upper bound must be non-negative")
	}
	return config, nil
}
