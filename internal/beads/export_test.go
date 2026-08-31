package beads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

const exportTestRepository = "30617:1111111111111111111111111111111111111111111111111111111111111111:repo"

var exportTestTime = time.Date(2026, 8, 31, 7, 0, 0, 0, time.UTC)

func TestExportPortableAndFullGoldensAreDeterministic(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		full   bool
		golden string
		count  int
	}{
		{name: "portable", golden: "default.golden.jsonl", count: 4},
		{name: "full", full: true, golden: "full.golden.jsonl", count: 8},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			call := 0
			source := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) {
				call++
				return goldenExportSnapshot(call%2 == 0), nil
			})
			var first, second bytes.Buffer
			options := ExportOptions{Repository: exportTestRepository, Full: testCase.full, EvaluatedAt: exportTestTime}
			firstReport, err := Export(context.Background(), source, &first, options)
			if err != nil {
				t.Fatal(err)
			}
			secondReport, err := Export(context.Background(), source, &second, options)
			if err != nil {
				t.Fatal(err)
			}
			golden, err := os.ReadFile(filepath.Join("testdata", "interchange", testCase.golden))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(first.Bytes(), golden) || !bytes.Equal(second.Bytes(), golden) {
				t.Fatalf("golden mismatch\nfirst:\n%s\nsecond:\n%s\nwant:\n%s", first.Bytes(), second.Bytes(), golden)
			}
			digest := sha256.Sum256(golden)
			if !reflect.DeepEqual(firstReport, secondReport) || firstReport.RecordCount != testCase.count ||
				firstReport.SHA256 != hex.EncodeToString(digest[:]) || firstReport.ByteCount != int64(len(golden)) {
				t.Fatalf("reports first=%#v second=%#v", firstReport, secondReport)
			}
			if firstReport.DependencyCount != 1 || firstReport.LabelCount != 2 || firstReport.CommentCount != 1 ||
				firstReport.MemoryCount != 2 || firstReport.HistoryCount != 0 || !firstReport.Evidence.Authoritative {
				t.Fatalf("report counts/evidence=%#v", firstReport)
			}
			if bytes.Contains(first.Bytes(), []byte(`"_type":"manifest.history"`)) {
				t.Fatal("history was invented by the core full export")
			}
		})
	}
}

func TestExportFailsBeforeStdoutAndPreservesAtomicDestination(t *testing.T) {
	incomplete := goldenExportSnapshot(false)
	incomplete.Evidence.Authoritative = false
	incomplete.Evidence.Completeness = indexstore.CompletenessPendingParents
	incomplete.Evidence.PendingCount = 1
	source := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) { return incomplete, nil })
	var stdout bytes.Buffer
	_, err := Export(context.Background(), source, &stdout, ExportOptions{Repository: exportTestRepository, EvaluatedAt: exportTestTime})
	if !errors.Is(err, indexstore.ErrHistoryIncomplete) || stdout.Len() != 0 {
		t.Fatalf("incomplete export err=%v stdout=%q", err, stdout.String())
	}

	path := filepath.Join(t.TempDir(), "export.jsonl")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	complete := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) {
		return goldenExportSnapshot(false), nil
	})
	_, err = ExportFile(context.Background(), complete, path, ExportOptions{
		Repository: exportTestRepository, EvaluatedAt: exportTestTime,
		Limits: InterchangeLimits{MaxRecords: 1},
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds 1 records") {
		t.Fatalf("limit error=%v", err)
	}
	current, readErr := os.ReadFile(path)
	if readErr != nil || string(current) != "old\n" {
		t.Fatalf("destination changed: %q err=%v", current, readErr)
	}

	report, err := ExportFile(context.Background(), complete, path, ExportOptions{Repository: exportTestRepository, EvaluatedAt: exportTestTime})
	if err != nil {
		t.Fatal(err)
	}
	golden, _ := os.ReadFile(filepath.Join("testdata", "interchange", "default.golden.jsonl"))
	current, _ = os.ReadFile(path)
	info, _ := os.Stat(path)
	if !bytes.Equal(current, golden) || report.Output != path || info.Mode().Perm() != 0o644 {
		t.Fatalf("atomic export bytes=%q report=%#v mode=%o", current, report, info.Mode().Perm())
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".export.jsonl-*"))
	if len(matches) != 0 {
		t.Fatalf("temporary files left behind: %v", matches)
	}
}

func TestExportHonorsCancellationWithoutCallingSource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	source := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) {
		called = true
		return goldenExportSnapshot(false), nil
	})
	var output bytes.Buffer
	_, err := Export(ctx, source, &output, ExportOptions{Repository: exportTestRepository, EvaluatedAt: exportTestTime})
	if !errors.Is(err, context.Canceled) || called || output.Len() != 0 {
		t.Fatalf("cancel err=%v called=%t output=%q", err, called, output.String())
	}
}

func goldenExportSnapshot(reverse bool) ExportSnapshot {
	dependency := taskmodel.DependencyDocument{IssueID: "task-b", DependsOnID: "task-a", Type: "blocks",
		Created: "1970-01-01T00:00:20Z", CreatedBy: "alice", Metadata: `{"gate":"all"}`}
	comment := taskmodel.CommentDocument{ID: "comment-1", IssueID: "task-b", Author: "bob", Text: "note body", Created: "1970-01-01T00:00:30Z"}
	issues := []taskmodel.IssueDocument{
		{ID: "task-b", Title: "Beta", Description: "second", Status: "in_progress", Priority: "P2",
			Labels: []string{"zeta", "alpha"}, Dependencies: []taskmodel.DependencyDocument{dependency},
			Comments: []taskmodel.CommentDocument{comment}, Repository: exportTestRepository,
			Metadata: map[string]string{AliasMetadataKey: `["alias-a","alias-z"]`}},
		{ID: "task-a", Title: "Alpha", Status: "open"},
	}
	dependencies := []DependencyRecord{{RecordType: RecordTypeDependency, IssueID: "task-b", DependsOnID: "task-a", Type: "blocks",
		CreatedAt: dependency.Created, CreatedBy: dependency.CreatedBy, Metadata: dependency.Metadata}}
	labels := []LabelRecord{{RecordType: RecordTypeLabel, IssueID: "task-b", Label: "zeta"}, {RecordType: RecordTypeLabel, IssueID: "task-b", Label: "alpha"}}
	comments := []CommentRecord{{RecordType: RecordTypeComment, ID: comment.ID, IssueID: comment.IssueID, Author: comment.Author,
		Text: comment.Text, CreatedAt: comment.Created, Mode: "note"}}
	memories := []MemoryDocument{{RecordType: "memory", Key: "z/key", Value: "last"}, {RecordType: "memory", Key: "a/key", Value: "first"}}
	if reverse {
		issues[0], issues[1] = issues[1], issues[0]
		labels[0], labels[1] = labels[1], labels[0]
		memories[0], memories[1] = memories[1], memories[0]
	}
	return ExportSnapshot{
		Repository: exportTestRepository, GenerationID: "generation-1",
		Evidence: ExportEvidence{ActiveGeneration: "generation-1", CoverageState: indexstore.CompletenessComplete,
			Completeness: indexstore.CompletenessComplete, Authoritative: true},
		Issues: issues, Dependencies: dependencies, Labels: labels, Comments: comments, Memories: memories,
	}
}
