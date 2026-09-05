package developmentautomation

import (
	"fmt"
	"sort"
	"strings"
)

const ciAggregateVersion = "ci-aggregate-v1"

type CIState string

const (
	CIQueued    CIState = "queued"
	CIRunning   CIState = "running"
	CISuccess   CIState = "success"
	CIFailure   CIState = "failure"
	CICancelled CIState = "cancelled"
)

type CIConclusion string

const (
	CIConclusionSuccess   CIConclusion = "success"
	CIConclusionFailure   CIConclusion = "failure"
	CIConclusionCancelled CIConclusion = "cancelled"
)

type CICommit struct {
	Repository string `json:"repository"`
	SHA        string `json:"sha"`
}

type CIObservation struct {
	Repository        string  `json:"repository"`
	CommitSHA         string  `json:"commit_sha"`
	Context           string  `json:"context"`
	Provider          string  `json:"provider"`
	ProviderRevision  string  `json:"provider_revision"`
	RevisionTimestamp int64   `json:"revision_timestamp"`
	State             CIState `json:"state"`
	EvidenceID        string  `json:"evidence_id"`
	Description       string  `json:"description,omitempty"`
	TargetURL         string  `json:"target_url,omitempty"`
}

type CIAggregate struct {
	Commit           CICommit        `json:"commit"`
	RequiredContexts []string        `json:"required_contexts"`
	Observations     []CIObservation `json:"observations"`
	Complete         bool            `json:"complete"`
	Conclusion       CIConclusion    `json:"conclusion,omitempty"`
	Missing          []string        `json:"missing,omitempty"`
	Collisions       []string        `json:"collisions,omitempty"`
	Digest           string          `json:"digest"`
}

func (a CIAggregate) Quarantined() bool { return len(a.Collisions) != 0 }

// AggregateCI is pure and permutation-stable. Only the newest provider revision
// for each exact required context participates; an immutable revision whose
// content disagrees with another copy is quarantined.
func AggregateCI(commit CICommit, required []string, observations []CIObservation) CIAggregate {
	commit.Repository = strings.TrimSpace(commit.Repository)
	commit.SHA = strings.ToLower(strings.TrimSpace(commit.SHA))
	a := CIAggregate{Commit: commit, RequiredContexts: append([]string(nil), required...)}
	sort.Strings(a.RequiredContexts)
	requiredSet := map[string]bool{}
	for _, context := range a.RequiredContexts {
		requiredSet[context] = true
	}
	type keyed struct {
		value   CIObservation
		content string
	}
	byRevision := map[string]map[string]keyed{}
	for _, value := range observations {
		if value.Repository != commit.Repository || strings.ToLower(strings.TrimSpace(value.CommitSHA)) != commit.SHA || !requiredSet[value.Context] || !validCIState(value.State) || strings.TrimSpace(value.Provider) == "" || strings.TrimSpace(value.ProviderRevision) == "" {
			continue
		}
		value.CommitSHA = commit.SHA
		key := value.Context + "\x00" + value.Provider + "\x00" + value.ProviderRevision
		content := framedDigest(value.Repository, value.CommitSHA, value.Context, value.Provider, value.ProviderRevision, fmt.Sprint(value.RevisionTimestamp), string(value.State), value.EvidenceID, value.Description, value.TargetURL)
		if byRevision[key] == nil {
			byRevision[key] = map[string]keyed{}
		}
		byRevision[key][content] = keyed{value: value, content: content}
	}
	winners := map[string]CIObservation{}
	for revisionKey, variants := range byRevision {
		if len(variants) != 1 {
			a.Collisions = append(a.Collisions, revisionKey)
			continue
		}
		var item keyed
		for _, candidate := range variants {
			item = candidate
		}
		value := item.value
		key := value.Context + "\x00" + value.Provider
		old, ok := winners[key]
		if !ok || value.RevisionTimestamp > old.RevisionTimestamp || value.RevisionTimestamp == old.RevisionTimestamp && value.ProviderRevision > old.ProviderRevision {
			winners[key] = value
		}
	}
	for _, value := range winners {
		a.Observations = append(a.Observations, value)
	}
	sort.Slice(a.Observations, func(i, j int) bool {
		if a.Observations[i].Context != a.Observations[j].Context {
			return a.Observations[i].Context < a.Observations[j].Context
		}
		if a.Observations[i].Provider != a.Observations[j].Provider {
			return a.Observations[i].Provider < a.Observations[j].Provider
		}
		return a.Observations[i].ProviderRevision < a.Observations[j].ProviderRevision
	})
	sort.Strings(a.Collisions)
	states := map[string]CIState{}
	for _, value := range a.Observations {
		if old, ok := states[value.Context]; ok && old != value.State {
			a.Collisions = append(a.Collisions, value.Context)
		} else {
			states[value.Context] = value.State
		}
	}
	for _, context := range a.RequiredContexts {
		state, ok := states[context]
		if !ok || state == CIQueued || state == CIRunning {
			a.Missing = append(a.Missing, context)
		}
	}
	a.Complete = len(a.RequiredContexts) != 0 && len(a.Missing) == 0 && len(a.Collisions) == 0
	if a.Complete {
		a.Conclusion = CIConclusionSuccess
		for _, state := range states {
			if state == CIFailure {
				a.Conclusion = CIConclusionFailure
				break
			}
			if state == CICancelled {
				a.Conclusion = CIConclusionCancelled
			}
		}
	}
	parts := []string{ciAggregateVersion, commit.Repository, commit.SHA}
	parts = append(parts, a.RequiredContexts...)
	for _, value := range a.Observations {
		parts = append(parts, value.Context, value.Provider, value.ProviderRevision, string(value.State), value.EvidenceID)
	}
	parts = append(parts, a.Missing...)
	parts = append(parts, a.Collisions...)
	a.Digest = framedDigest(parts...)
	return a
}

func ciObservationCanonicalKey(value CIObservation) string {
	return framedDigest(value.Repository, value.CommitSHA, value.Context, value.Provider, value.ProviderRevision, fmt.Sprint(value.RevisionTimestamp), string(value.State), value.EvidenceID, value.Description, value.TargetURL)
}

func sortCIObservations(values []CIObservation) {
	sort.Slice(values, func(i, j int) bool {
		return ciObservationCanonicalKey(values[i]) < ciObservationCanonicalKey(values[j])
	})
}

func validCIState(state CIState) bool {
	switch state {
	case CIQueued, CIRunning, CISuccess, CIFailure, CICancelled:
		return true
	}
	return false
}

func normalizeCIState(value string) (CIState, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "queued", "pending":
		return CIQueued, true
	case "running":
		return CIRunning, true
	case "success", "successful", "passed", "applied":
		return CISuccess, true
	case "failure", "failed", "error":
		return CIFailure, true
	case "cancelled", "canceled", "closed":
		return CICancelled, true
	default:
		return "", false
	}
}
