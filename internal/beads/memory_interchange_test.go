package beads

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	pb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type fixedMemoryExportSource []indexstore.MemoryRecord

func (s fixedMemoryExportSource) ListExportableMemories(context.Context, MemoryExportQuery) ([]indexstore.MemoryRecord, error) {
	return append([]indexstore.MemoryRecord(nil), s...), nil
}

func TestMemoryDocumentParseImportAndFlattenPreservesFrozenBytes(t *testing.T) {
	raw := json.RawMessage(`{"_type":"memory","key":"build/cache","value":"line one\nline two"}`)
	document, err := ParseMemoryDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	reencoded, _ := json.Marshal(document)
	if string(reencoded) != string(raw) {
		t.Fatalf("re-encoded=%s", reencoded)
	}
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":repo"
	ctx := MemoryImportContext{Repository: repository, Owner: owner, BatchID: "batch-1", Policy: "policy", PolicyEventID: strings.Repeat("b", 64)}
	payload, err := MemoryImportIntent(document, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Key != document.Key || payload.Body != document.Value || payload.Title != "" || payload.Scope != protocol.MemoryScopeRepository || payload.Sensitivity != protocol.MemorySensitivityInternal {
		t.Fatalf("payload=%#v", payload)
	}
	operation, err := MemoryImportOperation(document, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if operation.Import == nil || operation.Import.Source != MemoryImportSource || operation.Import.BatchID != "batch-1" || operation.Import.SourceID != document.Key {
		t.Fatalf("import=%#v", operation.Import)
	}
	record := interchangeRecord(document.Key, payload.MemoryID, "", document.Value)
	flattened, err := FlattenMemory(record)
	if err != nil || flattened != document {
		t.Fatalf("flattened=%#v err=%v", flattened, err)
	}
}

func TestMemoryImportOperationReducesAndExportsSameKeyValue(t *testing.T) {
	signer := gonostr.Generate()
	repository := "30617:" + signer.Public().Hex() + ":repo"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	context := MemoryImportContext{Repository: repository, Owner: signer.Public().Hex(), BatchID: "batch-e2e",
		Policy: "30910:" + signer.Public().Hex() + ":" + policyD, PolicyEventID: strings.Repeat("b", 64)}
	document := MemoryDocument{RecordType: "memory", Key: "roundtrip/key", Value: "exact\nvalue"}
	operation, err := MemoryImportOperation(document, context)
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildManifestOperationEvent(operation, time.Unix(50, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(signer); err != nil {
		t.Fatal(err)
	}
	payload, err := MemoryImportIntent(document, context)
	if err != nil {
		t.Fatal(err)
	}
	reducer, err := memoryreducer.New(repository, payload.MemoryID)
	if err != nil {
		t.Fatal(err)
	}
	if result := reducer.Apply(event); result.Status == memoryreducer.ApplyRejected {
		t.Fatalf("apply=%#v", result)
	}
	snapshot, err := reducer.Snapshot(context.Policy, context.PolicyEventID)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalMemoryRecord(indexstore.MemoryRecord{Key: indexstore.MemoryKey{Repository: repository, MemoryID: payload.MemoryID},
		ProjectionGeneration: "generation", Snapshot: snapshot, Frontier: snapshot.Frontier, Completeness: indexstore.CompletenessComplete})
	if err != nil {
		t.Fatal(err)
	}
	flattened, err := FlattenMemory(record)
	if err != nil || flattened != document {
		t.Fatalf("round trip=%#v err=%v", flattened, err)
	}
}

func TestRenderExportWithMemoriesMixedOrderCollisionAndVisibility(t *testing.T) {
	dir := t.TempDir()
	at := time.Unix(100, 0).UTC()
	first := interchangeRecord("shared", "mem-"+strings.Repeat("b", 64), "First", "body")
	second := interchangeRecord("shared", "mem-"+strings.Repeat("a", 64), "", "second")
	expired := interchangeRecord("expired", "mem-"+strings.Repeat("c", 64), "", "gone")
	expires := int64(100)
	expired.Snapshot.ExpiresAt = &expires
	deleted := interchangeRecord("deleted", "mem-"+strings.Repeat("d", 64), "", "gone")
	deleted.Snapshot.Deleted = true
	export := &pb.Export{Issues: []*pb.Issue{{Id: "issue-1", Title: "Issue", Status: pb.Status_STATUS_OPEN}}}
	if err := NewRenderer(dir).RenderExportWithMemories(context.Background(), export,
		fixedMemoryExportSource{first, deleted, second, expired}, MemoryExportOptions{Query: MemoryExportQuery{Repository: "repo", At: at}}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, ".beads", "issues.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var lines []map[string]any
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0]["_type"] != "issue" {
		t.Fatalf("mixed lines=%#v", lines)
	}
	if lines[1]["key"] != "shared~aaaaaaaaaaaaaaaa" || lines[2]["key"] != "shared~bbbbbbbbbbbbbbbb" {
		t.Fatalf("collision keys=%#v %#v", lines[1], lines[2])
	}
	if lines[2]["value"] != "First\n\nbody" {
		t.Fatalf("rich projection=%#v", lines[2])
	}
}

func TestRenderExportWithMemoriesFailsClosedWithoutReplacingFile(t *testing.T) {
	dir := t.TempDir()
	beadsDir := filepath.Join(dir, ".beads")
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(beadsDir, "issues.jsonl")
	if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	private := interchangeRecord("private", "mem-"+strings.Repeat("e", 64), "", "secret")
	private.Snapshot.Sensitivity = protocol.MemorySensitivityPrivate
	if err := NewRenderer(dir).RenderExportWithMemories(context.Background(), &pb.Export{}, fixedMemoryExportSource{private}, MemoryExportOptions{}); err == nil {
		t.Fatal("private memory exported")
	}
	got, _ := os.ReadFile(path)
	if string(got) != "original\n" {
		t.Fatalf("atomic file changed: %q", got)
	}
}

func interchangeRecord(key, memoryID, title, body string) indexstore.MemoryRecord {
	return indexstore.MemoryRecord{Key: indexstore.MemoryKey{Repository: "repo", MemoryID: memoryID},
		Snapshot:     protocol.MemorySnapshotV1{Key: key, Title: title, Body: body, Sensitivity: protocol.MemorySensitivityInternal},
		Completeness: indexstore.CompletenessComplete}
}
