package sqlcore

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

type duplicateReadCursor struct {
	Version     string `json:"version"`
	Generation  string `json:"generation"`
	QueryDigest string `json:"query_digest"`
	TaskID      string `json:"task_id"`
}

func (r *readTx) ListDuplicates(ctx context.Context, generationID string, query indexstore.DuplicateQuery) (indexstore.DuplicatePage, error) {
	if strings.TrimSpace(generationID) == "" {
		return indexstore.DuplicatePage{}, fmt.Errorf("duplicate query generation is required")
	}
	normalized, digest, err := normalizeDuplicateQuery(query)
	if err != nil {
		return indexstore.DuplicatePage{}, err
	}
	target, err := r.duplicateTask(ctx, normalized.Repository, generationID, normalized.TargetTaskID)
	if err != nil {
		return indexstore.DuplicatePage{}, err
	}
	statement := `SELECT p.record_json FROM task_projections p
		WHERE p.repository=? AND p.generation_id=? AND p.duplicate_of=?`
	args := []any{normalized.Repository, generationID, normalized.TargetTaskID}
	if !normalized.IncludeDeleted {
		statement += ` AND p.deleted=0`
	}
	statement += ` ORDER BY p.task_id`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return indexstore.DuplicatePage{}, err
	}
	links := make([]indexstore.DuplicateLinkRecord, 0)
	documents := make([]indexstore.TaskQueryDocument, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			rows.Close()
			return indexstore.DuplicatePage{}, err
		}
		record, document, err := decodeQueryTask(body, normalized.Repository, generationID)
		if err != nil {
			rows.Close()
			return indexstore.DuplicatePage{}, err
		}
		links = append(links, indexstore.DuplicateLinkRecord{Source: record, DuplicateOf: document.DuplicateOf})
		documents = append(documents, document)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return indexstore.DuplicatePage{}, err
	}
	if err := rows.Close(); err != nil {
		return indexstore.DuplicatePage{}, err
	}
	for i := range links {
		if err := validateTaskQueryProjection(ctx, r.q, links[i].Source, false); err != nil {
			return indexstore.DuplicatePage{}, err
		}
		if documents[i].DuplicateOf != normalized.TargetTaskID {
			return indexstore.DuplicatePage{}, fmt.Errorf("%w: duplicate source target mismatch", indexstore.ErrIntegrityViolation)
		}
	}
	start, err := duplicateCursorStart(normalized.Cursor, generationID, digest, len(links), func(i int) string {
		return links[i].Source.Key.TaskID
	})
	if err != nil {
		return indexstore.DuplicatePage{}, err
	}
	end := start + normalized.Limit
	if end > len(links) {
		end = len(links)
	}
	page := indexstore.DuplicatePage{Target: target, Links: append([]indexstore.DuplicateLinkRecord(nil), links[start:end]...)}
	if page.Links == nil {
		page.Links = []indexstore.DuplicateLinkRecord{}
	}
	if end < len(links) {
		page.NextCursor, err = encodeDuplicateReadCursor(duplicateReadCursor{
			Version: "v1", Generation: generationID, QueryDigest: digest, TaskID: links[end-1].Source.Key.TaskID,
		})
		if err != nil {
			return indexstore.DuplicatePage{}, err
		}
	}
	return page, nil
}

func (r *readTx) ScanDuplicateCandidates(ctx context.Context, generationID string, query indexstore.DuplicateCandidateQuery) (indexstore.DuplicateCandidatePage, error) {
	if strings.TrimSpace(generationID) == "" {
		return indexstore.DuplicateCandidatePage{}, fmt.Errorf("duplicate candidate generation is required")
	}
	normalized, digest, err := normalizeDuplicateCandidateQuery(query)
	if err != nil {
		return indexstore.DuplicateCandidatePage{}, err
	}
	statement := `SELECT p.record_json FROM task_projections p
		JOIN task_search_documents d
		  ON d.repository=p.repository AND d.generation_id=p.generation_id AND d.task_id=p.task_id
		WHERE p.repository=? AND p.generation_id=?`
	args := []any{normalized.Repository, generationID}
	if !normalized.IncludeDeleted {
		statement += ` AND p.deleted=0`
	}
	statement += ` ORDER BY p.task_id`
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return indexstore.DuplicateCandidatePage{}, err
	}
	candidates := make([]indexstore.DuplicateCandidate, 0)
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			rows.Close()
			return indexstore.DuplicateCandidatePage{}, err
		}
		record, document, err := decodeQueryTask(body, normalized.Repository, generationID)
		if err != nil {
			rows.Close()
			return indexstore.DuplicateCandidatePage{}, err
		}
		candidates = append(candidates, indexstore.DuplicateCandidate{Task: record, Document: document})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return indexstore.DuplicateCandidatePage{}, err
	}
	if err := rows.Close(); err != nil {
		return indexstore.DuplicateCandidatePage{}, err
	}
	for i := range candidates {
		if err := validateTaskQueryProjection(ctx, r.q, candidates[i].Task, false); err != nil {
			return indexstore.DuplicateCandidatePage{}, err
		}
	}
	start, err := duplicateCursorStart(normalized.Cursor, generationID, digest, len(candidates), func(i int) string {
		return candidates[i].Task.Key.TaskID
	})
	if err != nil {
		return indexstore.DuplicateCandidatePage{}, err
	}
	end := start + normalized.Limit
	if end > len(candidates) {
		end = len(candidates)
	}
	page := indexstore.DuplicateCandidatePage{Candidates: append([]indexstore.DuplicateCandidate(nil), candidates[start:end]...)}
	if page.Candidates == nil {
		page.Candidates = []indexstore.DuplicateCandidate{}
	}
	if end < len(candidates) {
		page.NextCursor, err = encodeDuplicateReadCursor(duplicateReadCursor{
			Version: "v1", Generation: generationID, QueryDigest: digest, TaskID: candidates[end-1].Task.Key.TaskID,
		})
		if err != nil {
			return indexstore.DuplicateCandidatePage{}, err
		}
	}
	return page, nil
}

func (r *readTx) duplicateTask(ctx context.Context, repository, generationID, taskID string) (indexstore.TaskRecord, error) {
	var body []byte
	if err := r.q.QueryRowContext(ctx, `SELECT record_json FROM task_projections
		WHERE repository=? AND generation_id=? AND task_id=?`, repository, generationID, taskID).Scan(&body); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return indexstore.TaskRecord{}, fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, taskID)
		}
		return indexstore.TaskRecord{}, err
	}
	record, _, err := decodeQueryTask(body, repository, generationID)
	if err != nil {
		return indexstore.TaskRecord{}, err
	}
	if err := validateTaskQueryProjection(ctx, r.q, record, false); err != nil {
		return indexstore.TaskRecord{}, err
	}
	return record, nil
}

func normalizeDuplicateQuery(input indexstore.DuplicateQuery) (indexstore.DuplicateQuery, string, error) {
	query := input
	query.Repository = strings.TrimSpace(query.Repository)
	query.TargetTaskID = strings.TrimSpace(query.TargetTaskID)
	if query.Repository == "" || query.TargetTaskID == "" {
		return query, "", fmt.Errorf("duplicate query repository and target task ID are required")
	}
	if err := normalizeDuplicateLimit(&query.Limit); err != nil {
		return query, "", err
	}
	identity := query
	identity.Limit, identity.Cursor = 0, ""
	body, err := json.Marshal(identity)
	if err != nil {
		return query, "", err
	}
	return query, indexstore.DigestBytes(body), nil
}

func normalizeDuplicateCandidateQuery(input indexstore.DuplicateCandidateQuery) (indexstore.DuplicateCandidateQuery, string, error) {
	query := input
	query.Repository = strings.TrimSpace(query.Repository)
	if query.Repository == "" {
		return query, "", fmt.Errorf("duplicate candidate repository is required")
	}
	if err := normalizeDuplicateLimit(&query.Limit); err != nil {
		return query, "", err
	}
	identity := query
	identity.Limit, identity.Cursor = 0, ""
	body, err := json.Marshal(identity)
	if err != nil {
		return query, "", err
	}
	return query, indexstore.DigestBytes(body), nil
}

func normalizeDuplicateLimit(limit *int) error {
	if *limit == 0 {
		*limit = defaultTaskQueryLimit
	}
	if *limit < 1 || *limit > maxTaskQueryLimit {
		return fmt.Errorf("duplicate query limit must be between 1 and %d", maxTaskQueryLimit)
	}
	return nil
}

func duplicateCursorStart(cursorValue, generationID, digest string, length int, taskID func(int) string) (int, error) {
	if cursorValue == "" {
		return 0, nil
	}
	cursor, err := decodeDuplicateReadCursor(cursorValue)
	if err != nil || cursor.Version != "v1" || cursor.Generation != generationID || cursor.QueryDigest != digest {
		return 0, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
	}
	for i := 0; i < length; i++ {
		if taskID(i) == cursor.TaskID {
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
}

func encodeDuplicateReadCursor(cursor duplicateReadCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeDuplicateReadCursor(value string) (duplicateReadCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return duplicateReadCursor{}, err
	}
	var cursor duplicateReadCursor
	err = json.Unmarshal(raw, &cursor)
	return cursor, err
}
