package viewquery_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

const runEventID = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"

func runnerFor(t *testing.T, c *corpus) viewquery.Runner {
	t.Helper()
	store := c.store(t)
	activate(t, store, c.repository)
	return viewquery.Runner{Store: store}
}

// activate promotes the corpus generation to the active one, because a run
// answers from the active generation and nothing else.
func activate(t *testing.T, store *indexsqlite.Store, repository string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.ActivateGeneration(ctx, repository, parityGeneration, "")
	}); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, runner viewquery.Runner, c *corpus, view protocol.SavedViewV1, reference bool, allowIncomplete bool) viewquery.RunResult {
	t.Helper()
	result, err := runner.Run(context.Background(), viewquery.RunRequest{
		Repository: c.repository, View: view, ViewEventID: runEventID,
		EvaluatedAt: c.at, AllowIncomplete: allowIncomplete, ForceReference: reference,
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	return result
}

// The Nostr-first proof point: the same signed view answered through the
// compiled query and through the pure reference path produces the same result,
// down to the evidence digest.
//
// This is not a performance test with a correctness afterthought. The web
// client is a relay-only peer, so the reference path is the one a browser
// actually has; if the indexed path could answer differently, then "the server
// and the browser show the same view" would be a hope rather than a property.
// The result digest is the check because it covers the matches, their order,
// the groups, and the unsettled set at once.
func TestIndexedAndReferencePathsProduceTheSameAnswer(t *testing.T) {
	c := newCorpus(t, 45)
	runner := runnerFor(t, c)
	status := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo", "open"},
	})
	priority := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldPriority, Operator: protocol.ViewOperatorIn, Numbers: []int32{0, 1},
	})
	missing := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldAssignee, Operator: protocol.ViewOperatorIsMissing,
	})
	text := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldFullText, Operator: protocol.ViewOperatorAllTerms, Terms: []string{"relay"},
	})

	cases := map[string]struct {
		filter *protocol.ViewExpressionV1
		want   viewquery.Capability
	}{
		"exact conjunction": {filter: &protocol.ViewExpressionV1{
			Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{status, priority},
		}, want: viewquery.CapabilityExact},
		"prefilter with an is-missing": {filter: &protocol.ViewExpressionV1{
			Kind: protocol.ViewNodeAnd, Children: []protocol.ViewExpressionV1{status, missing},
		}, want: viewquery.CapabilityPrefilter},
		"reference-only disjunction": {filter: &protocol.ViewExpressionV1{
			Kind: protocol.ViewNodeOr, Children: []protocol.ViewExpressionV1{status, priority},
		}, want: viewquery.CapabilityReferenceOnly},
		"full text": {filter: &text, want: viewquery.CapabilityExact},
		"no filter": {filter: nil, want: viewquery.CapabilityExact},
	}
	for name, candidate := range cases {
		t.Run(name, func(t *testing.T) {
			view := c.view(t, candidate.filter)
			indexed := run(t, runner, c, view, false, false)
			reference := run(t, runner, c, view, true, false)

			if indexed.Plan.Capability != candidate.want {
				t.Fatalf("capability = %q %v", indexed.Plan.Capability, indexed.Plan.Reasons)
			}
			if reference.Path != viewquery.RunPathReference || reference.PathReason == "" {
				t.Fatalf("reference run reported path %q reason %q", reference.Path, reference.PathReason)
			}
			wantPath := viewquery.RunPathIndexed
			if candidate.want == viewquery.CapabilityReferenceOnly {
				wantPath = viewquery.RunPathReference
			}
			if indexed.Path != wantPath {
				t.Fatalf("path = %q, want %q", indexed.Path, wantPath)
			}
			if !reflect.DeepEqual(indexed.Evaluation.Matches, reference.Evaluation.Matches) {
				t.Fatalf("paths disagree:\nindexed  %v\nreference %v",
					viewquery.SortedTaskIDs(indexed.Evaluation.Matches),
					viewquery.SortedTaskIDs(reference.Evaluation.Matches))
			}
			if indexed.Evaluation.Evidence.ResultDigest != reference.Evaluation.Evidence.ResultDigest {
				t.Fatal("the two paths produced different result digests")
			}
			if !indexed.Evaluation.Evidence.Complete || !reference.Evaluation.Evidence.Complete {
				t.Fatalf("a settled corpus reported incomplete evidence: %+v", indexed.Evaluation.Evidence)
			}
			// The indexed path only avoids work; it must never avoid tasks the
			// reference path would have had to consider.
			if candidate.want != viewquery.CapabilityReferenceOnly && indexed.Candidates > reference.Candidates {
				t.Fatalf("indexed candidates %d exceed the whole task set %d", indexed.Candidates, reference.Candidates)
			}
		})
	}
}

// A graph question is answered over the whole materialized graph, whatever the
// compiler could express: an edge from a task the filter excludes is still the
// edge that decides a match.
func TestGraphQuestionsForceTheReferencePath(t *testing.T) {
	c := newCorpus(t, 12)
	runner := runnerFor(t, c)
	filter := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldDescendantOf, Operator: protocol.ViewOperatorTraverse,
		Values: []string{"t-000"}, Depth: 4,
	})
	view := c.view(t, &filter)
	result := run(t, runner, c, view, false, true)
	if result.Path != viewquery.RunPathReference {
		t.Fatalf("path = %q, want the reference path", result.Path)
	}
	if !strings.Contains(result.PathReason, "graph") {
		t.Fatalf("path reason = %q", result.PathReason)
	}
	if result.Candidates != result.TaskCount {
		t.Fatalf("a graph run narrowed to %d of %d tasks", result.Candidates, result.TaskCount)
	}
}

// An unsettled task projection is unknown on both paths.
//
// The indexed path has to work for this: a candidate query filters on exactly
// the fields that are in doubt, so a task it excluded could still have matched.
// Keeping every incomplete task in the evaluated set is what makes the two
// paths agree about what is not yet known, rather than only about what is.
func TestIncompleteTasksAreUnknownOnBothPaths(t *testing.T) {
	c := newCorpus(t, 8)
	// One task is deliberately unsettled, and its status is one the filter
	// excludes, so a prefilter that trusted the index would have dropped it.
	c.states[3].Status = "done"
	store := c.store(t)
	ctx := context.Background()
	record, err := taskRecord(c.states[3])
	if err != nil {
		t.Fatal(err)
	}
	record.MaterializerCompleteness = indexstore.CompletenessPendingParents
	canonical, err := indexstore.CanonicalTaskRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	var revision uint64
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		existing, _, e := tx.Task(ctx, canonical.Key, parityGeneration)
		revision = existing.RowRevision
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceTaskProjection(ctx, canonical, revision)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	activate(t, store, c.repository)
	runner := viewquery.Runner{Store: store}

	filter := predicateNode(protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
	})
	view := c.view(t, &filter)

	for _, reference := range []bool{false, true} {
		_, err := runner.Run(ctx, viewquery.RunRequest{
			Repository: c.repository, View: view, ViewEventID: runEventID,
			EvaluatedAt: c.at, ForceReference: reference,
		})
		if !errors.Is(err, savedview.ErrIncompleteEvidence) {
			t.Fatalf("reference=%t: an unsettled task did not qualify the run: %v", reference, err)
		}
	}

	indexed := run(t, runner, c, view, false, true)
	reference := run(t, runner, c, view, true, true)
	if !reflect.DeepEqual(indexed.Evaluation.UnknownTaskIDs, []string{c.states[3].ID}) {
		t.Fatalf("indexed unknown = %v", indexed.Evaluation.UnknownTaskIDs)
	}
	if !reflect.DeepEqual(indexed.Evaluation.UnknownTaskIDs, reference.Evaluation.UnknownTaskIDs) {
		t.Fatalf("paths disagree about what is unsettled: %v vs %v",
			indexed.Evaluation.UnknownTaskIDs, reference.Evaluation.UnknownTaskIDs)
	}
	if indexed.Evaluation.Evidence.ResultDigest != reference.Evaluation.Evidence.ResultDigest {
		t.Fatal("the two paths produced different result digests over an unsettled corpus")
	}
}

// An open coverage gap qualifies a run even when every task in hand is settled:
// the task that has not arrived cannot be shown to be absent from the view.
func TestOpenCoverageGapQualifiesARun(t *testing.T) {
	c := newCorpus(t, 5)
	store := c.store(t)
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.OpenGap(ctx, indexstore.CoverageGap{
			ID: "gap-1", Reason: indexstore.ReasonProjectionUnavailable,
			Key: indexstore.CursorKey{
				Relay: "wss://relay.example", Repository: c.repository,
				Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("f", 64),
			},
			ScanGeneration: parityGeneration, OpenedAt: time.Unix(1, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	activate(t, store, c.repository)
	runner := viewquery.Runner{Store: store}

	view := c.view(t, nil)
	if _, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: c.repository, View: view, ViewEventID: runEventID, EvaluatedAt: c.at,
	}); !errors.Is(err, savedview.ErrIncompleteEvidence) {
		t.Fatalf("an open gap did not qualify the run: %v", err)
	}
	qualified := run(t, runner, c, view, false, true)
	if qualified.Evaluation.Evidence.Complete {
		t.Fatal("a run over a gapped repository reported complete evidence")
	}
	if !contains(qualified.Evaluation.Evidence.IncompleteReasons, savedview.ReasonOpenCoverageGaps) {
		t.Fatalf("incomplete reasons = %v", qualified.Evaluation.Evidence.IncompleteReasons)
	}
}

// A run always names the revision it answered and the instant it answered at,
// and a tombstone answers nothing at all.
func TestRunRequiresPinnedInputsAndRefusesTombstones(t *testing.T) {
	c := newCorpus(t, 3)
	runner := runnerFor(t, c)
	ctx := context.Background()
	view := c.view(t, nil)

	if _, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: c.repository, View: view, EvaluatedAt: c.at,
	}); err == nil {
		t.Fatal("a run without a view revision was accepted")
	}
	if _, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: c.repository, View: view, ViewEventID: runEventID,
	}); err == nil {
		t.Fatal("a run without an evaluation instant was accepted")
	}
	other := c.view(t, nil)
	other.Repository = "30617:" + c.owner + ":other"
	if _, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: c.repository, View: other, ViewEventID: runEventID, EvaluatedAt: c.at,
	}); err == nil {
		t.Fatal("a view from another repository was run")
	}

	tombstone := view
	tombstone.Action = protocol.SavedViewActionDelete
	tombstone.PreviousEventID = strings.Repeat("e", 64)
	tombstone.Filter, tombstone.Sort, tombstone.Display = nil, nil, nil
	if _, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: c.repository, View: tombstone, ViewEventID: runEventID, EvaluatedAt: c.at,
	}); err == nil {
		t.Fatal("a deleted view was run")
	}
}

// A limit truncates the ordered answer and says so, on either path, without
// changing what the evidence reports about the whole match set.
func TestRunLimitTruncatesConsistently(t *testing.T) {
	c := newCorpus(t, 20)
	runner := runnerFor(t, c)
	view := c.view(t, nil)
	view.Sort = []protocol.ViewSortV1{{Field: protocol.ViewSortTaskID, Direction: protocol.ViewSortAscending, Nulls: protocol.ViewNullsLast}}
	canonical, err := protocol.CanonicalSavedViewV1(view)
	if err != nil {
		t.Fatal(err)
	}
	view = canonical
	ctx := context.Background()
	full, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: c.repository, View: view, ViewEventID: runEventID, EvaluatedAt: c.at,
	})
	if err != nil {
		t.Fatal(err)
	}
	limited, err := runner.Run(ctx, viewquery.RunRequest{
		Repository: c.repository, View: view, ViewEventID: runEventID, EvaluatedAt: c.at, Limit: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.Evaluation.Matches) != 3 || !limited.Evaluation.Truncated {
		t.Fatalf("limited run returned %d matches truncated=%t", len(limited.Evaluation.Matches), limited.Evaluation.Truncated)
	}
	if limited.Evaluation.Evidence.MatchCount != full.Evaluation.Evidence.MatchCount {
		t.Fatalf("a truncated page changed the reported match count: %d vs %d",
			limited.Evaluation.Evidence.MatchCount, full.Evaluation.Evidence.MatchCount)
	}
	for index := range limited.Evaluation.Matches {
		if limited.Evaluation.Matches[index].TaskID != full.Evaluation.Matches[index].TaskID {
			t.Fatal("a truncated page is not a prefix of the whole answer")
		}
	}
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
