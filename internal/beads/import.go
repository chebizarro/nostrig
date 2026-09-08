package beads

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

const InterchangeImportSchema = "nostrig.interchange-import.v1"

type ImportSeverity string

const (
	ImportSeverityInfo    ImportSeverity = "info"
	ImportSeverityWarning ImportSeverity = "warning"
	ImportSeverityError   ImportSeverity = "error"
)

type ImportDiagnostic struct {
	Line     int            `json:"line,omitempty"`
	Type     RecordType     `json:"type,omitempty"`
	SourceID string         `json:"source_id,omitempty"`
	MappedID string         `json:"mapped_id,omitempty"`
	Severity ImportSeverity `json:"severity"`
	Code     string         `json:"code"`
	Message  string         `json:"message"`
}

type ScannedRecord struct {
	Line       int
	Offset     int64
	Type       RecordType
	RawDigest  string
	Presence   map[string]bool
	Issue      *taskmodel.IssueDocument
	Memory     *MemoryDocument
	Dependency *DependencyRecord
	Label      *LabelRecord
	Comment    *CommentRecord
	Batch      *ImportBatchRecord
}

type ScannedImport struct {
	SourceName   string
	SourceDigest string
	BatchID      string
	ByteCount    int64
	RecordCount  int
	Records      []ScannedRecord
	Diagnostics  []ImportDiagnostic
	spoolPath    string
}

func (s *ScannedImport) Close() error {
	if s == nil || s.spoolPath == "" {
		return nil
	}
	err := os.Remove(s.spoolPath)
	s.spoolPath = ""
	return err
}

func ScanImport(ctx context.Context, reader io.Reader, sourceName string, limits InterchangeLimits) (ScannedImport, error) {
	if reader == nil {
		return ScannedImport{}, fmt.Errorf("import reader is required")
	}
	limits, err := limits.normalized()
	if err != nil {
		return ScannedImport{}, err
	}
	spool, err := os.CreateTemp("", "nostrig-beads-import-*.jsonl")
	if err != nil {
		return ScannedImport{}, err
	}
	result := ScannedImport{SourceName: importSourceName(sourceName), spoolPath: spool.Name(), Records: []ScannedRecord{}, Diagnostics: []ImportDiagnostic{}}
	keep := false
	defer func() {
		_ = spool.Close()
		if !keep {
			_ = os.Remove(spool.Name())
		}
	}()
	hash := sha256.New()
	buffered := bufio.NewReaderSize(reader, 64<<10)
	var offset int64
	lineNumber := 0
	for {
		if err := ctx.Err(); err != nil {
			return ScannedImport{}, err
		}
		line, readErr := readBoundedImportLine(buffered, limits.MaxRecordBytes)
		if len(line) == 0 && errors.Is(readErr, io.EOF) {
			break
		}
		lineNumber++
		if result.ByteCount+int64(len(line)) > limits.MaxStreamBytes {
			result.Diagnostics = append(result.Diagnostics, importDiagnostic(lineNumber, "", "", ImportSeverityError, "stream_limit", "import stream exceeds configured byte limit"))
			break
		}
		if _, err := spool.Write(line); err != nil {
			return ScannedImport{}, err
		}
		if _, err := hash.Write(line); err != nil {
			return ScannedImport{}, err
		}
		result.ByteCount += int64(len(line))
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			result.Diagnostics = append(result.Diagnostics, importDiagnostic(lineNumber, "", "", ImportSeverityError, "record_limit", readErr.Error()))
			break
		}
		raw := bytes.TrimSpace(line)
		if len(raw) == 0 {
			offset += int64(len(line))
			if errors.Is(readErr, io.EOF) {
				break
			}
			continue
		}
		if result.RecordCount >= limits.MaxRecords {
			result.Diagnostics = append(result.Diagnostics, importDiagnostic(lineNumber, "", "", ImportSeverityError, "record_count_limit", "import record count exceeds configured limit"))
			break
		}
		result.RecordCount++
		record, diagnostics := decodeScannedRecord(lineNumber, offset, raw)
		result.Diagnostics = append(result.Diagnostics, diagnostics...)
		if record != nil {
			result.Records = append(result.Records, *record)
		}
		offset += int64(len(line))
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	result.SourceDigest = hex.EncodeToString(hash.Sum(nil))
	result.BatchID = "imp-" + result.SourceDigest
	if err := spool.Sync(); err != nil {
		return ScannedImport{}, err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return ScannedImport{}, err
	}
	keep = true
	sortImportDiagnostics(result.Diagnostics)
	return result, nil
}

func readBoundedImportLine(reader *bufio.Reader, limit int64) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if int64(len(line)+len(fragment)) > limit {
			return nil, fmt.Errorf("record exceeds configured byte limit")
		}
		line = append(line, fragment...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func decodeScannedRecord(line int, offset int64, raw []byte) (*ScannedRecord, []ImportDiagnostic) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, []ImportDiagnostic{importDiagnostic(line, "", "", ImportSeverityError, "malformed_json", err.Error())}
	}
	presence := make(map[string]bool, len(object))
	for key := range object {
		presence[canonicalImportField(key)] = true
	}
	var discriminator string
	if value, ok := object["_type"]; ok {
		_ = json.Unmarshal(value, &discriminator)
	}
	typeName := canonicalRecordType(RecordType(strings.TrimSpace(discriminator)))
	if typeName == "" {
		typeName = RecordTypeIssue
	}
	record := &ScannedRecord{Line: line, Offset: offset, Type: typeName, RawDigest: digestHex(raw), Presence: presence}
	decodeError := func(sourceID string, err error) (*ScannedRecord, []ImportDiagnostic) {
		return nil, []ImportDiagnostic{importDiagnostic(line, typeName, sourceID, ImportSeverityError, "invalid_record", err.Error())}
	}
	switch typeName {
	case RecordTypeIssue:
		document, err := taskmodel.DecodeBeads(raw)
		if err != nil {
			return decodeError(stringField(object, "id"), err)
		}
		if strings.TrimSpace(document.ID) == "" || strings.TrimSpace(document.Title) == "" {
			return decodeError(document.ID, fmt.Errorf("issue id and title are required"))
		}
		record.Issue = document
	case RecordTypeMemory:
		document, err := ParseMemoryDocument(raw)
		if err != nil {
			return decodeError(stringField(object, "key"), err)
		}
		record.Memory = &document
	case RecordTypeDependency:
		var value DependencyRecord
		if err := strictDecode(raw, &value); err != nil {
			return decodeError(stringField(object, "issue_id"), err)
		}
		value.RecordType = RecordTypeDependency
		if strings.TrimSpace(value.IssueID) == "" || strings.TrimSpace(value.DependsOnID) == "" || strings.TrimSpace(value.Type) == "" {
			return decodeError(value.IssueID, fmt.Errorf("dependency issue_id, depends_on_id, and type are required"))
		}
		record.Dependency = &value
	case RecordTypeLabel:
		var value LabelRecord
		if err := strictDecode(raw, &value); err != nil {
			return decodeError(stringField(object, "issue_id"), err)
		}
		value.RecordType = RecordTypeLabel
		if strings.TrimSpace(value.IssueID) == "" || strings.TrimSpace(value.Label) == "" {
			return decodeError(value.IssueID, fmt.Errorf("label issue_id and label are required"))
		}
		record.Label = &value
	case RecordTypeComment:
		var value CommentRecord
		if err := strictDecode(raw, &value); err != nil {
			return decodeError(stringField(object, "id"), err)
		}
		value.RecordType = RecordTypeComment
		if strings.TrimSpace(value.ID) == "" || strings.TrimSpace(value.IssueID) == "" {
			return decodeError(value.ID, fmt.Errorf("comment id and issue_id are required"))
		}
		if value.Mode != "" && value.Mode != string(protocol.CommentModeComment) && value.Mode != string(protocol.CommentModeNote) {
			return decodeError(value.ID, fmt.Errorf("unsupported comment mode %q", value.Mode))
		}
		if value.CreatedAt != "" {
			if _, err := time.Parse(time.RFC3339, value.CreatedAt); err != nil {
				return decodeError(value.ID, fmt.Errorf("comment created_at: %w", err))
			}
		}
		record.Comment = &value
	case RecordTypeImportBatch:
		var value ImportBatchRecord
		if err := strictDecode(raw, &value); err != nil {
			return decodeError(stringField(object, "batch_id"), err)
		}
		record.Batch = &value
		return record, []ImportDiagnostic{importDiagnostic(line, typeName, value.BatchID, ImportSeverityInfo, "metadata_only", "import batch record is metadata-only")}
	default:
		return nil, []ImportDiagnostic{importDiagnostic(line, typeName, "", ImportSeverityError, "unknown_type", fmt.Sprintf("unsupported interchange record type %q", typeName))}
	}
	return record, nil
}

func strictDecode(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing JSON")
	}
	return nil
}

func canonicalRecordType(value RecordType) RecordType {
	switch value {
	case LegacyTypeDependency:
		return RecordTypeDependency
	case LegacyTypeLabel:
		return RecordTypeLabel
	case LegacyTypeComment:
		return RecordTypeComment
	default:
		return value
	}
}

func canonicalImportField(value string) string {
	switch value {
	case "body":
		return "description"
	case "created":
		return "created_at"
	case "updated":
		return "updated_at"
	case "claimed":
		return "claimed_at"
	case "blocked":
		return "blocked_at"
	case "reviewed":
		return "reviewed_at"
	case "closed":
		return "closed_at"
	case "dependsOn":
		return "depends_on"
	default:
		return value
	}
}

func importSourceName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "-" {
		return "stdin"
	}
	return filepath.Base(value)
}

func stringField(object map[string]json.RawMessage, key string) string {
	var value string
	_ = json.Unmarshal(object[key], &value)
	return value
}
func digestHex(value []byte) string { sum := sha256.Sum256(value); return hex.EncodeToString(sum[:]) }
func importDiagnostic(line int, kind RecordType, sourceID string, severity ImportSeverity, code, message string) ImportDiagnostic {
	return ImportDiagnostic{Line: line, Type: kind, SourceID: sourceID, Severity: severity, Code: code, Message: message}
}
func hasImportErrors(diagnostics []ImportDiagnostic) bool {
	for _, d := range diagnostics {
		if d.Severity == ImportSeverityError {
			return true
		}
	}
	return false
}
func sortImportDiagnostics(values []ImportDiagnostic) {
	sort.SliceStable(values, func(i, j int) bool {
		if values[i].Line != values[j].Line {
			return values[i].Line < values[j].Line
		}
		if values[i].Code != values[j].Code {
			return values[i].Code < values[j].Code
		}
		return values[i].SourceID < values[j].SourceID
	})
}

// importTime is the instant an import's mutations are stamped with.
//
// It is the invocation time, not a value derived from the file, because a
// published event's timestamp is transport metadata that every reader orders
// by: a relay cursor skips an event stamped before the reader last synced, and
// a replaceable projection pinned in the future can never be superseded by a
// later real mutation. A digest-derived instant -- the earlier behavior --
// landed anywhere in a thirty-year window, so an imported batch was routinely
// invisible to an index that had already synced past it.
//
// Import identity does not depend on this: the batch ID, the per-record command
// IDs, and the import metadata are all pure functions of the file and the
// destination, so a re-import is still recognized as already applied.
func importTime(now func() time.Time) time.Time {
	if now == nil {
		return time.Now().UTC()
	}
	return now().UTC()
}

func stableImportCommand(repository, batchID, sourceID, resource string) string {
	return digestHex([]byte(strings.Join([]string{repository, batchID, sourceID, resource}, "\x00")))
}

func normalizedTitle(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

// ImportStateSource provides the same generation-consistent projection used by export.
type ImportStateSource interface {
	Snapshot(context.Context, string, time.Time, bool) (ExportSnapshot, error)
}

type ImportPlanOptions struct {
	Repository         string
	Policy             string
	PolicyEventID      string
	Owner              string
	DeduplicateByTitle bool
	Limits             InterchangeLimits
	// Now supplies the invocation time an import's mutations are stamped with.
	// A nil clock reads the wall clock.
	Now func() time.Time
}

type PlannedTaskImport struct {
	CommandID       string                  `json:"command_id"`
	GenerationToken string                  `json:"generation_token"`
	SourceID        string                  `json:"source_id"`
	At              time.Time               `json:"at"`
	Import          protocol.ImportMetadata `json:"import"`
	BaseEventID     string                  `json:"base_event_id,omitempty"`
	Desired         taskmodel.IssueDocument `json:"desired"`
}

type PlannedCommentImport struct {
	CommandID       string                        `json:"command_id"`
	GenerationToken string                        `json:"generation_token"`
	SourceID        string                        `json:"source_id"`
	TaskID          string                        `json:"task_id"`
	At              time.Time                     `json:"at"`
	Import          protocol.ImportMetadata       `json:"import"`
	Payload         protocol.CommentAppendPayload `json:"payload"`
	DependsOn       string                        `json:"depends_on,omitempty"`
}

type PlannedMemoryImport struct {
	CommandID       string                  `json:"command_id"`
	GenerationToken string                  `json:"generation_token"`
	SourceID        string                  `json:"source_id"`
	At              time.Time               `json:"at"`
	Import          protocol.ImportMetadata `json:"import"`
	Document        MemoryDocument          `json:"document"`
	Context         MemoryImportContext     `json:"context"`
}

type ImportPlan struct {
	Repository       string                 `json:"repository"`
	BatchID          string                 `json:"batch_id"`
	SourceDigest     string                 `json:"source_digest"`
	SourceName       string                 `json:"source_name"`
	Source           string                 `json:"source"`
	GenerationToken  string                 `json:"generation_token"`
	ScannedCount     int                    `json:"scanned_count"`
	ValidRecordCount int                    `json:"valid_record_count"`
	SkippedCount     int                    `json:"skipped_count"`
	Mapping          map[string]string      `json:"mapping"`
	Tasks            []PlannedTaskImport    `json:"tasks"`
	Comments         []PlannedCommentImport `json:"comments"`
	Memories         []PlannedMemoryImport  `json:"memories"`
	Diagnostics      []ImportDiagnostic     `json:"diagnostics"`
	Executable       bool                   `json:"executable"`
}

func PlanImport(ctx context.Context, source ImportStateSource, scanned ScannedImport, options ImportPlanOptions) (ImportPlan, error) {
	options.Repository = strings.TrimSpace(options.Repository)
	if source == nil || options.Repository == "" {
		return ImportPlan{}, fmt.Errorf("import state source and repository are required")
	}
	limits, err := options.Limits.normalized()
	if err != nil {
		return ImportPlan{}, err
	}
	plan := ImportPlan{Repository: options.Repository, BatchID: scanned.BatchID, SourceDigest: scanned.SourceDigest, SourceName: scanned.SourceName, Source: MemoryImportSource, ScannedCount: scanned.RecordCount, ValidRecordCount: len(scanned.Records), Mapping: map[string]string{}, Diagnostics: append([]ImportDiagnostic(nil), scanned.Diagnostics...)}
	if hasImportErrors(plan.Diagnostics) {
		sortImportDiagnostics(plan.Diagnostics)
		return plan, nil
	}
	at := importTime(options.Now)
	current, err := source.Snapshot(ctx, options.Repository, at, true)
	if err != nil {
		return ImportPlan{}, err
	}
	plan.GenerationToken = current.GenerationID
	for _, record := range scanned.Records {
		if record.Batch != nil {
			plan.SkippedCount++
		}
	}
	currentByID := map[string]taskmodel.IssueDocument{}
	currentByTitle := map[string][]string{}
	aliases := map[string]string{}
	for _, issue := range current.Issues {
		currentByID[issue.ID] = issue
		key := normalizedTitle(issue.Title)
		if key != "" && !current.TaskDeleted[issue.ID] && !taskmodel.IsSentinelTitle(issue.Title) {
			currentByTitle[key] = append(currentByTitle[key], issue.ID)
		}
		if current.TaskDeleted[issue.ID] {
			continue
		}
		for _, alias := range issueAliases(issue) {
			if prior, ok := aliases[alias]; ok && prior != issue.ID {
				aliases[alias] = ""
			} else {
				aliases[alias] = issue.ID
			}
		}
	}
	inputIssues := map[string]ScannedRecord{}
	inputTitles := map[string]string{}
	for _, record := range scanned.Records {
		if record.Issue == nil {
			continue
		}
		id := record.Issue.ID
		if prior, ok := inputIssues[id]; ok {
			priorJSON, _ := json.Marshal(prior.Issue)
			currentJSON, _ := json.Marshal(record.Issue)
			if !bytes.Equal(priorJSON, currentJSON) || !maps.Equal(prior.Presence, record.Presence) {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeIssue, id, ImportSeverityError, "duplicate_disagreement", "duplicate issue records disagree"))
			}
			continue
		}
		inputIssues[id] = record
		mapped := id
		key := normalizedTitle(record.Issue.Title)
		if options.DeduplicateByTitle && !taskmodel.IsSentinelTitle(record.Issue.Title) {
			if prior, ok := inputTitles[key]; ok && prior != id {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeIssue, id, ImportSeverityError, "ambiguous_input_title", "two input issues share a normalized title"))
			}
			inputTitles[key] = id
		}
		if _, ok := currentByID[id]; !ok && options.DeduplicateByTitle && !taskmodel.IsSentinelTitle(record.Issue.Title) {
			matches := currentByTitle[key]
			if len(matches) == 1 {
				mapped = matches[0]
			} else if len(matches) > 1 {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeIssue, id, ImportSeverityError, "ambiguous_title", "title matches multiple current tasks"))
			}
		}
		plan.Mapping[id] = mapped
		if current.TaskDeleted[mapped] {
			plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeIssue, id, ImportSeverityError, "deleted_target", "source issue resolves to a deleted current task"))
		}
		if mapped != id {
			plan.Diagnostics = append(plan.Diagnostics, ImportDiagnostic{Line: record.Line, Type: RecordTypeIssue, SourceID: id, MappedID: mapped, Severity: ImportSeverityInfo, Code: "title_deduplicated", Message: "source issue mapped to one current task by normalized title"})
		}
	}
	for alias, id := range aliases {
		if id != "" {
			if _, exists := plan.Mapping[alias]; !exists {
				plan.Mapping[alias] = id
			}
		}
	}
	labels := map[string][]string{}
	dependencies := map[string][]DependencyRecord{}
	comments := map[string][]CommentRecord{}
	for _, record := range scanned.Records {
		switch {
		case record.Label != nil:
			labels[record.Label.IssueID] = append(labels[record.Label.IssueID], record.Label.Label)
		case record.Dependency != nil:
			dependencies[record.Dependency.IssueID] = append(dependencies[record.Dependency.IssueID], *record.Dependency)
		case record.Comment != nil:
			comments[record.Comment.IssueID] = append(comments[record.Comment.IssueID], *record.Comment)
		}
	}
	for _, record := range scanned.Records {
		owner := ""
		switch {
		case record.Label != nil:
			owner = record.Label.IssueID
		case record.Dependency != nil:
			owner = record.Dependency.IssueID
		case record.Comment != nil:
			owner = record.Comment.IssueID
		default:
			continue
		}
		if _, exists := inputIssues[owner]; exists {
			continue
		}
		mapped := plan.Mapping[owner]
		if mapped == "" {
			if _, ok := currentByID[owner]; ok {
				mapped = owner
			} else {
				mapped = aliases[owner]
			}
		}
		currentIssue, ok := currentByID[mapped]
		if mapped == "" || !ok || current.TaskDeleted[mapped] {
			plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, record.Type, owner, ImportSeverityError, "missing_parent", "standalone child requires an issue in the file or one unique current task"))
			continue
		}
		currentIssue.Comments = nil
		plan.Mapping[owner] = mapped
		inputIssues[owner] = ScannedRecord{Line: record.Line, Type: RecordTypeIssue, Presence: map[string]bool{}, Issue: &currentIssue}
	}
	orderedIDs := make([]string, 0, len(inputIssues))
	for id := range inputIssues {
		orderedIDs = append(orderedIDs, id)
	}
	sort.Strings(orderedIDs)
	plannedOps := 0
	for _, sourceID := range orderedIDs {
		record := inputIssues[sourceID]
		mapped := plan.Mapping[sourceID]
		incoming := *record.Issue
		incoming.ID = mapped
		rebindImportedRepository(&incoming, options.Repository)
		if currentIssue, ok := currentByID[mapped]; ok {
			incoming, err = mergeImportedIssue(currentIssue, incoming, record.Presence)
			if err != nil {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeIssue, sourceID, ImportSeverityError, "merge_failed", err.Error()))
				continue
			}
		}
		incoming.Labels = indexstore.SortedUniqueStrings(append(incoming.Labels, labels[sourceID]...))
		if mapped != sourceID {
			addIssueAlias(&incoming, sourceID)
		}
		incoming.Dependencies, err = mapImportDependencies(mapped, incoming.Dependencies, dependencies[sourceID], plan.Mapping, currentByID)
		if err != nil {
			plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeIssue, sourceID, ImportSeverityError, "dependency_target", err.Error()))
			continue
		}
		embeddedComments := append([]taskmodel.CommentDocument(nil), incoming.Comments...)
		incoming.Comments = nil
		normalized, err := taskmodel.Normalize(&incoming)
		if err != nil {
			plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeIssue, sourceID, ImportSeverityError, "normalize_failed", err.Error()))
			continue
		}
		metadata := protocol.ImportMetadata{BatchID: scanned.BatchID, Source: MemoryImportSource, SourceID: "issue/" + sourceID}
		plan.Tasks = append(plan.Tasks, PlannedTaskImport{CommandID: stableImportCommand(options.Repository, scanned.BatchID, metadata.SourceID, mapped), GenerationToken: current.GenerationID, SourceID: sourceID, At: at, Import: metadata, BaseEventID: current.TaskRevisions[mapped], Desired: *normalized})
		plannedOps++
		commentSet := map[string]taskmodel.CommentDocument{}
		commentModes := map[string]protocol.CommentMode{}
		for _, comment := range embeddedComments {
			commentSet[comment.ID] = comment
			commentModes[comment.ID] = protocol.CommentModeComment
		}
		for _, comment := range comments[sourceID] {
			candidate := taskmodel.CommentDocument{ID: comment.ID, IssueID: mapped, Author: comment.Author, Text: comment.Text, Created: comment.CreatedAt}
			if prior, ok := commentSet[comment.ID]; ok && (prior.Text != candidate.Text || prior.Author != candidate.Author || prior.Created != candidate.Created) {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeComment, comment.ID, ImportSeverityError, "duplicate_disagreement", "embedded and standalone comments disagree"))
				continue
			}
			commentSet[comment.ID] = candidate
			mode := protocol.CommentModeComment
			if comment.Mode == string(protocol.CommentModeNote) {
				mode = protocol.CommentModeNote
			}
			commentModes[comment.ID] = mode
		}
		commentIDs := make([]string, 0, len(commentSet))
		for id := range commentSet {
			commentIDs = append(commentIDs, id)
		}
		sort.Strings(commentIDs)
		for _, commentID := range commentIDs {
			comment := commentSet[commentID]
			payload := protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: commentModes[commentID], Body: comment.Text, AssertedAuthor: comment.Author}
			if comment.Created != "" {
				parsed, parseErr := time.Parse(time.RFC3339, comment.Created)
				if parseErr != nil {
					plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeComment, commentID, ImportSeverityError, "invalid_timestamp", parseErr.Error()))
					continue
				}
				seconds := parsed.Unix()
				payload.AssertedCreatedAt = &seconds
			}
			// The command key namespaces a comment against the issue record
			// of the same batch; the import identity does not. An imported
			// comment is exported under its import source ID -- that is how a
			// comment keeps one identity across repositories -- so a composite
			// provenance key there would re-export every imported comment
			// under a manufactured ID and lose the round trip.
			if strings.TrimSpace(commentID) == "" {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeComment, commentID, ImportSeverityError, "missing_identity", "comment record has no id"))
				continue
			}
			command := stableImportCommand(options.Repository, scanned.BatchID, "comment/"+sourceID+"/"+commentID, mapped)
			plan.Comments = append(plan.Comments, PlannedCommentImport{CommandID: command, GenerationToken: current.GenerationID, SourceID: commentID, TaskID: mapped, At: at, Import: protocol.ImportMetadata{BatchID: scanned.BatchID, Source: MemoryImportSource, SourceID: commentID}, Payload: payload, DependsOn: metadata.SourceID})
			plannedOps++
		}
	}
	currentMemories := map[string]string{}
	for _, memory := range current.Memories {
		currentMemories[memory.Key] = memory.Value
	}
	seenMemories := map[string]MemoryDocument{}
	for _, record := range scanned.Records {
		if record.Memory == nil {
			continue
		}
		document := *record.Memory
		if prior, exists := seenMemories[document.Key]; exists {
			if prior != document {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeMemory, document.Key, ImportSeverityError, "duplicate_disagreement", "duplicate memory records disagree"))
			}
			continue
		}
		seenMemories[document.Key] = document
		if value, ok := currentMemories[document.Key]; ok {
			if value != document.Value {
				plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeMemory, document.Key, ImportSeverityError, "memory_collision", "memory key already exists with different content"))
			} else {
				plan.SkippedCount++
			}
			continue
		}
		context := MemoryImportContext{Repository: options.Repository, Owner: strings.ToLower(strings.TrimSpace(options.Owner)), Policy: strings.TrimSpace(options.Policy), PolicyEventID: strings.TrimSpace(options.PolicyEventID), BatchID: scanned.BatchID}
		if _, err := MemoryImportIntent(document, context); err != nil {
			plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(record.Line, RecordTypeMemory, document.Key, ImportSeverityError, "memory_invalid", err.Error()))
			continue
		}
		metadata, _ := context.ImportMetadata(document.Key)
		plan.Memories = append(plan.Memories, PlannedMemoryImport{CommandID: stableImportCommand(options.Repository, scanned.BatchID, document.Key, "memory"), GenerationToken: current.GenerationID, SourceID: document.Key, At: at, Import: *metadata, Document: document, Context: context})
		plannedOps++
	}
	if plannedOps > limits.MaxPlannedOperations {
		plan.Diagnostics = append(plan.Diagnostics, importDiagnostic(0, "", "", ImportSeverityError, "planned_operation_limit", "planned operations exceed configured limit"))
	}
	sort.Slice(plan.Tasks, func(i, j int) bool { return plan.Tasks[i].SourceID < plan.Tasks[j].SourceID })
	sort.Slice(plan.Comments, func(i, j int) bool {
		if plan.Comments[i].TaskID != plan.Comments[j].TaskID {
			return plan.Comments[i].TaskID < plan.Comments[j].TaskID
		}
		return plan.Comments[i].SourceID < plan.Comments[j].SourceID
	})
	sort.Slice(plan.Memories, func(i, j int) bool { return plan.Memories[i].SourceID < plan.Memories[j].SourceID })
	sortImportDiagnostics(plan.Diagnostics)
	plan.Executable = !hasImportErrors(plan.Diagnostics)
	return plan, nil
}

func mergeImportedIssue(current, incoming taskmodel.IssueDocument, presence map[string]bool) (taskmodel.IssueDocument, error) {
	currentJSON, _ := json.Marshal(current)
	incomingJSON, _ := json.Marshal(incoming)
	var base, update map[string]json.RawMessage
	if err := json.Unmarshal(currentJSON, &base); err != nil {
		return taskmodel.IssueDocument{}, err
	}
	if err := json.Unmarshal(incomingJSON, &update); err != nil {
		return taskmodel.IssueDocument{}, err
	}
	for key := range presence {
		if key == "_type" || key == "id" || key == "comments" || key == "labels" || key == "dependencies" || key == "depends_on" {
			continue
		}
		if value, ok := update[key]; ok {
			base[key] = value
		}
	}
	base["id"] = update["id"]
	base["repository"] = update["repository"]
	body, err := json.Marshal(base)
	if err != nil {
		return taskmodel.IssueDocument{}, err
	}
	merged, err := taskmodel.DecodeBeads(body)
	if err != nil {
		return taskmodel.IssueDocument{}, err
	}
	merged.Labels = indexstore.SortedUniqueStrings(append(current.Labels, incoming.Labels...))
	if presence["dependencies"] || presence["depends_on"] {
		merged.Dependencies = incoming.Dependencies
	}
	merged.Comments = incoming.Comments
	return *merged, nil
}

// rebindImportedRepository moves one record into the repository being imported
// into.
//
// The repository is carried twice -- as the top-level field and as the mirrored
// legacy nip34.repo_addr metadata key -- and the model treats a disagreement
// between them as corruption. Rebinding only the first is what made an
// interchange file exported from one repository impossible to import into
// another: every record failed normalization before any coordinator saw it.
func rebindImportedRepository(issue *taskmodel.IssueDocument, repository string) {
	if issue == nil {
		return
	}
	issue.Repository = repository
	if issue.Metadata == nil {
		return
	}
	if _, mirrored := issue.Metadata["nip34.repo_addr"]; mirrored {
		issue.Metadata["nip34.repo_addr"] = repository
	}
}

func mapImportDependencies(issueID string, embedded []taskmodel.DependencyDocument, standalone []DependencyRecord, mapping map[string]string, current map[string]taskmodel.IssueDocument) ([]taskmodel.DependencyDocument, error) {
	values := map[string]taskmodel.DependencyDocument{}
	add := func(candidate taskmodel.DependencyDocument) error {
		target := candidate.DependsOnID
		if mapped, ok := mapping[target]; ok {
			target = mapped
		} else if _, ok := current[target]; !ok {
			return fmt.Errorf("dependency target %s is neither imported nor current", target)
		}
		candidate.IssueID = issueID
		candidate.DependsOnID = target
		key := target + "\x00" + candidate.Type
		if prior, ok := values[key]; ok && prior != candidate {
			return fmt.Errorf("embedded and standalone dependency %s disagree", target)
		}
		values[key] = candidate
		return nil
	}
	for _, candidate := range embedded {
		if err := add(candidate); err != nil {
			return nil, err
		}
	}
	for _, candidate := range standalone {
		if err := add(taskmodel.DependencyDocument{IssueID: candidate.IssueID, DependsOnID: candidate.DependsOnID, Type: candidate.Type, Created: candidate.CreatedAt, CreatedBy: candidate.CreatedBy, Metadata: candidate.Metadata}); err != nil {
			return nil, err
		}
	}
	out := make([]taskmodel.DependencyDocument, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DependsOnID != out[j].DependsOnID {
			return out[i].DependsOnID < out[j].DependsOnID
		}
		return out[i].Type < out[j].Type
	})
	return out, nil
}

func issueAliases(issue taskmodel.IssueDocument) []string {
	if issue.Metadata == nil {
		return nil
	}
	var values []string
	_ = json.Unmarshal([]byte(issue.Metadata[AliasMetadataKey]), &values)
	return indexstore.SortedUniqueStrings(values)
}
func addIssueAlias(issue *taskmodel.IssueDocument, alias string) {
	if issue.Metadata == nil {
		issue.Metadata = map[string]string{}
	}
	values := append(issueAliases(*issue), alias)
	body, _ := json.Marshal(indexstore.SortedUniqueStrings(values))
	issue.Metadata[AliasMetadataKey] = string(body)
}
