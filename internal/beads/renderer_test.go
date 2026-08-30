package beads

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	pb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestRenderer_RenderExport_WritesJSONL(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "manifest-render-*")
	if err != nil {
		t.Fatalf("MkdirTemp error: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	now := time.Unix(1700000000, 0).UTC()

	export := &pb.Export{
		Epics: []*pb.Epic{
			{
				Id:          "repo-my-repo",
				Name:        "My Repo",
				Description: "desc",
				Status:      pb.Status_STATUS_OPEN,
				Created:     timestamppb.New(now),
				Updated:     timestamppb.New(now.Add(5 * time.Minute)),
				Metadata: &pb.Metadata{
					Custom: map[string]string{
						"nostr.id":      "repoev",
						"nip34.repo_id": "my-repo",
					},
				},
			},
		},
		Issues: []*pb.Issue{
			{
				Id:          "issue1",
				Title:       "Test issue",
				Description: "Body",
				Status:      pb.Status_STATUS_CLOSED,
				Priority:    pb.Priority_PRIORITY_UNSPECIFIED,
				Epic:        "repo-my-repo",
				Labels:      []string{"issue", "bug"},
				DependsOn:   []string{},
				Created:     timestamppb.New(now),
				Updated:     timestamppb.New(now.Add(1 * time.Hour)),
				Metadata: &pb.Metadata{
					Custom: map[string]string{
						"nostr.id":        "issue1",
						"nip34.repo_addr": "30617:pub:my-repo",
					},
				},
			},
		},
	}

	r := NewRenderer(tmpDir)
	if err := r.RenderExport(export); err != nil {
		t.Fatalf("RenderExport error: %v", err)
	}

	issuesPath := filepath.Join(tmpDir, ".beads", "issues.jsonl")
	epicsPath := filepath.Join(tmpDir, ".beads", "epics.jsonl")

	if _, err := os.Stat(issuesPath); err != nil {
		t.Fatalf("issues.jsonl stat error: %v", err)
	}
	if _, err := os.Stat(epicsPath); err != nil {
		t.Fatalf("epics.jsonl stat error: %v", err)
	}

	// Read first (and only) issue line and validate a few fields.
	{
		f, err := os.Open(issuesPath)
		if err != nil {
			t.Fatalf("open issues.jsonl: %v", err)
		}
		defer func() { _ = f.Close() }()

		sc := bufio.NewScanner(f)
		if !sc.Scan() {
			t.Fatalf("expected at least one line in issues.jsonl")
		}

		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("unmarshal issue json: %v", err)
		}

		if m["id"] != "issue1" {
			t.Fatalf("issue id=%v, want %v", m["id"], "issue1")
		}
		if m["status"] != "closed" {
			t.Fatalf("issue status=%v, want %v", m["status"], "closed")
		}
		// Priority omitted when unspecified (omitempty); allow either missing or empty.
		if v, ok := m["priority"]; ok && v != "" {
			t.Fatalf("issue priority=%v, want omitted or empty", v)
		}

		if err := sc.Err(); err != nil {
			t.Fatalf("scanner error reading issues.jsonl: %v", err)
		}
	}

	// Read first (and only) epic line and validate a few fields.
	{
		f, err := os.Open(epicsPath)
		if err != nil {
			t.Fatalf("open epics.jsonl: %v", err)
		}
		defer func() { _ = f.Close() }()

		sc := bufio.NewScanner(f)
		if !sc.Scan() {
			t.Fatalf("expected at least one line in epics.jsonl")
		}

		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("unmarshal epic json: %v", err)
		}

		if m["id"] != "repo-my-repo" {
			t.Fatalf("epic id=%v, want %v", m["id"], "repo-my-repo")
		}
		if m["status"] != "open" {
			t.Fatalf("epic status=%v, want %v", m["status"], "open")
		}

		if err := sc.Err(); err != nil {
			t.Fatalf("scanner error reading epics.jsonl: %v", err)
		}
	}
}

func TestRendererJoinsLegacyImportedNativeAndNotesDeterministically(t *testing.T) {
	repository := "30617:owner:repo"
	nativeCollisionID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	importedCanonicalID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	noteID := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	deletedID := "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	assertedAt := int64(20)
	legacy := &pb.Export{Issues: []*pb.Issue{{
		Id: "task-1", Title: "comments", Status: pb.Status_STATUS_OPEN, Repository: repository,
		Comments: []*pb.Comment{
			{Id: "legacy-1", IssueId: "task-1", Author: "legacy author", Text: "legacy body", CreatedAt: timestamppb.New(time.Unix(20, 0))},
			{Id: nativeCollisionID, IssueId: "task-1", Author: "old", Text: "legacy collision", CreatedAt: timestamppb.New(time.Unix(30, 0))},
		},
	}}}
	before := proto.Clone(legacy).(*pb.Export)
	projections := []indexstore.CommentProjection{
		{Current: indexstore.CommentRecord{ID: noteID, Mode: protocol.CommentModeNote, Creator: "note signer", CreatedAt: 10, Body: "note body"}},
		{Current: indexstore.CommentRecord{ID: nativeCollisionID, Mode: protocol.CommentModeComment, Creator: "native signer", CreatedAt: 30, Body: "native wins"}},
		{Current: indexstore.CommentRecord{ID: importedCanonicalID, Mode: protocol.CommentModeComment, Creator: "migration signer", CreatedAt: 100,
			Body: "imported current", AssertedAuthor: "asserted author", AssertedCreatedAt: &assertedAt,
			Import: &protocol.ImportMetadata{BatchID: "batch-1", Source: "cascadia.task-state.v2", SourceID: "legacy-1"}}},
		{Current: indexstore.CommentRecord{ID: deletedID, Mode: protocol.CommentModeComment, Creator: "native signer", CreatedAt: 40, Deleted: true}},
	}
	source := CommentProjectionSourceFunc(func(_ context.Context, key indexstore.TaskKey, query indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error) {
		if key.Repository != repository || key.TaskID != "task-1" || !query.IncludeDeleted {
			t.Fatalf("query key=%#v query=%#v", key, query)
		}
		return indexstore.CommentQueryResult{Task: key, GenerationID: "generation-1", ProjectionRevision: "projection-1", Completeness: indexstore.CompletenessComplete, Comments: projections}, true, nil
	})
	firstDir, secondDir := t.TempDir(), t.TempDir()
	if err := NewRenderer(firstDir).RenderExportWithComments(context.Background(), legacy, source, CommentExportOptions{}); err != nil {
		t.Fatal(err)
	}
	// Permuting source rows must not change the frozen JSONL bytes.
	for left, right := 0, len(projections)-1; left < right; left, right = left+1, right-1 {
		projections[left], projections[right] = projections[right], projections[left]
	}
	if err := NewRenderer(secondDir).RenderExportWithComments(context.Background(), legacy, source, CommentExportOptions{}); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(firstDir, ".beads", "issues.jsonl"))
	second, _ := os.ReadFile(filepath.Join(secondDir, ".beads", "issues.jsonl"))
	if string(first) != string(second) {
		t.Fatalf("permuted joined export differs:\n%s\n%s", first, second)
	}
	if !proto.Equal(legacy, before) {
		t.Fatal("joined renderer mutated caller export")
	}
	var document taskmodel.IssueDocument
	if err := json.Unmarshal(first, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Comments) != 3 {
		t.Fatalf("comments=%#v", document.Comments)
	}
	if document.Comments[0].ID != noteID || document.Comments[0].Text != "note body" {
		t.Fatalf("note/order=%#v", document.Comments)
	}
	if document.Comments[1].ID != "legacy-1" || document.Comments[1].Author != "asserted author" || document.Comments[1].Created != "1970-01-01T00:00:20Z" || document.Comments[1].Text != "imported current" {
		t.Fatalf("imported projection=%#v", document.Comments[1])
	}
	if document.Comments[2].ID != nativeCollisionID || document.Comments[2].Text != "native wins" {
		t.Fatalf("native collision=%#v", document.Comments[2])
	}
}

func TestRendererJoinedCommentsFailsClosedOnIncompleteProjection(t *testing.T) {
	export := &pb.Export{Issues: []*pb.Issue{{Id: "task-1", Title: "task", Status: pb.Status_STATUS_OPEN, Repository: "repo"}}}
	source := CommentProjectionSourceFunc(func(_ context.Context, key indexstore.TaskKey, _ indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error) {
		return indexstore.CommentQueryResult{Task: key, Completeness: indexstore.CompletenessPendingParents, MissingSeedProvenance: true}, true, nil
	})
	if err := NewRenderer(t.TempDir()).RenderExportWithComments(context.Background(), export, source, CommentExportOptions{}); err == nil {
		t.Fatal("incomplete comment projection was exported without opt-in")
	}
	if err := NewRenderer(t.TempDir()).RenderExportWithComments(context.Background(), export, source, CommentExportOptions{AllowIncomplete: true}); err != nil {
		t.Fatalf("allow-incomplete export failed: %v", err)
	}
	missing := CommentProjectionSourceFunc(func(_ context.Context, _ indexstore.TaskKey, _ indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error) {
		return indexstore.CommentQueryResult{}, false, nil
	})
	if err := NewRenderer(t.TempDir()).RenderExportWithComments(context.Background(), export, missing, CommentExportOptions{}); err == nil {
		t.Fatal("missing comment projection was exported without opt-in")
	}
	if err := NewRenderer(t.TempDir()).RenderExportWithComments(context.Background(), export, missing, CommentExportOptions{AllowIncomplete: true}); err != nil {
		t.Fatalf("allow-incomplete missing projection export failed: %v", err)
	}
}

func TestRendererWritesCurrentBeadsShapeWithoutDroppingFields(t *testing.T) {
	tmpDir := t.TempDir()
	count := int32(1)
	issue := &pb.Issue{
		Id: "task-1", Title: "complete", Status: pb.Status_STATUS_IN_PROGRESS,
		Priority: pb.Priority_PRIORITY_P9, IssueType: "feature", Owner: "Stew", CreatedBy: "Gus",
		Created: timestamppb.New(time.Unix(10, 0)), Updated: timestamppb.New(time.Unix(20, 0)),
		Dependencies:    []*pb.Dependency{{IssueId: "task-1", DependsOnId: "task-0", Type: "discovered-from"}},
		Comments:        []*pb.Comment{{Id: "c1", IssueId: "task-1", Author: "Gus", Text: "note"}},
		DependencyCount: &count, CommentCount: &count,
		Project: "nostrig", Queue: "p0", Repository: "30617:owner:repo",
	}
	if err := NewRenderer(tmpDir).RenderExport(&pb.Export{Issues: []*pb.Issue{issue}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(tmpDir, ".beads", "issues.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["_type"] != "issue" || got["priority"] != float64(9) || got["created_at"] == nil || got["updated_at"] == nil {
		t.Fatalf("wrong Beads scalar shape: %s", raw)
	}
	deps, ok := got["dependencies"].([]any)
	if !ok || len(deps) != 1 || deps[0].(map[string]any)["type"] != "discovered-from" {
		t.Fatalf("typed dependencies missing: %s", raw)
	}
	if got["owner"] != "Stew" || got["issue_type"] != "feature" || got["project"] != "nostrig" {
		t.Fatalf("complete fields missing: %s", raw)
	}
}
