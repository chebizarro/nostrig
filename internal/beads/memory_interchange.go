package beads

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const MemoryImportSource = "beads.v1.0.3"

// MemoryDocument is the frozen Beads 1.0.3 interchange record. It is
// intentionally unable to carry Manifest's richer memory metadata.
type MemoryDocument struct {
	RecordType string `json:"_type"`
	Key        string `json:"key"`
	Value      string `json:"value"`
}

type MemoryExportQuery struct {
	Repository string
	At         time.Time
}

type MemoryExportOptions struct {
	Query MemoryExportQuery
}

type MemoryExportSource interface {
	ListExportableMemories(context.Context, MemoryExportQuery) ([]indexstore.MemoryRecord, error)
}

// IndexMemoryExportSource reads one active generation from an indexstore.
type IndexMemoryExportSource struct{ Store indexstore.Store }

func (s IndexMemoryExportSource) ListExportableMemories(ctx context.Context, query MemoryExportQuery) ([]indexstore.MemoryRecord, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("memory export store is unavailable")
	}
	var records []indexstore.MemoryRecord
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, query.Repository)
		if err != nil || !found {
			return err
		}
		records, err = tx.ListMemories(ctx, generation, indexstore.MemoryQuery{Repository: query.Repository})
		return err
	})
	return records, err
}

// FlattenMemory projects rich Manifest state into the frozen key/value shape.
func FlattenMemory(record indexstore.MemoryRecord) (MemoryDocument, error) {
	if strings.TrimSpace(record.Snapshot.Key) == "" || strings.TrimSpace(record.Key.MemoryID) == "" {
		return MemoryDocument{}, fmt.Errorf("memory identity is required")
	}
	if record.Snapshot.Deleted {
		return MemoryDocument{}, fmt.Errorf("deleted memory %s is not exportable", record.Key.MemoryID)
	}
	if !record.Snapshot.Sensitivity.SupportedPlaintext() {
		return MemoryDocument{}, fmt.Errorf("memory %s has unsupported sensitivity %q", record.Key.MemoryID, record.Snapshot.Sensitivity)
	}
	value := record.Snapshot.Body
	if record.Snapshot.Title != "" {
		value = record.Snapshot.Title + "\n\n" + record.Snapshot.Body
	}
	return MemoryDocument{RecordType: "memory", Key: record.Snapshot.Key, Value: value}, nil
}

// ParseMemoryDocument strictly decodes the exact frozen memory record while
// preserving key and value bytes.
func ParseMemoryDocument(raw json.RawMessage) (MemoryDocument, error) {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	var document MemoryDocument
	if err := decoder.Decode(&document); err != nil {
		return MemoryDocument{}, fmt.Errorf("decode Beads memory: %w", err)
	}
	if document.RecordType != "memory" {
		return MemoryDocument{}, fmt.Errorf("Beads memory _type must be memory")
	}
	if document.Key == "" {
		return MemoryDocument{}, fmt.Errorf("Beads memory key is required")
	}
	return document, nil
}

type MemoryImportContext struct {
	Repository    string
	Owner         string
	Policy        string
	PolicyEventID string
	BatchID       string
}

func (c MemoryImportContext) ImportMetadata(key string) (*protocol.ImportMetadata, error) {
	if strings.TrimSpace(c.BatchID) == "" {
		return nil, fmt.Errorf("memory import batch ID is required")
	}
	return &protocol.ImportMetadata{BatchID: c.BatchID, Source: MemoryImportSource, SourceID: key}, nil
}

// MemoryImportIntent maps Beads memory into the deterministic repository-scope
// Phase 1 default. The caller adds the returned payload and ImportMetadata to a
// signed memory/append operation; projections must never be written directly.
func MemoryImportIntent(document MemoryDocument, importContext MemoryImportContext) (protocol.MemoryAppendPayload, error) {
	if document.RecordType != "memory" {
		return protocol.MemoryAppendPayload{}, fmt.Errorf("Beads memory _type must be memory")
	}
	key, err := protocol.NormalizeMemoryKey(document.Key)
	if err != nil || key != document.Key {
		return protocol.MemoryAppendPayload{}, fmt.Errorf("Beads memory key must already be canonical to preserve it byte-for-byte")
	}
	if _, err := importContext.ImportMetadata(document.Key); err != nil {
		return protocol.MemoryAppendPayload{}, err
	}
	payload := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: document.Key, Scope: protocol.MemoryScopeRepository, ScopeRef: importContext.Repository,
		Owner: strings.ToLower(strings.TrimSpace(importContext.Owner)), Body: document.Value,
		Sensitivity: protocol.MemorySensitivityInternal,
	}
	payload.MemoryID, err = protocol.MemoryID(importContext.Repository, payload)
	if err != nil {
		return protocol.MemoryAppendPayload{}, err
	}
	return payload, nil
}

// MemoryImportOperation creates the canonical unsigned operation intent used by
// import runners before the normal signer/journal/outbox mutation path.
func MemoryImportOperation(document MemoryDocument, importContext MemoryImportContext) (protocol.Operation, error) {
	payload, err := MemoryImportIntent(document, importContext)
	if err != nil {
		return protocol.Operation{}, err
	}
	metadata, err := importContext.ImportMetadata(document.Key)
	if err != nil {
		return protocol.Operation{}, err
	}
	value, err := json.Marshal(payload)
	if err != nil {
		return protocol.Operation{}, err
	}
	return protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: importContext.Repository, Policy: importContext.Policy, PolicyEventID: importContext.PolicyEventID,
		Value: value, Import: metadata,
	}, nil
}
