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
	"github.com/chebizarro/nostrig/internal/protocol"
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
	entities, err := indexer.CollaborationEntityFilters(config.Repository, []protocol.EntityType{
		protocol.EntityMemorySnapshot, protocol.EntityFormula, protocol.EntityMoleculeRun,
		// A repository-scoped workflow configuration carries the repository as
		// its own scope tag, so it is bootstrapped here. A team-scoped one tags
		// its team coordinate instead and needs the caller to name that scope
		// through WorkflowConfigurationEntityFilters.
		protocol.EntityWorkflowConfiguration,
	}, bounds)
	if err != nil {
		return report, err
	}
	queries := []indexer.FilterSet{operations, checkpoints, entities}

	var scanErr error
	for _, relay := range config.Relays {
		for _, query := range queries {
			if contextErr := ctx.Err(); contextErr != nil {
				report.Incomplete = true
				return report, contextErr
			}
			stream := indexer.RepositoryStream{
				Repository: config.Repository, Relay: relay, Query: query,
				UpperBound:     config.UpperBound,
				ScanGeneration: fmt.Sprintf("sync-%d", config.UpperBound),
			}
			scan, scanError := idx.BackfillStream(ctx, stream)
			report.Scans = append(report.Scans, summarizeScan(scan, relay, query, scanError))
			scanErr = errors.Join(scanErr, scanError)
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
