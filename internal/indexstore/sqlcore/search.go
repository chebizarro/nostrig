package sqlcore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	lexical "github.com/chebizarro/nostrig/internal/search"
)

type searchCursor struct {
	Version     string `json:"version"`
	Generation  string `json:"generation"`
	QueryDigest string `json:"query_digest"`
	Score       int64  `json:"score"`
	TaskID      string `json:"task_id"`
}

func (r *readTx) SearchTasks(ctx context.Context, generationID string, query indexstore.SearchQuery) (indexstore.SearchPage, error) {
	terms, err := lexical.NormalizeQuery(query.Text)
	if err != nil {
		return indexstore.SearchPage{}, err
	}
	if len(terms) == 0 {
		return indexstore.SearchPage{}, fmt.Errorf("search query has no lexical terms")
	}
	filterInput := query.Filter
	filterInput.Limit, filterInput.Cursor = 0, ""
	filterInput.Sort, filterInput.Direction = "", ""
	filter, _, err := normalizeTaskQuery(filterInput)
	if err != nil {
		return indexstore.SearchPage{}, err
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultTaskQueryLimit
	}
	if limit < 1 || limit > maxTaskQueryLimit {
		return indexstore.SearchPage{}, fmt.Errorf("search limit must be between 1 and %d", maxTaskQueryLimit)
	}
	filterIdentity := filter
	filterIdentity.Limit, filterIdentity.Cursor, filterIdentity.Sort, filterIdentity.Direction = 0, "", "", ""
	identity, err := json.Marshal(struct {
		Terms  []string             `json:"terms"`
		Filter indexstore.TaskQuery `json:"filter"`
	}{terms, filterIdentity})
	if err != nil {
		return indexstore.SearchPage{}, err
	}
	queryDigest := indexstore.DigestBytes(identity)

	where, args := compileTaskPredicates(generationID, filter)
	if r.useFTS {
		hashes := make([]string, len(terms))
		for i, term := range terms {
			hashes[i] = lexical.HashToken(term)
		}
		// The accelerator narrows candidates and does nothing else. Which engine
		// spells that narrowing which way is the dialect's business; that it
		// never contributes to the ORDER BY below is this package's.
		predicate, predicateArgs := r.d.SearchCandidatePredicate(hashes)
		where += ` AND EXISTS (SELECT 1 FROM task_search_fts WHERE repository=p.repository AND generation_id=p.generation_id AND task_id=p.task_id AND ` + predicate + `)`
		args = append(args, predicateArgs...)
	} else {
		for _, term := range terms {
			where += ` AND instr(d.hashed_tokens, ?) > 0`
			args = append(args, " "+lexical.HashToken(term)+" ")
		}
	}
	rows, err := r.q.QueryContext(ctx, `SELECT p.record_json, d.document_json, d.query_digest
		FROM task_projections p JOIN task_search_documents d
		ON d.repository=p.repository AND d.generation_id=p.generation_id AND d.task_id=p.task_id
		WHERE `+where, args...)
	if err != nil {
		return indexstore.SearchPage{}, err
	}
	hits := make([]indexstore.SearchHit, 0)
	for rows.Next() {
		var recordBody, documentBody []byte
		var storedDigest string
		if err := rows.Scan(&recordBody, &documentBody, &storedDigest); err != nil {
			rows.Close()
			return indexstore.SearchPage{}, err
		}
		record, canonicalDocument, err := decodeQueryTask(recordBody, filter.Repository, generationID)
		if err != nil {
			rows.Close()
			return indexstore.SearchPage{}, err
		}
		document, expectedJSON, digest, err := indexstore.CanonicalTaskQueryDocument(record)
		if err != nil {
			rows.Close()
			return indexstore.SearchPage{}, err
		}
		storedJSON, err := indexstore.CanonicalJSON(documentBody)
		if err != nil || !bytes.Equal(storedJSON, expectedJSON) || digest != storedDigest || digest != record.QueryDigest || canonicalDocument.Key != document.Key {
			rows.Close()
			return indexstore.SearchPage{}, fmt.Errorf("%w: search document disagrees with task %s", indexstore.ErrIntegrityViolation, record.Key.TaskID)
		}
		// The scope predicates live inside the projected checkpoint rather than
		// in a column, so the SQL WHERE clause above cannot carry them. A search
		// that skipped this filtered by text and then quietly ignored the cycle,
		// project, or team the caller also asked for -- which is what a listing
		// of the same filter would have honoured.
		match, err := taskMatchesScopes(record, filter)
		if err != nil {
			rows.Close()
			return indexstore.SearchPage{}, err
		}
		if !match {
			continue
		}
		if !lexical.ContainsAll(document.Search, terms) {
			if r.useFTS {
				rows.Close()
				return indexstore.SearchPage{}, fmt.Errorf("%w: FTS candidate omitted a literal term", indexstore.ErrIntegrityViolation)
			}
			continue
		}
		score, matched := lexical.Score(document.Search, terms)
		hits = append(hits, indexstore.SearchHit{Task: record, Score: score, MatchedFields: matched, Snippet: lexical.Snippet(document.Search, matched)})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return indexstore.SearchPage{}, err
	}
	if err := rows.Close(); err != nil {
		return indexstore.SearchPage{}, err
	}
	for _, hit := range hits {
		if err := validateTaskQueryProjection(ctx, r.q, hit.Task, r.useFTS); err != nil {
			return indexstore.SearchPage{}, err
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Task.Key.TaskID < hits[j].Task.Key.TaskID
	})
	start := 0
	if query.Cursor != "" {
		cursor, err := decodeSearchCursor(query.Cursor)
		if err != nil || cursor.Version != "v1" || cursor.Generation != generationID || cursor.QueryDigest != queryDigest {
			return indexstore.SearchPage{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
		found := false
		for i, hit := range hits {
			if hit.Task.Key.TaskID == cursor.TaskID && hit.Score == cursor.Score {
				start, found = i+1, true
				break
			}
		}
		if !found {
			return indexstore.SearchPage{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
	}
	end := start + limit
	if end > len(hits) {
		end = len(hits)
	}
	page := indexstore.SearchPage{Terms: append([]string(nil), terms...), Hits: append([]indexstore.SearchHit(nil), hits[start:end]...)}
	if page.Hits == nil {
		page.Hits = []indexstore.SearchHit{}
	}
	if end < len(hits) {
		last := hits[end-1]
		page.NextCursor, err = encodeSearchCursor(searchCursor{Version: "v1", Generation: generationID, QueryDigest: queryDigest, Score: last.Score, TaskID: last.Task.Key.TaskID})
		if err != nil {
			return indexstore.SearchPage{}, err
		}
	}
	return page, nil
}

func encodeSearchCursor(cursor searchCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
func decodeSearchCursor(value string) (searchCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return searchCursor{}, err
	}
	var cursor searchCursor
	err = json.Unmarshal(raw, &cursor)
	return cursor, err
}
