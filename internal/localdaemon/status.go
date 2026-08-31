package localdaemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
)

const StatusSchemaV1 = "manifest.daemon-status.v1"

const (
	SessionRecovering SessionState = "recovering"
	SessionSubscribed SessionState = "subscribed"
	SessionRetrying   SessionState = "retrying"
	SessionStopped    SessionState = "stopped"
)

type SessionState string

type CursorSnapshot struct {
	BoundarySecond int64     `json:"boundary_second"`
	BoundaryIDs    []string  `json:"boundary_ids"`
	ScanGeneration string    `json:"scan_generation,omitempty"`
	LowerBound     int64     `json:"lower_bound"`
	UpperBound     int64     `json:"upper_bound"`
	LastSuccessAt  time.Time `json:"last_success_at,omitempty"`
}

type SessionSnapshot struct {
	Relay              string                 `json:"relay"`
	Stream             indexstore.RelayStream `json:"stream"`
	FilterDigest       string                 `json:"filter_digest"`
	State              SessionState           `json:"state"`
	Connected          bool                   `json:"connected"`
	BackfillComplete   bool                   `json:"backfill_complete"`
	RetryAttempt       int                    `json:"retry_attempt"`
	NextRetryAt        time.Time              `json:"next_retry_at,omitempty"`
	LastTransitionAt   time.Time              `json:"last_transition_at"`
	LastTerminalReason indexstore.ReasonCode  `json:"last_terminal_reason,omitempty"`
	Cursor             CursorSnapshot         `json:"cursor"`
}

type Counters struct {
	Backfills        uint64            `json:"backfills"`
	Subscriptions    uint64            `json:"subscriptions"`
	Terminals        uint64            `json:"terminals"`
	Reconnects       uint64            `json:"reconnects"`
	IngestOutcomes   map[string]uint64 `json:"ingest_outcomes"`
	SubscriptionLoss map[string]uint64 `json:"subscription_loss"`
}

type Snapshot struct {
	Schema                    string                  `json:"schema"`
	StartedAt                 time.Time               `json:"started_at"`
	ObservedAt                time.Time               `json:"observed_at"`
	UptimeSeconds             int64                   `json:"uptime_seconds"`
	Responsive                bool                    `json:"responsive"`
	Ready                     bool                    `json:"ready"`
	ReadinessReasons          []string                `json:"readiness_reasons"`
	Repository                string                  `json:"repository"`
	WorkspaceID               string                  `json:"workspace_id"`
	IndexID                   string                  `json:"index_id"`
	IndexSchemaVersion        int                     `json:"index_schema_version"`
	FTS5Available             bool                    `json:"fts5_available"`
	FTS5Enabled               bool                    `json:"fts5_enabled"`
	StoreHealthy              bool                    `json:"store_healthy"`
	InitialRefreshComplete    bool                    `json:"initial_refresh_complete"`
	ActiveGeneration          string                  `json:"active_generation,omitempty"`
	CoverageState             indexstore.Completeness `json:"coverage_state"`
	CoverageReason            indexstore.ReasonCode   `json:"coverage_reason,omitempty"`
	CoverageRecordCount       int                     `json:"coverage_record_count"`
	OpenGapCount              int                     `json:"open_gap_count"`
	MissingSeedProvenance     bool                    `json:"missing_seed_provenance"`
	PendingParentCount        int                     `json:"pending_parent_count"`
	SignerReferenceConfigured bool                    `json:"signer_reference_configured"`
	ConfiguredSessions        int                     `json:"configured_sessions"`
	ActiveSubscriptions       int                     `json:"active_subscriptions"`
	Sessions                  []SessionSnapshot       `json:"sessions"`
	Counters                  Counters                `json:"counters"`
}

type StatusConfig struct {
	Repository                string
	WorkspacePath             string
	IndexPath                 string
	IndexSchemaVersion        int
	FTS5Available             bool
	FTS5Enabled               bool
	SignerReferenceConfigured bool
	LivenessStaleAfter        time.Duration
	Now                       func() time.Time
}

type sessionRecord struct {
	rawRelay string
	snapshot SessionSnapshot
}

type Status struct {
	mu             sync.RWMutex
	store          indexstore.Store
	now            func() time.Time
	stale          time.Duration
	expectedSchema int

	snapshot Snapshot
	sessions map[string]sessionRecord
}

func NewStatus(config StatusConfig, store indexstore.Store) *Status {
	now := config.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	stale := config.LivenessStaleAfter
	if stale <= 0 {
		stale = 20 * time.Second
	}
	started := now().UTC()
	return &Status{
		store: store, now: now, stale: stale, expectedSchema: config.IndexSchemaVersion, sessions: map[string]sessionRecord{},
		snapshot: Snapshot{
			Schema: StatusSchemaV1, StartedAt: started, ObservedAt: started,
			Repository: strings.TrimSpace(config.Repository), WorkspaceID: StableIdentifier(config.WorkspacePath),
			IndexID: StableIdentifier(config.IndexPath), IndexSchemaVersion: config.IndexSchemaVersion,
			FTS5Available: config.FTS5Available, FTS5Enabled: config.FTS5Enabled,
			SignerReferenceConfigured: config.SignerReferenceConfigured,
			CoverageState:             indexstore.CompletenessStale,
			Counters:                  Counters{IngestOutcomes: map[string]uint64{}, SubscriptionLoss: map[string]uint64{}},
		},
	}
}

func StableIdentifier(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "none"
	}
	if absolute, err := filepath.Abs(value); err == nil {
		value = filepath.Clean(absolute)
	}
	digest := sha256.Sum256([]byte(value))
	return fmt.Sprintf("sha256:%x", digest[:8])
}

func RedactRelayURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "<redacted>"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	if parsed.Path != "" && parsed.Path != "/" {
		parsed.Path = "/<redacted>"
	}
	return parsed.String()
}

func (status *Status) RegisterSession(relay string, query indexer.FilterSet) {
	if status == nil {
		return
	}
	now := status.now().UTC()
	key := sessionKey(relay, query.Stream, query.Digest)
	status.mu.Lock()
	defer status.mu.Unlock()
	if _, found := status.sessions[key]; found {
		return
	}
	status.sessions[key] = sessionRecord{rawRelay: relay, snapshot: SessionSnapshot{
		Relay: RedactRelayURL(relay), Stream: query.Stream, FilterDigest: query.Digest,
		State: SessionRecovering, LastTransitionAt: now,
	}}
	status.snapshot.ObservedAt = now
	status.rebuildSessionsLocked()
}

func (status *Status) AttemptStarted(relay string, query indexer.FilterSet, attempt int) {
	status.updateSession(relay, query, func(session *SessionSnapshot, now time.Time) {
		session.State, session.Connected, session.BackfillComplete = SessionRecovering, false, false
		session.RetryAttempt, session.NextRetryAt, session.LastTransitionAt = attempt, time.Time{}, now
	})
}

func (status *Status) Subscribed(request indexer.SubscribeRequest) {
	status.updateSession(request.Relay, request.Query, func(session *SessionSnapshot, now time.Time) {
		session.State, session.Connected, session.LastTransitionAt = SessionSubscribed, true, now
		status.snapshot.Counters.Subscriptions++
	})
}

func (status *Status) BackfillFinished(request indexer.BackfillRequest, result indexer.BackfillResult, err error) {
	status.updateSession(request.Relay, request.Query, func(session *SessionSnapshot, now time.Time) {
		status.snapshot.Counters.Backfills++
		session.BackfillComplete = err == nil && !result.Session.Truncated
		if result.Session.Reason != "" {
			session.LastTerminalReason = result.Session.Reason
		}
		session.LastTransitionAt = now
	})
}

func (status *Status) SubscriptionTerminal(request indexer.SubscribeRequest, result indexer.RelaySessionResult) {
	status.updateSession(request.Relay, request.Query, func(session *SessionSnapshot, now time.Time) {
		session.Connected, session.State, session.LastTransitionAt = false, SessionRetrying, now
		session.LastTerminalReason = result.Reason
		status.snapshot.Counters.Terminals++
		status.snapshot.Counters.SubscriptionLoss[string(result.Reason)]++
	})
}

func (status *Status) AttemptFinished(relay string, query indexer.FilterSet, result indexer.SubscriptionResult) {
	status.updateSession(relay, query, func(session *SessionSnapshot, now time.Time) {
		session.Cursor = cursorSnapshot(result.Cursor)
		for _, outcome := range append(append([]indexer.IngestResult(nil), result.Backfill.Results...), result.Live...) {
			status.snapshot.Counters.IngestOutcomes[string(outcome.Status)]++
		}
		session.LastTransitionAt = now
	})
}

func (status *Status) RetryScheduled(relay string, query indexer.FilterSet, attempt int, next time.Time) {
	status.updateSession(relay, query, func(session *SessionSnapshot, now time.Time) {
		session.State, session.Connected = SessionRetrying, false
		session.RetryAttempt, session.NextRetryAt, session.LastTransitionAt = attempt, next.UTC(), now
		status.snapshot.Counters.Reconnects++
	})
}

func (status *Status) Stopped(relay string, query indexer.FilterSet) {
	status.updateSession(relay, query, func(session *SessionSnapshot, now time.Time) {
		session.State, session.Connected, session.NextRetryAt, session.LastTransitionAt = SessionStopped, false, time.Time{}, now
	})
}

func (status *Status) Beat() {
	if status == nil {
		return
	}
	now := status.now().UTC()
	status.mu.Lock()
	status.snapshot.ObservedAt = now
	status.mu.Unlock()
}

func (status *Status) SetInitialRefreshComplete() {
	if status == nil {
		return
	}
	status.mu.Lock()
	status.snapshot.InitialRefreshComplete = true
	status.mu.Unlock()
}

func (status *Status) Refresh(ctx context.Context) error {
	if status == nil || status.store == nil {
		return fmt.Errorf("daemon status store is required")
	}
	schema, err := status.store.SchemaVersion(ctx)
	if err != nil {
		status.setStoreFailure()
		return err
	}
	reader, err := indexer.New(status.store, nil, nil, indexer.Options{Materializer: materializer.Config{
		ProtocolVersion: "3", MaterializerVersion: "nostrig-v3-v1",
	}})
	if err != nil {
		status.setStoreFailure()
		return err
	}
	coverage, err := reader.Coverage(ctx, status.snapshot.Repository)
	if err != nil {
		status.setStoreFailure()
		return err
	}
	var generation string
	err = status.store.View(ctx, func(tx indexstore.ReadTx) error {
		active, found, err := tx.ActiveGeneration(ctx, status.snapshot.Repository)
		if err == nil && found {
			generation = active
		}
		return err
	})
	if err != nil {
		status.setStoreFailure()
		return err
	}
	evidence := indexer.TaskReadEvidence{}
	if generation != "" {
		if result, readErr := indexer.ReadTasks(ctx, status.store, indexstore.TaskQuery{Repository: status.snapshot.Repository, Limit: 1}); readErr == nil {
			evidence = result.Evidence
		}
	}
	status.mu.Lock()
	status.snapshot.IndexSchemaVersion = schema
	status.snapshot.StoreHealthy = true
	status.snapshot.ActiveGeneration = generation
	status.snapshot.CoverageState = coverage.State
	status.snapshot.CoverageReason = coverage.Reason
	status.snapshot.CoverageRecordCount = len(coverage.Records)
	status.snapshot.OpenGapCount = len(coverage.OpenGaps)
	status.snapshot.MissingSeedProvenance = evidence.MissingSeedProvenance
	status.snapshot.PendingParentCount = evidence.PendingCount
	status.rebuildSessionsLocked()
	status.mu.Unlock()
	return nil
}

func (status *Status) Snapshot() Snapshot {
	if status == nil {
		return Snapshot{Schema: StatusSchemaV1, ReadinessReasons: []string{"status unavailable"}}
	}
	now := status.now().UTC()
	status.mu.RLock()
	copy := status.snapshot
	copy.Sessions = append([]SessionSnapshot(nil), status.snapshot.Sessions...)
	for i := range copy.Sessions {
		copy.Sessions[i].Cursor.BoundaryIDs = append([]string(nil), copy.Sessions[i].Cursor.BoundaryIDs...)
	}
	copy.Counters.IngestOutcomes = cloneCounters(status.snapshot.Counters.IngestOutcomes)
	copy.Counters.SubscriptionLoss = cloneCounters(status.snapshot.Counters.SubscriptionLoss)
	status.mu.RUnlock()
	copy.UptimeSeconds = max(0, int64(now.Sub(copy.StartedAt).Seconds()))
	copy.Responsive = now.Sub(copy.ObservedAt) <= status.stale
	copy.Ready, copy.ReadinessReasons = snapshotReady(copy, status.expectedSchema)
	return copy
}

func (status *Status) updateSession(relay string, query indexer.FilterSet, update func(*SessionSnapshot, time.Time)) {
	if status == nil {
		return
	}
	now := status.now().UTC()
	key := sessionKey(relay, query.Stream, query.Digest)
	status.mu.Lock()
	record, found := status.sessions[key]
	if !found {
		record = sessionRecord{rawRelay: relay, snapshot: SessionSnapshot{Relay: RedactRelayURL(relay), Stream: query.Stream, FilterDigest: query.Digest}}
	}
	update(&record.snapshot, now)
	status.sessions[key] = record
	status.snapshot.ObservedAt = now
	status.rebuildSessionsLocked()
	status.mu.Unlock()
}

func (status *Status) rebuildSessionsLocked() {
	status.snapshot.Sessions = status.snapshot.Sessions[:0]
	active := 0
	for _, record := range status.sessions {
		session := record.snapshot
		if session.Connected {
			active++
		}
		status.snapshot.Sessions = append(status.snapshot.Sessions, session)
	}
	sort.Slice(status.snapshot.Sessions, func(i, j int) bool {
		if status.snapshot.Sessions[i].Relay != status.snapshot.Sessions[j].Relay {
			return status.snapshot.Sessions[i].Relay < status.snapshot.Sessions[j].Relay
		}
		if status.snapshot.Sessions[i].Stream != status.snapshot.Sessions[j].Stream {
			return status.snapshot.Sessions[i].Stream < status.snapshot.Sessions[j].Stream
		}
		return status.snapshot.Sessions[i].FilterDigest < status.snapshot.Sessions[j].FilterDigest
	})
	status.snapshot.ConfiguredSessions = len(status.snapshot.Sessions)
	status.snapshot.ActiveSubscriptions = active
}

func (status *Status) setStoreFailure() {
	status.mu.Lock()
	status.snapshot.StoreHealthy = false
	status.mu.Unlock()
}

func snapshotReady(snapshot Snapshot, expectedSchema int) (bool, []string) {
	reasons := make([]string, 0)
	if expectedSchema > 0 && snapshot.IndexSchemaVersion != expectedSchema {
		reasons = append(reasons, "index schema is not current")
	}
	if !snapshot.Responsive {
		reasons = append(reasons, "supervisor heartbeat stale")
	}
	if !snapshot.StoreHealthy {
		reasons = append(reasons, "index store unavailable")
	}
	if !snapshot.InitialRefreshComplete {
		reasons = append(reasons, "initial refresh incomplete")
	}
	if snapshot.ActiveGeneration == "" {
		reasons = append(reasons, "active generation missing")
	}
	if snapshot.CoverageState != indexstore.CompletenessComplete {
		reasons = append(reasons, "coverage is "+string(snapshot.CoverageState))
	}
	if snapshot.OpenGapCount != 0 {
		reasons = append(reasons, "coverage gaps are open")
	}
	if snapshot.MissingSeedProvenance {
		reasons = append(reasons, "seed provenance missing")
	}
	if snapshot.PendingParentCount != 0 {
		reasons = append(reasons, "causal parents pending")
	}
	if snapshot.ConfiguredSessions == 0 || snapshot.ActiveSubscriptions != snapshot.ConfiguredSessions {
		reasons = append(reasons, "required subscriptions inactive")
	}
	return len(reasons) == 0, reasons
}

func cursorSnapshot(cursor indexstore.RelayCursor) CursorSnapshot {
	return CursorSnapshot{
		BoundarySecond: cursor.BoundarySecond, BoundaryIDs: append([]string(nil), cursor.BoundaryIDs...),
		ScanGeneration: cursor.ScanGeneration, LowerBound: cursor.LowerBound, UpperBound: cursor.UpperBound,
		LastSuccessAt: cursor.LastSuccessAt,
	}
}

func sessionKey(relay string, stream indexstore.RelayStream, digest string) string {
	return strings.TrimSpace(relay) + "\x00" + string(stream) + "\x00" + digest
}

func cloneCounters(input map[string]uint64) map[string]uint64 {
	output := make(map[string]uint64, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}
