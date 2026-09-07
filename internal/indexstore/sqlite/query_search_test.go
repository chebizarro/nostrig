package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestTypedQueryPredicatesCountAndCursor(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{SearchMode: SearchForceFallback})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	minusFive, ten, fifteen, twenty, thirty := int64(-5), int64(10), int64(15), int64(20), int64(30)
	negative, two, three := int32(-1), int32(2), int32(3)
	deletedAt := int64(99)
	records := []indexstore.TaskRecord{
		querySearchTask(t, "generation", protocol.TaskStateV3{ID: "a", Repository: "repo", Title: "First", Status: "Open", StatusCategory: protocol.StatusUnstarted, Assignee: "bob", Priority: &negative, IssueType: "bug", ParentID: "root", Queue: "q1", Labels: []string{"red", "blue", "green"}, CreatedAt: &minusFive, UpdatedAt: &fifteen, DueAt: &thirty}, nil),
		querySearchTask(t, "generation", protocol.TaskStateV3{ID: "b", Repository: "repo", Title: "Second", Status: "doing", StatusCategory: protocol.StatusStarted, Assignee: "bob", Priority: &two, IssueType: "task", Queue: "q2", Labels: []string{"blue", "green"}, CreatedAt: &twenty}, nil),
		querySearchTask(t, "generation", protocol.TaskStateV3{ID: "c", Repository: "repo", Title: "Third", Status: "done", StatusCategory: protocol.StatusCompleted, Assignee: "alice", Priority: &three, IssueType: "bug", Labels: []string{"red"}, CreatedAt: &ten, DeletedAt: &deletedAt}, nil),
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, id := range []string{"generation", "other"} {
			if err := tx.CreateGeneration(ctx, testQueryGeneration(id)); err != nil {
				return err
			}
		}
		for _, record := range []indexstore.TaskRecord{records[2], records[1], records[0]} {
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	query := indexstore.TaskQuery{
		Repository: "repo", Statuses: []string{" OPEN "}, StatusCategories: []protocol.StatusCategory{protocol.StatusUnstarted},
		Assignees: []string{"bob"}, Priorities: []int32{-1}, IssueTypes: []string{"bug"}, Queues: []string{"q1"}, ParentIDs: []string{"root"},
		Labels:    indexstore.StringSetPredicate{All: []string{"blue", "red"}, Any: []string{"yellow", "green"}},
		CreatedAt: indexstore.Int64Range{Min: &minusFive, Max: &minusFive}, UpdatedAt: indexstore.Int64Range{Min: &fifteen}, DueAt: indexstore.Int64Range{Max: &thirty},
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		page, err := tx.QueryTasks(ctx, "generation", query)
		if err != nil || taskIDs(page.Tasks) != "a" {
			return fmt.Errorf("combined query ids=%q err=%w", taskIDs(page.Tasks), err)
		}
		count, err := tx.CountTasks(ctx, "generation", query)
		if err != nil || count != 1 {
			return fmt.Errorf("combined count=%d err=%w", count, err)
		}
		count, err = tx.CountTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo"})
		if err != nil || count != 2 {
			return fmt.Errorf("default deleted count=%d err=%w", count, err)
		}
		count, err = tx.CountTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo", IncludeDeleted: true})
		if err != nil || count != 3 {
			return fmt.Errorf("inclusive deleted count=%d err=%w", count, err)
		}

		first, err := tx.QueryTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo", Sort: indexstore.TaskSortCreatedAt, Limit: 1})
		if err != nil || taskIDs(first.Tasks) != "a" || first.NextCursor == "" {
			return fmt.Errorf("first page ids=%q cursor=%q err=%w", taskIDs(first.Tasks), first.NextCursor, err)
		}
		second, err := tx.QueryTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo", Sort: indexstore.TaskSortCreatedAt, Limit: 1, Cursor: first.NextCursor})
		if err != nil || taskIDs(second.Tasks) != "b" || second.NextCursor != "" {
			return fmt.Errorf("second page ids=%q cursor=%q err=%w", taskIDs(second.Tasks), second.NextCursor, err)
		}
		_, err = tx.QueryTasks(ctx, "other", indexstore.TaskQuery{Repository: "repo", Sort: indexstore.TaskSortCreatedAt, Limit: 1, Cursor: first.NextCursor})
		if !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
			return fmt.Errorf("cross-generation cursor error=%v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFTSAndFallbackSearchHaveIdenticalSemantics(t *testing.T) {
	ctx := context.Background()
	auto, err := Open(ctx, t.TempDir()+"/auto.db", Options{SearchMode: SearchAuto})
	if err != nil {
		t.Fatal(err)
	}
	defer auto.Close()
	fallback, err := Open(ctx, t.TempDir()+"/fallback.db", Options{SearchMode: SearchForceFallback})
	if err != nil {
		t.Fatal(err)
	}
	defer fallback.Close()

	if !auto.Features().FTS5Available || !auto.Features().FTS5Enabled {
		t.Fatal("modernc.org/sqlite build does not expose the expected FTS5 module")
	}
	if fallback.Features().FTS5Available || fallback.Features().FTS5Enabled {
		t.Fatal("forced fallback unexpectedly enabled FTS")
	}
	stateA := protocol.TaskStateV3{ID: "a", Repository: "repo", Title: "titleword common common", Description: "descriptionword", Design: "designword", Notes: "notesword", Status: "open", Labels: []string{"old"}, DuplicateOf: "b"}
	stateB := protocol.TaskStateV3{ID: "b", Repository: "repo", Title: "common", Description: "secondary"}
	records := []indexstore.TaskRecord{
		querySearchTask(t, "generation", stateA, []testComment{{mode: protocol.CommentModeComment, body: "commentword"}, {mode: protocol.CommentModeNote, body: "notebodyword"}}),
		querySearchTask(t, "generation", stateB, nil),
	}
	for _, store := range []*Store{auto, fallback} {
		if err := writeQuerySearchRecords(ctx, store, records); err != nil {
			t.Fatal(err)
		}
	}

	var autoQueryPage, fallbackQueryPage indexstore.TaskPage
	var autoDuplicatePage, fallbackDuplicatePage indexstore.DuplicatePage
	var autoCandidatePage, fallbackCandidatePage indexstore.DuplicateCandidatePage
	var autoCount, fallbackCount uint64
	for i, store := range []*Store{auto, fallback} {
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			page, err := tx.QueryTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo", Sort: indexstore.TaskSortTaskID, Limit: 1})
			if err != nil {
				return err
			}
			count, err := tx.CountTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo"})
			if err != nil {
				return err
			}
			duplicates, err := tx.ListDuplicates(ctx, "generation", indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "b"})
			if err != nil {
				return err
			}
			candidates, err := tx.ScanDuplicateCandidates(ctx, "generation", indexstore.DuplicateCandidateQuery{Repository: "repo", Limit: 1})
			if i == 0 {
				autoQueryPage, autoCount, autoDuplicatePage, autoCandidatePage = page, count, duplicates, candidates
			} else {
				fallbackQueryPage, fallbackCount, fallbackDuplicatePage, fallbackCandidatePage = page, count, duplicates, candidates
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(autoQueryPage, fallbackQueryPage) || autoCount != fallbackCount || autoCount != 2 {
		t.Fatalf("query/count differs: auto=%#v/%d fallback=%#v/%d", autoQueryPage, autoCount, fallbackQueryPage, fallbackCount)
	}
	if !reflect.DeepEqual(autoDuplicatePage, fallbackDuplicatePage) || !reflect.DeepEqual(autoCandidatePage, fallbackCandidatePage) ||
		len(autoDuplicatePage.Links) != 1 || autoDuplicatePage.Links[0].Source.Key.TaskID != "a" ||
		len(autoCandidatePage.Candidates) != 1 || autoCandidatePage.Candidates[0].Document.DuplicateOf != "b" {
		t.Fatalf("duplicate reads differ: auto=%#v/%#v fallback=%#v/%#v", autoDuplicatePage, autoCandidatePage, fallbackDuplicatePage, fallbackCandidatePage)
	}

	for _, text := range []string{"titleword", "descriptionword", "designword", "notesword", "commentword", "notebodyword", "COMMON", "common secondary"} {
		autoPage := searchPage(t, ctx, auto, indexstore.SearchQuery{Text: text, Filter: indexstore.TaskQuery{Repository: "repo"}})
		fallbackPage := searchPage(t, ctx, fallback, indexstore.SearchQuery{Text: text, Filter: indexstore.TaskQuery{Repository: "repo"}})
		if !reflect.DeepEqual(autoPage, fallbackPage) {
			t.Fatalf("search %q differs:\nauto=%#v\nfallback=%#v", text, autoPage, fallbackPage)
		}
	}

	firstQuery := indexstore.SearchQuery{Text: "common", Filter: indexstore.TaskQuery{Repository: "repo"}, Limit: 1}
	first := searchPage(t, ctx, auto, firstQuery)
	fallbackFirst := searchPage(t, ctx, fallback, firstQuery)
	if !reflect.DeepEqual(first, fallbackFirst) || len(first.Hits) != 1 || first.Hits[0].Task.Key.TaskID != "a" || first.NextCursor == "" {
		t.Fatalf("first search pages differ or are invalid: auto=%#v fallback=%#v", first, fallbackFirst)
	}
	secondQuery := firstQuery
	secondQuery.Cursor = first.NextCursor
	second := searchPage(t, ctx, auto, secondQuery)
	fallbackSecond := searchPage(t, ctx, fallback, secondQuery)
	if !reflect.DeepEqual(second, fallbackSecond) || len(second.Hits) != 1 || second.Hits[0].Task.Key.TaskID != "b" || second.NextCursor != "" {
		t.Fatalf("second search pages differ or are invalid: auto=%#v fallback=%#v", second, fallbackSecond)
	}
}

func TestDuplicateReadRejectsFlattenedProjectionCorruption(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{SearchMode: SearchForceFallback})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	record := querySearchTask(t, "generation", protocol.TaskStateV3{ID: "a", Repository: "repo", Title: "canonical"}, nil)
	target := querySearchTask(t, "generation", protocol.TaskStateV3{ID: "b", Repository: "repo", Title: "target"}, nil)
	if err := writeQuerySearchRecords(ctx, store, []indexstore.TaskRecord{record, target}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE task_projections SET duplicate_of='b' WHERE repository='repo' AND generation_id='generation' AND task_id='a'`); err != nil {
		t.Fatal(err)
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		_, err := tx.ListDuplicates(ctx, "generation", indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "b"})
		return err
	})
	if !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("query error=%v, want integrity violation", err)
	}
}

func TestReplaceAndResetRefreshDerivedQuerySearchState(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	old := querySearchTask(t, "generation", protocol.TaskStateV3{ID: "a", Repository: "repo", Title: "oldterm", Labels: []string{"old"}}, nil)
	target := querySearchTask(t, "generation", protocol.TaskStateV3{ID: "target", Repository: "repo", Title: "target"}, nil)
	if err := writeQuerySearchRecords(ctx, store, []indexstore.TaskRecord{old, target}); err != nil {
		t.Fatal(err)
	}
	updated := querySearchTask(t, "generation", protocol.TaskStateV3{ID: "a", Repository: "repo", Title: "newterm", Labels: []string{"new"}, DuplicateOf: "target"}, nil)
	var rowRevision uint64
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		stored, ok, err := tx.Task(ctx, old.Key, "generation")
		if err == nil && !ok {
			return fmt.Errorf("stored task not found")
		}
		rowRevision = stored.RowRevision
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceTaskProjection(ctx, updated, rowRevision)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		oldLabels, err := tx.CountTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo", Labels: indexstore.StringSetPredicate{All: []string{"old"}}})
		if err != nil || oldLabels != 0 {
			return fmt.Errorf("old label count=%d err=%w", oldLabels, err)
		}
		newLabels, err := tx.CountTasks(ctx, "generation", indexstore.TaskQuery{Repository: "repo", Labels: indexstore.StringSetPredicate{All: []string{"new"}}})
		if err != nil || newLabels != 1 {
			return fmt.Errorf("new label count=%d err=%w", newLabels, err)
		}
		oldSearch, err := tx.SearchTasks(ctx, "generation", indexstore.SearchQuery{Text: "oldterm", Filter: indexstore.TaskQuery{Repository: "repo"}})
		if err != nil || len(oldSearch.Hits) != 0 {
			return fmt.Errorf("old search=%#v err=%w", oldSearch, err)
		}
		newSearch, err := tx.SearchTasks(ctx, "generation", indexstore.SearchQuery{Text: "newterm", Filter: indexstore.TaskQuery{Repository: "repo"}})
		if err != nil || len(newSearch.Hits) != 1 {
			return fmt.Errorf("new search=%#v err=%w", newSearch, err)
		}
		duplicates, err := tx.ListDuplicates(ctx, "generation", indexstore.DuplicateQuery{Repository: "repo", TargetTaskID: "target"})
		if err != nil || len(duplicates.Links) != 1 || duplicates.Links[0].Source.Key.TaskID != "a" {
			return fmt.Errorf("refreshed duplicate links=%#v err=%w", duplicates, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.ResetGeneration(ctx, "repo", "generation") }); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"task_projection_labels", "task_search_documents", "task_search_fts"} {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s count=%d err=%v", table, count, err)
		}
	}
	var duplicateRows int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM task_projections WHERE duplicate_of<>''`).Scan(&duplicateRows); err != nil || duplicateRows != 0 {
		t.Fatalf("duplicate projection rows=%d err=%v", duplicateRows, err)
	}
}

func TestSearchMigrationFeatureDecision(t *testing.T) {
	ctx := context.Background()
	auto, err := Open(ctx, t.TempDir()+"/auto.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer auto.Close()
	var enabled int
	var detail string
	if err := auto.DB().QueryRowContext(ctx, `SELECT enabled,detail FROM index_features WHERE name='fts5'`).Scan(&enabled, &detail); err != nil {
		t.Fatal(err)
	}
	if enabled != 1 || !auto.Features().FTS5Available || !strings.Contains(detail, "probe") {
		t.Fatalf("auto feature enabled=%d available=%v detail=%q", enabled, auto.Features().FTS5Available, detail)
	}
	required, err := Open(ctx, t.TempDir()+"/required.db", Options{SearchMode: SearchRequireFTS5})
	if err != nil {
		t.Fatal(err)
	}
	required.Close()

	fallbackPath := t.TempDir() + "/fallback.db"
	fallback, err := Open(ctx, fallbackPath, Options{SearchMode: SearchForceFallback})
	if err != nil {
		t.Fatal(err)
	}
	if err := fallback.DB().QueryRowContext(ctx, `SELECT enabled FROM index_features WHERE name='fts5'`).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	var tableCount int
	if err := fallback.DB().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='task_search_fts'`).Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || fallback.Features().FTS5Available || tableCount != 0 {
		t.Fatalf("fallback enabled=%d available=%v table_count=%d", enabled, fallback.Features().FTS5Available, tableCount)
	}
	if err := fallback.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = OpenReadOnly(ctx, fallbackPath, Options{SearchMode: SearchRequireFTS5})
	if !errors.Is(err, indexstore.ErrSearchUnavailable) {
		t.Fatalf("required FTS read-only error=%v, want search unavailable", err)
	}
}

type testComment struct {
	mode protocol.CommentMode
	body string
}

func querySearchTask(t *testing.T, generationID string, state protocol.TaskStateV3, comments []testComment) indexstore.TaskRecord {
	t.Helper()
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository, ProtocolVersion: "3", MaterializerVersion: "query-search-test", Task: state})
	if err != nil {
		t.Fatal(err)
	}
	record := indexstore.TaskRecord{Key: indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID}, ProjectionGeneration: generationID, CheckpointJSON: checkpoint, MaterializerCompleteness: indexstore.CompletenessComplete, ProtocolVersion: "3", MaterializerVersion: "query-search-test"}
	for i, input := range comments {
		id := fmt.Sprintf("%064x", i+1)
		signer := strings.Repeat("a", 64)
		current, err := indexstore.NewCommentRecord(record.Key, materializer.CommentRecord{ID: id, Mode: input.mode, Creator: signer, CreatedAt: int64(i + 1), CurrentRevisionID: id, Body: input.body, Format: protocol.CommentFormatPlain})
		if err != nil {
			t.Fatal(err)
		}
		revision, err := indexstore.NewCommentRevisionRecord(record.Key, materializer.CommentRevision{CommentID: id, RevisionEventID: id, Action: protocol.CommentActionCreate, Mode: input.mode, Signer: signer, CreatedAt: int64(i + 1), Body: input.body, Format: protocol.CommentFormatPlain})
		if err != nil {
			t.Fatal(err)
		}
		record.Comments = append(record.Comments, current)
		record.CommentRevisions = append(record.CommentRevisions, revision)
	}
	canonical, err := indexstore.CanonicalTaskRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func testQueryGeneration(id string) indexstore.GenerationRecord {
	return indexstore.GenerationRecord{Repository: "repo", GenerationID: id, Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(id))}
}

func writeQuerySearchRecords(ctx context.Context, store *Store, records []indexstore.TaskRecord) error {
	return store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, testQueryGeneration("generation")); err != nil {
			return err
		}
		for _, record := range records {
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

func searchPage(t *testing.T, ctx context.Context, store *Store, query indexstore.SearchQuery) indexstore.SearchPage {
	t.Helper()
	var page indexstore.SearchPage
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		page, err = tx.SearchTasks(ctx, "generation", query)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return page
}

func taskIDs(tasks []indexstore.TaskRecord) string {
	ids := make([]string, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].Key.TaskID
	}
	return strings.Join(ids, ",")
}
