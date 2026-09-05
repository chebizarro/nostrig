package integrationsdk

import (
	"errors"
	"testing"
)

func TestCursorRoundTripRejectsStaleGenerationAndAcceptsLegacyState(t *testing.T) {
	type state struct {
		Position string `json:"position"`
	}
	generation := CursorGeneration("adapter", "configured-origin")
	cursor, err := EncodeCursor(generation, state{Position: "next"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded state
	if err := DecodeCursor(cursor, generation, &decoded); err != nil || decoded.Position != "next" {
		t.Fatalf("decoded=%#v err=%v", decoded, err)
	}
	if err := DecodeCursor(cursor, CursorGeneration("adapter", "other-origin"), &decoded); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale generation error=%v", err)
	}
	decoded = state{}
	if err := DecodeCursor(Cursor(`{"position":"legacy"}`), generation, &decoded); err != nil || decoded.Position != "legacy" {
		t.Fatalf("legacy decoded=%#v err=%v", decoded, err)
	}
}
