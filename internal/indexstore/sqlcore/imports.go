package sqlcore

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) ListImportContributions(ctx context.Context, repository string, query indexstore.ImportContributionQuery) (indexstore.ImportContributionPage, error) {
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return indexstore.ImportContributionPage{}, fmt.Errorf("repository is required")
	}
	limit := query.Limit
	if limit <= 0 {
		limit = 1000
	}
	if limit > 5000 {
		limit = 5000
	}
	clauses := []string{"repository=?"}
	args := []any{repository}
	if value := strings.TrimSpace(query.BatchID); value != "" {
		clauses = append(clauses, "batch_id=?")
		args = append(args, value)
	}
	if value := strings.TrimSpace(query.Source); value != "" {
		clauses = append(clauses, "source=?")
		args = append(args, value)
	}
	if value := strings.TrimSpace(query.SourceID); value != "" {
		clauses = append(clauses, "source_id=?")
		args = append(args, value)
	}
	if query.AfterCreatedAt != 0 || strings.TrimSpace(query.AfterEventID) != "" {
		clauses = append(clauses, "(created_at>? OR (created_at=? AND event_id>?))")
		args = append(args, query.AfterCreatedAt, query.AfterCreatedAt, strings.TrimSpace(query.AfterEventID))
	}
	args = append(args, limit+1)
	rows, err := r.q.QueryContext(ctx, `SELECT record_json FROM import_contributions WHERE `+strings.Join(clauses, " AND ")+` ORDER BY created_at, event_id LIMIT ?`, args...)
	if err != nil {
		return indexstore.ImportContributionPage{}, err
	}
	defer rows.Close()
	items := make([]indexstore.ImportContributionRecord, 0, limit+1)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return indexstore.ImportContributionPage{}, err
		}
		record, err := decodeRecord[indexstore.ImportContributionRecord](body, "import contribution")
		if err != nil {
			return indexstore.ImportContributionPage{}, err
		}
		if record.Repository != repository {
			return indexstore.ImportContributionPage{}, fmt.Errorf("%w: import contribution repository disagrees with row key", indexstore.ErrIntegrityViolation)
		}
		items = append(items, record)
	}
	if err := rows.Err(); err != nil {
		return indexstore.ImportContributionPage{}, err
	}
	page := indexstore.ImportContributionPage{Contributions: items}
	if len(page.Contributions) > limit {
		last := page.Contributions[limit-1]
		page.Contributions = page.Contributions[:limit]
		page.NextCreatedAt, page.NextEventID = last.CreatedAt, last.EventID
	}
	return page, nil
}
