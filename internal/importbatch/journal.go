package importbatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/chebizarro/nostrig/internal/beads"
)

// JournalSchema names the operational import journal format.
const JournalSchema = "nostrig.import-journal.v1"

// journalHeader is the first line of every journal. It pins the journal to
// one repository and batch so a journal can never replay against the wrong
// import.
type journalHeader struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	BatchID    string `json:"batch_id"`
}

// JournalItem records one durably applied import item. Every field is a pure
// function of the batch and the coordinator's deterministic acknowledgement —
// no timestamps, no local identity — so a resumed run appends exactly the
// lines the uninterrupted run would have written and the two journals end
// byte-identical.
type JournalItem struct {
	ItemKey  string   `json:"item_key"`
	Resource string   `json:"resource"`
	SourceID string   `json:"source_id"`
	Status   string   `json:"status"`
	EventIDs []string `json:"event_ids"`
}

// Journal is the operational resume journal for one import batch: an
// append-only JSONL file, synced after every line.
//
// It is never an authority. The canonical dedupe lives in the coordinator,
// keyed by each item's deterministic command ID; the journal only lets an
// interrupted run skip the local re-submission of work it already saw
// acknowledged, per the developmentautomation exact-artifact precedent. A
// deleted journal costs one round of "already applied" acknowledgements and
// nothing else.
type Journal struct {
	mu        sync.Mutex
	path      string
	file      *os.File
	header    journalHeader
	completed map[string]JournalItem
	order     []string
}

// OpenJournal creates or reopens the journal for one repository and batch.
//
// Reopening validates the pinned header and refuses a journal belonging to a
// different import. A torn final line — a crash between write and sync — is
// truncated away: its item's outcome is unknown, so the item is simply
// re-submitted and the coordinator's deterministic dedupe answers with the
// same event IDs it already assigned.
func OpenJournal(path, repository, batchID string) (*Journal, error) {
	repository, batchID = strings.TrimSpace(repository), strings.TrimSpace(batchID)
	if strings.TrimSpace(path) == "" || repository == "" || batchID == "" {
		return nil, fmt.Errorf("journal path, repository, and batch are required")
	}
	header := journalHeader{Schema: JournalSchema, Repository: repository, BatchID: batchID}
	journal := &Journal{path: path, header: header, completed: map[string]JournalItem{}}
	existing, err := os.ReadFile(path)
	switch {
	case err == nil:
		valid, loadErr := journal.load(existing)
		if loadErr != nil {
			return nil, loadErr
		}
		file, openErr := os.OpenFile(path, os.O_WRONLY, 0o600)
		if openErr != nil {
			return nil, openErr
		}
		if truncErr := file.Truncate(valid); truncErr != nil {
			_ = file.Close()
			return nil, truncErr
		}
		if _, seekErr := file.Seek(valid, 0); seekErr != nil {
			_ = file.Close()
			return nil, seekErr
		}
		journal.file = file
	case os.IsNotExist(err):
		file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr != nil {
			return nil, createErr
		}
		line, marshalErr := json.Marshal(header)
		if marshalErr != nil {
			_ = file.Close()
			return nil, marshalErr
		}
		if _, writeErr := file.Write(append(line, '\n')); writeErr != nil {
			_ = file.Close()
			return nil, writeErr
		}
		if syncErr := file.Sync(); syncErr != nil {
			_ = file.Close()
			return nil, syncErr
		}
		journal.file = file
	default:
		return nil, err
	}
	return journal, nil
}

// load parses existing journal bytes, returning the byte offset of the last
// fully persisted line. Anything after it is a torn tail to truncate.
func (j *Journal) load(raw []byte) (int64, error) {
	var offset int64
	first := true
	for offset < int64(len(raw)) {
		next := bytes.IndexByte(raw[offset:], '\n')
		if next < 0 {
			break // torn tail without newline
		}
		line := raw[offset : offset+int64(next)]
		lineLength := int64(next) + 1
		trimmed := bytes.TrimSpace(line)
		if first {
			var header journalHeader
			if err := json.Unmarshal(trimmed, &header); err != nil || header.Schema != JournalSchema {
				return 0, fmt.Errorf("journal %s is not a %s journal", j.path, JournalSchema)
			}
			if header.Repository != j.header.Repository || header.BatchID != j.header.BatchID {
				return 0, fmt.Errorf("journal %s belongs to batch %s of %s, not batch %s of %s",
					j.path, header.BatchID, header.Repository, j.header.BatchID, j.header.Repository)
			}
			first = false
			offset += lineLength
			continue
		}
		var item JournalItem
		if err := json.Unmarshal(trimmed, &item); err != nil || strings.TrimSpace(item.ItemKey) == "" {
			break // torn or foreign tail; truncate from here
		}
		if _, exists := j.completed[item.ItemKey]; !exists {
			j.order = append(j.order, item.ItemKey)
		}
		j.completed[item.ItemKey] = item
		offset += lineLength
	}
	if first {
		return 0, fmt.Errorf("journal %s carries no header", j.path)
	}
	return offset, nil
}

// Completed reports the durable record for one item key, if any.
func (j *Journal) Completed(itemKey string) (JournalItem, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	item, ok := j.completed[itemKey]
	return item, ok
}

// CompletedCount reports how many items the journal has durably recorded.
func (j *Journal) CompletedCount() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.completed)
}

// Record appends one item durably. It is idempotent per item key.
func (j *Journal) Record(item JournalItem) error {
	if strings.TrimSpace(item.ItemKey) == "" {
		return fmt.Errorf("journal item key is required")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, exists := j.completed[item.ItemKey]; exists {
		return nil
	}
	if item.EventIDs == nil {
		item.EventIDs = []string{}
	} else {
		item.EventIDs = append([]string(nil), item.EventIDs...)
		sort.Strings(item.EventIDs)
	}
	line, err := json.Marshal(item)
	if err != nil {
		return err
	}
	if _, err := j.file.Write(append(line, '\n')); err != nil {
		return err
	}
	if err := j.file.Sync(); err != nil {
		return err
	}
	j.completed[item.ItemKey] = item
	j.order = append(j.order, item.ItemKey)
	return nil
}

// Close releases the journal file.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	return err
}

// JournaledExecutor decorates an import executor with the resume journal.
//
// Prepares pass through untouched — preflight must observe the coordinator.
// Applies consult the journal first: an item the journal already recorded is
// answered locally with its recorded event IDs and marked already-applied, so
// resuming an interrupted import submits exactly the missing remainder and a
// completed import re-runs without producing a single new event.
type JournaledExecutor struct {
	Inner   beads.ImportExecutor
	Journal *Journal
}

func (e *JournaledExecutor) PrepareTask(ctx context.Context, value beads.PlannedTaskImport) (beads.PreparedImportOperation, error) {
	return e.Inner.PrepareTask(ctx, value)
}

func (e *JournaledExecutor) PrepareComment(ctx context.Context, value beads.PlannedCommentImport) (beads.PreparedImportOperation, error) {
	return e.Inner.PrepareComment(ctx, value)
}

func (e *JournaledExecutor) PrepareMemory(ctx context.Context, value beads.PlannedMemoryImport) (beads.PreparedImportOperation, error) {
	return e.Inner.PrepareMemory(ctx, value)
}

func (e *JournaledExecutor) ApplyTask(ctx context.Context, value beads.PlannedTaskImport) (beads.AppliedImportOperation, error) {
	return e.apply(ctx, value.CommandID, "task", value.SourceID, func() (beads.AppliedImportOperation, error) {
		return e.Inner.ApplyTask(ctx, value)
	})
}

func (e *JournaledExecutor) ApplyComment(ctx context.Context, value beads.PlannedCommentImport) (beads.AppliedImportOperation, error) {
	return e.apply(ctx, value.CommandID, "comment", value.SourceID, func() (beads.AppliedImportOperation, error) {
		return e.Inner.ApplyComment(ctx, value)
	})
}

func (e *JournaledExecutor) ApplyMemory(ctx context.Context, value beads.PlannedMemoryImport) (beads.AppliedImportOperation, error) {
	return e.apply(ctx, value.CommandID, "memory", value.SourceID, func() (beads.AppliedImportOperation, error) {
		return e.Inner.ApplyMemory(ctx, value)
	})
}

func (e *JournaledExecutor) apply(_ context.Context, itemKey, resource, sourceID string, inner func() (beads.AppliedImportOperation, error)) (beads.AppliedImportOperation, error) {
	if e.Journal != nil {
		if item, done := e.Journal.Completed(itemKey); done {
			return beads.AppliedImportOperation{EventIDs: append([]string(nil), item.EventIDs...), Already: true}, nil
		}
	}
	applied, err := inner()
	if err != nil {
		return applied, err
	}
	if e.Journal != nil {
		status := "applied"
		if applied.Already {
			status = "already"
		}
		if recordErr := e.Journal.Record(JournalItem{ItemKey: itemKey, Resource: resource, SourceID: sourceID,
			Status: status, EventIDs: applied.EventIDs}); recordErr != nil {
			return applied, fmt.Errorf("import applied but journal write failed: %w", recordErr)
		}
	}
	return applied, nil
}

var _ beads.ImportExecutor = (*JournaledExecutor)(nil)
