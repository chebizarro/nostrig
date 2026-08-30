package indexstore

// AggregateCoverage returns the most conservative repository state represented
// by per-relay coverage and open gaps. Equal-severity reasons are selected
// lexicographically so callers do not inherit input-order dependence.
func AggregateCoverage(records []Coverage, gaps []CoverageGap) (Completeness, ReasonCode) {
	state := CompletenessComplete
	if len(records) == 0 {
		state = CompletenessStale
	}
	var reason ReasonCode
	consider := func(candidate Completeness, candidateReason ReasonCode) {
		candidateRank := completenessRank(candidate)
		stateRank := completenessRank(state)
		if candidateRank > stateRank {
			state, reason = candidate, candidateReason
			return
		}
		if candidateRank == stateRank && candidateReason != "" && (reason == "" || candidateReason < reason) {
			reason = candidateReason
		}
	}
	for _, record := range records {
		consider(record.NetworkState, record.Reason)
		consider(record.SemanticState, record.Reason)
	}
	for _, gap := range gaps {
		switch gap.Reason {
		case ReasonMissingParent:
			consider(CompletenessPendingParents, gap.Reason)
		case ReasonSubscriptionLost, ReasonFilterChanged:
			consider(CompletenessStale, gap.Reason)
		default:
			consider(CompletenessBoundedIncomplete, gap.Reason)
		}
	}
	return state, reason
}

func completenessRank(value Completeness) int {
	switch value {
	case CompletenessBoundedIncomplete:
		return 4
	case CompletenessPendingParents:
		return 3
	case CompletenessStale:
		return 2
	case CompletenessComplete:
		return 1
	default:
		return 4
	}
}
