// The two-surface offline convergence proof.
//
// The Phase 3 acceptance criterion this file answers is a conjunction:
//
//	"Web and CLI clients converge after offline changes and display unresolved
//	 conflicts."
//
// Both halves were already proven, separately and well. The CLI queue is
// proven in Go (internal/mutationqueue), the browser queue is proven in
// TypeScript (web/src/domain/mutation), and both derive eligibility from the
// same exported contract so they cannot disagree about what may be queued.
// Convergence itself is proven at the layer that owns it, the materializer,
// over partitions and every arrival permutation.
//
// What no test did was put a browser and a Go process in ONE scenario, have
// both queue while offline, drain both when the network returns, and compare
// what each ended up believing. That conjunction is what this file is. The
// criteria audit carried it as the offline-convergence PARTIAL; this closes it.
//
// # The shape of the run
//
//	   relay (in process, real sockets, three endpoints)
//	     /hub  -- the coordinator
//	     /cli  -- the Go client, partitionable
//	     /web  -- the browser, partitionable
//
//	coordinator: the real taskfabric.Serve, dual-writing V3 operations
//	CLI:         the real cliapp.Runtime queue and flush
//	browser:     a real headless Chromium running the real web/src modules
//
// Both clients observe the same task. Both are taken offline -- the CLI by
// severing its relay endpoint, the browser by Playwright's browser-enforced
// offline mode -- and both queue a mutation while the other is also offline.
// Both then reconnect and drain. Finally both fold what the relay holds with
// their own materializer and compare a canonical digest of the result.
//
// # Falsifiability
//
// A test like this is worth nothing if it cannot fail, so the same scenario is
// run with one surface's stored envelope corrupted, once per surface, and the
// convergence assertion is required to fail. See TestCorruptingEitherQueue...
package convergence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/testsupport/liveacceptance"
)

const (
	convergenceTaskID = "conv-two-surface"
	hubEndpoint       = "hub"
	// legacyTaskStateKind is the kind 30900 V2 task-state event whose id the
	// coordinator uses as a task's compare-and-swap revision.
	legacyTaskStateKind = 30900
	cliEndpoint         = "cli"
	webEndpoint         = "web"
)

// TestABrowserAndACLIQueueOfflineAndConvergeOnTheSameProjection is the
// conjunction the criterion states.
func TestABrowserAndACLIQueueOfflineAndConvergeOnTheSameProjection(t *testing.T) {
	requireBrowserToolchain(t)
	scenario := newTwoSurfaceScenario(t)

	// (a) Both surfaces derive queue eligibility from the SAME signed contract.
	//
	// Not "both have a rule that looks similar": every probe the exported
	// contract carries is run on both surfaces and the verdicts are compared
	// one for one. A browser that queued something the CLI refuses -- or
	// refused something the CLI queues -- fails here, before any of the rest of
	// the scenario has a chance to hide it.
	scenario.assertBothSurfacesAgreeOnTheContract(t)

	baselineBrowser := scenario.browserObserve(t)
	baselineCLI := scenario.goFold(t)
	if baselineBrowser.Digest != baselineCLI.Digest {
		t.Fatalf("the two surfaces disagreed before either went offline:\n browser=%s\n cli    =%s",
			baselineBrowser.Digest, baselineCLI.Digest)
	}
	t.Logf("baseline projection digest agreed: %s (frontier %d)", baselineCLI.Digest, len(baselineCLI.Frontier))

	// Both surfaces go offline, and stay offline together. The interleaving is
	// the point: a browser queue drained before the CLI ever queued would be
	// two sequential single-surface tests wearing one name.
	scenario.relay.Partition(cliEndpoint)
	scenario.browser.step("offline", nil)

	browserQueueID := scenario.browserQueuesOffline(t, baselineBrowser.SourceEventID)
	cliQueueID := scenario.cliQueuesOffline(t, baselineCLI.Revision)

	scenario.assertBothQueuesHoldExactlyOnePendingEntry(t)

	acceptedBefore := map[string]int{
		cliEndpoint: scenario.relay.Accepted(cliEndpoint),
		webEndpoint: scenario.relay.Accepted(webEndpoint),
	}

	// (b) Both drain on reconnect. Both really put bytes on the wire.
	scenario.relay.Heal(cliEndpoint)
	scenario.browser.step("online", nil)

	browserFlush := scenario.browser.stepList("flush", nil)
	if len(browserFlush) == 0 {
		t.Fatal("the browser flushed nothing; the queued mutation never left the page")
	}
	cliFlush := scenario.cliFlush(t)

	// Publication is asserted against the RELAY's own count of accepted EVENT
	// frames per endpoint, not against either client's report of itself. A
	// client that believed it had published would not move this number.
	if after := scenario.relay.Accepted(webEndpoint); after <= acceptedBefore[webEndpoint] {
		t.Fatalf("the browser accepted %d events before the flush and %d after; "+
			"the browser did not actually publish anything", acceptedBefore[webEndpoint], after)
	}
	if after := scenario.relay.Accepted(cliEndpoint); after <= acceptedBefore[cliEndpoint] {
		t.Fatalf("the CLI accepted %d events before the flush and %d after; "+
			"the Go client enqueued but never published", acceptedBefore[cliEndpoint], after)
	}
	t.Logf("both surfaces published on reconnect: browser %d->%d, cli %d->%d accepted events",
		acceptedBefore[webEndpoint], scenario.relay.Accepted(webEndpoint),
		acceptedBefore[cliEndpoint], scenario.relay.Accepted(cliEndpoint))

	// The browser's drain is accepted by the real coordinator. This was
	// nostrig-mdop's defect and is now a fail-if-REGRESSED guard: the browser
	// cites the compatibility revision, which is a base the coordinator speaks.
	scenario.assertTheBrowsersDrainWasAccepted(t, browserQueueID)

	// The CLI now loses the race, and that is CORRECT rather than a defect.
	// Two surfaces queued against the SAME baseline revision; the browser's
	// comment landed first and moved the task's revision, so the CLI's update is
	// genuinely stale. A compare-and-swap that admitted both would be a lost
	// update. What the criterion requires is that the loser is TOLD, which is
	// the "display unresolved conflicts" half of the conjunction.
	scenario.assertCLIQueueConflictedAndSaidWhy(t, cliQueueID, cliFlush)

	// The operator resolves it the way the product offers: rebase onto the
	// revision that actually won, and flush again. Only the base changes.
	scenario.cliRebasesOntoTheWinningRevision(t, cliQueueID)

	// (c) Both surfaces converge on the same projection, byte for byte.
	//
	// They do -- and the honest reading is that they converge on a state that
	// is missing what the browser queued, because the coordinator refused it.
	// Equal digests are necessary for the criterion and are not sufficient for
	// it, which is exactly why (d) is a separate assertion.
	finalBrowser := scenario.browserObserve(t)
	finalCLI := scenario.goFold(t)
	if finalBrowser.Digest != finalCLI.Digest {
		t.Fatalf("the two surfaces did not converge:\n browser=%s\n cli    =%s\n browser frontier=%v\n cli frontier=%v",
			finalBrowser.Digest, finalCLI.Digest, finalBrowser.Frontier, finalCLI.Frontier)
	}
	if finalCLI.Digest == baselineCLI.Digest {
		t.Fatal("the projection is unchanged after both surfaces drained; nothing was actually applied")
	}
	t.Logf("converged projection digest: %s (frontier %d)", finalCLI.Digest, len(finalCLI.Frontier))

	// (d) Each surface observes the operation the other one queued.
	scenario.assertEachSurfaceSeesTheOthersWork(t, finalBrowser, finalCLI)
}

// --- the scenario ---

type twoSurfaceScenario struct {
	relay       *convergenceRelay
	owner       liveacceptance.Actor
	cliActor    convergenceActor
	webActor    convergenceActor
	coordinator convergenceActor
	repository  string
	browser     *browserSurface
	workspace   string
	indexPath   string
	runtime     *cliapp.Runtime

	createResult json.RawMessage
}

// projection is one surface's folded answer, in the form both surfaces report.
type projection struct {
	Digest   string
	Frontier []string
	// SourceEventID is the V3 checkpoint the projection was seeded from. It
	// names the DELIVERY this view was decoded from and is deliberately NOT a
	// compare-and-swap base: the coordinator holds no kind 30911 id to compare
	// it against. Citing it as one was nostrig-mdop.
	SourceEventID string
	// BaseRevision is the browser's compare-and-swap base: the material revision
	// of the folded V2 projection, which is what a V3 checkpoint publishes as
	// its compatibility revision and what taskfabric.checkTaskBase recomputes
	// from its own authoritative state before comparing.
	BaseRevision string
	// Revision is the kind 30900 V2 task-state event id -- the other vocabulary
	// checkTaskBase accepts, and the one the CLI cites because its index holds
	// that event. A relay-only browser never ingests kind 30900 at all, which is
	// why the browser cannot simply use this and the two surfaces legitimately
	// name the same revision differently.
	Revision     string
	Title        string
	Description  string
	CommentCount int
	Applied      int
}

func newTwoSurfaceScenarioNoBrowser(t *testing.T) *twoSurfaceScenario {
	t.Helper()
	return buildScenario(t, false)
}

func newTwoSurfaceScenario(t *testing.T) *twoSurfaceScenario {
	t.Helper()
	return buildScenario(t, true)
}

func buildScenario(t *testing.T, withBrowser bool) *twoSurfaceScenario {
	t.Helper()
	relay := startConvergenceRelay(t, hubEndpoint, cliEndpoint, webEndpoint)

	owner := newOwnerActor(t)
	cliActor := newConvergenceActor(t, "cli")
	webActor := newConvergenceActor(t, "web")
	coordinator := newConvergenceActor(t, "coordinator")
	repository := fmt.Sprintf("30617:%s:convergence", owner.PubKey)

	policy, err := liveacceptance.PublishCoordinationPolicy(context.Background(),
		[]string{relay.URL(hubEndpoint)}, owner, repository,
		liveacceptance.CoordinationPolicySpec{
			Writers:              []string{owner.PubKey, cliActor.PubKey, webActor.PubKey},
			CheckpointPublishers: []string{coordinator.PubKey},
			Authorities:          []string{coordinator.PubKey},
		})
	if err != nil {
		t.Fatalf("publish the repository policy: %v", err)
	}

	startCoordinator(t, relay, coordinator, repository, policy,
		map[string]convergenceActor{"cli": cliActor, "web": webActor})

	scenario := &twoSurfaceScenario{
		relay: relay, owner: owner, cliActor: cliActor, webActor: webActor,
		coordinator: coordinator, repository: repository,
		workspace: t.TempDir(),
	}
	scenario.indexPath = filepath.Join(t.TempDir(), "cli-index.db")
	scenario.runtime = cliapp.NewRuntime(cliapp.Dependencies{})

	// The task both surfaces will edit. It is created online, by the CLI
	// identity, through the same command transport everything else uses: this
	// is the repository state that exists BEFORE anybody goes offline, so it is
	// setup rather than a claim.
	scenario.createResult = scenario.publishCommand(t, cliActor, "task/create", map[string]any{
		"task_id": convergenceTaskID, "repo_addr": repository,
		"title": "a task two surfaces will edit offline", "description": "seeded online",
	})

	if !withBrowser {
		return scenario
	}
	scenario.browser = startBrowserSurface(t, relay.URL(webEndpoint), map[string]any{
		"repository":          repository,
		"coordinator":         coordinator.PubKey,
		"secret":              webActor.SecretHex,
		"taskId":              convergenceTaskID,
		"protocolVersion":     localindex.DefaultProtocolVersion,
		"materializerVersion": localindex.DefaultMaterializerVersion,
	})
	return scenario
}

// publishCommand runs one online command end to end and fails on refusal.
func (s *twoSurfaceScenario) publishCommand(t *testing.T, actor convergenceActor, method string, params map[string]any) json.RawMessage {
	t.Helper()
	command, err := manifestnostr.BuildContextVMCommand(method, s.coordinator.PubKey, params, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := actor.Signer.SignEvent(context.Background(), command); err != nil {
		t.Fatal(err)
	}
	relays := []string{s.relay.URL(cliEndpoint)}
	waiter, err := taskfabric.PrepareContextVMResponseWait(context.Background(), relays, command, s.coordinator.PubKey, 45*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	if _, err := manifestnostr.NewPublisher().Publish(context.Background(), relays, actor.Signer, []*gonostr.Event{command}); err != nil {
		t.Fatalf("publish %s: %v", method, err)
	}
	response, err := waiter.Wait()
	if err != nil {
		t.Fatalf("%s got no response: %v", method, err)
	}
	if response.ErrorCode != 0 {
		t.Fatalf("%s was refused: code=%d %s", method, response.ErrorCode, response.Error)
	}
	if response.Result == nil {
		return nil
	}
	return *response.Result
}

// --- (a) the shared contract ---

// contractProbe is one queue-eligibility probe the exported contract carries.
type contractProbe struct {
	About        string         `json:"about"`
	CLIOperation string         `json:"cli_operation"`
	Params       map[string]any `json:"params"`
	Error        string         `json:"error"`
}

func (s *twoSurfaceScenario) assertBothSurfacesAgreeOnTheContract(t *testing.T) {
	t.Helper()
	root := repositoryRoot(t)
	body, err := os.ReadFile(filepath.Join(root, "internal", "taskfabric", "testdata", "v1", "mutation-contract.json"))
	if err != nil {
		t.Fatalf("read the exported mutation contract: %v", err)
	}
	var contract struct {
		Probes []contractProbe `json:"queue_probes"`
	}
	if err := json.Unmarshal(body, &contract); err != nil {
		t.Fatal(err)
	}
	if len(contract.Probes) == 0 {
		t.Fatal("the exported contract carries no queue probes, so this assertion would pass vacuously")
	}

	// The browser offers a SUBSET of the CLI's operations, and that subset is
	// pinned here rather than skipped. An operation the browser does not declare
	// answers "unknown CLI operation", which is a different fact from "declared
	// and not queueable" -- and the day the browser starts offering one of
	// these, or stops offering one it does offer, this fails and the ledger has
	// to move.
	notOfferedInTheBrowser := map[string]bool{}
	for _, name := range browserDoesNotOffer {
		notOfferedInTheBrowser[name] = true
	}
	unexpectedlyUnknown := []string{}
	observedUnknown := map[string]bool{}
	unexpectedlyKnown := map[string]bool{}
	for name := range notOfferedInTheBrowser {
		unexpectedlyKnown[name] = true
	}

	disagreements := []string{}
	compared := 0
	for _, probe := range contract.Probes {
		goQueueable := mutationqueue.CheckEligibility(probe.CLIOperation, probe.Params) == nil

		params := probe.Params
		if params == nil {
			params = map[string]any{}
		}
		verdict := s.browser.step("eligibility", map[string]any{
			"operation": probe.CLIOperation,
			"params":    params,
		})
		browserQueueable, ok := verdict["queueable"].(bool)
		if !ok {
			t.Fatalf("the browser answered probe %q with %v, which carries no verdict", probe.About, verdict)
		}
		if browserRefusalReason(verdict) == "unknown CLI operation" {
			observedUnknown[probe.CLIOperation] = true
			if !notOfferedInTheBrowser[probe.CLIOperation] {
				unexpectedlyUnknown = append(unexpectedlyUnknown, probe.CLIOperation)
			}
			delete(unexpectedlyKnown, probe.CLIOperation)
			continue
		}
		if notOfferedInTheBrowser[probe.CLIOperation] {
			delete(unexpectedlyKnown, probe.CLIOperation)
			t.Errorf("the browser now declares %q, which this test recorded as not offered; "+
				"the two surfaces have converged further and the ledger must say so", probe.CLIOperation)
			continue
		}
		compared++
		if goQueueable != browserQueueable {
			disagreements = append(disagreements, fmt.Sprintf(
				"%s (%s): go=%v browser=%v", probe.About, probe.CLIOperation, goQueueable, browserQueueable))
		}
	}
	if len(disagreements) > 0 {
		t.Fatalf("the two surfaces disagree about what the SAME signed contract admits offline:\n  %s",
			strings.Join(disagreements, "\n  "))
	}
	if len(unexpectedlyUnknown) > 0 {
		sort.Strings(unexpectedlyUnknown)
		observed := make([]string, 0, len(observedUnknown))
		for name := range observedUnknown {
			observed = append(observed, name)
		}
		sort.Strings(observed)
		t.Fatalf("the browser no longer declares operations this test expected it to offer: %s\n"+
			"the probed operations the browser does not declare are now: %q",
			strings.Join(unexpectedlyUnknown, ", "), observed)
	}
	if len(unexpectedlyKnown) > 0 {
		names := make([]string, 0, len(unexpectedlyKnown))
		for name := range unexpectedlyKnown {
			names = append(names, name)
		}
		sort.Strings(names)
		t.Fatalf("the contract no longer probes %s, so this test's record of what the browser does not "+
			"offer is stale", strings.Join(names, ", "))
	}
	if compared == 0 {
		t.Fatal("no probe was compared on both surfaces, so this assertion would pass vacuously")
	}
	t.Logf("both surfaces agreed on %d of the %d queue probes in "+
		"internal/taskfabric/testdata/v1/mutation-contract.json; %d name operations the browser does not offer",
		compared, len(contract.Probes), len(contract.Probes)-compared)
}

// browserDoesNotOffer is the exact set of probed CLI operations the browser
// does not declare at all.
//
// It is pinned rather than skipped, in both directions. The browser is
// deliberately a subset of the CLI -- it offers the operations the product puts
// in front of a person in a page -- and "subset" is only a meaningful claim
// while somebody has written down which subset. An operation added to the
// browser fails this list; an operation quietly dropped from the browser fails
// it too.
var browserDoesNotOffer = []string{
	"memory-forget",
	"memory-remember",
	"task-assign",
	"task-claim",
	"task-close",
	"task-comment-edit",
	"task-invent",
	"task-note-add",
	"task-pin",
}

// browserRefusalReason reads the reason out of one eligibility verdict.
func browserRefusalReason(verdict map[string]any) string {
	refusal, _ := verdict["refusal"].(map[string]any)
	reason, _ := refusal["reason"].(string)
	return reason
}

// --- the browser surface ---

func (s *twoSurfaceScenario) browserObserve(t *testing.T) projection {
	t.Helper()
	result := s.browser.step("observe", nil)
	digest, _ := result["digest"].(string)
	if digest == "" {
		t.Fatalf("the browser folded nothing: %v", result)
	}
	frontier := []string{}
	if raw, ok := result["frontier"].([]any); ok {
		for _, value := range raw {
			if text, ok := value.(string); ok {
				frontier = append(frontier, text)
			}
		}
	}
	applied := 0
	if value, ok := result["applied"].(float64); ok {
		applied = int(value)
	}
	if applied == 0 {
		t.Fatalf("the browser applied no operations, so it observed nothing to converge on: %v", result)
	}
	source, _ := result["sourceEventId"].(string)
	base, _ := result["baseRevision"].(string)
	comments := 0
	if value, ok := result["commentCount"].(float64); ok {
		comments = int(value)
	}
	if base == "" {
		t.Fatalf("the browser folded without deriving a compare-and-swap base: %v", result)
	}
	if base == source {
		// If these ever coincided, every assertion below that the browser cites
		// the base rather than the checkpoint would pass vacuously.
		t.Fatalf("the browser's base revision and checkpoint event id are the same string %q, "+
			"so this scenario can no longer tell the two revision spaces apart", base)
	}
	return projection{
		Digest: digest, Frontier: frontier, Applied: applied,
		SourceEventID: source, BaseRevision: base, CommentCount: comments,
	}
}

// browserQueuesOffline queues one mutation in the page while it is offline.
func (s *twoSurfaceScenario) browserQueuesOffline(t *testing.T, _ string) string {
	t.Helper()
	disposition := s.browser.step("submit", map[string]any{
		"operation": "task-comment-add",
		"params":    map[string]any{"task_id": convergenceTaskID, "body": browserCommentBody},
	})
	kind, _ := disposition["kind"].(string)
	if kind != "queued" {
		t.Fatalf("the browser was offline and reported %v; a queued mutation was expected", disposition)
	}
	queueID, _ := disposition["queueId"].(string)
	if queueID == "" {
		t.Fatalf("the browser queued without naming an entry: %v", disposition)
	}
	return queueID
}

const browserCommentBody = "queued in the browser while the network was down"

// --- the Go surface ---

func (s *twoSurfaceScenario) cliQueuesOffline(t *testing.T, baseEventID string) string {
	t.Helper()
	params := map[string]any{
		"task_id":       convergenceTaskID,
		"repo_addr":     s.repository,
		"base_event_id": baseEventID,
		"description":   cliDescription,
	}
	command, err := manifestnostr.BuildContextVMCommand("task/update", s.coordinator.PubKey, params, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.runtime.QueueMutation(context.Background(), cliapp.QueueMutationRequest{
		Mutation: cliapp.MutationRequest{
			CLIOperation: "task-update",
			Params:       params,
			Recipient:    s.coordinator.PubKey,
			Signer:       cliapp.SignerOptions{PrivateKey: s.cliActor.SecretHex},
		},
		WorkspaceRoot: s.workspace,
		Repository:    s.repository,
		Event:         command,
	})
	if err != nil {
		t.Fatalf("the CLI could not queue while offline: %v", err)
	}
	if result.Entry.State != mutationqueue.StatePending {
		t.Fatalf("the CLI queued an entry in state %q, want pending", result.Entry.State)
	}
	return result.Entry.QueueID
}

const cliDescription = "rewritten by the CLI while the network was down"

func (s *twoSurfaceScenario) cliFlush(t *testing.T) cliapp.QueueFlushResult {
	t.Helper()
	// The index the flush proves materialization against is built from the
	// relay by the production local refresh, under the production policy
	// authorizer. A flush with no index would leave every acknowledged entry
	// published-but-unproven, which is a different outcome and would make the
	// drain assertion weaker than it reads.
	s.refreshCLIIndex(t)
	flush, err := s.runtime.FlushMutationQueue(context.Background(), cliapp.FlushMutationQueueRequest{
		WorkspaceRoot: s.workspace,
		IndexPath:     s.indexPath,
		Relays:        []string{s.relay.URL(cliEndpoint)},
		Timeout:       45 * time.Second,
		Signer:        cliapp.SignerOptions{PrivateKey: s.cliActor.SecretHex},
	})
	// A flush error is reported rather than fatal, because one of them is not a
	// failure of the drain: a workspace with no exact replay basis for this
	// task cannot prove materialization locally, and the flush says so. What
	// the drain has to have achieved is asserted on the outcome itself, below.
	if err != nil {
		t.Logf("the CLI flush reported: %v", err)
	}
	return flush
}

func (s *twoSurfaceScenario) assertCLIQueueDrained(t *testing.T, queueID string, flush cliapp.QueueFlushResult) {
	t.Helper()
	if flush.Attempted == 0 {
		t.Fatal("the CLI flush attempted nothing, so the Go surface never drained")
	}
	for _, outcome := range flush.Outcomes {
		if outcome.QueueID != queueID {
			continue
		}
		if !outcome.Published {
			t.Fatalf("the CLI reported %s as unpublished: %+v", queueID, outcome)
		}
		if !outcome.Acknowledged {
			t.Fatalf("the coordinator never acknowledged %s: %+v", queueID, outcome)
		}
		switch outcome.State {
		case mutationqueue.StateMaterialized, mutationqueue.StatePublished:
			return
		default:
			t.Fatalf("the CLI's queued mutation is %q after the flush: %+v", outcome.State, outcome)
		}
	}
	t.Fatalf("the CLI flush reported no outcome for %s: %+v", queueID, flush)
}

func (s *twoSurfaceScenario) assertBothQueuesHoldExactlyOnePendingEntry(t *testing.T) {
	t.Helper()
	pending, err := s.runtime.PendingMutationQueue(context.Background(), s.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("the CLI holds %d pending entries while offline, want 1", len(pending))
	}
	browserPending := 0
	for _, raw := range s.browser.stepList("queue", nil) {
		entry, _ := raw.(map[string]any)
		if entry["state"] == "pending" {
			browserPending++
		}
	}
	if browserPending != 1 {
		t.Fatalf("the browser holds %d pending entries while offline, want 1", browserPending)
	}
	t.Log("both surfaces are holding a signed, unpublished mutation at the same instant")
}

func (s *twoSurfaceScenario) refreshCLIIndex(t *testing.T) {
	t.Helper()
	refreshLocalIndex(t, s.indexPath, s.repository, []string{s.relay.URL(cliEndpoint)})
}

// --- the Go fold ---

// goFold reads this repository's operations off the relay and folds them with
// the production materializer, exactly as the browser folds them with its port.
func (s *twoSurfaceScenario) goFold(t *testing.T) projection {
	t.Helper()
	events := s.relay.Stored()
	operations := []gonostr.Event{}
	checkpoint := ""
	checkpointAt := gonostr.Timestamp(0)
	revision := ""
	revisionAt := gonostr.Timestamp(0)
	for _, event := range events {
		if int(event.Kind) == legacyTaskStateKind {
			for _, tag := range event.Tags {
				if len(tag) >= 2 && tag[0] == "d" && tag[1] == "task:"+convergenceTaskID {
					if event.CreatedAt >= revisionAt {
						revisionAt, revision = event.CreatedAt, event.ID.Hex()
					}
				}
			}
			continue
		}
		// The revision a command compare-and-swaps against is the authority's
		// published checkpoint for this task, which is what both surfaces read
		// their CAS base from.
		if int(event.Kind) == protocol.KindTaskCheckpoint {
			for _, tag := range event.Tags {
				if len(tag) >= 2 && tag[0] == "d" && strings.HasSuffix(tag[1], ":"+convergenceTaskID) {
					if event.CreatedAt >= checkpointAt {
						checkpointAt, checkpoint = event.CreatedAt, event.ID.Hex()
					}
				}
			}
			continue
		}
		if int(event.Kind) != protocol.KindOperation {
			continue
		}
		var envelope struct {
			TaskID     string `json:"task_id"`
			Repository string `json:"repository"`
		}
		if json.Unmarshal([]byte(event.Content), &envelope) != nil {
			continue
		}
		if envelope.TaskID != convergenceTaskID || envelope.Repository != s.repository {
			continue
		}
		operations = append(operations, event)
	}
	sort.SliceStable(operations, func(i, j int) bool {
		if operations[i].CreatedAt == operations[j].CreatedAt {
			return operations[i].ID.Hex() < operations[j].ID.Hex()
		}
		return operations[i].CreatedAt < operations[j].CreatedAt
	})

	task, err := materializer.NewTask(
		materializer.TaskCoordinate{Repository: s.repository, TaskID: convergenceTaskID},
		materializer.Config{
			ProtocolVersion:     localindex.DefaultProtocolVersion,
			MaterializerVersion: localindex.DefaultMaterializerVersion,
		})
	if err != nil {
		t.Fatal(err)
	}
	decision := materializer.AuthorizationDecision{
		Outcome:      materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
	}
	applied := 0
	for index := range operations {
		event := operations[index]
		if task.Apply(&event, decision).Status == materializer.StatusApplied {
			applied++
		}
	}
	state, err := task.State()
	if err != nil {
		t.Fatalf("the Go fold produced no state: %v", err)
	}
	return projection{
		Digest:        goProjectionDigest(t, state, task.Frontier(), task.StateInfo()),
		Frontier:      task.Frontier(),
		SourceEventID: checkpoint,
		Revision:      revision,
		Title:         state.Title,
		Description:   state.Description,
		CommentCount:  len(task.Comments()),
		Applied:       applied,
	}
}

// goProjectionDigest is the Go end of the shared digest.
//
// It is deliberately three facts in a fixed order, encoded by encoding/json.
// The browser computes the same digest with encodeGoJson, which is the
// certified reproduction of this encoder -- so equality here is byte equality
// of a canonical encoding rather than two lenient readers agreeing.
func goProjectionDigest(t *testing.T, state protocol.TaskStateV3, frontier []string, info materializer.StateInfo) string {
	t.Helper()
	if frontier == nil {
		frontier = []string{}
	}
	body, err := json.Marshal(struct {
		State     protocol.TaskStateV3   `json:"state"`
		Frontier  []string               `json:"frontier"`
		StateInfo materializer.StateInfo `json:"state_info"`
	}{State: state, Frontier: frontier, StateInfo: info})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// --- (d) each surface sees the other's work ---

func (s *twoSurfaceScenario) assertEachSurfaceSeesTheOthersWork(t *testing.T, browser, cli projection) {
	t.Helper()
	if browser.Digest != cli.Digest {
		t.Fatalf("browser %s != cli %s", browser.Digest, cli.Digest)
	}

	// The CLI's offline edit is in the state both surfaces fold. That direction
	// of the criterion holds.
	if cli.Description != cliDescription {
		t.Fatalf("the Go fold does not carry the CLI's own offline edit: description=%q", cli.Description)
	}
	t.Log("the browser observes the description the CLI queued offline (equal digests, and the CLI's fold carries it)")

	// And the other direction holds too: the browser's offline comment is in the
	// state the CLI folds. This is the fail-if-REGRESSED counterpart of the guard
	// nostrig-b32c left here -- under nostrig-mdop this count was structurally
	// pinned at zero, because no browser task mutation could ever be accepted.
	if cli.CommentCount != 1 {
		t.Fatalf("the folded state carries %d comment(s), want exactly 1. The browser's offline mutation is "+
			"not reaching the projection, which is the nostrig-mdop regression: check that the browser's "+
			"compare-and-swap base is the compatibility revision", cli.CommentCount)
	}
	if browser.CommentCount != cli.CommentCount {
		t.Fatalf("the browser folds %d comment(s) and the CLI folds %d", browser.CommentCount, cli.CommentCount)
	}
	t.Log("the CLI observes the comment the browser queued offline, and the browser observes the CLI's edit: " +
		"both offline changes survived, and the surface that lost the compare-and-swap was told and recovered")
}

// assertTheBrowsersDrainWasAccepted is the fail-if-REGRESSED guard that
// replaced nostrig-b32c's fail-if-fixed one.
//
// The defect b32c pinned (nostrig-mdop): the browser's compare-and-swap base
// was the kind 30911 V3 checkpoint event it projected the task from --
// web/src/domain/store/repository.ts writes `sourceEventId: event.id` for that
// event and service.ts sent it as `base_event_id`. The coordinator's
// checkTaskBase compares against the kind 30900 V2 event id or against the
// task's compatibility revision, and a 30911 event id is neither. Every browser
// task mutation carrying a revision was therefore refused `stale_revision`,
// offline-queued or not.
//
// The fix is that the browser now cites the compatibility revision -- the
// material revision of the V2 projection, which it can compute from V3 state
// and which checkTaskBase already accepts as a first-class base. A relay-only
// browser still cannot cite the kind 30900 event id, because it never ingests
// that kind; the compatibility revision is the one name for this revision both
// surfaces can compute, and cross-language equality of it is pinned by the
// shared materializer vectors.
//
// If this ever fails with `stale_revision` again, the browser has gone back to
// citing a revision the coordinator does not speak.
func (s *twoSurfaceScenario) assertTheBrowsersDrainWasAccepted(t *testing.T, queueID string) {
	t.Helper()
	for _, raw := range s.browser.stepList("queue", nil) {
		entry, _ := raw.(map[string]any)
		if entry["queueId"] != queueID {
			continue
		}
		state, _ := entry["state"].(string)
		message, _ := entry["error"].(string)
		if strings.Contains(message, "stale_revision") {
			t.Fatalf("REGRESSION (nostrig-mdop): the browser's mutation was refused %q. The browser is "+
				"citing a compare-and-swap base the coordinator does not speak again -- check that "+
				"MutationService.baseRevision reads projection.compatibilityRevision and not sourceEventId", message)
		}
		switch state {
		case "published", "materialized":
			t.Logf("the browser's offline mutation drained and the coordinator accepted it (state %q)", state)
			return
		default:
			t.Fatalf("the browser's queued mutation is %q after the flush, want published or materialized: %v",
				state, entry)
		}
	}
	t.Fatalf("the browser's queue no longer holds %s at all", queueID)
}

// assertCLIQueueConflictedAndSaidWhy is the other half of the criterion.
//
// Both surfaces queued against the same baseline revision and the browser's
// comment landed first, so the CLI's update is genuinely stale. This is a
// correct compare-and-swap refusal, not a defect: admitting both would silently
// drop one operator's work. What the criterion demands is that the losing
// surface is told, in the authority's own words, rather than having its intent
// retried behind the operator's back.
func (s *twoSurfaceScenario) assertCLIQueueConflictedAndSaidWhy(t *testing.T, queueID string, flush cliapp.QueueFlushResult) {
	t.Helper()
	if flush.Attempted == 0 {
		t.Fatal("the CLI flush attempted nothing, so the Go surface never drained")
	}
	for _, outcome := range flush.Outcomes {
		if outcome.QueueID != queueID {
			continue
		}
		if !outcome.Published {
			t.Fatalf("the CLI reported %s as unpublished: %+v", queueID, outcome)
		}
		if outcome.State != mutationqueue.StateConflicted {
			t.Fatalf("the CLI's queued mutation is %q after losing the race to the browser, want conflicted: %+v",
				outcome.State, outcome)
		}
		if !strings.Contains(outcome.Reason, "stale_revision") {
			t.Fatalf("the CLI was refused for %q rather than stale_revision: %+v", outcome.Reason, outcome)
		}
		t.Logf("the CLI lost the compare-and-swap race and was told so: %q", outcome.Reason)
		return
	}
	t.Fatalf("the CLI flush reported no outcome for %s: %+v", queueID, flush)
}

// cliRebasesOntoTheWinningRevision resolves the conflict the way the product
// offers, and flushes again.
//
// Only base_event_id changes: the rebase re-signs the same intent against the
// revision that actually won, which is what makes the CLI's offline edit
// survive losing the race rather than being discarded by it.
func (s *twoSurfaceScenario) cliRebasesOntoTheWinningRevision(t *testing.T, queueID string) {
	t.Helper()
	// The revision that won is read off the relay, not from either client's
	// belief about it: this is the kind 30900 event the coordinator republished
	// when it applied the browser's comment.
	winning := s.goFold(t).Revision
	if winning == "" {
		t.Fatal("the relay holds no V2 task-state event to rebase onto")
	}
	result, err := s.runtime.RebaseQueuedMutation(context.Background(), cliapp.RebaseQueuedMutationRequest{
		WorkspaceRoot: s.workspace,
		QueueID:       queueID,
		BaseEventID:   winning,
		Signer:        cliapp.SignerOptions{PrivateKey: s.cliActor.SecretHex},
	})
	if err != nil {
		t.Fatalf("the CLI could not rebase %s onto %s: %v", queueID, winning, err)
	}
	rebased := result.Entry.QueueID
	if rebased == queueID {
		t.Fatal("the rebase reused the original queue id, so the losing intent is no longer auditable")
	}
	flush := s.cliFlush(t)
	for _, outcome := range flush.Outcomes {
		if outcome.QueueID != rebased {
			continue
		}
		if !outcome.Acknowledged {
			t.Fatalf("the coordinator never acknowledged the rebased %s: %+v", rebased, outcome)
		}
		switch outcome.State {
		case mutationqueue.StateMaterialized, mutationqueue.StatePublished:
			t.Logf("the CLI rebased onto %s and the coordinator accepted the replacement", winning)
			return
		default:
			t.Fatalf("the rebased mutation is %q after the second flush: %+v", outcome.State, outcome)
		}
	}
	t.Fatalf("the second CLI flush reported no outcome for the rebased %s: %+v", rebased, flush)
}

// --- shared helpers ---

// newOwnerActor is the repository owner.
//
// It is a liveacceptance.Actor rather than a convergenceActor because policy is
// published through the shared helper, which takes that type -- and because the
// owner is the one identity in this scenario whose key nothing else needs.
func newOwnerActor(t *testing.T) liveacceptance.Actor {
	t.Helper()
	built, err := liveacceptance.NewActor("owner")
	if err != nil {
		t.Fatal(err)
	}
	return built
}
