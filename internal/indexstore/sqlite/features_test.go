package sqlite

import (
	"context"
	"path/filepath"
	"testing"
)

func TestFeaturesReportsSelectedSearchBackend(t *testing.T) {
	store, err := Open(context.Background(), filepath.Join(t.TempDir(), "index.db"), Options{SearchMode: SearchForceFallback})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	features := store.Features()
	if features.FTS5Available || features.FTS5Enabled {
		t.Fatalf("forced fallback features=%#v", features)
	}
	if got := (*Store)(nil).Features(); got != (Features{}) {
		t.Fatalf("nil store features=%#v", got)
	}
}
