package beads

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const ImportBatchesReportSchema = "nostrig.import-batches.v1"

type ImportBatchesReport struct {
	Schema     string              `json:"schema"`
	Repository string              `json:"repository"`
	Batches    []ImportBatchRecord `json:"batches"`
	Evidence   ExportEvidence      `json:"evidence"`
}

func ListImportBatches(ctx context.Context, store indexstore.Store, repository string) (ImportBatchesReport, error) {
	if store == nil {
		return ImportBatchesReport{}, fmt.Errorf("import batch index store is unavailable")
	}
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return ImportBatchesReport{}, fmt.Errorf("repository is required")
	}
	report := ImportBatchesReport{Schema: ImportBatchesReportSchema, Repository: repository, Batches: []ImportBatchRecord{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, repository)
		}
		coverage, err := tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		state, reason := indexstore.AggregateCoverage(coverage, gaps)
		report.Evidence = ExportEvidence{ActiveGeneration: generation, CoverageState: state, CoverageReason: reason, Completeness: state, Authoritative: state == indexstore.CompletenessComplete}
		report.Batches, err = listImportBatchRecords(ctx, tx, repository, report.Evidence)
		return err
	})
	return report, err
}

type batchAccumulator struct {
	record ImportBatchRecord
	actors map[string]struct{}
	ids    map[string]struct{}
	first  int64
	last   int64
}

func listImportBatchRecords(ctx context.Context, tx indexstore.ReadTx, repository string, evidence ExportEvidence) ([]ImportBatchRecord, error) {
	groups := map[string]*batchAccumulator{}
	query := indexstore.ImportContributionQuery{Limit: 1000}
	for {
		page, err := tx.ListImportContributions(ctx, repository, query)
		if err != nil {
			return nil, err
		}
		for _, contribution := range page.Contributions {
			key := contribution.BatchID + "\x00" + contribution.Source
			group := groups[key]
			if group == nil {
				group = &batchAccumulator{record: ImportBatchRecord{
					RecordType: RecordTypeImportBatch, Schema: ImportBatchSchema, Repository: repository,
					BatchID: contribution.BatchID, Source: contribution.Source, SourceDigest: sourceDigest(contribution.BatchID), Evidence: evidence,
				}, actors: map[string]struct{}{}, ids: map[string]struct{}{}, first: contribution.CreatedAt, last: contribution.CreatedAt}
				groups[key] = group
			}
			group.actors[contribution.Actor] = struct{}{}
			group.ids[contribution.EventID] = struct{}{}
			if contribution.CreatedAt < group.first {
				group.first = contribution.CreatedAt
			}
			if contribution.CreatedAt > group.last {
				group.last = contribution.CreatedAt
			}
			if contribution.Source == materializer.RevertImportSource {
				group.record.RevertOperationCount++
			}
			switch contribution.Domain {
			case protocol.DomainComment:
				group.record.CommentOperationCount++
			case protocol.DomainMemory:
				group.record.MemoryOperationCount++
			default:
				group.record.TaskOperationCount++
			}
		}
		if page.NextEventID == "" {
			break
		}
		query.AfterCreatedAt, query.AfterEventID = page.NextCreatedAt, page.NextEventID
	}
	out := make([]ImportBatchRecord, 0, len(groups))
	for _, group := range groups {
		group.record.FirstAcceptedAt = time.Unix(group.first, 0).UTC().Format(time.RFC3339)
		group.record.LastAcceptedAt = time.Unix(group.last, 0).UTC().Format(time.RFC3339)
		for actor := range group.actors {
			group.record.Actors = append(group.record.Actors, actor)
		}
		for id := range group.ids {
			group.record.OperationIDs = append(group.record.OperationIDs, id)
		}
		sort.Strings(group.record.Actors)
		sort.Strings(group.record.OperationIDs)
		out = append(out, group.record)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FirstAcceptedAt != out[j].FirstAcceptedAt {
			return out[i].FirstAcceptedAt < out[j].FirstAcceptedAt
		}
		if out[i].BatchID != out[j].BatchID {
			return out[i].BatchID < out[j].BatchID
		}
		return out[i].Source < out[j].Source
	})
	return out, nil
}

func sourceDigest(batchID string) string {
	value := strings.TrimPrefix(strings.TrimSpace(batchID), "imp-")
	if len(value) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(value); err != nil {
		return ""
	}
	return strings.ToLower(value)
}
