package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SearchGeneration is the generation the shared search corpus is written into.
const SearchGeneration = "search-generation"

// SearchRepository is the repository the shared search corpus belongs to.
const SearchRepository = "repo"

// SearchProbe is one query put to every backend and every search mode.
type SearchProbe struct {
	Name  string
	Query indexstore.SearchQuery
}

// SearchProbes is the shared question set.
//
// It is a package-level value rather than a literal inside one test because
// the cross-backend identity proof and the single-backend contract must ask
// exactly the same questions; two lists that drift would compare two different
// things and still pass.
func SearchProbes() []SearchProbe {
	filter := indexstore.TaskQuery{Repository: SearchRepository}
	return []SearchProbe{
		{"single-term", indexstore.SearchQuery{Text: "needle", Filter: filter}},
		{"weighted-fields", indexstore.SearchQuery{Text: "haystack", Filter: filter}},
		{"conjunction", indexstore.SearchQuery{Text: "needle haystack", Filter: filter}},
		{"parser-hostile-single", indexstore.SearchQuery{Text: "z9", Filter: filter}},
		{"parser-hostile-conjunction", indexstore.SearchQuery{Text: "z9 z16 z30", Filter: filter}},
		{"parser-hostile-absent", indexstore.SearchQuery{Text: "z30", Filter: filter}},
		{"no-match", indexstore.SearchQuery{Text: "absentterm", Filter: filter}},
		{"first-page", indexstore.SearchQuery{Text: "common", Filter: filter, Limit: 2}},
	}
}

// SeedSearchCorpus writes the shared search corpus.
//
// Every field the ranker weights differently carries a distinguishable term, so
// a fingerprint over the result is sensitive to the weights rather than only to
// which rows came back.
func SeedSearchCorpus(tb testing.TB, store indexstore.Store) {
	tb.Helper()
	ctx := context.Background()
	records := []indexstore.TaskRecord{
		// "haystack" in the title: the heaviest field, weight 8.
		queryTaskRecord(tb, SearchGeneration, protocol.TaskStateV3{
			ID: "task-title", Repository: SearchRepository, Title: "haystack needle common z9",
			Description: "unrelated body", Status: "open", StatusCategory: protocol.StatusUnstarted,
		}, ""),
		// "haystack" in the description: weight 4.
		queryTaskRecord(tb, SearchGeneration, protocol.TaskStateV3{
			ID: "task-description", Repository: SearchRepository, Title: "plain title common",
			Description: "haystack needle z9 z16", Status: "open", StatusCategory: protocol.StatusUnstarted,
		}, ""),
		// "haystack" in design (weight 3) and notes (weight 2) at once.
		queryTaskRecord(tb, SearchGeneration, protocol.TaskStateV3{
			ID: "task-design-notes", Repository: SearchRepository, Title: "third title common",
			Design: "haystack in design", Notes: "haystack in notes z16 z30",
			Status: "open", StatusCategory: protocol.StatusUnstarted,
		}, ""),
		// "haystack" only in a comment: the lightest field, weight 1.
		queryTaskRecord(tb, SearchGeneration, protocol.TaskStateV3{
			ID: "task-comment", Repository: SearchRepository, Title: "fourth title common",
			Status: "open", StatusCategory: protocol.StatusUnstarted,
		}, "haystack needle in a comment"),
		// A repeated term in one field: the score accumulates per occurrence, so
		// this row must outrank a single occurrence in the same field.
		queryTaskRecord(tb, SearchGeneration, protocol.TaskStateV3{
			ID: "task-repeated", Repository: SearchRepository, Title: "needle needle needle common",
			Status: "open", StatusCategory: protocol.StatusUnstarted,
		}, ""),
		// Carries none of the probe terms except "common": it must appear in the
		// paging probe and in nothing else.
		queryTaskRecord(tb, SearchGeneration, protocol.TaskStateV3{
			ID: "task-unrelated", Repository: SearchRepository, Title: "common quiet row",
			Status: "open", StatusCategory: protocol.StatusUnstarted,
		}, ""),
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation(SearchRepository, SearchGeneration)); err != nil {
			return err
		}
		for _, record := range records {
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}
}

// SearchFingerprint is everything a caller can observe about a search answer,
// rendered so that two backends can be compared byte for byte.
//
// It deliberately includes SCORE, MATCHED FIELDS, SNIPPET, and ORDER, not only
// the set of task IDs. A backend that returned the right rows in a different
// order, or with a different relevance score, would be a divergence this store
// does not have and this fingerprint is what refuses to let it acquire one
// silently.
func SearchFingerprint(tb testing.TB, store indexstore.Store) string {
	tb.Helper()
	ctx := context.Background()
	lines := make([]string, 0)
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		for _, probe := range SearchProbes() {
			page, err := tx.SearchTasks(ctx, SearchGeneration, probe.Query)
			if err != nil {
				lines = append(lines, fmt.Sprintf("%s\terror=%v", probe.Name, err))
				continue
			}
			lines = append(lines, fmt.Sprintf("%s\tterms=%s\tnext=%t",
				probe.Name, strings.Join(page.Terms, ","), page.NextCursor != ""))
			for index, hit := range page.Hits {
				matched := make([]string, len(hit.MatchedFields))
				for i, field := range hit.MatchedFields {
					matched[i] = string(field)
				}
				lines = append(lines, fmt.Sprintf("%s\t%d\t%s\tscore=%d\tfields=%s\tsnippet=%q",
					probe.Name, index, hit.Task.Key.TaskID, hit.Score, strings.Join(matched, ","), hit.Snippet))
			}
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}
	body, err := json.Marshal(lines)
	if err != nil {
		tb.Fatal(err)
	}
	return string(body)
}

func runSearchContract(t *testing.T, factory Factory) {
	t.Helper()

	// The ranking every backend owes its callers, stated as behavior rather
	// than as a digest, so a reader of this file can see what is guaranteed.
	t.Run("ranking-is-field-weighted-and-total", func(t *testing.T) {
		store := fresh(t, factory)
		SeedSearchCorpus(t, store)
		ctx := context.Background()
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			page, err := tx.SearchTasks(ctx, SearchGeneration, indexstore.SearchQuery{
				Text: "haystack", Filter: indexstore.TaskQuery{Repository: SearchRepository}})
			if err != nil {
				return err
			}
			order := make([]string, len(page.Hits))
			for i, hit := range page.Hits {
				order[i] = hit.Task.Key.TaskID
			}
			// title(8) > design(3)+notes(2)=5 > description(4) > comments(1).
			want := []string{"task-title", "task-design-notes", "task-description", "task-comment"}
			if strings.Join(order, ",") != strings.Join(want, ",") {
				return fmt.Errorf("rank order = %v, want %v", order, want)
			}
			for i := 1; i < len(page.Hits); i++ {
				if page.Hits[i-1].Score <= page.Hits[i].Score {
					return fmt.Errorf("scores are not strictly descending: %#v", page.Hits)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// A term repeated in one field must outscore a single occurrence in that
	// same field. This is the property that distinguishes a real ranker from a
	// boolean filter that happens to sort by key.
	t.Run("repetition-outranks-single-occurrence", func(t *testing.T) {
		store := fresh(t, factory)
		SeedSearchCorpus(t, store)
		ctx := context.Background()
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			page, err := tx.SearchTasks(ctx, SearchGeneration, indexstore.SearchQuery{
				Text: "needle", Filter: indexstore.TaskQuery{Repository: SearchRepository}})
			if err != nil {
				return err
			}
			if len(page.Hits) == 0 || page.Hits[0].Task.Key.TaskID != "task-repeated" {
				return fmt.Errorf("three occurrences in a title did not rank first: %#v", page.Hits)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// z9, z16 and z30 are ordinary words whose sha256 hex PostgreSQL's default
	// text-search parser reads as TWO lexemes rather than one, because the head
	// of the hash has scientific-notation shape:
	//
	//	sha256("z9")  = 91154e3dc6d41b78...  => '91154e3' + 'dc6d41b78...'
	//	sha256("z16") = 64e478211627e706...  => '64e478211627' + 'e706...'
	//	sha256("z30") = 67e4e9e4b297d8b2...  => '67e4' + 'e9e4b297d8b2...'
	//
	// Matching stays correct under either storage choice -- a parser splits
	// to_tsvector and to_tsquery the same way, so an all-terms conjunction still
	// answers correctly, and this subtest passes either way. It is here to keep
	// the boundary case in the corpus permanently rather than to forbid the
	// parser: what forbids it is the postgres package's own
	// TestAcceleratorStoresOneLexemePerTerm, which can see the storage that this
	// backend-neutral contract deliberately cannot.
	t.Run("parser-hostile-tokens-match-exactly", func(t *testing.T) {
		store := fresh(t, factory)
		SeedSearchCorpus(t, store)
		ctx := context.Background()
		expected := map[string][]string{
			"z9":      {"task-description", "task-title"},
			"z16":     {"task-description", "task-design-notes"},
			"z30":     {"task-design-notes"},
			"z16 z30": {"task-design-notes"},
			"z9 z30":  {},
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			for text, want := range expected {
				page, err := tx.SearchTasks(ctx, SearchGeneration, indexstore.SearchQuery{
					Text: text, Filter: indexstore.TaskQuery{Repository: SearchRepository}})
				if err != nil {
					return fmt.Errorf("search %q: %w", text, err)
				}
				got := make([]string, len(page.Hits))
				for i, hit := range page.Hits {
					got[i] = hit.Task.Key.TaskID
				}
				sort.Strings(got)
				sort.Strings(want)
				if strings.Join(got, ",") != strings.Join(want, ",") {
					return fmt.Errorf("search %q = %v, want %v", text, got, want)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// Paging is over the ranked list, so a cursor must resume without repeating
	// or dropping a hit however the candidates were found.
	t.Run("cursor-pages-the-ranked-list", func(t *testing.T) {
		store := fresh(t, factory)
		SeedSearchCorpus(t, store)
		ctx := context.Background()
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			seen := make([]string, 0)
			cursor := ""
			for page := 0; page < 10; page++ {
				result, err := tx.SearchTasks(ctx, SearchGeneration, indexstore.SearchQuery{
					Text: "common", Filter: indexstore.TaskQuery{Repository: SearchRepository}, Limit: 2, Cursor: cursor})
				if err != nil {
					return err
				}
				for _, hit := range result.Hits {
					seen = append(seen, hit.Task.Key.TaskID)
				}
				if result.NextCursor == "" {
					break
				}
				cursor = result.NextCursor
			}
			whole, err := tx.SearchTasks(ctx, SearchGeneration, indexstore.SearchQuery{
				Text: "common", Filter: indexstore.TaskQuery{Repository: SearchRepository}})
			if err != nil {
				return err
			}
			want := make([]string, len(whole.Hits))
			for i, hit := range whole.Hits {
				want[i] = hit.Task.Key.TaskID
			}
			if strings.Join(seen, ",") != strings.Join(want, ",") {
				return fmt.Errorf("paged %v, unpaged %v", seen, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
