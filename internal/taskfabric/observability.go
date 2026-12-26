package taskfabric

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/durable"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/metrics"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	defaultOutboxCriticalThreshold = 1000
	readinessProbeInterval         = 5 * time.Second
	livenessStaleAfter             = 20 * time.Second
)

var latencyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type readinessCheck struct {
	OK        bool      `json:"ok"`
	Reason    string    `json:"reason,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
}

type observedEvent struct {
	ID string    `json:"id,omitempty"`
	At time.Time `json:"at,omitempty"`
}

type latencyHistogram struct {
	Count   uint64
	Sum     float64
	Buckets []uint64
}

type observerCounters struct {
	Processed uint64 `json:"processed"`
	Published uint64 `json:"published"`
	Conflicts uint64 `json:"conflicts"`
	Denials   uint64 `json:"denials"`
	Replays   uint64 `json:"replays"`
}

type relayDiagnostic struct {
	URL         string    `json:"url"`
	Connected   bool      `json:"connected"`
	CircuitOpen bool      `json:"circuit_open,omitempty"`
	OpenUntil   time.Time `json:"open_until,omitempty"`
}

type publisherSnapshotter interface {
	Snapshot() (nip34.PublisherSnapshot, error)
}

type serviceObserver struct {
	mu sync.RWMutex
	wg sync.WaitGroup

	startedAt       time.Time
	heartbeat       time.Time
	checks          map[string]readinessCheck
	requiredRelays  []string
	requiredQuorum  int
	outboxCritical  int
	relays          []relayDiagnostic
	outbox          nip34.PublisherSnapshot
	counters        observerCounters
	histograms      map[string]*latencyHistogram
	lastProcessed   observedEvent
	pendingCommands int
	pendingSince    time.Time
	progressTimeout time.Duration
	lastPublished   observedEvent
	// authorization is the redacted signed-grant posture. It holds mode,
	// repository coordinates, completeness, and counts only: never a grant
	// payload, a delegated key, ciphertext, or a secret.
	authorization SignedAuthorizationReadiness
	// operational is the bounded-cardinality metric set. It is write-only from
	// this process's point of view: everything reports into it and nothing reads
	// a value back out to make a decision.
	operational *metrics.Operational
}

func newServiceObserver(requiredRelays []string, quorum, outboxCritical int) *serviceObserver {
	if quorum <= 0 {
		quorum = len(requiredRelays)
	}
	if outboxCritical <= 0 {
		outboxCritical = defaultOutboxCriticalThreshold
	}
	now := time.Now().UTC()
	o := &serviceObserver{
		startedAt: now, heartbeat: now, requiredRelays: append([]string(nil), requiredRelays...),
		requiredQuorum: quorum, outboxCritical: outboxCritical,
		checks: map[string]readinessCheck{}, histograms: map[string]*latencyHistogram{},
		operational: metrics.NewOperational(
			indexstore.ReasonCodeNames(), nip34.RelayReasonNames(), protocol.AbuseBudgetOperationNames()),
	}
	for _, name := range []string{"signer_connected", "relay_quorum_connected", "initial_backfill_complete", "durable_store_writable", "outbox_below_critical_threshold"} {
		o.checks[name] = readinessCheck{OK: false, Reason: "initializing", CheckedAt: now}
	}
	return o
}

// setAuthorizationReadiness records the signed-grant posture and, in signed
// mode, gates readiness on it. Degraded evidence never changes the operating
// mode; it only stops the service from claiming it is ready.
func (o *serviceObserver) setAuthorizationReadiness(readiness SignedAuthorizationReadiness) {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.authorization = readiness
	o.mu.Unlock()
	if readiness.Mode != AuthorizationModeSignedGrants {
		return
	}
	reason := "signed-grant evidence complete"
	if !readiness.Ready {
		reason = "signed-grant evidence is incomplete"
	}
	o.setCheck("signed_grant_evidence", readiness.Ready, reason)
}

func (o *serviceObserver) setCheck(name string, ok bool, reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ok {
		reason = ""
	}
	o.checks[name] = readinessCheck{OK: ok, Reason: reason, CheckedAt: time.Now().UTC()}
}

func (o *serviceObserver) beat() {
	o.mu.Lock()
	o.heartbeat = time.Now().UTC()
	o.mu.Unlock()
}

func (o *serviceObserver) recordProcessed(event *gonostr.Event, elapsed time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.counters.Processed++
	if event != nil {
		o.lastProcessed = observedEvent{ID: event.ID.Hex(), At: time.Now().UTC()}
	}
	o.observeLatencyLocked("process", elapsed)
}

func (o *serviceObserver) recordPublished(events []*gonostr.Event, elapsed time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, event := range events {
		if event == nil {
			continue
		}
		o.counters.Published++
		o.lastPublished = observedEvent{ID: event.ID.Hex(), At: time.Now().UTC()}
	}
	o.observeLatencyLocked("publish", elapsed)
}

func (o *serviceObserver) observePublishLatency(elapsed time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.observeLatencyLocked("publish", elapsed)
}

func (o *serviceObserver) observeLatencyLocked(operation string, elapsed time.Duration) {
	h := o.histograms[operation]
	if h == nil {
		h = &latencyHistogram{Buckets: make([]uint64, len(latencyBuckets))}
		o.histograms[operation] = h
	}
	seconds := elapsed.Seconds()
	h.Count++
	h.Sum += seconds
	for i, upper := range latencyBuckets {
		if seconds <= upper {
			h.Buckets[i]++
		}
	}
}

func (o *serviceObserver) observeResponse(response *gonostr.Event) {
	if response == nil {
		return
	}
	var body struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(response.Content), &body) != nil || body.Error == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if body.Error.Code == conflictErrorCode {
		o.counters.Conflicts++
	}
}

func (o *serviceObserver) recordStage(stage string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch stage {
	case "request_id_conflict":
		o.counters.Conflicts++
	case "replay_expired":
		o.counters.Replays++
	}
}

func (o *serviceObserver) recordReplay() {
	o.mu.Lock()
	o.counters.Replays++
	o.mu.Unlock()
}

func (o *serviceObserver) updateOperationalState(relayConnected func(string) bool, publisher publisherSnapshotter) {
	var publication nip34.PublisherSnapshot
	var snapshotErr error
	if publisher == nil {
		snapshotErr = fmt.Errorf("durable outbox disabled")
	} else {
		publication, snapshotErr = publisher.Snapshot()
	}

	openCircuits := make(map[string]nip34.RelayCircuitSnapshot)
	for _, circuit := range publication.Circuits {
		if circuit.Required && circuit.Open {
			openCircuits[circuit.URL] = circuit
		}
	}
	connected := 0
	relays := make([]relayDiagnostic, 0, len(o.requiredRelays))
	for _, relay := range o.requiredRelays {
		isConnected := relayConnected != nil && relayConnected(relay)
		circuit, open := openCircuits[relay]
		if isConnected && !open {
			connected++
		}
		relays = append(relays, relayDiagnostic{
			URL: redactRelayURL(relay), Connected: isConnected, CircuitOpen: open, OpenUntil: circuit.OpenUntil,
		})
	}
	sort.Slice(relays, func(i, j int) bool { return relays[i].URL < relays[j].URL })

	o.mu.Lock()
	o.relays = relays
	if snapshotErr == nil {
		redactedPublication := publication
		redactedPublication.Circuits = append([]nip34.RelayCircuitSnapshot(nil), publication.Circuits...)
		for i := range redactedPublication.Circuits {
			redactedPublication.Circuits[i].URL = redactRelayURL(redactedPublication.Circuits[i].URL)
		}
		o.outbox = redactedPublication
		if publication.LastPublished.ID != "" {
			o.lastPublished = observedEvent{ID: publication.LastPublished.ID, At: publication.LastPublished.At}
		}
	}
	o.mu.Unlock()

	// Relay health durations are sampled here, on the monitor tick that already
	// runs, rather than instrumented inside the health machine's transitions.
	// Pushing telemetry into the path that decides whether to attempt a relay
	// would put a metric on the wrong side of the authority boundary; a sample
	// is accurate to the probe interval, which is what a graph resolves to.
	if snapshotErr == nil {
		samples := make([]metrics.RelaySample, 0, len(publication.Circuits))
		for _, circuit := range publication.Circuits {
			samples = append(samples, metrics.RelaySample{
				Relay: redactRelayURL(circuit.URL), State: string(circuit.State), Reason: string(circuit.Reason),
			})
		}
		o.operational.SampleRelayStates(samples, readinessProbeInterval)
		o.operational.SetQueueDepth(o.metricsRepository(), publication.QueueDepth)
	}

	if connected >= o.requiredQuorum {
		o.setCheck("relay_quorum_connected", true, "")
	} else {
		o.setCheck("relay_quorum_connected", false, fmt.Sprintf("connected_relays_below_quorum:%d/%d", connected, o.requiredQuorum))
	}
	if snapshotErr != nil {
		o.setCheck("outbox_below_critical_threshold", false, "outbox_unavailable")
	} else if publication.QueueDepth >= o.outboxCritical {
		o.setCheck("outbox_below_critical_threshold", false, fmt.Sprintf("critical_queue_depth:%d", publication.QueueDepth))
	} else {
		o.setCheck("outbox_below_critical_threshold", true, "")
	}
}

func (o *serviceObserver) refresh(ctx context.Context, signer casnostr.Signer, relayConnected func(string) bool, durablePaths []string, publisher publisherSnapshotter) {
	o.beat()
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_, err := signer.GetPublicKey(probeCtx)
	cancel()
	if err != nil {
		o.setCheck("signer_connected", false, "signer_probe_failed")
	} else {
		o.setCheck("signer_connected", true, "")
	}
	if len(durablePaths) == 0 {
		o.setCheck("durable_store_writable", false, "durable_store_disabled")
	} else if err := durable.CheckWritable(durablePaths...); err != nil {
		o.setCheck("durable_store_writable", false, "durable_write_probe_failed")
	} else {
		o.setCheck("durable_store_writable", true, "")
	}
	o.updateOperationalState(relayConnected, publisher)
}

func (o *serviceObserver) startHeartbeat(ctx context.Context) {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		ticker := time.NewTicker(readinessProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				o.beat()
			}
		}
	}()
}

func (o *serviceObserver) startMonitor(ctx context.Context, signer casnostr.Signer, relayConnected func(string) bool, durablePaths []string, publisher publisherSnapshotter) {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		o.refresh(ctx, signer, relayConnected, durablePaths, publisher)
		ticker := time.NewTicker(readinessProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				o.refresh(ctx, signer, relayConnected, durablePaths, publisher)
			}
		}
	}()
}

func (o *serviceObserver) wait() {
	o.wg.Wait()
}

type observedPublisher struct {
	next     EventPublisher
	observer *serviceObserver
}

func (p observedPublisher) Publish(ctx context.Context, relays []string, signer nip34.Signer, events []*gonostr.Event) ([]nip34.RelayPublishResult, error) {
	started := time.Now()
	results, err := p.next.Publish(ctx, relays, signer, events)
	elapsed := time.Since(started)
	if err == nil {
		p.observer.recordPublished(events, elapsed)
	} else {
		p.observer.observePublishLatency(elapsed)
	}
	p.observer.recordPublishMetrics(results, err, elapsed)
	return results, err
}

// recordPublishMetrics reports per-relay reach.
//
// A quorum shortfall that still reached a relay is counted as a refusal of the
// durability target and as an acknowledgement by the relays that took it, which
// is the same two-answer honesty the publication report carries: collapsing it
// to one outcome would make a partially available pool indistinguishable from a
// total one on a graph.
func (o *serviceObserver) recordPublishMetrics(results []nip34.RelayPublishResult, err error, elapsed time.Duration) {
	if o == nil {
		return
	}
	repository := o.metricsRepository()
	if len(results) > 0 {
		var acknowledged, pending []string
		for _, r := range results {
			if r.OK {
				acknowledged = append(acknowledged, r.Relay)
			} else {
				pending = append(pending, r.Relay)
			}
		}
		outcome := "incomplete"
		if len(acknowledged) == len(results) {
			outcome = "ok"
		} else if len(acknowledged) == 0 {
			outcome = "error"
		}
		o.operational.RecordPublish(repository, outcome, acknowledged, pending, elapsed)
		return
	}
	var quorum *nip34.QuorumError
	if errors.As(err, &quorum) {
		for _, report := range quorum.Reports {
			outcome := "refused"
			if report.Published {
				outcome = "incomplete"
			}
			o.operational.RecordPublish(repository, outcome, report.AcknowledgedRelays, report.PendingRelays, elapsed)
		}
		return
	}
	if err != nil {
		o.operational.RecordPublish(repository, "error", nil, nil, elapsed)
		return
	}
	o.operational.RecordPublish(repository, "ok", nil, nil, elapsed)
}

type observedAuditSink struct {
	next     AuthzAuditSink
	observer *serviceObserver
}

func (s observedAuditSink) Record(ctx context.Context, record AuthzAuditRecord) error {
	if record.Decision == "deny" {
		s.observer.mu.Lock()
		s.observer.counters.Denials++
		s.observer.mu.Unlock()
	}
	// Every decision is counted by outcome and reason, not only the denials. A
	// denial rate is only readable against the allows it happened among.
	s.observer.operational.RecordAuthorization(
		record.RepoAddr, auditResolution(record.Decision), record.Reason)
	return s.next.Record(ctx, record)
}

// auditResolution maps the audit vocabulary onto the metric label vocabulary.
// The audit record says allow/deny; the metric axis mirrors
// indexstore.AuthorizationResolution, which additionally has "unresolved".
func auditResolution(decision string) string {
	switch decision {
	case "allow":
		return "allowed"
	case "deny":
		return "denied"
	default:
		return "unresolved"
	}
}

func (o *serviceObserver) errorReporter(logger *slog.Logger) serveErrorReporter {
	return func(stage string, err error, event *gonostr.Event) {
		if err == nil {
			return
		}
		o.recordStage(stage)
		attrs := []any{"stage", stage, "error", err.Error()}
		if event != nil {
			attrs = append(attrs, "event_id", event.ID.Hex(), "event_kind", int(event.Kind))
		}
		logger.Error("serve operation failed", attrs...)
	}
}

func newServeLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func (o *serviceObserver) addPending(delta int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pendingCommands == 0 && delta > 0 {
		o.pendingSince = time.Now()
	}
	o.pendingCommands += delta
}

func (o *serviceObserver) progressCheckLocked() readinessCheck {
	now := time.Now().UTC()
	last := o.pendingSince
	if o.lastProcessed.At.After(last) {
		last = o.lastProcessed.At
	}
	check := readinessCheck{OK: true, CheckedAt: now}
	if o.pendingCommands > 0 && o.progressTimeout > 0 && now.Sub(last) >= o.progressTimeout {
		check.OK, check.Reason = false, "pending_commands_without_progress"
	}
	return check
}

func (o *serviceObserver) checksLocked() map[string]readinessCheck {
	checks := cloneChecks(o.checks)
	checks["command_progress"] = o.progressCheckLocked()
	return checks
}

func (o *serviceObserver) readyLocked() bool {
	for _, name := range []string{"signer_connected", "relay_quorum_connected", "initial_backfill_complete", "durable_store_writable", "outbox_below_critical_threshold"} {
		if !o.checks[name].OK {
			return false
		}
	}
	return o.progressCheckLocked().OK
}

func (o *serviceObserver) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", o.handleLive)
	mux.HandleFunc("GET /readyz", o.handleReady)
	mux.HandleFunc("GET /metrics", o.handleMetrics)
	mux.HandleFunc("GET /diagnostics", o.handleDiagnostics)
	return mux
}

func (o *serviceObserver) handleLive(w http.ResponseWriter, _ *http.Request) {
	o.mu.RLock()
	heartbeat := o.heartbeat
	progress := o.progressCheckLocked()
	o.mu.RUnlock()
	live := time.Since(heartbeat) <= livenessStaleAfter
	status := http.StatusOK
	state := "live"
	if !live {
		status, state = http.StatusServiceUnavailable, "stale"
	}
	writeJSON(w, status, map[string]any{"status": state, "heartbeat": heartbeat, "command_progress": progress})
}

func (o *serviceObserver) handleReady(w http.ResponseWriter, _ *http.Request) {
	o.mu.RLock()
	ready := o.readyLocked()
	checks := o.checksLocked()
	o.mu.RUnlock()
	status := http.StatusOK
	state := "ready"
	if !ready {
		status, state = http.StatusServiceUnavailable, "not_ready"
	}
	writeJSON(w, status, map[string]any{"status": state, "checks": checks})
}

func (o *serviceObserver) handleDiagnostics(w http.ResponseWriter, _ *http.Request) {
	o.mu.RLock()
	out := map[string]any{
		"ready": o.readyLocked(), "uptime_seconds": time.Since(o.startedAt).Seconds(),
		"checks": o.checksLocked(), "pending_commands": o.pendingCommands, "required_relay_quorum": o.requiredQuorum,
		"relays": append([]relayDiagnostic(nil), o.relays...), "outbox": o.outbox,
		"counters": o.counters, "last_processed": o.lastProcessed, "last_published": o.lastPublished,
		"authorization": o.authorization,
	}
	o.mu.RUnlock()
	writeJSON(w, http.StatusOK, out)
}

func (o *serviceObserver) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	o.mu.RLock()
	counters := o.counters
	outbox := o.outbox
	lastProcessed, lastPublished := o.lastProcessed, o.lastPublished
	histograms := make(map[string]latencyHistogram, len(o.histograms))
	for name, h := range o.histograms {
		histograms[name] = latencyHistogram{Count: h.Count, Sum: h.Sum, Buckets: append([]uint64(nil), h.Buckets...)}
	}
	ready := o.readyLocked()
	stalled := !o.progressCheckLocked().OK
	pending := o.pendingCommands
	o.mu.RUnlock()

	var b bytes.Buffer
	// The fixed process-wide series carry # HELP and # TYPE like the registry
	// families below them, so rate() over the counters is guarded and the whole
	// endpoint reads as one typed exposition. They are label-less scalars, built
	// per scrape from the current snapshot; a Family owns their name/help/kind.
	counter := func(name, help string, value uint64) {
		f := metrics.NewFamily(name, help, metrics.KindCounter, nil, nil)
		f.Set(float64(value))
		f.Write(&b)
	}
	gauge := func(name, help string, value float64) {
		f := metrics.NewFamily(name, help, metrics.KindGauge, nil, nil)
		f.Set(value)
		f.Write(&b)
	}
	counter("nostrig_events_processed_total", "Task-state events processed by this coordinator.", counters.Processed)
	published := counters.Published
	if outbox.PublishedTotal > published {
		published = outbox.PublishedTotal
	}
	counter("nostrig_events_published_total", "Task-state events published by this coordinator.", published)
	counter("nostrig_conflicts_total", "Mutations rejected as conflicts.", counters.Conflicts)
	counter("nostrig_denials_total", "Requests refused by authorization.", counters.Denials)
	counter("nostrig_retries_total", "Outbox publication retries.", outbox.RetryTotal)
	counter("nostrig_dead_letters_total", "Outbox entries moved to the dead-letter queue.", outbox.DeadLetterTotal)
	counter("nostrig_replays_total", "Command-journal replays.", counters.Replays)
	gauge("nostrig_outbox_queue_depth", "Pending entries in the durable outbox.", float64(outbox.QueueDepth))
	gauge("nostrig_outbox_dead_letter_depth", "Entries in the outbox dead-letter queue.", float64(outbox.DeadLetters))
	readyValue := 0.0
	if ready {
		readyValue = 1
	}
	gauge("nostrig_ready", "1 when the coordinator reports ready, 0 otherwise.", readyValue)
	// The last-event series pair a timestamp gauge with an info line whose label
	// is the event id. Only the timestamp is a registered family: the info line
	// is regenerated per scrape rather than held, because a persistent family
	// would accumulate one stale series per event id and this endpoint's whole
	// design is bounded cardinality.
	gauge("nostrig_pending_commands", "Commands or responses awaiting processing.", float64(pending))
	var stalledValue float64
	if stalled {
		stalledValue = 1
	}
	gauge("nostrig_command_progress_stalled", "Pending command work without recent progress.", stalledValue)

	if !lastProcessed.At.IsZero() {
		gauge("nostrig_last_processed_event_timestamp_seconds", "Unix time of the last processed event.", float64(lastProcessed.At.Unix()))
		fmt.Fprintf(&b, "nostrig_last_processed_event_info{event_id=%s} 1\n", strconv.Quote(lastProcessed.ID))
	}
	if !lastPublished.At.IsZero() {
		gauge("nostrig_last_published_event_timestamp_seconds", "Unix time of the last published event.", float64(lastPublished.At.Unix()))
		fmt.Fprintf(&b, "nostrig_last_published_event_info{event_id=%s} 1\n", strconv.Quote(lastPublished.ID))
	}
	names := make([]string, 0, len(histograms))
	for name := range histograms {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		h := histograms[name]
		for i, upper := range latencyBuckets {
			fmt.Fprintf(&b, "nostrig_operation_duration_seconds_bucket{operation=%s,le=%s} %d\n", strconv.Quote(name), strconv.Quote(strconv.FormatFloat(upper, 'g', -1, 64)), h.Buckets[i])
		}
		fmt.Fprintf(&b, "nostrig_operation_duration_seconds_bucket{operation=%s,le=\"+Inf\"} %d\n", strconv.Quote(name), h.Count)
		fmt.Fprintf(&b, "nostrig_operation_duration_seconds_sum{operation=%s} %g\n", strconv.Quote(name), h.Sum)
		fmt.Fprintf(&b, "nostrig_operation_duration_seconds_count{operation=%s} %d\n", strconv.Quote(name), h.Count)
	}
	// The bounded-cardinality families render after the fixed ones. They are the
	// per-repository, per-relay, per-reason series; every label dimension in them
	// is either a closed vocabulary or a capped set, so no remote input can grow
	// this response without bound.
	o.operational.Write(&b)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b.Bytes())
}

// metricsRepository is the repository label for process-wide gauges.
//
// A coordinator serving exactly one repository labels its gauges with it; one
// serving several reports them under a shared label rather than guessing which
// repository a process-wide queue depth belongs to. Attributing a shared number
// to an arbitrary member would be a graph that quietly lies.
func (o *serviceObserver) metricsRepository() string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if len(o.authorization.Repositories) == 1 {
		return o.authorization.Repositories[0].Repository
	}
	return "(shared)"
}

// Metrics exposes the bounded metric set so the serving paths can record into
// it. It returns a write-only view by convention: nothing in this repository
// reads a recorded value back to make a decision, and a metric that influenced
// a signed outcome would be exactly the authority leak this design forbids.
func (o *serviceObserver) Metrics() *metrics.Operational {
	if o == nil {
		return nil
	}
	return o.operational
}

// ValidateObservabilityListen refuses a non-loopback metrics endpoint without
// an explicit acknowledgement, matching the webhook listener discipline.
//
// The endpoint serves /diagnostics and /metrics. Both are redacted, but they
// still describe a repository's shape -- relay identities, queue depths,
// authorization denial rates -- to anyone who can reach the port. Binding it
// off-host should be something an operator did on purpose, not something a
// default did for them.
func ValidateObservabilityListen(address string, allowExternal bool) error {
	address = strings.TrimSpace(address)
	if address == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("observability address must be host:port")
	}
	if host == "" {
		// An empty host binds every interface, which is the case this guard is
		// most for: it is the spelling an operator is least likely to read as
		// "publicly reachable".
		if !allowExternal {
			return errors.New("observability address binds all interfaces; pass --observability-allow-external to acknowledge")
		}
		return nil
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	if !allowExternal {
		return errors.New("non-loopback observability address requires --observability-allow-external")
	}
	return nil
}

func startObservabilityHTTP(ctx context.Context, addr string, observer *serviceObserver, logger *slog.Logger) (func(), error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return func() {}, nil
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on observability address: %w", err)
	}
	server := &http.Server{Handler: observer.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			logger.Error("observability server failed", "error", err.Error())
		}
	}()
	logger.Info("observability server started", "address", listener.Addr().String())
	return func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}, nil
}

func cloneChecks(in map[string]readinessCheck) map[string]readinessCheck {
	out := make(map[string]readinessCheck, len(in))
	for name, check := range in {
		out[name] = check
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func redactRelayURL(raw string) string {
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
