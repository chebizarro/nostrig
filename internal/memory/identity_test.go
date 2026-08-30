package memory_test

import (
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/memory"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestGeneratedMemoryKeyIsStableAndContentSensitive(t *testing.T) {
	repository := "30617:" + strings.Repeat("1", 64) + ":identity-tests"
	seed := memory.IdentitySeed{
		Repository: repository, Scope: protocol.MemoryScopePersonal, Owner: strings.Repeat("2", 64),
		Title: "Useful fact", Body: "body", Tags: []string{"z", "a"},
		SourceTaskIDs:  []string{"task-z", "task-a"},
		SourceEventIDs: []string{strings.Repeat("4", 64), strings.Repeat("3", 64)},
	}
	first, err := memory.GenerateKey(seed)
	if err != nil {
		t.Fatal(err)
	}
	seed.Tags[0], seed.Tags[1] = seed.Tags[1], seed.Tags[0]
	seed.SourceTaskIDs[0], seed.SourceTaskIDs[1] = seed.SourceTaskIDs[1], seed.SourceTaskIDs[0]
	seed.SourceEventIDs[0], seed.SourceEventIDs[1] = seed.SourceEventIDs[1], seed.SourceEventIDs[0]
	second, err := memory.GenerateKey(seed)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || !strings.HasPrefix(first, "auto-") || len(first) != 69 {
		t.Fatalf("unstable auto key: %q %q", first, second)
	}
	seed.Body = "changed"
	third, err := memory.GenerateKey(seed)
	if err != nil {
		t.Fatal(err)
	}
	if third == first {
		t.Fatal("content change did not change auto key")
	}
}

func TestNormalizeLexicalTextIsDeterministic(t *testing.T) {
	if got := memory.NormalizeLexicalText("  Repo\nFACTS\tHere "); got != "repo facts here" {
		t.Fatalf("normalized text = %q", got)
	}
}
