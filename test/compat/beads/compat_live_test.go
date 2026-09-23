//go:build manifest_compat_live

package beads

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/dependency"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/testsupport/liveacceptance"
)

// This file is the live tier's adapter between the workflow corpus and real
// relay infrastructure.
//
// It is behind its own build tag because it needs Docker, three relays, and a
// built binary that the untagged build has none of. Everything it supplies is
// execution and evidence: scenario semantics, normalization, and comparison
// stay in the corpus package, so a live scenario is compared by exactly the
// code that compares a hermetic one.
//
// It never calls t.Skip. A live tier that skipped when its prerequisites were
// missing would report success for a run that certified nothing, which is the
// specific failure mode `make compat-live` exists to prevent.

var updateLive = flag.Bool("update-live", false, "author live goldens from the current behavior")

const (
	// liveRelaysEnv holds the three disposable relay URLs.
	liveRelaysEnv = "MANIFEST_COMPAT_LIVE_RELAYS"
	// liveArtifactEnv is where captures and redacted diagnostics are retained.
	liveArtifactEnv = "MANIFEST_COMPAT_LIVE_ARTIFACTS"

	liveSourceRepoID      = "live-source"
	liveDestinationRepoID = "live-destination"
	liveRestartRepoID     = "live-restart"

	liveLeaseDefaultSeconds = 300
	liveLeaseMaxSeconds     = 3600
)

// liveEnvironment is the infrastructure one live run shares across scenarios.
//
// Actors, repositories, policies, and the coordinator are built once: a run
// that rebuilt them per scenario would spend its time on setup and would stop
// proving that state authored by one command is visible to the next.
type liveEnvironment struct {
	relays      []string
	server      liveacceptance.Actor
	client      liveacceptance.Actor
	service     *liveacceptance.Service
	binary      string
	artifactDir string

	sourceRepo      string
	destinationRepo string
	// restartRepo is written only by the scenario that stops and starts the
	// coordinator. The corpus shares one coordinator and one relay set, so a
	// scenario that leaves tasks behind in a repository another scenario reads
	// would change that scenario's goldens without changing its manifest.
	restartRepo string
	policy      map[string]livePolicyReference

	// coordinatorIndex is the service's own indexed projection. A coordinator
	// validates a dependency mutation against an indexed generation, so
	// without one it refuses every edge as dependency_policy_unresolved.
	coordinatorIndex string
	// dependencyPolicies are the strict per-repository policy documents the
	// coordinator enforces edge mutations against.
	dependencyPolicies []string
}

// livePolicyReference is the immutable policy evidence bd cites on import.
type livePolicyReference struct {
	Coordinate string
	EventID    string
}

// requireEnv fails the run rather than skipping it.
func requireEnv(t *testing.T, name string) string {
	t.Helper()
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		t.Fatalf("%s is required; make compat-live sets it and never skips when it is absent", name)
	}
	return value
}

func newLiveEnvironment(t *testing.T) *liveEnvironment {
	t.Helper()
	ctx := context.Background()

	binary, err := ResolveBinary(os.Getenv(BinaryEnv))
	if err != nil {
		t.Fatalf("the live tier runs the built binary: %v", err)
	}
	relays := splitLiveRelays(requireEnv(t, liveRelaysEnv))
	if len(relays) != 3 {
		t.Fatalf("%s must name exactly three disposable relays, got %d", liveRelaysEnv, len(relays))
	}
	artifactDir := requireEnv(t, liveArtifactEnv)
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// The coordinator owns both repositories, so one signer is the repository
	// owner, the policy author, and the coordination epoch authority. Splitting
	// them would exercise nothing this corpus asserts and would need a second
	// published announcement per repository.
	server, err := liveacceptance.NewActor("coordinator")
	if err != nil {
		t.Fatal(err)
	}
	client, err := liveacceptance.NewActor("operator")
	if err != nil {
		t.Fatal(err)
	}
	environment := &liveEnvironment{
		relays: relays, server: server, client: client, binary: binary,
		artifactDir:     artifactDir,
		sourceRepo:      manifestnostr.RepoAddress(server.PubKey, liveSourceRepoID),
		destinationRepo: manifestnostr.RepoAddress(server.PubKey, liveDestinationRepoID),
		restartRepo:     manifestnostr.RepoAddress(server.PubKey, liveRestartRepoID),
		policy:          map[string]livePolicyReference{},
	}

	// Readiness is proved by an accepted publication, not a TCP connect: a
	// relay container answers connections before it will store an event.
	readyCtx, cancelReady := context.WithTimeout(ctx, 60*time.Second)
	defer cancelReady()
	if err := liveacceptance.WaitRelays(readyCtx, relays, server.Signer); err != nil {
		t.Fatalf("relays did not become ready: %v", err)
	}

	for _, repository := range environment.repositories() {
		environment.publishRepositoryAnnouncement(t, repository)
		environment.policy[repository] = environment.publishRepositoryPolicy(t, repository)
		environment.dependencyPolicies = append(environment.dependencyPolicies, environment.writeDependencyPolicy(t, repository))
	}
	environment.coordinatorIndex = environment.initializeCoordinatorIndex(t)

	environment.startCoordinator(t)
	return environment
}

// publishRepositoryAnnouncement publishes the kind-30617 announcement the
// coordinator resolves a repository through. Without it every mutation is
// refused as repo_unresolved, which reads as a bd failure rather than as
// missing infrastructure.
func (e *liveEnvironment) publishRepositoryAnnouncement(t *testing.T, repository string) {
	t.Helper()
	coordinate, err := manifestnostr.ParseRepositoryAddress(repository)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(manifestnostr.KindRepositoryAnnouncement),
		CreatedAt: gonostr.Timestamp(time.Now().Unix()),
		Tags: gonostr.Tags{
			{"d", coordinate.RepoID},
			{"name", coordinate.RepoID},
			{"description", "disposable bd compatibility live repository"},
			{"relays", strings.Join(e.relays, " ")},
		},
	}
	e.publish(t, e.server, event)
}

// publishRepositoryPolicy publishes the owner-signed kind-30910 policy naming
// the coordinator as the single coordination epoch authority.
func (e *liveEnvironment) publishRepositoryPolicy(t *testing.T, repository string) livePolicyReference {
	t.Helper()
	policy := protocol.RepositoryPolicy{
		Schema:               protocol.SchemaRepositoryPolicyV1,
		Writers:              []string{e.client.PubKey},
		CheckpointPublishers: []string{e.client.PubKey},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode:                protocol.CoordinationCoordinated,
			Authorities:         []string{e.server.PubKey},
			DefaultLeaseSeconds: liveLeaseDefaultSeconds,
			MaxLeaseSeconds:     liveLeaseMaxSeconds,
		},
	}
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	entity := protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: repository, ID: "current", Data: data,
	}
	content, err := json.Marshal(entity)
	if err != nil {
		t.Fatal(err)
	}
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindCollaborationEntity),
		CreatedAt: gonostr.Timestamp(time.Now().Unix()),
		Content:   string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, d},
			{protocol.TagAddress, repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	e.publish(t, e.server, event)
	return livePolicyReference{
		Coordinate: fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, e.server.PubKey, d),
		EventID:    event.ID.Hex(),
	}
}

// writeDependencyPolicy records the strict dependency policy this coordinator
// enforces for one repository.
//
// It is written rather than defaulted because the product refuses to invent
// one: an edge admitted under an assumed policy would be an edge no reviewed
// rule allowed. The document is the compatibility relation set, which is what
// bd's own dependency vocabulary maps onto.
func (e *liveEnvironment) writeDependencyPolicy(t *testing.T, repository string) string {
	t.Helper()
	policy := dependency.CompatibilityPolicyV1(repository)
	body, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := manifestnostr.ParseRepositoryAddress(repository)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.artifactDir, "dependency-policy-"+coordinate.RepoID+".json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// initializeCoordinatorIndex creates the service's indexed projection database.
//
// A deployment keeps this index current with the read-side maintainer; a live
// scenario refreshes it explicitly with a coordinator-sync step, through the
// same verified refresh, so every dependency decision names the generation it
// was made against.
func (e *liveEnvironment) initializeCoordinatorIndex(t *testing.T) string {
	t.Helper()
	path := filepath.Join(e.artifactDir, "coordinator-index.db")
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatalf("initialize coordinator index: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func (e *liveEnvironment) publish(t *testing.T, actor liveacceptance.Actor, event *gonostr.Event) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := actor.Signer.SignEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if err := manifestnostr.PublishResultError(manifestnostr.NewPublisher().Publish(ctx, e.relays, actor.Signer, []*gonostr.Event{event})); err != nil {
		t.Fatalf("publish kind %d: %v", event.Kind, err)
	}
}

// startCoordinator serves both repositories from one authorized instance.
func (e *liveEnvironment) startCoordinator(t *testing.T) {
	t.Helper()
	if err := e.launchCoordinator(context.Background()); err != nil {
		t.Fatalf("start coordinator: %v", err)
	}
	t.Cleanup(func() {
		if e.service == nil {
			return
		}
		if err := e.service.Close(context.Background()); err != nil {
			t.Errorf("stop coordinator: %v", err)
		}
	})
}

// stopCoordinator ends the running instance without touching anything durable.
// The command journal, the outbox, the materializer state, and the
// coordinator's index are exactly what the next instance will be given, which
// is the only way to certify that recovery reaches the commands that arrived
// while the service was down.
func (e *liveEnvironment) stopCoordinator(ctx context.Context) error {
	if e.service == nil {
		return fmt.Errorf("the coordinator is already stopped")
	}
	if err := e.service.Close(ctx); err != nil {
		return fmt.Errorf("stop coordinator: %w", err)
	}
	e.service = nil
	return nil
}

// launchCoordinator starts an instance and waits for it to be ready.
//
// The service's lifetime is deliberately not the caller's: ready bounds only
// how long this waits for readiness, while the service runs until it is closed.
// A service started on a step's own context would be cancelled the moment that
// step returned, and the scenario that started it would still pass -- served by
// the work the dying instance had already done.
func (e *liveEnvironment) launchCoordinator(ready context.Context) error {
	if e.service != nil {
		return fmt.Errorf("the coordinator is already running")
	}
	addr, err := liveacceptance.FreeLoopbackAddress()
	if err != nil {
		return err
	}
	repositories := e.repositories()
	options := taskfabric.ServeOptions{
		Relays: e.relays, RepoAddrs: repositories,
		Signer: e.server.Signer, PubKey: e.server.PubKey,
		ObservabilityAddr: addr,
		Authorization: taskfabric.AuthorizationConfig{
			Callers: map[string]taskfabric.CallerPolicy{
				e.client.PubKey: {
					Roles:        []taskfabric.Role{taskfabric.RoleMaintainer, taskfabric.RoleAdmin},
					Repositories: repositories, WorkerID: e.client.PubKey,
				},
			},
		},
		// Dual-write is what makes this tier meaningful. Without it the
		// coordinator publishes only the legacy compatibility projection, and
		// the V3 operations bd's local index materializes are never written:
		// every read would come back empty and the scenario would certify a
		// mutation nobody could see. It is also the configuration that lets
		// the coordinator compare the policy bd cites on import against the
		// policy that was actually published.
		DualWrite: taskfabric.DualWriteConfig{
			Mode:                  taskfabric.ModeDualWrite,
			MaterializerStatePath: filepath.Join(e.artifactDir, "materializer.json"),
			ProtocolVersion:       localindex.DefaultProtocolVersion,
			MaterializerVersion:   localindex.DefaultMaterializerVersion,
			// Coordination is declared alongside mutation because this
			// coordinator is the coordination epoch authority its own published
			// policy names, and certifying a display alias is a coordinated
			// operation: the metadata field that says which alias is the
			// permanent one is authorized under coordination, never under plain
			// mutation. Declaring only mutation made the service refuse the
			// operation it had just decided to make -- the same configuration
			// gap nostrig-2tz found in the shared seed fixture.
			MigrationAuthorization: materializer.AuthorizationDecision{
				Outcome: materializer.AuthorizationAllow,
				// Sorted, as the service requires: an unordered grant is refused
				// at startup rather than normalized.
				Capabilities: []materializer.AuthorityCapability{
					materializer.CapabilityCoordination, materializer.CapabilityMutation,
				},
			},
			PolicyReferences: e.policyReferences(),
		},
		Publication: manifestnostr.ReliablePublisherOptions{
			RequiredRelays: e.relays, AckQuorum: 2,
			OutboxPath:          filepath.Join(e.artifactDir, "outbox.json"),
			PublishTimeout:      5 * time.Second,
			BaseBackoff:         200 * time.Millisecond,
			MaxBackoff:          time.Second,
			MaxAttempts:         3,
			CircuitFailureLimit: 1,
		},
		CommandJournalPath: filepath.Join(e.artifactDir, "commands.json"),
		// A restart re-scans a gift-wrap randomization window of relay
		// history, so the journal has to remember at least that far back; the
		// journal enforces the floor, and naming it here keeps the
		// configuration honest about what it gets.
		CommandRetention: 24 * time.Hour,
		// Dependency validation is a configured capability, not a default: the
		// coordinator needs both the strict policy of each repository it
		// serves and an indexed generation of that repository's graph.
		HierarchyIndexPath:    e.coordinatorIndex,
		DependencyPolicyPaths: append([]string(nil), e.dependencyPolicies...),
	}
	service, err := liveacceptance.StartService(context.Background(), options, addr)
	if err != nil {
		return err
	}
	readyCtx, cancel := context.WithTimeout(ready, 60*time.Second)
	defer cancel()
	if err := service.WaitReady(readyCtx); err != nil {
		_ = service.Close(context.Background())
		return fmt.Errorf("coordinator readiness: %w", err)
	}
	e.service = service
	return nil
}

// repositories are every repository this run announces, in a fixed order.
func (e *liveEnvironment) repositories() []string {
	return []string{e.sourceRepo, e.destinationRepo, e.restartRepo}
}

func (e *liveEnvironment) policyReferences() map[string]taskfabric.PolicyReference {
	references := make(map[string]taskfabric.PolicyReference, len(e.repositories()))
	for _, repository := range e.repositories() {
		references[repository] = taskfabric.PolicyReference{
			Coordinate: e.policy[repository].Coordinate,
			EventID:    e.policy[repository].EventID,
		}
	}
	return references
}

func (e *liveEnvironment) journalPath() string {
	return filepath.Join(e.artifactDir, "commands.json")
}

func (e *liveEnvironment) outboxPath() string {
	return filepath.Join(e.artifactDir, "outbox.json")
}

// LiveWorkspaceFactory builds one scenario's workspace set against the shared
// live infrastructure.
type LiveWorkspaceFactory struct {
	environment *liveEnvironment
}

func (f *LiveWorkspaceFactory) Create(ctx context.Context, scenario Scenario) (Workspace, error) {
	if scenario.Backend.Profile != ProfileRelay {
		return nil, fmt.Errorf("the live tier builds only relay-backed workspaces, got %q", scenario.Backend.Profile)
	}
	root, err := os.MkdirTemp("", "bd-compat-live-"+scenario.Name+"-")
	if err != nil {
		return nil, err
	}
	// The canonical path matters: on macOS a temporary directory is reached
	// through a symlink, and a command that prints its own workspace prints
	// the resolved form.
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	set, err := liveacceptance.NewWorkspaceSet(resolved, f.environment.relays)
	if err != nil {
		_ = os.RemoveAll(resolved)
		return nil, err
	}
	return &LiveWorkspace{environment: f.environment, set: set}, nil
}

// LiveWorkspace is one scenario's filesystem root plus the backend control it
// can perform. It is the only Workspace that resolves runtime values and the
// only one that performs backend actions.
type LiveWorkspace struct {
	environment *liveEnvironment
	set         *liveacceptance.WorkspaceSet
}

func (w *LiveWorkspace) Root() string { return w.set.Root }

// Env deliberately supplies no repository or index. Each step selects its
// workspace by cwd, and bd discovers the strict marker upward from there, so
// the scenario proves workspace discovery instead of being handed the answer.
func (w *LiveWorkspace) Env() map[string]string {
	env := map[string]string{
		"NOSTR_RELAYS": strings.Join(w.environment.relays, ","),
	}
	for name, value := range w.environment.client.ProcessEnvironment() {
		env[name] = value
	}
	return env
}

func (w *LiveWorkspace) Close() error { return w.set.Close() }

// ResolvePlaceholder supplies the per-run values a committed manifest cannot
// hold. None of them is secret.
func (w *LiveWorkspace) ResolvePlaceholder(name Placeholder) (string, bool) {
	switch name {
	case PlaceholderRecipient:
		return w.environment.server.PubKey, true
	case PlaceholderOperator:
		return w.environment.client.PubKey, true
	case PlaceholderSourceRepo:
		return w.environment.sourceRepo, true
	case PlaceholderDestinationRepo:
		return w.environment.destinationRepo, true
	case PlaceholderRestartRepo:
		return w.environment.restartRepo, true
	case PlaceholderPolicy:
		return w.environment.policy[w.environment.sourceRepo].Coordinate, true
	case PlaceholderPolicyEventID:
		return w.environment.policy[w.environment.sourceRepo].EventID, true
	case PlaceholderDestinationPolicy:
		return w.environment.policy[w.environment.destinationRepo].Coordinate, true
	case PlaceholderDestinationPolicyEventID:
		return w.environment.policy[w.environment.destinationRepo].EventID, true
	default:
		return "", false
	}
}

// ExecuteControl performs one backend action. It implements no task semantics:
// creation goes through the product's workspace initialization and sync goes
// through the product's verified refresh.
func (w *LiveWorkspace) ExecuteControl(ctx context.Context, _ Workspace, action BackendAction) (Capture, error) {
	switch action.Kind {
	case BackendCreateWorkspace:
		if err := w.set.CreateNamed(ctx, action.Workspace, action.Repository); err != nil {
			return Capture{}, err
		}
		return Capture{Stdout: []byte(fmt.Sprintf("workspace\t%s\n", action.Workspace))}, nil
	case BackendSyncCoordinator:
		syncCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		report, err := liveacceptance.RefreshUntilQualified(syncCtx, liveacceptance.IndexTarget{
			Name: "coordinator", Repository: action.Repository,
			IndexPath: w.environment.coordinatorIndex, Relays: w.environment.relays,
			MinTasks: action.RequireTasks, MinComments: action.RequireComments,
		})
		if err != nil {
			return Capture{}, err
		}
		return Capture{Stdout: []byte(fmt.Sprintf("coordinator\t%s\n", report.Coverage.State))}, nil
	case BackendStopCoordinator:
		stopCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		if err := w.environment.stopCoordinator(stopCtx); err != nil {
			return Capture{}, err
		}
		return Capture{Stdout: []byte("coordinator\tstopped\n")}, nil
	case BackendStartCoordinator:
		startCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		if err := w.environment.launchCoordinator(startCtx); err != nil {
			return Capture{}, err
		}
		// The service's state, not its address: a golden that named the new
		// port would be a transcript of the machine that ran it.
		return Capture{Stdout: []byte("coordinator\tstarted\n")}, nil
	case BackendSyncWorkspace:
		syncCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		if err := w.set.SyncUntilQualified(syncCtx, action.Workspace, action.RequireTasks, action.RequireComments); err != nil {
			return Capture{}, err
		}
		report, ok := w.set.Report(action.Workspace)
		if action.RequireComplete && !ok {
			return Capture{}, fmt.Errorf("sync of %s produced no qualifying evidence", action.Workspace)
		}
		// The coverage state, not the event count: a count would change with
		// every authored task and make the golden a transcript of the fixture.
		return Capture{Stdout: []byte(fmt.Sprintf("coverage\t%s\n", report.Coverage.State))}, nil
	default:
		return Capture{}, fmt.Errorf("control action %q has no live implementation", action.Kind)
	}
}

// TestBDCompatibilityLiveCorpus drives every live scenario through the real
// binary against real relays.
func TestBDCompatibilityLiveCorpus(t *testing.T) {
	root := corpusRootForLive(t)
	scenarios, err := LoadCorpus(root)
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	if *updateLive {
		if err := EnsureUpdateAllowed(os.Getenv); err != nil {
			t.Fatal(err)
		}
	}

	live := make([]Scenario, 0, len(scenarios))
	for _, scenario := range scenarios {
		if scenario.Tier == TierLive {
			live = append(live, scenario)
		}
	}
	if len(live) == 0 {
		t.Fatal("the live tier ran with no live scenario; make compat-live must never report success for nothing")
	}

	environment := newLiveEnvironment(t)
	executor, err := NewProcessExecutor(environment.binary, filepath.Join(environment.artifactDir, "home"))
	if err != nil {
		t.Fatal(err)
	}

	for _, scenario := range live {
		t.Run(scenario.Name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			// Every scenario begins against a running coordinator. One that
			// exercises an outage may leave the shared service stopped -- by
			// design, or because it failed inside the outage -- and a later
			// scenario must not inherit that as an unexplained failure.
			if environment.service == nil {
				if err := environment.launchCoordinator(ctx); err != nil {
					t.Fatalf("restore coordinator before %s: %v", scenario.Name, err)
				}
			}
			result := Runner{}.Run(ctx, scenario, executor, RunOptions{
				CorpusRoot: root,
				Factory:    &LiveWorkspaceFactory{environment: environment},
				Update:     *updateLive,
			})
			environment.writeDiagnostics(t, scenario.Name, result)
			// A scenario that left the coordinator running must have been
			// served by a coordinator that was actually running. Without this,
			// a service that died mid-scenario could still be reported as a
			// pass, because the steps it had already answered would all check
			// out.
			if environment.service != nil {
				if exited, serviceErr := environment.service.Exited(); exited {
					t.Errorf("the coordinator exited during %s: %v", scenario.Name, serviceErr)
				}
			}
			if !result.Failed() {
				return
			}
			if err := WriteFailureArtifacts(environment.artifactDir, result); err != nil {
				t.Errorf("write failure artifacts: %v", err)
			}
			t.Fatalf("%s\nartifacts: %s", result.FailureSummary(),
				filepath.Join(environment.artifactDir, scenario.Name))
		})
	}
}

// writeDiagnostics retains redacted service evidence beside the captures. It
// runs for a passing scenario too: a live run that passed should still be able
// to say what infrastructure it passed against.
func (e *liveEnvironment) writeDiagnostics(t *testing.T, scenario string, result ScenarioResult) {
	t.Helper()
	journal, journalErr := liveacceptance.CountJSONArray(e.journalPath(), "commands")
	outbox, outboxErr := liveacceptance.CountJSONArray(e.outboxPath(), "entries")
	state := "running"
	serviceError := ""
	switch {
	case e.service == nil:
		// A scenario may deliberately leave the service stopped; saying so is
		// evidence, and reaching into a nil service would not be.
		state = "stopped"
	default:
		if exited, err := e.service.Exited(); exited {
			state = "exited"
			if err != nil {
				serviceError = err.Error()
			}
		}
	}
	notes := []string{fmt.Sprintf("steps completed: %d", len(result.Steps))}
	if result.Err != nil {
		notes = append(notes, "harness error: "+result.Err.Error())
	}
	for _, err := range []error{journalErr, outboxErr} {
		if err != nil {
			notes = append(notes, "evidence count: "+err.Error())
		}
	}
	snapshot := liveacceptance.DiagnosticSnapshot{
		Scenario: scenario, ServiceState: state, ServiceError: serviceError,
		ReadyAddr: e.service.Addr(), Relays: e.relays,
		Actors:      liveacceptance.Identities(e.server, e.client),
		JournalPath: e.journalPath(), JournalCommands: journal,
		OutboxPath: e.outboxPath(), OutboxEntries: outbox,
		Environment: map[string]string{
			"MANIFEST_COMPAT_LIVE_SOURCE_REPO":      e.sourceRepo,
			"MANIFEST_COMPAT_LIVE_DESTINATION_REPO": e.destinationRepo,
			"MANIFEST_COMPAT_LIVE_RESTART_REPO":     e.restartRepo,
			BinaryEnv:                               e.binary,
		},
		Notes: notes,
	}
	path := filepath.Join(e.artifactDir, scenario+"-diagnostics.json")
	if err := liveacceptance.WriteDiagnostics(path, snapshot); err != nil {
		t.Errorf("write diagnostics: %v", err)
	}
}

func corpusRootForLive(t *testing.T) string {
	t.Helper()
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(working, ScenarioDir)); err != nil {
		t.Fatalf("the live tier must run from the corpus root: %v", err)
	}
	return working
}

func splitLiveRelays(raw string) []string {
	var relays []string
	for _, relay := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(relay); trimmed != "" {
			relays = append(relays, trimmed)
		}
	}
	return relays
}
