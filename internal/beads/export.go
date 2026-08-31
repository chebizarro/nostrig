package beads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

// IndexExportSource captures every exported projection and its completeness
// evidence inside one active-generation Store.View transaction.
type IndexExportSource struct{ Store indexstore.Store }

func (s IndexExportSource) Snapshot(ctx context.Context, repository string, evaluatedAt time.Time, full bool) (ExportSnapshot, error) {
	if s.Store == nil {
		return ExportSnapshot{}, fmt.Errorf("export index store is unavailable")
	}
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return ExportSnapshot{}, fmt.Errorf("repository is required")
	}
	evaluatedAt = evaluatedAt.UTC().Truncate(time.Second)
	snapshot := ExportSnapshot{Repository: repository, TaskRevisions: map[string]string{}, TaskDeleted: map[string]bool{}}
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, repository)
		}
		generationRecord, found, err := tx.Generation(ctx, repository, generation)
		if err != nil {
			return err
		}
		if !found || generationRecord.Status != indexstore.GenerationActive {
			return fmt.Errorf("%w: generation %s is not active", indexstore.ErrRevisionUnavailable, generation)
		}
		projection, err := tx.RepositoryProjectionSnapshot(ctx, repository, generation)
		if err != nil {
			return err
		}
		if projection.Repository != repository || projection.GenerationID != generation {
			return fmt.Errorf("%w: repository projection identity disagrees", indexstore.ErrIntegrityViolation)
		}
		coverage, err := tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		coverageState, coverageReason := indexstore.AggregateCoverage(coverage, gaps)
		evidence := ExportEvidence{
			ActiveGeneration: generation,
			CoverageState:    coverageState,
			CoverageReason:   coverageReason,
			Completeness:     coverageState,
		}

		sort.Slice(projection.Tasks, func(i, j int) bool { return projection.Tasks[i].Key.TaskID < projection.Tasks[j].Key.TaskID })
		for _, task := range projection.Tasks {
			if task.Key.Repository != repository || task.ProjectionGeneration != generation {
				return fmt.Errorf("%w: task projection identity disagrees for %s", indexstore.ErrIntegrityViolation, task.Key.TaskID)
			}
			evidence.Completeness = worseCompleteness(evidence.Completeness, task.MaterializerCompleteness)
			evidence.MissingSeedProvenance = evidence.MissingSeedProvenance || task.MissingSeedProvenance
			evidence.PendingCount += task.PendingCount

			var checkpoint protocol.TaskCheckpointV3
			if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
				return fmt.Errorf("%w: decode task checkpoint for %s: %v", indexstore.ErrCorruptCanonicalJSON, task.Key.TaskID, err)
			}
			if checkpoint.Schema != protocol.SchemaTaskCheckpointV3 || checkpoint.Repository != repository || checkpoint.Task.ID != task.Key.TaskID {
				return fmt.Errorf("%w: checkpoint identity disagrees for task %s", indexstore.ErrIntegrityViolation, task.Key.TaskID)
			}
			snapshot.TaskRevisions[task.Key.TaskID] = checkpoint.CompatibilityRevision
			snapshot.TaskDeleted[task.Key.TaskID] = checkpoint.Task.DeletedAt != nil
			state := checkpoint.Task
			if state.Repository == "" {
				state.Repository = repository
			}
			issue, err := materializer.ProjectV3ToV2(state)
			if err != nil {
				return fmt.Errorf("project task %s to Beads: %w", task.Key.TaskID, err)
			}
			commentSource := CommentProjectionSourceFunc(func(_ context.Context, key indexstore.TaskKey, _ indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error) {
				if key != task.Key {
					return indexstore.CommentQueryResult{}, false, nil
				}
				comments := make([]indexstore.CommentProjection, 0, len(task.Comments))
				for _, current := range task.Comments {
					comments = append(comments, indexstore.CommentProjection{Current: current})
				}
				return indexstore.CommentQueryResult{
					Task: task.Key, GenerationID: generation, ProjectionRevision: task.ProjectionRevision,
					Completeness: task.MaterializerCompleteness, MissingSeedProvenance: task.MissingSeedProvenance,
					Comments: comments,
				}, true, nil
			})
			joined, err := joinedCommentCandidates(ctx, issue, commentSource, CommentExportOptions{})
			if err != nil {
				return fmt.Errorf("join comments for issue %s: %w", task.Key.TaskID, err)
			}
			document, err := taskmodel.FromProto(issue)
			if err != nil {
				return fmt.Errorf("convert issue %s: %w", task.Key.TaskID, err)
			}
			document.Comments = document.Comments[:0]
			for _, comment := range joined {
				document.Comments = append(document.Comments, comment.document)
			}
			document.Labels = indexstore.SortedUniqueStrings(document.Labels)
			setAliasMetadata(document, state.Aliases)
			document.SchemaVersion = ""
			document.RecordType = string(RecordTypeIssue)
			document.DependsOn = nil
			normalized, err := taskmodel.Normalize(document)
			if err != nil {
				return fmt.Errorf("normalize issue %s: %w", task.Key.TaskID, err)
			}
			normalized.SchemaVersion = ""
			normalized.RecordType = string(RecordTypeIssue)
			normalized.DependsOn = nil
			snapshot.Issues = append(snapshot.Issues, *normalized)

			for _, dependency := range normalized.Dependencies {
				snapshot.Dependencies = append(snapshot.Dependencies, DependencyRecord{
					RecordType: RecordTypeDependency, IssueID: normalized.ID, DependsOnID: dependency.DependsOnID,
					Type: dependency.Type, CreatedAt: dependency.Created, CreatedBy: dependency.CreatedBy, Metadata: dependency.Metadata,
				})
			}
			for _, label := range normalized.Labels {
				snapshot.Labels = append(snapshot.Labels, LabelRecord{RecordType: RecordTypeLabel, IssueID: normalized.ID, Label: label})
			}
			for _, comment := range joined {
				mode := ""
				if comment.mode == protocol.CommentModeNote {
					mode = string(protocol.CommentModeNote)
				}
				snapshot.Comments = append(snapshot.Comments, CommentRecord{
					RecordType: RecordTypeComment, ID: comment.document.ID, IssueID: comment.document.IssueID,
					Author: comment.document.Author, Text: comment.document.Text, CreatedAt: comment.document.Created, Mode: mode,
				})
			}
		}

		for _, memory := range projection.Memories {
			evidence.Completeness = worseCompleteness(evidence.Completeness, memory.Completeness)
			evidence.MissingSeedProvenance = evidence.MissingSeedProvenance || memory.MissingSeedProvenance
			evidence.PendingCount += len(memory.Pending)
		}
		memories, err := flattenExportableMemories(projection.Memories, evaluatedAt)
		if err != nil {
			return err
		}
		for _, memory := range memories {
			snapshot.Memories = append(snapshot.Memories, memory.document)
		}
		evidence.Authoritative = evidence.CoverageState == indexstore.CompletenessComplete &&
			evidence.Completeness == indexstore.CompletenessComplete && !evidence.MissingSeedProvenance && evidence.PendingCount == 0
		if full {
			snapshot.Batches, err = listImportBatchRecords(ctx, tx, repository, evidence)
			if err != nil {
				return err
			}
		}
		snapshot.GenerationID = generation
		snapshot.Evidence = evidence
		return nil
	})
	return snapshot, err
}

func setAliasMetadata(document *taskmodel.IssueDocument, aliases []string) {
	aliases = indexstore.SortedUniqueStrings(aliases)
	if document.Metadata == nil && len(aliases) != 0 {
		document.Metadata = make(map[string]string)
	}
	if len(aliases) == 0 {
		delete(document.Metadata, AliasMetadataKey)
		return
	}
	encoded, _ := json.Marshal(aliases)
	document.Metadata[AliasMetadataKey] = string(encoded)
}

func worseCompleteness(left, right indexstore.Completeness) indexstore.Completeness {
	if completenessSeverity(right) > completenessSeverity(left) {
		return right
	}
	return left
}

func completenessSeverity(value indexstore.Completeness) int {
	switch value {
	case indexstore.CompletenessComplete:
		return 1
	case indexstore.CompletenessStale:
		return 2
	case indexstore.CompletenessPendingParents:
		return 3
	case indexstore.CompletenessBoundedIncomplete:
		return 4
	default:
		return 5
	}
}

type stagedInterchange struct {
	file   *os.File
	path   string
	report ExportReport
}

func (s *stagedInterchange) close() {
	if s == nil {
		return
	}
	if s.file != nil {
		_ = s.file.Close()
	}
	if s.path != "" {
		_ = os.Remove(s.path)
	}
}

// Export validates and stages the complete stream before writing any payload
// bytes to writer. This keeps stdout pipe-safe on completeness/encoding errors.
func Export(ctx context.Context, source ExportSource, writer io.Writer, options ExportOptions) (ExportReport, error) {
	if writer == nil {
		return ExportReport{}, fmt.Errorf("export writer is required")
	}
	staged, err := stageInterchange(ctx, source, options)
	if err != nil {
		return ExportReport{}, err
	}
	defer staged.close()
	if _, err := copyWithContext(ctx, writer, staged.file); err != nil {
		return ExportReport{}, err
	}
	staged.report.Output = "stdout"
	return staged.report, nil
}

// ExportFile atomically replaces path after the same complete staging and limit
// checks used for stdout. Existing destinations survive all pre-rename errors.
func ExportFile(ctx context.Context, source ExportSource, path string, options ExportOptions) (ExportReport, error) {
	path = strings.TrimSpace(path)
	if path == "" || path == "-" {
		return ExportReport{}, fmt.Errorf("file output path is required")
	}
	staged, err := stageInterchange(ctx, source, options)
	if err != nil {
		return ExportReport{}, err
	}
	defer staged.close()
	if err := writeAtomicFile(ctx, path, 0o644, func(writer io.Writer) error {
		if _, err := staged.file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		_, err := copyWithContext(ctx, writer, staged.file)
		return err
	}); err != nil {
		return ExportReport{}, err
	}
	staged.report.Output = path
	return staged.report, nil
}

func stageInterchange(ctx context.Context, source ExportSource, options ExportOptions) (*stagedInterchange, error) {
	if ctx == nil || source == nil {
		return nil, fmt.Errorf("context and export source are required")
	}
	options, err := validateExportOptions(options)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot, err := source.Snapshot(ctx, options.Repository, options.EvaluatedAt, options.Full)
	if err != nil {
		return nil, err
	}
	if snapshot.Repository != options.Repository || snapshot.GenerationID == "" || snapshot.Evidence.ActiveGeneration != snapshot.GenerationID {
		return nil, fmt.Errorf("%w: export snapshot identity disagrees", indexstore.ErrIntegrityViolation)
	}
	if !snapshot.Evidence.Authoritative {
		return nil, fmt.Errorf("%w: export evidence is incomplete (coverage=%s completeness=%s missing_seed=%t pending=%d)",
			indexstore.ErrHistoryIncomplete, snapshot.Evidence.CoverageState, snapshot.Evidence.Completeness,
			snapshot.Evidence.MissingSeedProvenance, snapshot.Evidence.PendingCount)
	}

	file, err := os.CreateTemp("", ".manifest-interchange-*")
	if err != nil {
		return nil, err
	}
	staged := &stagedInterchange{file: file, path: file.Name()}
	fail := func(err error) (*stagedInterchange, error) {
		staged.close()
		return nil, err
	}
	hasher := sha256.New()
	emitter := interchangeEmitter{ctx: ctx, writer: io.MultiWriter(file, hasher), limits: options.Limits}

	sort.Slice(snapshot.Issues, func(i, j int) bool { return snapshot.Issues[i].ID < snapshot.Issues[j].ID })
	for index, issue := range snapshot.Issues {
		if index != 0 && snapshot.Issues[index-1].ID == issue.ID {
			return fail(fmt.Errorf("duplicate issue id %q", issue.ID))
		}
		issue.Labels = indexstore.SortedUniqueStrings(issue.Labels)
		encoded, err := taskmodel.EncodeBeads(&issue)
		if err != nil {
			return fail(fmt.Errorf("encode issue %s: %w", issue.ID, err))
		}
		if err := emitter.emitRaw(encoded); err != nil {
			return fail(err)
		}
	}

	sort.Slice(snapshot.Dependencies, func(i, j int) bool {
		left, right := snapshot.Dependencies[i], snapshot.Dependencies[j]
		if left.IssueID != right.IssueID {
			return left.IssueID < right.IssueID
		}
		if left.DependsOnID != right.DependsOnID {
			return left.DependsOnID < right.DependsOnID
		}
		if left.Type != right.Type {
			return left.Type < right.Type
		}
		return left.Metadata < right.Metadata
	})
	sort.Slice(snapshot.Labels, func(i, j int) bool {
		if snapshot.Labels[i].IssueID != snapshot.Labels[j].IssueID {
			return snapshot.Labels[i].IssueID < snapshot.Labels[j].IssueID
		}
		return snapshot.Labels[i].Label < snapshot.Labels[j].Label
	})
	sort.Slice(snapshot.Comments, func(i, j int) bool {
		left, right := snapshot.Comments[i], snapshot.Comments[j]
		if left.IssueID != right.IssueID {
			return left.IssueID < right.IssueID
		}
		if left.CreatedAt != right.CreatedAt {
			if left.CreatedAt == "" {
				return true
			}
			if right.CreatedAt == "" {
				return false
			}
			return left.CreatedAt < right.CreatedAt
		}
		return left.ID < right.ID
	})
	sort.Slice(snapshot.Memories, func(i, j int) bool { return snapshot.Memories[i].Key < snapshot.Memories[j].Key })
	sort.Slice(snapshot.Batches, func(i, j int) bool {
		if snapshot.Batches[i].FirstAcceptedAt != snapshot.Batches[j].FirstAcceptedAt {
			return snapshot.Batches[i].FirstAcceptedAt < snapshot.Batches[j].FirstAcceptedAt
		}
		return snapshot.Batches[i].BatchID < snapshot.Batches[j].BatchID
	})
	if options.Full {
		for _, record := range snapshot.Dependencies {
			if err := emitter.emit(record); err != nil {
				return fail(err)
			}
		}
		for _, record := range snapshot.Labels {
			if err := emitter.emit(record); err != nil {
				return fail(err)
			}
		}
		for _, record := range snapshot.Comments {
			if err := emitter.emit(record); err != nil {
				return fail(err)
			}
		}
	}
	for _, record := range snapshot.Memories {
		record.RecordType = string(RecordTypeMemory)
		if err := emitter.emit(record); err != nil {
			return fail(err)
		}
	}
	if options.Full {
		for _, record := range snapshot.Batches {
			if err := emitter.emit(record); err != nil {
				return fail(err)
			}
		}
	}

	historyCount := 0
	if options.Full && len(options.Extensions) != 0 {
		extensions := append([]FullExportExtension(nil), options.Extensions...)
		sort.Slice(extensions, func(i, j int) bool { return extensions[i].RecordType() < extensions[j].RecordType() })
		seen := make(map[string]struct{}, len(extensions))
		for _, extension := range extensions {
			recordType := strings.TrimSpace(extension.RecordType())
			if !strings.HasPrefix(recordType, "manifest.") || recordType == string(RecordTypeDependency) ||
				recordType == string(RecordTypeLabel) || recordType == string(RecordTypeComment) || recordType == string(RecordTypeImportBatch) {
				return fail(fmt.Errorf("invalid full export extension record type %q", recordType))
			}
			if _, duplicate := seen[recordType]; duplicate {
				return fail(fmt.Errorf("duplicate full export extension %q", recordType))
			}
			seen[recordType] = struct{}{}
			before := emitter.records
			err := extension.Stream(ctx, snapshot.GenerationID, func(record any) error {
				encoded, err := json.Marshal(record)
				if err != nil {
					return err
				}
				var header struct {
					RecordType string `json:"_type"`
				}
				if err := json.Unmarshal(encoded, &header); err != nil {
					return err
				}
				if header.RecordType != recordType {
					return fmt.Errorf("extension %s emitted record type %q", recordType, header.RecordType)
				}
				return emitter.emitRaw(encoded)
			})
			if err != nil {
				return fail(err)
			}
			if recordType == string(RecordTypeHistory) {
				historyCount += emitter.records - before
			}
		}
	}
	if err := file.Sync(); err != nil {
		return fail(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}

	staged.report = ExportReport{
		Schema: InterchangeExportSchema, Repository: options.Repository, Full: options.Full,
		EvaluatedAt: options.EvaluatedAt.Format(time.RFC3339), Output: "stdout",
		IssueCount: len(snapshot.Issues), DependencyCount: len(snapshot.Dependencies), LabelCount: len(snapshot.Labels),
		CommentCount: len(snapshot.Comments), MemoryCount: len(snapshot.Memories), BatchCount: len(snapshot.Batches),
		HistoryCount: historyCount, RecordCount: emitter.records, ByteCount: emitter.bytes,
		SHA256: hex.EncodeToString(hasher.Sum(nil)), Evidence: snapshot.Evidence, Diagnostics: []ExportDiagnostic{},
	}
	return staged, nil
}

type interchangeEmitter struct {
	ctx     context.Context
	writer  io.Writer
	limits  InterchangeLimits
	records int
	bytes   int64
}

func (e *interchangeEmitter) emit(value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return e.emitRaw(encoded)
}

func (e *interchangeEmitter) emitRaw(encoded []byte) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if !json.Valid(encoded) {
		return fmt.Errorf("interchange record is not valid JSON")
	}
	if int64(len(encoded)) > e.limits.MaxRecordBytes {
		return fmt.Errorf("interchange record exceeds %d bytes", e.limits.MaxRecordBytes)
	}
	if e.records >= e.limits.MaxRecords {
		return fmt.Errorf("interchange stream exceeds %d records", e.limits.MaxRecords)
	}
	lineBytes := int64(len(encoded) + 1)
	if e.bytes+lineBytes > e.limits.MaxStreamBytes {
		return fmt.Errorf("interchange stream exceeds %d bytes", e.limits.MaxStreamBytes)
	}
	if _, err := e.writer.Write(encoded); err != nil {
		return err
	}
	if _, err := e.writer.Write([]byte{'\n'}); err != nil {
		return err
	}
	e.records++
	e.bytes += lineBytes
	return nil
}
