package main

import (
	"bytes"
	"errors"
	"testing"
)

func TestImportCommandRegistersBeadsListBatchesAndRevert(t *testing.T) {
	cmd := newImportCmd()
	seen := map[string]bool{}
	for _, child := range cmd.Commands() {
		seen[child.Name()] = true
	}
	if !seen["beads"] || !seen["list-batches"] || !seen["revert"] || !seen["memories"] || !seen["taskflow"] ||
		!seen["status"] || !seen["reverse"] || !seen["file"] {
		t.Fatalf("registered imports=%v", seen)
	}
}

func TestImportReverseRejectsNoWaitBeforeOpeningIndex(t *testing.T) {
	cmd := newImportReverseCmd()
	cmd.SetArgs([]string{"imp-batch", "--no-wait"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("--no-wait was accepted")
	}
	var coded *commandExitError
	if !errors.As(err, &coded) || coded.code != exitUsage {
		t.Fatalf("error=%T %v", err, err)
	}
}

func TestImportRevertRejectsNoWaitBeforeOpeningIndex(t *testing.T) {
	cmd := newImportRevertCmd()
	cmd.SetArgs([]string{"imp-batch", "--no-wait"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("--no-wait was accepted")
	}
	var coded *commandExitError
	if !errors.As(err, &coded) || coded.code != exitUsage {
		t.Fatalf("error=%T %v", err, err)
	}
}

func TestBeadsImportRejectsNoWaitBeforeOpeningInputOrIndex(t *testing.T) {
	cmd := newBeadsInterchangeImportCmd()
	cmd.SetArgs([]string{"--no-wait"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("--no-wait was accepted")
	}
	var coded *commandExitError
	if !errors.As(err, &coded) || coded.code != exitUsage {
		t.Fatalf("error=%T %v", err, err)
	}
}
