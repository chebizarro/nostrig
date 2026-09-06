package nostr

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"
)

// RelayState is the closed admission vocabulary for one relay.
//
// There is deliberately no boolean here. "healthy" cannot be true or false
// because the two failures that matter are not each other's opposite: a relay
// that answered part of a query is not unreachable, and a relay nobody has
// tried is not working. Three states, each carrying a reason, is the smallest
// vocabulary that can tell those apart.
type RelayState string

const (
	// RelayConnected means this relay recently proved something and nothing
	// outstanding contradicts it.
	RelayConnected RelayState = "connected"
	// RelayDegraded means the relay is still worth attempting but the evidence
	// is qualified: it has never been observed, it answered incompletely, it
	// failed recently without tripping, or its breaker has just reopened for a
	// probe. A degraded relay is admitted; what it is not is trusted.
	RelayDegraded RelayState = "degraded"
	// RelayFailed means the breaker is open: this relay is not attempted until
	// RetryAfter. It is the only state that withholds an attempt.
	RelayFailed RelayState = "failed"
)

// RelayReason is the closed reason vocabulary. Every state is reported with
// one, because a state without a reason is the same unactionable claim a
// boolean makes.
type RelayReason string

const (
	// RelayReasonProven is an end-of-stored-events acknowledgement for a read or
	// an accepted publication for a write. It is the only reason that means the
	// relay established something.
	RelayReasonProven RelayReason = "proven"
	// RelayReasonNeverObserved is the honest answer for a relay in the pool that
	// nothing has yet attempted. Absence of evidence, never evidence of absence.
	RelayReasonNeverObserved RelayReason = "never_observed"
	// RelayReasonConnectRefused and RelayReasonSubscribeRefused separate a host
	// that was never reached from one that was reached and refused the query.
	RelayReasonConnectRefused   RelayReason = "connect_refused"
	RelayReasonSubscribeRefused RelayReason = "subscribe_refused"
	// RelayReasonStreamLost is a subscription that died after it was
	// established, which is a partial answer rather than an outage.
	RelayReasonStreamLost RelayReason = "stream_lost"
	// RelayReasonClosedByRelay is the relay declining a query it had accepted.
	RelayReasonClosedByRelay RelayReason = "closed_by_relay"
	// RelayReasonTruncated is a relay that answered within a bound rather than
	// to exhaustion. It answered; the answer is just not the whole answer.
	RelayReasonTruncated RelayReason = "truncated"
	// RelayReasonTimeout is a deadline reached with nothing proven.
	RelayReasonTimeout RelayReason = "timeout"
	// RelayReasonPublishRejected is a relay refusing an event it received.
	RelayReasonPublishRejected RelayReason = "publish_rejected"
	// RelayReasonCircuitOpen accompanies RelayFailed: the attempt was withheld
	// by this process, not refused by the relay.
	RelayReasonCircuitOpen RelayReason = "circuit_open"
	// RelayReasonRecovering is a breaker whose cooldown has expired and which is
	// admitting one probe. It is distinct from a merely flaky relay because an
	// operator reading it is looking at a half-open circuit.
	RelayReasonRecovering RelayReason = "recovering"
)

// RelayOutcome is what one attempt against one relay established.
type RelayOutcome string

const (
	// OutcomeProven is a completed, bounded-by-nothing answer.
	OutcomeProven RelayOutcome = "proven"
	// OutcomePartial is an answer that arrived but stopped at a stated bound.
	// It counts as reachability and as doubt at the same time, which is why it
	// is neither of the other two.
	OutcomePartial RelayOutcome = "partial"
	// OutcomeFailed is an attempt that established nothing.
	OutcomeFailed RelayOutcome = "failed"
)

// RelayStates and RelayReasons expose the closed vocabularies so a rule test
// can assert that every member is mapped, rather than trusting a switch.
func RelayStates() []RelayState {
	return []RelayState{RelayConnected, RelayDegraded, RelayFailed}
}

// RelayReasonNames is the reason vocabulary as strings, for a bounded metric
// label set. Telemetry must not import this package's types, and this package
// must not import telemetry, so the vocabulary crosses as plain strings.
func RelayReasonNames() []string {
	reasons := RelayReasons()
	names := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		names = append(names, string(reason))
	}
	return names
}

func RelayReasons() []RelayReason {
	return []RelayReason{
		RelayReasonProven, RelayReasonNeverObserved, RelayReasonConnectRefused,
		RelayReasonSubscribeRefused, RelayReasonStreamLost, RelayReasonClosedByRelay,
		RelayReasonTruncated, RelayReasonTimeout, RelayReasonPublishRejected,
		RelayReasonCircuitOpen, RelayReasonRecovering,
	}
}

// RelayStatus is one relay's current evidence-bearing status.
type RelayStatus struct {
	Relay  string      `json:"relay"`
	State  RelayState  `json:"state"`
	Reason RelayReason `json:"reason"`
	// FailureWeight is the time-decayed accumulation of recent failures. It is
	// reported because a threshold nobody can see is a magic number.
	FailureWeight float64 `json:"failure_weight"`
	// ConsecutiveFailures counts attempts since the last one that answered.
	ConsecutiveFailures int          `json:"consecutive_failures"`
	Observations        uint64       `json:"observations"`
	LastOutcome         RelayOutcome `json:"last_outcome,omitempty"`
	LastAnsweredAt      time.Time    `json:"last_answered_at,omitempty"`
	LastFailureAt       time.Time    `json:"last_failure_at,omitempty"`
	// RetryAfter is set only while the breaker is open.
	RetryAfter time.Time `json:"retry_after,omitempty"`
	// Detail is free prose for an operator. It is never a vocabulary and
	// nothing may branch on it.
	Detail string `json:"detail,omitempty"`
}

// Admitted reports whether an attempt against this relay is currently allowed.
func (s RelayStatus) Admitted() bool { return s.State != RelayFailed }

// HealthOptions configures the decay and breaker discipline.
type HealthOptions struct {
	// FailureLimit is the decayed failure weight at which the breaker trips.
	FailureLimit float64
	// DegradedThreshold is the decayed weight above which a relay is reported
	// degraded even though it is still admitted.
	DegradedThreshold float64
	// DecayHalfLife is how long a unit of failure evidence takes to lose half
	// its weight. It is what makes an outage an hour ago stop being an argument
	// against a relay that has worked since.
	DecayHalfLife time.Duration
	// SuccessDamping multiplies the accumulated weight when a relay proves a
	// query. It is deliberately not zero: a relay that fails, succeeds once, and
	// fails again is flapping, and zeroing on success is exactly how a flapping
	// relay gets reported as pristine.
	SuccessDamping float64
	// PartialWeight is the weight added by an answer that stopped at a bound.
	PartialWeight float64
	// BaseCooldown and MaxCooldown bound the breaker's open period.
	BaseCooldown time.Duration
	MaxCooldown  time.Duration
	// Store persists breaker state so a restart does not hand every tripped
	// relay a clean slate.
	Store *RelayHealthStore
	Now   func() time.Time
	// Jitter returns a value in [0,1). See cooldown for why this is equal jitter
	// rather than the full jitter the browser pool uses for reconnect.
	Jitter func() float64
}

// Default health discipline.
const (
	DefaultFailureLimit      = 3.0
	DefaultDegradedThreshold = 1.0
	DefaultDecayHalfLife     = 5 * time.Minute
	DefaultSuccessDamping    = 0.5
	DefaultPartialWeight     = 0.5
	DefaultBaseCooldown      = 30 * time.Second
	DefaultMaxCooldown       = 15 * time.Minute
)

func (o HealthOptions) normalized() HealthOptions {
	if o.FailureLimit <= 0 {
		o.FailureLimit = DefaultFailureLimit
	}
	if o.DegradedThreshold <= 0 {
		o.DegradedThreshold = DefaultDegradedThreshold
	}
	if o.DecayHalfLife <= 0 {
		o.DecayHalfLife = DefaultDecayHalfLife
	}
	// Zero is corrected rather than honoured. A damping factor of zero is
	// delete-on-success, which is precisely the behaviour that reported a
	// flapping relay as pristine; leaving the zero value meaning that would put
	// the bug back for every caller who did not set the field.
	if o.SuccessDamping <= 0 || o.SuccessDamping >= 1 {
		o.SuccessDamping = DefaultSuccessDamping
	}
	if o.PartialWeight <= 0 {
		o.PartialWeight = DefaultPartialWeight
	}
	if o.BaseCooldown <= 0 {
		o.BaseCooldown = DefaultBaseCooldown
	}
	if o.MaxCooldown <= 0 || o.MaxCooldown < o.BaseCooldown {
		o.MaxCooldown = DefaultMaxCooldown
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	if o.Jitter == nil {
		o.Jitter = rand.Float64
	}
	return o
}

// relayRecord is the persisted per-relay state.
type relayRecord struct {
	Relay               string       `json:"relay"`
	FailureWeight       float64      `json:"failure_weight"`
	ConsecutiveFailures int          `json:"consecutive_failures"`
	Observations        uint64       `json:"observations"`
	LastOutcome         RelayOutcome `json:"last_outcome,omitempty"`
	LastReason          RelayReason  `json:"last_reason,omitempty"`
	// LastFailureReason is retained separately from LastReason because a relay
	// carrying decayed failure weight is degraded *by that history*, and
	// reporting the last thing that happened would label it "proven" while
	// withholding trust for a reason it no longer states.
	LastFailureReason RelayReason `json:"last_failure_reason,omitempty"`
	LastDetail        string      `json:"last_detail,omitempty"`
	LastAnsweredAt    time.Time   `json:"last_answered_at,omitempty"`
	LastFailureAt     time.Time   `json:"last_failure_at,omitempty"`
	UpdatedAt         time.Time   `json:"updated_at,omitempty"`
	OpenUntil         time.Time   `json:"open_until,omitempty"`
	Tripped           int         `json:"tripped,omitempty"`
}

// PoolHealth is the per-relay state machine shared by the read and publish
// paths.
//
// It is one machine on purpose. A relay that refuses connections refuses them
// for reads and for writes alike, and two independently maintained opinions
// about the same host would let a publish keep hammering a relay a scan had
// already given up on. It is safe for concurrent use.
type PoolHealth struct {
	mu         sync.Mutex
	opts       HealthOptions
	relays     map[string]*relayRecord
	persistErr error
}

// NewPoolHealth builds a state machine, loading any persisted breaker state.
func NewPoolHealth(options HealthOptions) (*PoolHealth, error) {
	options = options.normalized()
	health := &PoolHealth{opts: options, relays: map[string]*relayRecord{}}
	if options.Store != nil {
		records, err := options.Store.Load()
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			copied := record
			health.relays[record.Relay] = &copied
		}
	}
	return health, nil
}

// Track registers relays so a pool reports every member, including the ones
// nothing has attempted yet. Without it a fresh pool would report an empty
// health set, which reads as "no problems" when it means "no evidence".
func (h *PoolHealth) Track(relays ...string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, relay := range relays {
		relay = strings.TrimSpace(relay)
		if relay == "" {
			continue
		}
		if _, found := h.relays[relay]; !found {
			h.relays[relay] = &relayRecord{Relay: relay}
		}
	}
}

// Observe records one attempt's outcome and returns the resulting status.
func (h *PoolHealth) Observe(relay string, outcome RelayOutcome, reason RelayReason, detail string) RelayStatus {
	if h == nil {
		return RelayStatus{Relay: relay, State: RelayDegraded, Reason: RelayReasonNeverObserved}
	}
	relay = strings.TrimSpace(relay)
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.opts.Now()
	record := h.relays[relay]
	if record == nil {
		record = &relayRecord{Relay: relay}
		h.relays[relay] = record
	}
	record.FailureWeight = decayWeight(record.FailureWeight, now.Sub(record.UpdatedAt), h.opts.DecayHalfLife)
	record.Observations++
	record.LastOutcome = outcome
	record.LastReason = reason
	record.LastDetail = detail

	switch outcome {
	case OutcomeProven:
		record.FailureWeight *= h.opts.SuccessDamping
		record.ConsecutiveFailures = 0
		record.LastAnsweredAt = now
		record.OpenUntil = time.Time{}
		record.Tripped = 0
	case OutcomePartial:
		// A bounded answer proves reachability and costs trust at the same time.
		// It does not reset the breaker, and it does not count as a failed
		// attempt either, because the relay demonstrably answered.
		record.FailureWeight += h.opts.PartialWeight
		record.LastFailureReason = reason
		record.ConsecutiveFailures = 0
		record.LastAnsweredAt = now
		record.OpenUntil = time.Time{}
	default:
		record.FailureWeight += 1
		record.ConsecutiveFailures++
		record.LastFailureAt = now
		record.LastFailureReason = reason
		if record.FailureWeight >= h.opts.FailureLimit {
			record.Tripped++
			record.OpenUntil = now.Add(h.cooldownLocked(record.Tripped))
		}
	}
	record.UpdatedAt = now
	h.persistLocked()
	return statusOf(record, now, h.opts)
}

// Admit reports whether an attempt is allowed and the status that decided it.
//
// It is the only gate. A caller that ignores it is not doing anything unsafe --
// the relay may well answer -- it is simply spending a timeout the breaker
// already paid for.
func (h *PoolHealth) Admit(relay string) (bool, RelayStatus) {
	status := h.Status(relay)
	return status.Admitted(), status
}

// Status returns one relay's current decayed status.
func (h *PoolHealth) Status(relay string) RelayStatus {
	if h == nil {
		return RelayStatus{Relay: relay, State: RelayDegraded, Reason: RelayReasonNeverObserved}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.opts.Now()
	record := h.relays[strings.TrimSpace(relay)]
	if record == nil {
		return RelayStatus{Relay: relay, State: RelayDegraded, Reason: RelayReasonNeverObserved}
	}
	return statusOf(record, now, h.opts)
}

// Snapshot returns every tracked relay's status in relay order.
func (h *PoolHealth) Snapshot() []RelayStatus {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.opts.Now()
	statuses := make([]RelayStatus, 0, len(h.relays))
	for _, record := range h.relays {
		statuses = append(statuses, statusOf(record, now, h.opts))
	}
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].Relay < statuses[j].Relay })
	return statuses
}

// PersistError reports a durable health store that could not be written.
//
// It is surfaced rather than returned from Observe because a health record that
// cannot be saved is a degradation of the record, not of the relay, and must
// not be able to fail a publish. It is also not swallowed: a caller that never
// checks it is choosing to, and Snapshot consumers can report it.
func (h *PoolHealth) PersistError() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.persistErr
}

// cooldownLocked returns the breaker's open period for the nth trip.
//
// The jitter is equal jitter -- half the bound plus up to half again -- rather
// than the full jitter the browser reconnect loop uses. Full jitter on a
// reconnect delay is right because its worst case is retrying immediately,
// which is merely wasteful. Full jitter on a breaker cooldown would sometimes
// produce a cooldown of nearly zero, which is not a cooldown at all.
func (h *PoolHealth) cooldownLocked(trips int) time.Duration {
	if trips < 1 {
		trips = 1
	}
	bound := h.opts.BaseCooldown
	for i := 1; i < trips && bound < h.opts.MaxCooldown; i++ {
		bound *= 2
	}
	if bound > h.opts.MaxCooldown {
		bound = h.opts.MaxCooldown
	}
	jitter := h.opts.Jitter()
	if jitter < 0 {
		jitter = 0
	}
	if jitter >= 1 {
		jitter = 0.999999
	}
	return time.Duration(float64(bound) * (0.5 + jitter/2))
}

func (h *PoolHealth) persistLocked() {
	if h.opts.Store == nil {
		return
	}
	records := make([]relayRecord, 0, len(h.relays))
	for _, record := range h.relays {
		records = append(records, *record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Relay < records[j].Relay })
	h.persistErr = h.opts.Store.Save(records)
}

func statusOf(record *relayRecord, now time.Time, opts HealthOptions) RelayStatus {
	weight := decayWeight(record.FailureWeight, now.Sub(record.UpdatedAt), opts.DecayHalfLife)
	status := RelayStatus{
		Relay: record.Relay, FailureWeight: weight,
		ConsecutiveFailures: record.ConsecutiveFailures, Observations: record.Observations,
		LastOutcome: record.LastOutcome, LastAnsweredAt: record.LastAnsweredAt,
		LastFailureAt: record.LastFailureAt, Detail: record.LastDetail,
	}
	switch {
	case record.OpenUntil.After(now):
		status.State, status.Reason, status.RetryAfter = RelayFailed, RelayReasonCircuitOpen, record.OpenUntil
		if record.LastReason != "" {
			status.Detail = fmt.Sprintf("breaker open after %s: %s", record.LastReason, record.LastDetail)
		}
	case record.Observations == 0:
		status.State, status.Reason = RelayDegraded, RelayReasonNeverObserved
	case !record.OpenUntil.IsZero() && record.LastOutcome == OutcomeFailed:
		// The cooldown has expired and nothing has answered since. This is a
		// half-open circuit admitting one probe, which is not the same fact as a
		// relay that has merely been flaky.
		status.State, status.Reason = RelayDegraded, RelayReasonRecovering
	case weight >= opts.DegradedThreshold:
		// Degraded by retained evidence: the reason is what that evidence was,
		// not whatever happened most recently.
		status.State, status.Reason = RelayDegraded, record.LastFailureReason
	case record.LastOutcome == OutcomeFailed:
		status.State, status.Reason = RelayDegraded, record.LastReason
	case record.LastOutcome == OutcomePartial:
		status.State, status.Reason = RelayDegraded, RelayReasonTruncated
	default:
		status.State, status.Reason = RelayConnected, RelayReasonProven
	}
	if status.Reason == "" {
		status.Reason = RelayReasonNeverObserved
	}
	return status
}

// decayWeight halves accumulated failure evidence every half-life. It is what
// stops an outage from being held against a relay forever, without pretending
// the outage did not happen.
func decayWeight(weight float64, elapsed, halfLife time.Duration) float64 {
	if weight <= 0 {
		return 0
	}
	if elapsed <= 0 || halfLife <= 0 {
		return weight
	}
	decayed := weight * math.Exp2(-elapsed.Seconds()/halfLife.Seconds())
	if decayed < 1e-9 {
		return 0
	}
	return decayed
}
