package cliapp

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

func TestOutputTransactionStaysInMemoryBelowThreshold(t *testing.T) {
	transaction := NewOutputTransaction(1024, t.TempDir())
	defer transaction.Close()

	if _, err := transaction.Write([]byte("small payload")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if path := transaction.SpoolPath(); path != "" {
		t.Fatalf("expected no spool file, got %q", path)
	}
	var out bytes.Buffer
	if err := transaction.CommitTo(context.Background(), &out); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if out.String() != "small payload" {
		t.Fatalf("committed %q", out.String())
	}
}

func TestOutputTransactionSpillsAndCleansUp(t *testing.T) {
	transaction := NewOutputTransaction(8, t.TempDir())
	payload := strings.Repeat("x", 64)
	if _, err := transaction.Write([]byte(payload)); err != nil {
		t.Fatalf("write: %v", err)
	}
	spool := transaction.SpoolPath()
	if spool == "" {
		t.Fatal("expected the transaction to spill to a temporary file")
	}
	info, err := os.Stat(spool)
	if err != nil {
		t.Fatalf("stat spool: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("spool permissions = %o, want 600", mode)
	}

	var out bytes.Buffer
	if err := transaction.CommitTo(context.Background(), &out); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if out.String() != payload {
		t.Fatalf("committed %d bytes, want %d", out.Len(), len(payload))
	}
	if err := transaction.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Fatalf("spool file must be removed, stat err = %v", err)
	}
}

// Cancellation before commit must leave the destination completely untouched:
// a canceled command never emits partial output.
func TestOutputTransactionCancellationLeavesDestinationUntouched(t *testing.T) {
	transaction := NewOutputTransaction(8, t.TempDir())
	defer transaction.Close()
	if _, err := transaction.Write([]byte(strings.Repeat("y", 64))); err != nil {
		t.Fatalf("write: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	if err := transaction.CommitTo(ctx, &out); err == nil {
		t.Fatal("expected commit to fail after cancellation")
	}
	if out.Len() != 0 {
		t.Fatalf("destination must stay untouched, got %q", out.String())
	}
}

func TestOutputTransactionRejectsUseAfterClose(t *testing.T) {
	transaction := NewOutputTransaction(0, t.TempDir())
	if err := transaction.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := transaction.Write([]byte("late")); err == nil {
		t.Fatal("expected a write after close to fail")
	}
	if err := transaction.CommitTo(context.Background(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected a commit after close to fail")
	}
}
