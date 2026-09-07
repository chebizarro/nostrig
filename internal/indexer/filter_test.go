package indexer

import (
	"reflect"
	"sort"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestOperationFiltersExactProtocolProfile(t *testing.T) {
	const repository = "30617:owner:repo"
	set, err := OperationFilters(repository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if set.Stream != indexstore.RelayStreamOperations || set.Digest == "" {
		t.Fatalf("unexpected filter identity: %#v", set)
	}
	if len(set.Filters) != 9 {
		t.Fatalf("got %d domain filters, want 9", len(set.Filters))
	}

	var selectors []string
	seenTopics := make(map[string]bool)
	for _, filter := range set.Filters {
		if !reflect.DeepEqual(filter.Kinds, []gonostr.Kind{gonostr.Kind(protocol.KindOperation)}) {
			t.Fatalf("unexpected operation kinds: %#v", filter.Kinds)
		}
		if containsKind(filter.Kinds, protocol.KindPresence) {
			t.Fatal("durable operation query included ephemeral kind 20900")
		}
		if !reflect.DeepEqual(filter.Tags[protocol.TagAddress], []string{repository}) {
			t.Fatalf("unexpected repository tag: %#v", filter.Tags)
		}
		if len(filter.Tags[protocol.TagTopic]) != 1 || len(filter.Tags[protocol.TagOp]) == 0 {
			t.Fatalf("topic and operation selectors must be exact: %#v", filter.Tags)
		}
		seenTopics[filter.Tags[protocol.TagTopic][0]] = true
		selectors = append(selectors, filter.Tags[protocol.TagOp]...)
	}
	for _, topic := range []string{protocol.DomainTask.Topic(), protocol.DomainComment.Topic(), protocol.DomainGate.Topic(), protocol.DomainMemory.Topic(), protocol.DomainSecurity.Topic(), protocol.DomainProjectHealth.Topic(), protocol.DomainTriage.Topic(), protocol.DomainConversation.Topic(), protocol.DomainRetention.Topic()} {
		if !seenTopics[topic] {
			t.Errorf("missing topic %q", topic)
		}
	}
	sort.Strings(selectors)
	wantSelectors := append(MaterializedOperationSelectors(), protocol.OpMemoryAppend)
	wantSelectors = append(wantSelectors, securityOperations()...)
	wantSelectors = append(wantSelectors, projectHealthOperations()...)
	wantSelectors = append(wantSelectors, triageOperations()...)
	wantSelectors = append(wantSelectors, protocol.DomainOperations(protocol.DomainConversation)...)
	wantSelectors = append(wantSelectors, protocol.DomainOperations(protocol.DomainRetention)...)
	sort.Slice(wantSelectors, func(i, j int) bool { return wantSelectors[i] < wantSelectors[j] })
	want := make([]string, len(wantSelectors))
	for i := range wantSelectors {
		want[i] = string(wantSelectors[i])
	}
	if !reflect.DeepEqual(selectors, want) {
		t.Fatalf("selectors = %#v, want %#v", selectors, want)
	}
}

func TestMemoryEntityFiltersExactProtocolProfile(t *testing.T) {
	const repository = "30617:owner:repo"
	set, err := MemoryEntityFilters(repository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if set.Stream != indexstore.RelayStreamEntities || len(set.Filters) != 1 {
		t.Fatalf("unexpected entity filter set: %#v", set)
	}
	filter := set.Filters[0]
	if !reflect.DeepEqual(filter.Kinds, []gonostr.Kind{gonostr.Kind(protocol.KindCollaborationEntity)}) ||
		!reflect.DeepEqual(filter.Tags[protocol.TagAddress], []string{repository}) ||
		!reflect.DeepEqual(filter.Tags[protocol.TagTopic], []string{"manifest:memory-snapshot"}) {
		t.Fatalf("unexpected memory entity filter: %#v", filter)
	}
}

func TestCheckpointFiltersExactProtocolProfile(t *testing.T) {
	const repository = "30617:owner:repo"
	set, err := CheckpointFilters(repository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Filters) != 1 {
		t.Fatalf("got %d filters, want 1", len(set.Filters))
	}
	filter := set.Filters[0]
	if !reflect.DeepEqual(filter.Kinds, []gonostr.Kind{gonostr.Kind(protocol.KindTaskCheckpoint)}) ||
		!reflect.DeepEqual(filter.Tags[protocol.TagAddress], []string{repository}) ||
		!reflect.DeepEqual(filter.Tags[protocol.TagTopic], []string{"manifest:task-checkpoint"}) {
		t.Fatalf("unexpected checkpoint filter: %#v", filter)
	}
	if containsKind(filter.Kinds, protocol.KindPresence) {
		t.Fatal("checkpoint query included ephemeral kind 20900")
	}
}

func TestFilterDigestStableUnderPermutations(t *testing.T) {
	set, err := OperationFilters("30617:owner:repo", QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	permuted := make([]gonostr.Filter, len(set.Filters))
	for i := range set.Filters {
		permuted[len(set.Filters)-1-i] = set.Filters[i].Clone()
	}
	for i := range permuted {
		for tag, values := range permuted[i].Tags {
			for left, right := 0, len(values)-1; left < right; left, right = left+1, right-1 {
				values[left], values[right] = values[right], values[left]
			}
			permuted[i].Tags[tag] = values
		}
	}
	permutedSet, err := NewFilterSet(indexstore.RelayStreamOperations, permuted)
	if err != nil {
		t.Fatal(err)
	}
	if permutedSet.Digest != set.Digest {
		t.Fatalf("filter digest changed under permutation: %s != %s", permutedSet.Digest, set.Digest)
	}

	since := int64(42)
	bounded, err := OperationFilters("30617:owner:repo", QueryBounds{Since: &since})
	if err != nil {
		t.Fatal(err)
	}
	if bounded.Digest == set.Digest {
		t.Fatal("filter digest did not include query bounds")
	}
}

func TestDurableFiltersNeverContainPresenceKind(t *testing.T) {
	operations, _ := OperationFilters("30617:owner:repo", QueryBounds{})
	checkpoints, _ := CheckpointFilters("30617:owner:repo", QueryBounds{})
	for _, set := range []FilterSet{operations, checkpoints} {
		for _, filter := range set.Filters {
			if containsKind(filter.Kinds, protocol.KindPresence) {
				t.Fatalf("stream %q included ephemeral presence kind", set.Stream)
			}
		}
	}
}

func containsKind(kinds []gonostr.Kind, kind int) bool {
	for _, candidate := range kinds {
		if int(candidate) == kind {
			return true
		}
	}
	return false
}
