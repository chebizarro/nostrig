// Package metrics is bounded-cardinality operational telemetry.
//
// # Metrics are never Manifest authority
//
// Nothing signed depends on anything in this package, and nothing here can
// change what a signed operation means. A counter is a count of things that
// already happened; it is not evidence, it is not policy, and no authorization,
// projection, coverage qualification, or refusal reads a metric. The one-way
// direction is deliberate and is what makes it safe for this package to be
// lossy: a collapsed label or a dropped series costs an operator a graph, never
// a decision.
//
// # Why the cardinality bound is the point
//
// A metric label is an attacker-reachable string in more places than it looks:
// a relay URL comes off the wire, a rejection reason comes from a relay, a
// grant identity comes from whoever installed an app. A Prometheus series is
// created per distinct label tuple and lives until the process dies, so an
// unbounded label is a remote memory-exhaustion primitive dressed as
// observability.
//
// Every label dimension here is therefore bounded in one of two ways, and there
// is no third way to make one:
//
//   - Closed: the value must be a member of a compile-time vocabulary. Anything
//     else becomes OverflowValue. Closed vocabularies are used for every value
//     the codebase itself defines -- states, reasons, outcomes, operations.
//   - Capped: the first N distinct values are tracked and every later one
//     becomes OverflowValue. Capped is used for values an operator legitimately
//     controls but which have no compile-time list: repositories, relays, grants.
//
// Collapsing is never silent. MetricLabelOverflow counts it, so an operator
// reading "other" knows it is a bucket rather than a value.
//
// # Format
//
// Prometheus text exposition, hand-rendered, no client library. That is the
// format this repository already exposes from the coordinator's /metrics
// endpoint, and matching it means one scrape config rather than two. It also
// keeps the dependency surface unchanged, which matters here because the module
// already cannot be `go install`ed from a public proxy.
package metrics

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// OverflowValue is the bucket every out-of-bounds label value collapses into.
const OverflowValue = "other"

// DefaultCap bounds a capped dimension. It is generous enough for any real
// deployment's repository or relay count and small enough that reaching it is a
// bug or an attack rather than growth.
const DefaultCap = 64

// Kind is the exposition type of a family.
type Kind string

const (
	KindCounter Kind = "counter"
	KindGauge   Kind = "gauge"
)

// Vocabulary bounds one label dimension.
type Vocabulary struct {
	mu     sync.Mutex
	closed map[string]struct{}
	seen   map[string]struct{}
	limit  int
}

// Closed builds a vocabulary that admits exactly the listed values.
func Closed(values ...string) *Vocabulary {
	allowed := make(map[string]struct{}, len(values))
	for _, value := range values {
		allowed[value] = struct{}{}
	}
	// The overflow bucket is itself a legal value, so a collapsed series is
	// renderable rather than collapsing forever into nothing.
	allowed[OverflowValue] = struct{}{}
	return &Vocabulary{closed: allowed}
}

// Capped builds a vocabulary that admits the first limit distinct values.
func Capped(limit int) *Vocabulary {
	if limit <= 0 {
		limit = DefaultCap
	}
	return &Vocabulary{seen: map[string]struct{}{}, limit: limit}
}

// Canonical returns the value to record, and whether it was collapsed.
func (v *Vocabulary) Canonical(value string) (string, bool) {
	if v == nil {
		return OverflowValue, true
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return OverflowValue, true
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed != nil {
		if _, ok := v.closed[value]; ok {
			return value, false
		}
		return OverflowValue, true
	}
	if _, ok := v.seen[value]; ok {
		return value, false
	}
	if len(v.seen) >= v.limit {
		return OverflowValue, true
	}
	v.seen[value] = struct{}{}
	return value, false
}

// Family is one metric name and its bounded label tuple.
type Family struct {
	name   string
	help   string
	kind   Kind
	labels []string
	vocab  []*Vocabulary

	mu      sync.Mutex
	samples map[string]*sample
	// overflow reports collapsed writes so a Registry can surface them.
	overflow func(metric, label string)
}

type sample struct {
	labels []string
	value  float64
}

// NewFamily builds a family. len(vocab) must equal len(labels); a mismatch is a
// programming error and panics at construction rather than mis-recording later.
func NewFamily(name, help string, kind Kind, labels []string, vocab []*Vocabulary) *Family {
	if len(labels) != len(vocab) {
		panic(fmt.Sprintf("metrics: family %s has %d labels and %d vocabularies", name, len(labels), len(vocab)))
	}
	return &Family{
		name: name, help: help, kind: kind,
		labels: append([]string(nil), labels...), vocab: append([]*Vocabulary(nil), vocab...),
		samples: map[string]*sample{},
	}
}

// Add increments a counter series.
func (f *Family) Add(delta float64, values ...string) {
	f.mutate(values, func(s *sample) { s.value += delta })
}

// Set replaces a gauge series.
func (f *Family) Set(value float64, values ...string) {
	f.mutate(values, func(s *sample) { s.value = value })
}

func (f *Family) mutate(values []string, apply func(*sample)) {
	if f == nil {
		return
	}
	canonical := make([]string, len(f.labels))
	for index := range f.labels {
		raw := ""
		if index < len(values) {
			raw = values[index]
		}
		value, collapsed := f.vocab[index].Canonical(raw)
		canonical[index] = value
		if collapsed && f.overflow != nil {
			f.overflow(f.name, f.labels[index])
		}
	}
	key := strings.Join(canonical, "\x00")
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := f.samples[key]
	if entry == nil {
		entry = &sample{labels: canonical}
		f.samples[key] = entry
	}
	apply(entry)
}

// Series returns how many distinct label tuples this family holds. It is the
// number the cardinality bound is about, and it is exported so a test can
// assert on it rather than on a rendering.
func (f *Family) Series() int {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.samples)
}

// Write renders the family in deterministic order.
func (f *Family) Write(b *bytes.Buffer) {
	if f == nil {
		return
	}
	f.mu.Lock()
	entries := make([]*sample, 0, len(f.samples))
	for _, entry := range f.samples {
		entries = append(entries, &sample{labels: entry.labels, value: entry.value})
	}
	f.mu.Unlock()
	if len(entries) == 0 {
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		for index := range entries[i].labels {
			if entries[i].labels[index] != entries[j].labels[index] {
				return entries[i].labels[index] < entries[j].labels[index]
			}
		}
		return false
	})
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", f.name, f.help, f.name, f.kind)
	for _, entry := range entries {
		if len(f.labels) == 0 {
			fmt.Fprintf(b, "%s %s\n", f.name, formatValue(entry.value))
			continue
		}
		pairs := make([]string, 0, len(f.labels))
		for index, label := range f.labels {
			pairs = append(pairs, label+"="+strconv.Quote(entry.labels[index]))
		}
		fmt.Fprintf(b, "%s{%s} %s\n", f.name, strings.Join(pairs, ","), formatValue(entry.value))
	}
}

func formatValue(value float64) string {
	if value == float64(int64(value)) {
		return strconv.FormatInt(int64(value), 10)
	}
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// MetricLabelOverflow is the metric that reports collapsing. Its own labels are
// compile-time constants of this process, so it cannot itself grow.
const MetricLabelOverflow = "nostrig_metric_label_overflow_total"

// Registry owns a set of families and renders them together.
//
// The exported metric prefix stays `nostrig_` even though the binary is now
// called manifest. Renaming a scraped metric silently breaks every dashboard
// and alert built on it, which is a worse outcome than an unfashionable prefix;
// the Go module path was kept for the same reason.
type Registry struct {
	mu       sync.Mutex
	families []*Family
	overflow *Family
}

// NewRegistry builds a registry with its own overflow accounting.
func NewRegistry() *Registry {
	registry := &Registry{}
	registry.overflow = NewFamily(MetricLabelOverflow,
		"Label values collapsed into the overflow bucket by a cardinality bound.",
		KindCounter, []string{"metric", "label"},
		[]*Vocabulary{Capped(DefaultCap), Capped(DefaultCap)})
	registry.families = append(registry.families, registry.overflow)
	return registry
}

// Register adds a family and wires its overflow accounting.
func (r *Registry) Register(family *Family) *Family {
	if r == nil || family == nil {
		return family
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	family.overflow = func(metric, label string) { r.overflow.Add(1, metric, label) }
	r.families = append(r.families, family)
	return family
}

// Write renders every registered family in registration order.
func (r *Registry) Write(b *bytes.Buffer) {
	if r == nil {
		return
	}
	r.mu.Lock()
	families := append([]*Family(nil), r.families...)
	r.mu.Unlock()
	for _, family := range families {
		family.Write(b)
	}
}

// Series is the total number of series across every family, which is the
// quantity a cardinality bound exists to bound.
func (r *Registry) Series() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	families := append([]*Family(nil), r.families...)
	r.mu.Unlock()
	total := 0
	for _, family := range families {
		total += family.Series()
	}
	return total
}
