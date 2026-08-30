package beads

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"

	pb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Renderer handles rendering protobuf beads to JSONL files (jira-beads-sync compatible).
type Renderer struct {
	outputDir string
}

type exportedMemory struct {
	document MemoryDocument
	memoryID string
}

// NewRenderer creates a new JSONL renderer.
func NewRenderer(outputDir string) *Renderer {
	return &Renderer{
		outputDir: outputDir,
	}
}

// RenderExportWithComments clones an export, joins legacy embedded and active
// V3 comment projections, then renders the existing frozen Beads JSONL shape.
func (r *Renderer) RenderExportWithComments(ctx context.Context, export *pb.Export, source CommentProjectionSource, options CommentExportOptions) error {
	if ctx == nil || export == nil {
		return fmt.Errorf("context and export are required")
	}
	joined := proto.Clone(export).(*pb.Export)
	for index, issue := range joined.Issues {
		if issue == nil {
			continue
		}
		comments, err := joinedCommentDocuments(ctx, issue, source, options)
		if err != nil {
			return fmt.Errorf("join comments for issue %s: %w", issue.Id, err)
		}
		document, err := taskmodel.FromProto(issue)
		if err != nil {
			return fmt.Errorf("convert issue %s: %w", issue.Id, err)
		}
		document.Comments = comments
		joined.Issues[index], err = taskmodel.ToProto(document)
		if err != nil {
			return fmt.Errorf("encode joined issue %s: %w", issue.Id, err)
		}
	}
	return r.RenderExport(joined)
}

// RenderExportWithMemories atomically writes existing issue records followed by
// the frozen Beads memory records. Legacy RenderExport remains issue-only.
func (r *Renderer) RenderExportWithMemories(ctx context.Context, export *pb.Export, source MemoryExportSource, options MemoryExportOptions) error {
	if ctx == nil || export == nil || source == nil {
		return fmt.Errorf("context, export, and memory source are required")
	}
	if err := r.ensureDirectory(); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}
	records, err := source.ListExportableMemories(ctx, options.Query)
	if err != nil {
		return fmt.Errorf("list exportable memories: %w", err)
	}
	at := options.Query.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC().Truncate(time.Second)
	}
	counts := make(map[string]int)
	visible := make([]indexstore.MemoryRecord, 0, len(records))
	for _, record := range records {
		if record.Snapshot.Deleted || record.Snapshot.ExpiresAt != nil && *record.Snapshot.ExpiresAt <= at.Unix() {
			continue
		}
		if !record.Snapshot.Sensitivity.SupportedPlaintext() {
			return fmt.Errorf("memory %s has unsupported sensitivity %q", record.Key.MemoryID, record.Snapshot.Sensitivity)
		}
		if record.Completeness != indexstore.CompletenessComplete || record.MissingSeedProvenance {
			return fmt.Errorf("memory %s is incomplete and cannot be exported", record.Key.MemoryID)
		}
		visible = append(visible, record)
		counts[record.Snapshot.Key]++
	}
	memories := make([]exportedMemory, 0, len(visible))
	finalKeys := make(map[string]string, len(visible))
	for _, record := range visible {
		document, err := FlattenMemory(record)
		if err != nil {
			return err
		}
		if counts[document.Key] > 1 {
			hexID := strings.TrimPrefix(record.Key.MemoryID, "mem-")
			if len(hexID) < 16 {
				return fmt.Errorf("memory %s cannot form collision suffix", record.Key.MemoryID)
			}
			document.Key += "~" + hexID[:16]
		}
		if prior, exists := finalKeys[document.Key]; exists {
			return fmt.Errorf("memory export key collision %q between %s and %s", document.Key, prior, record.Key.MemoryID)
		}
		finalKeys[document.Key] = record.Key.MemoryID
		memories = append(memories, exportedMemory{document: document, memoryID: record.Key.MemoryID})
	}
	sort.Slice(memories, func(i, j int) bool {
		if memories[i].document.Key != memories[j].document.Key {
			return memories[i].document.Key < memories[j].document.Key
		}
		return memories[i].memoryID < memories[j].memoryID
	})
	issuesFile := filepath.Join(r.outputDir, ".beads", "issues.jsonl")
	if err := r.renderMixedIssuesAtomic(issuesFile, export.Issues, memories); err != nil {
		return fmt.Errorf("failed to render issues and memories: %w", err)
	}
	if len(export.Epics) > 0 {
		if err := r.renderEpicsToJSONL(filepath.Join(r.outputDir, ".beads", "epics.jsonl"), export.Epics); err != nil {
			return fmt.Errorf("failed to render epics: %w", err)
		}
	}
	return nil
}

func (r *Renderer) renderMixedIssuesAtomic(filename string, issues []*pb.Issue, memories []exportedMemory) (err error) {
	file, err := os.CreateTemp(filepath.Dir(filename), ".issues.jsonl-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	encoder := json.NewEncoder(file)
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		document, convertErr := r.issueToJSON(issue)
		if convertErr != nil {
			_ = file.Close()
			return fmt.Errorf("failed to convert issue %s: %w", issue.Id, convertErr)
		}
		if encodeErr := encoder.Encode(document); encodeErr != nil {
			_ = file.Close()
			return encodeErr
		}
	}
	for _, memory := range memories {
		if encodeErr := encoder.Encode(memory.document); encodeErr != nil {
			_ = file.Close()
			return encodeErr
		}
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Chmod(0o644); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, filename)
}

// RenderExport renders a beads export to JSONL files.
func (r *Renderer) RenderExport(export *pb.Export) error {
	if export == nil {
		return fmt.Errorf("export is nil")
	}

	if err := r.ensureDirectory(); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	issuesFile := filepath.Join(r.outputDir, ".beads", "issues.jsonl")
	if err := r.renderIssuesToJSONL(issuesFile, export.Issues); err != nil {
		return fmt.Errorf("failed to render issues: %w", err)
	}

	if len(export.Epics) > 0 {
		epicsFile := filepath.Join(r.outputDir, ".beads", "epics.jsonl")
		if err := r.renderEpicsToJSONL(epicsFile, export.Epics); err != nil {
			return fmt.Errorf("failed to render epics: %w", err)
		}
	}

	return nil
}

func (r *Renderer) ensureDirectory() error {
	beadsDir := filepath.Join(r.outputDir, ".beads")
	return os.MkdirAll(beadsDir, 0755)
}

// BeadsIssue is the complete Beads v1.0.3 issue document.
type BeadsIssue = taskmodel.IssueDocument

// BeadsEpic represents a beads epic in JSON format (jira-beads-sync compatible).
type BeadsEpic struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Status      string            `json:"status"`
	Created     string            `json:"created,omitempty"`
	Updated     string            `json:"updated,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

func (r *Renderer) renderIssuesToJSONL(filename string, issues []*pb.Issue) (err error) {
	file, err := os.Create(filename)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := file.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	encoder := json.NewEncoder(file)
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		jsonIssue, err := r.issueToJSON(issue)
		if err != nil {
			return fmt.Errorf("failed to convert issue %s: %w", issue.Id, err)
		}
		if err := encoder.Encode(jsonIssue); err != nil {
			return fmt.Errorf("failed to encode issue %s: %w", issue.Id, err)
		}
	}

	return nil
}

func (r *Renderer) renderEpicsToJSONL(filename string, epics []*pb.Epic) (err error) {
	file, err := os.Create(filename)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := file.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	encoder := json.NewEncoder(file)
	for _, epic := range epics {
		if epic == nil {
			continue
		}
		jsonEpic := r.epicToJSON(epic)
		if err := encoder.Encode(jsonEpic); err != nil {
			return fmt.Errorf("failed to encode epic %s: %w", epic.Id, err)
		}
	}

	return nil
}

func (r *Renderer) issueToJSON(issue *pb.Issue) (*BeadsIssue, error) {
	doc, err := taskmodel.FromProto(issue)
	if err != nil {
		return nil, err
	}
	doc.SchemaVersion = ""
	doc.RecordType = "issue"
	doc.DependsOn = nil
	return doc, nil
}

func (r *Renderer) epicToJSON(epic *pb.Epic) *BeadsEpic {
	jsonEpic := &BeadsEpic{
		ID:          epic.Id,
		Name:        epic.Name,
		Description: epic.Description,
		Status:      r.statusToString(epic.Status),
	}

	if epic.Created != nil {
		jsonEpic.Created = r.timestampToString(epic.Created)
	}
	if epic.Updated != nil {
		jsonEpic.Updated = r.timestampToString(epic.Updated)
	}

	if epic.Metadata != nil {
		jsonEpic.Metadata = make(map[string]string)

		if epic.Metadata.JiraKey != "" {
			jsonEpic.Metadata["jiraKey"] = epic.Metadata.JiraKey
		}
		if epic.Metadata.JiraId != "" {
			jsonEpic.Metadata["jiraId"] = epic.Metadata.JiraId
		}
		if epic.Metadata.JiraIssueType != "" {
			jsonEpic.Metadata["jiraIssueType"] = epic.Metadata.JiraIssueType
		}

		for k, v := range epic.Metadata.Custom {
			jsonEpic.Metadata[k] = v
		}
	}

	return jsonEpic
}

func (r *Renderer) statusToString(status pb.Status) string {
	switch status {
	case pb.Status_STATUS_OPEN:
		return "open"
	case pb.Status_STATUS_IN_PROGRESS:
		return "in_progress"
	case pb.Status_STATUS_BLOCKED:
		return "blocked"
	case pb.Status_STATUS_CLOSED:
		return "closed"
	case pb.Status_STATUS_DEFERRED:
		return "deferred"
	default:
		return "open"
	}
}

func (r *Renderer) priorityToString(priority pb.Priority) string {
	switch priority {
	case pb.Priority_PRIORITY_P0:
		return "p0"
	case pb.Priority_PRIORITY_P1:
		return "p1"
	case pb.Priority_PRIORITY_P2:
		return "p2"
	case pb.Priority_PRIORITY_P3:
		return "p3"
	case pb.Priority_PRIORITY_P4:
		return "p4"
	case pb.Priority_PRIORITY_P9:
		return "p9"
	default:
		return ""
	}
}

func (r *Renderer) timestampToString(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return ""
	}
	return ts.AsTime().Format("2006-01-02T15:04:05Z07:00")
}
