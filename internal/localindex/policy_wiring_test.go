package localindex

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/chebizarro/nostrig/internal/coordination"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
)

// The read-side authorizer composition has to attach every resolver the
// families it ingests actually consult.
//
// This is a regression test for a class, not a case. Five seams existed on
// coordination.IndexerAuthorizer and were attached only by unit tests: the
// workflow revision resolver, and the permission resolver used by workflow
// configuration, templates, projects (and conversation links), and delegated
// device keys. A seam nobody attaches is fail-closed, so nothing was ever
// admitted wrongly -- but every one of those families stayed permanently
// unresolved on a real deployment unless the repository owner signed it
// personally, and a workflow-pinned task operation could never be folded at
// all.
//
// The failure mode is quiet by construction: an unresolved event is retried
// forever rather than refused, so it looks like a slow relay rather than a
// missing wire. That is exactly why it is pinned here rather than left to be
// noticed.
func TestIndexedAuthorizerAttachesEveryResolverItsFamiliesConsult(t *testing.T) {
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	authorizer, ok := NewIndexedPolicyAuthorizerWithFetcher(nil, []string{"wss://relay.example"}, store).(*coordination.IndexerAuthorizer)
	if !ok {
		t.Fatal("the indexed composition no longer returns a coordination.IndexerAuthorizer")
	}
	for name, attached := range authorizer.AttachedResolvers() {
		if !attached {
			t.Errorf("the read-side authorizer attaches no %s, so every family that "+
				"consults it stays permanently unresolved", name)
		}
	}
}
