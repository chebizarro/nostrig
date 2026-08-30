package indexstore

import "testing"

func TestAggregateCoverage(t *testing.T) {
	tests := []struct {
		name    string
		records []Coverage
		gaps    []CoverageGap
		state   Completeness
		reason  ReasonCode
	}{
		{name: "no evidence", state: CompletenessStale},
		{name: "complete", records: []Coverage{{NetworkState: CompletenessComplete, SemanticState: CompletenessComplete}}, state: CompletenessComplete},
		{name: "subscription stale", records: []Coverage{{NetworkState: CompletenessComplete, SemanticState: CompletenessComplete}}, gaps: []CoverageGap{{Reason: ReasonSubscriptionLost}}, state: CompletenessStale, reason: ReasonSubscriptionLost},
		{name: "pending parent", records: []Coverage{{NetworkState: CompletenessComplete, SemanticState: CompletenessComplete}}, gaps: []CoverageGap{{Reason: ReasonMissingParent}}, state: CompletenessPendingParents, reason: ReasonMissingParent},
		{name: "bounded wins", records: []Coverage{{NetworkState: CompletenessStale, SemanticState: CompletenessPendingParents, Reason: ReasonSubscriptionLost}}, gaps: []CoverageGap{{Reason: ReasonAuthorizationUnresolved}}, state: CompletenessBoundedIncomplete, reason: ReasonAuthorizationUnresolved},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state, reason := AggregateCoverage(test.records, test.gaps)
			if state != test.state || reason != test.reason {
				t.Fatalf("AggregateCoverage() = (%q, %q), want (%q, %q)", state, reason, test.state, test.reason)
			}
		})
	}
}

func TestAggregateCoverageReasonIsOrderIndependent(t *testing.T) {
	forward := []CoverageGap{{Reason: ReasonPageLimit}, {Reason: ReasonAuthorizationUnresolved}}
	reverse := []CoverageGap{{Reason: ReasonAuthorizationUnresolved}, {Reason: ReasonPageLimit}}
	stateA, reasonA := AggregateCoverage(nil, forward)
	stateB, reasonB := AggregateCoverage(nil, reverse)
	if stateA != stateB || reasonA != reasonB || reasonA != ReasonAuthorizationUnresolved {
		t.Fatalf("order-dependent aggregate: (%q, %q) vs (%q, %q)", stateA, reasonA, stateB, reasonB)
	}
}
