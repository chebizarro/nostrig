package metrics

import (
	"bytes"
	"time"
)

// Operational is the process-wide operational metric set.
//
// Every label dimension is bounded at construction, and the bound is chosen by
// what the dimension actually is: values this codebase defines get closed
// vocabularies, values an operator supplies get caps. Nothing takes a label
// from an unbounded remote string.
type Operational struct {
	registry *Registry

	// Repository-scoped activity.
	publishes    *Family
	publishRelay *Family
	refreshes    *Family
	reads        *Family
	latency      *Family
	queueDepth   *Family

	// Per-relay health, sampled.
	relayState     *Family
	relayStateNow  *Family
	relayReasonNow *Family

	// Authorization outcomes.
	authzDecisions *Family

	// Per-installation-grant rate-limit consumption.
	grantRateLimited *Family

	// Abuse budgets.
	budgetChecks    *Family
	budgetRemaining *Family

	// relayReasons is retained so a sample can zero the complete reason set.
	relayReasons []string
}

// Closed vocabularies for the dimensions this codebase owns.
var (
	// outcomeVocabulary is the shared success/failure axis. It is closed rather
	// than free text so a new call site cannot invent a third spelling of
	// "failed" and split every dashboard in two.
	outcomeVocabulary = Closed("ok", "refused", "error", "incomplete")
	// resolutionVocabulary mirrors indexstore.AuthorizationResolution. It is
	// duplicated as literals rather than imported because a metrics package that
	// imported the store would invert the dependency that keeps telemetry out of
	// the authority path; the rule test asserts the two agree.
	resolutionVocabulary = Closed("allowed", "denied", "unresolved")
	relayStateVocabulary = Closed("connected", "degraded", "failed")
	operationVocabulary  = Closed(
		"publish", "refresh", "read", "rebuild", "backup-create", "index-verify-deep", "epoch-rotation",
	)
)

// AuthorizationResolutions and RelayStates report the vocabularies this package
// assumes, so a rule test in the packages that own them can assert agreement
// without this package importing them.
func AuthorizationResolutions() []string { return []string{"allowed", "denied", "unresolved"} }
func RelayStates() []string              { return []string{"connected", "degraded", "failed"} }
func Outcomes() []string                 { return []string{"ok", "refused", "error", "incomplete"} }

// ReasonNone is the sentinel recorded when a decision carried no reason, which
// is the ordinary case for an allow. It is a value this package invents, so
// this package is the one that must admit it: a sentinel absent from its own
// vocabulary would collapse into the overflow bucket and report a cardinality
// bound engaging on the most common event in the system.
const ReasonNone = "none"

// NewOperational builds the metric set. The reason vocabularies are supplied by
// the caller because they live in packages this one must not import; they are
// closed, so an unknown reason collapses rather than growing.
func NewOperational(reasons []string, relayReasons []string, budgetOperations []string) *Operational {
	reasons = append(append([]string(nil), reasons...), ReasonNone)
	relayReasons = append(append([]string(nil), relayReasons...), ReasonNone)
	registry := NewRegistry()
	repository := Capped(DefaultCap)
	relay := Capped(DefaultCap)
	grant := Capped(DefaultCap)

	operational := &Operational{registry: registry, relayReasons: relayReasons}
	operational.publishes = registry.Register(NewFamily(
		"nostrig_repository_publishes_total", "Publication attempts by repository and outcome.",
		KindCounter, []string{"repository", "outcome"}, []*Vocabulary{repository, outcomeVocabulary}))
	operational.publishRelay = registry.Register(NewFamily(
		"nostrig_repository_publish_relay_acks_total", "Per-relay publication acknowledgements by repository.",
		KindCounter, []string{"repository", "relay", "outcome"},
		[]*Vocabulary{repository, relay, outcomeVocabulary}))
	operational.refreshes = registry.Register(NewFamily(
		"nostrig_repository_refreshes_total", "Index refreshes by repository and outcome.",
		KindCounter, []string{"repository", "outcome"}, []*Vocabulary{repository, outcomeVocabulary}))
	operational.reads = registry.Register(NewFamily(
		"nostrig_repository_reads_total", "Indexed reads by repository and outcome.",
		KindCounter, []string{"repository", "outcome"}, []*Vocabulary{repository, outcomeVocabulary}))
	operational.latency = registry.Register(NewFamily(
		"nostrig_repository_operation_seconds_total", "Cumulative operation duration by repository and operation.",
		KindCounter, []string{"repository", "operation"}, []*Vocabulary{repository, operationVocabulary}))
	operational.queueDepth = registry.Register(NewFamily(
		"nostrig_mutation_queue_depth", "Durable mutation queue depth by repository.",
		KindGauge, []string{"repository"}, []*Vocabulary{repository}))

	operational.relayState = registry.Register(NewFamily(
		"nostrig_relay_state_seconds_total",
		"Sampled seconds each relay has been observed in each health state.",
		KindCounter, []string{"relay", "state"}, []*Vocabulary{relay, relayStateVocabulary}))
	// The state and the reason are separate gauges rather than one gauge with
	// both labels. A combined gauge can only zero the tuples it writes, so a
	// relay whose reason changed would leave its previous (state, reason) tuple
	// sitting at 1 forever and two states would read as active at once.
	// Splitting them means every sample zeroes a complete set.
	operational.relayStateNow = registry.Register(NewFamily(
		"nostrig_relay_state", "Current relay health state, 1 for the active state.",
		KindGauge, []string{"relay", "state"},
		[]*Vocabulary{relay, relayStateVocabulary}))
	operational.relayReasonNow = registry.Register(NewFamily(
		"nostrig_relay_state_reason", "Current relay health reason, 1 for the active reason.",
		KindGauge, []string{"relay", "reason"},
		[]*Vocabulary{relay, Closed(relayReasons...)}))

	operational.authzDecisions = registry.Register(NewFamily(
		"nostrig_authorization_decisions_total",
		"Authorization decisions by repository, resolution, and reason.",
		KindCounter, []string{"repository", "resolution", "reason"},
		[]*Vocabulary{repository, resolutionVocabulary, Closed(reasons...)}))

	operational.grantRateLimited = registry.Register(NewFamily(
		"nostrig_installation_rate_limit_total",
		"Per-installation-grant rate-limit decisions by repository, grant, and outcome.",
		KindCounter, []string{"repository", "grant", "outcome"},
		[]*Vocabulary{repository, grant, outcomeVocabulary}))

	operational.budgetChecks = registry.Register(NewFamily(
		"nostrig_abuse_budget_checks_total",
		"Abuse budget checks by repository, operation, and outcome.",
		KindCounter, []string{"repository", "operation", "outcome"},
		[]*Vocabulary{repository, Closed(budgetOperations...), outcomeVocabulary}))
	operational.budgetRemaining = registry.Register(NewFamily(
		"nostrig_abuse_budget_tokens_remaining",
		"Tokens remaining in each repository's abuse budget bucket.",
		KindGauge, []string{"repository", "operation"},
		[]*Vocabulary{repository, Closed(budgetOperations...)}))
	return operational
}

// Registry exposes the underlying registry for rendering and for tests.
func (o *Operational) Registry() *Registry {
	if o == nil {
		return nil
	}
	return o.registry
}

// Write renders every metric.
func (o *Operational) Write(b *bytes.Buffer) {
	if o == nil {
		return
	}
	o.registry.Write(b)
}

// RecordPublish counts one publication attempt and its per-relay reach.
func (o *Operational) RecordPublish(repository, outcome string, acknowledged, pending []string, elapsed time.Duration) {
	if o == nil {
		return
	}
	o.publishes.Add(1, repository, outcome)
	for _, relay := range acknowledged {
		o.publishRelay.Add(1, repository, relay, "ok")
	}
	for _, relay := range pending {
		o.publishRelay.Add(1, repository, relay, "refused")
	}
	o.latency.Add(elapsed.Seconds(), repository, "publish")
}

// RecordRefresh counts one index refresh.
func (o *Operational) RecordRefresh(repository, outcome string, elapsed time.Duration) {
	if o == nil {
		return
	}
	o.refreshes.Add(1, repository, outcome)
	o.latency.Add(elapsed.Seconds(), repository, "refresh")
}

// RecordRead counts one indexed read.
func (o *Operational) RecordRead(repository, outcome string, elapsed time.Duration) {
	if o == nil {
		return
	}
	o.reads.Add(1, repository, outcome)
	o.latency.Add(elapsed.Seconds(), repository, "read")
}

// SetQueueDepth records the durable mutation queue depth.
func (o *Operational) SetQueueDepth(repository string, depth int) {
	if o == nil {
		return
	}
	o.queueDepth.Set(float64(depth), repository)
}

// RelaySample is one relay's observed state at a sampling instant.
type RelaySample struct {
	Relay  string
	State  string
	Reason string
}

// SampleRelayStates attributes one sampling interval to each relay's current
// state.
//
// It is a sampled duration, not an exact one. Attributing exact durations would
// mean instrumenting every transition inside the health machine and pushing a
// telemetry concern into the path that decides whether to attempt a relay; a
// sample taken by the monitor loop that already runs costs nothing there and is
// accurate to the sampling interval, which is what an operator's graph resolves
// to anyway.
func (o *Operational) SampleRelayStates(samples []RelaySample, interval time.Duration) {
	if o == nil || interval <= 0 {
		return
	}
	for _, sample := range samples {
		o.relayState.Add(interval.Seconds(), sample.Relay, sample.State)
		for _, state := range RelayStates() {
			value := 0.0
			if state == sample.State {
				value = 1
			}
			o.relayStateNow.Set(value, sample.Relay, state)
		}
		for _, reason := range o.relayReasons {
			value := 0.0
			if reason == sample.Reason {
				value = 1
			}
			o.relayReasonNow.Set(value, sample.Relay, reason)
		}
	}
}

// RecordAuthorization counts one authorization decision by outcome and reason.
func (o *Operational) RecordAuthorization(repository, resolution, reason string) {
	if o == nil {
		return
	}
	if reason == "" {
		// An allowed decision usually carries no reason; the sentinel keeps the
		// series countable without inventing a reason that was never stated.
		reason = ReasonNone
	}
	o.authzDecisions.Add(1, repository, resolution, reason)
}

// RecordInstallationRateLimit counts one per-installation rate-limit decision.
func (o *Operational) RecordInstallationRateLimit(repository, grant, outcome string) {
	if o == nil {
		return
	}
	o.grantRateLimited.Add(1, repository, grant, outcome)
}

// RecordBudgetCheck counts one abuse-budget decision and the tokens it left.
func (o *Operational) RecordBudgetCheck(repository, operation, outcome string, remaining float64) {
	if o == nil {
		return
	}
	o.budgetChecks.Add(1, repository, operation, outcome)
	o.budgetRemaining.Set(remaining, repository, operation)
}
