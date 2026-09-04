//go:build manifest_acceptance || nostrig_acceptance

package team

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// The live tier of the Phase 2 team acceptance walk.
//
// The hermetic tier runs the same criteria against an in-process scripted
// relay, which is a real websocket but not real relay software. This tier
// publishes the team's whole configuration to disposable relays that a real
// relay implementation is serving, then recovers it into a fresh workspace with
// nothing but a repository coordinate and a relay address.
//
// What it proves that the hermetic tier cannot: that the events this team signs
// are accepted, stored, and re-served by a relay nobody wrote for this test,
// and that the recovery path closes over that relay's real pagination and
// acknowledgement behaviour.
//
// What it deliberately does NOT prove, stated so the ledger cannot overclaim:
// it does not run `taskfabric.Serve`, and it does not exercise ContextVM
// dispatch or NIP-46 signing. Those boundaries have their own live harnesses
// (test/acceptance/three_agent_live_test.go, `make acceptance-live`), and
// duplicating them here would produce a slower copy rather than new evidence.
//
// It skips, loudly, when no relay set is configured. `scripts/run-team-acceptance-live.sh`
// is the entry point that refuses instead of skipping, because a live tier that
// silently skipped in CI would report success for a run that certified nothing.
func TestLiveTeamConfigurationSurvivesRealRelays(t *testing.T) {
	relays := liveRelays(t)
	ctx := context.Background()

	f := newTeamFixture(t)
	f.publishWholeConfiguration()
	f.workItem("task-live-1", f.projectCoordinate, f.cycleCoordinate, false, f.at.Add(time.Hour))

	// Publish every signed event the walk produced to the real relays.
	publisher := nip34.NewPublisher()
	for _, event := range f.published {
		if _, err := publisher.PublishSigned(ctx, relays, event); err != nil {
			t.Fatalf("publish %s: %v", event.ID.Hex(), err)
		}
	}

	// A fresh workspace recovers all of it, from the relays alone.
	indexPath := filepath.Join(t.TempDir(), "live-recovered.db")
	upperBound := time.Now().Add(time.Minute).Unix()

	var lastErr error
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		report, err := f.refresh(indexPath, relays, upperBound, false)
		if err == nil && !report.Incomplete {
			lastErr = nil
			break
		}
		lastErr = err
		time.Sleep(2 * time.Second)
	}
	if lastErr != nil {
		t.Fatalf("relay-direct recovery never completed: %v", lastErr)
	}

	store, _ := f.openIndex(indexPath)
	assertRoles(t, f, store)
	assertWorkflow(t, f, store)
	assertProjects(t, f, store)
	assertCycles(t, f, store)

	// And the recovered workspace can export, with no provider anywhere in the
	// path that produced it.
	var buffer strings.Builder
	report, err := beads.Export(ctx, beads.IndexExportSource{Store: store}, &buffer, beads.ExportOptions{
		Repository: f.repository, EvaluatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("export from a relay-recovered workspace: %v", err)
	}
	if report.IssueCount == 0 {
		t.Fatalf("the live export carried no issues: %+v", report)
	}
}

// liveRelays reads the configured disposable relay set.
func liveRelays(t *testing.T) []string {
	t.Helper()
	var relays []string
	for _, relay := range strings.Split(envutil.Get("MANIFEST_ACCEPTANCE_RELAYS"), ",") {
		if relay = strings.TrimSpace(relay); relay != "" {
			relays = append(relays, relay)
		}
	}
	if len(relays) == 0 {
		t.Skip("live team acceptance requires MANIFEST_ACCEPTANCE_RELAYS; run scripts/run-team-acceptance-live.sh")
	}
	return relays
}
