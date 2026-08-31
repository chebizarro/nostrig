package main

import (
	"bytes"
	"errors"
	"testing"
)

func TestImportCommandRegistersBeadsAndListBatches(t *testing.T) {
	cmd := newImportCmd()
	seen := map[string]bool{}
	for _, child := range cmd.Commands() {
		seen[child.Name()] = true
	}
	if !seen["beads"] || !seen["list-batches"] || !seen["memories"] || !seen["taskflow"] {
		t.Fatalf("registered imports=%v", seen)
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
