package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
)

func TestInterchangeExportCLISeparatesPayloadAndJSONReport(t *testing.T) {
	path := seedHierarchyCLIIndex(t)
	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"export", "--repo-addr", "repo", "--index-db", path, "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(stdout.Bytes()))
	count := 0
	for scanner.Scan() {
		count++
		var header struct {
			RecordType string `json:"_type"`
			Schema     string `json:"schema"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &header); err != nil {
			t.Fatalf("payload line %d: %v", count, err)
		}
		if header.RecordType != "issue" || header.Schema != "" {
			t.Fatalf("payload line %d is not pure issue JSONL: %s", count, scanner.Bytes())
		}
	}
	if err := scanner.Err(); err != nil || count != 5 {
		t.Fatalf("payload count=%d err=%v", count, err)
	}
	var report beads.ExportReport
	if err := json.Unmarshal(stderr.Bytes(), &report); err != nil {
		t.Fatalf("report stderr=%q err=%v", stderr.String(), err)
	}
	if report.Schema != beads.InterchangeExportSchema || report.RecordCount != 5 || report.Output != "stdout" || !report.Evidence.Authoritative {
		t.Fatalf("report=%#v", report)
	}
}

func TestInterchangeExportCLIFileOutputAndTextReport(t *testing.T) {
	indexPath := seedHierarchyCLIIndex(t)
	outputPath := filepath.Join(t.TempDir(), "interchange.jsonl")
	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"export", "--repo-addr", "repo", "--index-db", indexPath, "--full", "--out", outputPath})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if stdout.Len() != 0 || len(payload) == 0 || !strings.HasPrefix(stderr.String(), beads.InterchangeExportSchema+"\t") ||
		!strings.Contains(stderr.String(), "\tfull=true\toutput="+outputPath+"\t") {
		t.Fatalf("stdout=%q stderr=%q payload=%q", stdout.String(), stderr.String(), payload)
	}
}

func TestInterchangeExportCLIIncompleteIndexWritesNoPayload(t *testing.T) {
	path := seedHierarchyCLIIndex(t)
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	key := indexstore.CursorKey{Repository: "repo", Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessStale,
			SemanticState: indexstore.CompletenessStale, ScanGeneration: "generation", ObservedAt: time.Unix(3, 0).UTC()})
	}); err != nil {
		store.Close()
		t.Fatal(err)
	}
	store.Close()

	cmd := newRootCmd()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"export", "--repo-addr", "repo", "--index-db", path})
	err = cmd.Execute()
	if err == nil || commandErrorExitCode(err) != exitIncomplete || stdout.Len() != 0 {
		t.Fatalf("incomplete err=%v exit=%d stdout=%q", err, commandErrorExitCode(err), stdout.String())
	}
}
