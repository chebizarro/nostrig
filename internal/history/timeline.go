package history

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

const (
	defaultHistoryLimit = 100
	maxHistoryLimit     = 500
)

type historyCursor struct {
	Version string `json:"version"`
	Digest  string `json:"digest"`
	After   string `json:"after"`
}

func (s Service) Timeline(ctx context.Context, key indexstore.TaskKey, query HistoryQuery) (HistoryResult, error) {
	if (query.Key.Repository != "" || query.Key.TaskID != "") && query.Key != key {
		return HistoryResult{}, fmt.Errorf("history query key does not match requested task")
	}
	loaded, err := s.load(ctx, key)
	if err != nil {
		return HistoryResult{}, err
	}
	if !loaded.exact && !query.AllowIncomplete {
		return HistoryResult{}, incompleteError(loaded.active)
	}
	view, err := replayAudit(ctx, key, loaded.generation, loaded.active, loaded.nodes, nil, query.IncludePayload)
	if err != nil {
		return HistoryResult{}, err
	}
	if loaded.exact {
		if err := verifyFinalProjection(key, loaded.active, view.engine); err != nil {
			return HistoryResult{}, err
		}
	} else {
		view.final.Evidence.Exact = false
		view.final.Evidence.ProvenanceBoundary = loaded.active.SnapshotDigest
	}

	limit := query.Limit
	if limit == 0 {
		limit = defaultHistoryLimit
	}
	if limit < 1 || limit > maxHistoryLimit {
		return HistoryResult{}, fmt.Errorf("history limit must be between 1 and %d", maxHistoryLimit)
	}
	digestParts := []string{loaded.generation, loaded.active.ProjectionRevision}
	for _, entry := range view.entries {
		digestParts = append(digestParts, entry.EventID)
	}
	digest := indexstore.DigestBytes([]byte(strings.Join(digestParts, "\x00")))
	start := 0
	if query.Cursor != "" {
		cursor, err := decodeHistoryCursor(query.Cursor)
		if err != nil || cursor.Version != "v1" || cursor.Digest != digest || !validEventID(cursor.After) {
			return HistoryResult{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
		found := false
		for i, entry := range view.entries {
			if entry.EventID == cursor.After {
				start, found = i+1, true
				break
			}
		}
		if !found {
			return HistoryResult{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
	}
	end := start + limit
	if end > len(view.entries) {
		end = len(view.entries)
	}
	entries := append([]HistoryEntry(nil), view.entries[start:end]...)
	if entries == nil {
		entries = []HistoryEntry{}
	}
	result := HistoryResult{Key: key, Evidence: view.final.Evidence, Entries: entries}
	if end < len(view.entries) {
		result.NextCursor, err = encodeHistoryCursor(historyCursor{Version: "v1", Digest: digest, After: view.entries[end-1].EventID})
		if err != nil {
			return HistoryResult{}, err
		}
	}
	return result, nil
}

func encodeHistoryCursor(cursor historyCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeHistoryCursor(value string) (historyCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return historyCursor{}, err
	}
	var cursor historyCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return historyCursor{}, err
	}
	return cursor, nil
}
