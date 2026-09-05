package analytics

import (
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// The dashboard entity restates this package's frozen measure, dimension, and
// bucket vocabularies because the protocol layer cannot import the analytics
// layer. This rule test is the arrangement's other half: the two lists must
// never drift apart, exactly as the saved-view graph relations are pinned
// against internal/dependency.
func TestDashboardVocabulariesMatchTheFrozenAnalyticsVocabularies(t *testing.T) {
	measures := []string{
		string(MeasureCycleTime), string(MeasureLeadTime), string(MeasurePoints),
		string(MeasureScopeChange), string(MeasureThroughput), string(MeasureWIP),
	}
	if got := protocol.DashboardSeriesMeasures(); !reflect.DeepEqual(got, measures) {
		t.Fatalf("protocol restates measures %v, analytics freezes %v", got, measures)
	}
	dimensions := []string{
		string(DimensionAssignee), string(DimensionCustomerTier), string(DimensionCycle),
		string(DimensionProject), string(DimensionStateCategory), string(DimensionTeam),
	}
	if got := protocol.DashboardSeriesDimensions(); !reflect.DeepEqual(got, dimensions) {
		t.Fatalf("protocol restates dimensions %v, analytics freezes %v", got, dimensions)
	}
	buckets := []string{string(BucketDay), string(BucketWeek), string(BucketWindow)}
	if got := protocol.DashboardSeriesBuckets(); !reflect.DeepEqual(got, buckets) {
		t.Fatalf("protocol restates buckets %v, analytics freezes %v", got, buckets)
	}
	// Every restated value must round-trip through this package's own
	// validators, so a widget the protocol accepts is a question this package
	// can answer.
	for _, measure := range protocol.DashboardSeriesMeasures() {
		if !MeasureV1(measure).Valid() {
			t.Fatalf("measure %q is restated but not derivable", measure)
		}
	}
	for _, dimension := range protocol.DashboardSeriesDimensions() {
		if !DimensionV1(dimension).Valid() {
			t.Fatalf("dimension %q is restated but not derivable", dimension)
		}
	}
	for _, bucket := range protocol.DashboardSeriesBuckets() {
		if !BucketV1(bucket).Valid() {
			t.Fatalf("bucket %q is restated but not derivable", bucket)
		}
	}
}
