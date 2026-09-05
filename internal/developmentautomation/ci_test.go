package developmentautomation

import (
	"reflect"
	"testing"
)

func ciObservation(context, revision string, timestamp int64, state CIState) CIObservation {
	return CIObservation{Repository: "repo", CommitSHA: "abcdef1", Context: context, Provider: "gitea", ProviderRevision: revision, RevisionTimestamp: timestamp, State: state, EvidenceID: revision}
}

func TestAggregateCIMatrix(t *testing.T) {
	tests := []struct {
		name         string
		observations []CIObservation
		complete     bool
		conclusion   CIConclusion
		missing      []string
	}{
		{"missing", []CIObservation{ciObservation("build", "1", 1, CISuccess)}, false, "", []string{"test"}},
		{"running", []CIObservation{ciObservation("build", "1", 1, CISuccess), ciObservation("test", "1", 1, CIRunning)}, false, "", []string{"test"}},
		{"queued", []CIObservation{ciObservation("build", "1", 1, CIQueued), ciObservation("test", "1", 1, CISuccess)}, false, "", []string{"build"}},
		{"success", []CIObservation{ciObservation("build", "1", 1, CISuccess), ciObservation("test", "1", 1, CISuccess)}, true, CIConclusionSuccess, nil},
		{"failure", []CIObservation{ciObservation("build", "1", 1, CIFailure), ciObservation("test", "1", 1, CISuccess)}, true, CIConclusionFailure, nil},
		{"cancelled", []CIObservation{ciObservation("build", "1", 1, CICancelled), ciObservation("test", "1", 1, CISuccess)}, true, CIConclusionCancelled, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := AggregateCI(CICommit{Repository: "repo", SHA: "abcdef1"}, []string{"test", "build"}, test.observations)
			if got.Complete != test.complete || got.Conclusion != test.conclusion || !reflect.DeepEqual(got.Missing, test.missing) {
				t.Fatalf("aggregate=%#v", got)
			}
		})
	}
}

func TestAggregateCIPermutationDuplicateAndOlderRevision(t *testing.T) {
	old := ciObservation("build", "old", 1, CIFailure)
	latest := ciObservation("build", "new", 2, CISuccess)
	duplicate := latest
	first := AggregateCI(CICommit{Repository: "repo", SHA: "abcdef1"}, []string{"build"}, []CIObservation{old, latest, duplicate})
	second := AggregateCI(CICommit{Repository: "repo", SHA: "abcdef1"}, []string{"build"}, []CIObservation{duplicate, latest, old})
	if first.Digest != second.Digest || first.Conclusion != CIConclusionSuccess || first.Quarantined() {
		t.Fatalf("first=%#v second=%#v", first, second)
	}
	if len(first.Observations) != 1 || first.Observations[0].ProviderRevision != "new" {
		t.Fatalf("winning observations=%#v", first.Observations)
	}
}

func TestAggregateCIEqualRevisionCollisionIsQuarantined(t *testing.T) {
	left := ciObservation("build", "same", 4, CISuccess)
	right := left
	right.State = CIFailure
	right.EvidenceID = "other"
	got := AggregateCI(CICommit{Repository: "repo", SHA: "abcdef1"}, []string{"build"}, []CIObservation{left, right})
	reversed := AggregateCI(CICommit{Repository: "repo", SHA: "abcdef1"}, []string{"build"}, []CIObservation{right, left})
	if !got.Quarantined() || got.Complete || got.Digest != reversed.Digest {
		t.Fatalf("aggregate=%#v reversed=%#v", got, reversed)
	}
}

func TestAggregateCIDigestCoversEveryProviderRevision(t *testing.T) {
	base := []CIObservation{ciObservation("build", "r1", 1, CISuccess), ciObservation("test", "r2", 1, CISuccess)}
	one := AggregateCI(CICommit{Repository: "repo", SHA: "abcdef1"}, []string{"build", "test"}, base)
	base[1].ProviderRevision = "r3"
	two := AggregateCI(CICommit{Repository: "repo", SHA: "abcdef1"}, []string{"build", "test"}, base)
	if one.Digest == two.Digest {
		t.Fatal("provider revision did not affect aggregate digest")
	}
}
