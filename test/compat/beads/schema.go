// Package beads is the bd workflow compatibility corpus harness.
//
// The corpus certifies that inventoried Beads 1.0.3 workflows run against
// Manifest infrastructure. It certifies Manifest's documented compatibility
// contract, not byte or wire parity with upstream bd: upstream may inform an
// authored expectation, but it is never executed here.
//
// The package is deliberately small and closed:
//
//   - It owns scenario decoding, step ordering, output normalization, and
//     golden comparison.
//   - It owns no command behavior. Commands are run through an Executor the
//     caller supplies, so the in-process seam (cmd/bd's newRootCmd) and the
//     real-process seam (a built bin/bd) certify the same scenarios.
//   - It owns no mutation semantics. A scenario that needs coordinated
//     outcomes drives the existing services; the harness never models a task
//     transition itself.
package beads

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ScenarioSchema is the only accepted scenario manifest schema. A manifest
// without it is rejected rather than interpreted.
const ScenarioSchema = "manifest.bd.compat-scenario.v1"

// Tier is where a scenario executes. The set is closed: a new tier is a
// deliberate contract change, not a manifest typo.
type Tier string

const (
	// TierHermetic runs in process against an isolated workspace, a seeded
	// index, and dry-run mutation requests. It is fast and always on.
	TierHermetic Tier = "hermetic"
	// TierProcess runs a real built binary, certifying argv, cwd, environment,
	// stdin, stdout, stderr, and exit code across the process boundary.
	TierProcess Tier = "process"
	// TierLive runs against real relay infrastructure and is build-tagged.
	TierLive Tier = "live"
)

func (t Tier) Valid() bool {
	switch t {
	case TierHermetic, TierProcess, TierLive:
		return true
	default:
		return false
	}
}

// BackendProfile is the workspace and evidence a scenario runs against. The
// set is closed, and the adapter that builds each profile lives beside the
// command tree in cmd/bd, so a scenario never describes how to build its own
// evidence.
type BackendProfile string

const (
	// ProfileCompleteIndex is a seeded index with proven coverage: reads are
	// authoritative.
	ProfileCompleteIndex BackendProfile = "complete-index"
	// ProfileIncompleteIndex is the same evidence without proven coverage, so
	// every read must qualify or withhold itself.
	ProfileIncompleteIndex BackendProfile = "incomplete-index"
	// ProfileEmptyWorkspace is a bare directory with no Manifest configuration.
	ProfileEmptyWorkspace BackendProfile = "empty-workspace"
	// ProfileFormulaLocal is a complete index plus local formula sources, for
	// the composition surface.
	ProfileFormulaLocal BackendProfile = "formula-local"
	// ProfileCorruptManifest holds an unparseable .manifest/workspace.json, so
	// a command that must not read configuration can be proved not to.
	ProfileCorruptManifest BackendProfile = "corrupt-manifest"
	// ProfileBeadsHintOnly holds a .beads projection and no Manifest
	// workspace. The projection is a location hint and never task authority.
	ProfileBeadsHintOnly BackendProfile = "beads-hint-only"
	// ProfileRelay is real relay infrastructure and is valid only in the live
	// tier.
	ProfileRelay BackendProfile = "relay"
)

func (p BackendProfile) Valid() bool {
	switch p {
	case ProfileCompleteIndex, ProfileIncompleteIndex, ProfileEmptyWorkspace,
		ProfileFormulaLocal, ProfileCorruptManifest, ProfileBeadsHintOnly, ProfileRelay:
		return true
	default:
		return false
	}
}

// BackendSpec selects the evidence a scenario runs against.
type BackendSpec struct {
	Profile BackendProfile `json:"profile"`
	// DryRun declares that every mutation in the scenario must be a dry run.
	// It is an assertion the catalog gate checks against the steps' argv, not
	// a flag the harness injects.
	DryRun bool `json:"dry_run,omitempty"`
}

// BackendActionKind is the closed set of backend operations a scenario may
// drive between commands.
//
// A live workflow needs state that no bd invocation establishes: a second,
// empty repository to import into, and the moment at which a mutation has
// actually propagated far enough for a fresh read to be authoritative. Letting
// a scenario express that as "run this shell command" or "sleep" would put
// backend semantics into the manifest, so the vocabulary is closed and each
// entry names an operation the tier's adapter already knows how to perform.
type BackendActionKind string

const (
	// BackendCreateWorkspace initializes one named, isolated workspace with
	// its own strict marker and empty index.
	BackendCreateWorkspace BackendActionKind = "workspace-create"
	// BackendSyncWorkspace runs the existing verified refresh against the
	// workspace's relays until its evidence qualifies.
	BackendSyncWorkspace BackendActionKind = "sync"
	// BackendSyncCoordinator runs the same verified refresh against the
	// coordinator's own indexed projection.
	//
	// A coordinator validates a dependency mutation against an indexed
	// generation of the repository, not against the relay stream: it must
	// already hold the graph an edge is being added to before it can say
	// whether the edge closes a cycle. A deployment keeps that index current
	// with the read-side maintainer; a scenario says when, so the refusal it
	// asserts is proved against a stated generation rather than a race.
	BackendSyncCoordinator BackendActionKind = "coordinator-sync"
	// BackendStopCoordinator and BackendStartCoordinator bracket a window in
	// which the coordinator is not running.
	//
	// They are two actions rather than one restart because the window is the
	// point. A command published while the service is down must still be
	// executed exactly once when it comes back, recovered from relay history
	// and admitted by the journal rather than by a process that happened to
	// stay up; a restart with no gap in it could never ask for that. The new
	// instance is given the same journal, outbox, materializer state, and
	// index as the old one: this is a restart, not a reconfiguration.
	BackendStopCoordinator  BackendActionKind = "coordinator-stop"
	BackendStartCoordinator BackendActionKind = "coordinator-start"
)

// appliesToCoordinator reports whether an action names the run's own service
// rather than one of the workspaces a scenario creates.
func (k BackendActionKind) appliesToCoordinator() bool {
	switch k {
	case BackendSyncCoordinator, BackendStopCoordinator, BackendStartCoordinator:
		return true
	default:
		return false
	}
}

func (k BackendActionKind) Valid() bool {
	switch k {
	case BackendCreateWorkspace, BackendSyncWorkspace, BackendSyncCoordinator,
		BackendStopCoordinator, BackendStartCoordinator:
		return true
	default:
		return false
	}
}

// BackendAction is one explicit control operation.
//
// It is deliberately not a general escape hatch: it names a workspace and an
// operation, and everything else — which relays, which signer, how long to
// wait, what "qualified" means — belongs to the adapter, which reuses the
// product's own paths for all of it.
type BackendAction struct {
	Kind BackendActionKind `json:"kind"`
	// Workspace is the named workspace the action applies to.
	Workspace string `json:"workspace"`
	// Repository is the address a newly created workspace is bound to.
	Repository string `json:"repository,omitempty"`
	// RequireComplete demands that a sync end with complete, gap-free
	// coverage rather than reporting whatever it reached.
	RequireComplete bool `json:"require_complete,omitempty"`
	// RequireTasks is the number of tasks the refreshed projection must hold
	// before the refresh is considered done.
	//
	// Complete coverage does not by itself mean a just-published mutation has
	// arrived: propagation is asynchronous, and a refresh can report complete
	// coverage of everything it has seen while an event is still in flight. A
	// step that is about to read state an earlier step wrote states how much
	// of it it expects, so the wait is bounded by evidence rather than by a
	// sleep -- and a mutation that never propagates fails the run instead of
	// producing an empty read.
	RequireTasks int `json:"require_tasks,omitempty"`
	// RequireComments is the number of comments the refreshed projection must
	// hold before it is considered current, for the same reason as
	// RequireTasks: a comment is published as its own operation and arrives on
	// its own schedule, so a step that is about to read a comment it just
	// wrote states how many it expects.
	RequireComments int `json:"require_comments,omitempty"`
}

func (a BackendAction) validate() error {
	if !a.Kind.Valid() {
		return fmt.Errorf("control kind %q is not a recognized backend action", a.Kind)
	}
	if a.RequireComments < 0 {
		return fmt.Errorf("control %s: require_comments %d is negative", a.Kind, a.RequireComments)
	}
	if a.RequireTasks < 0 {
		return fmt.Errorf("control %s: require_tasks %d is negative", a.Kind, a.RequireTasks)
	}
	if a.Kind.appliesToCoordinator() {
		// The coordinator is the run's own service, not one of the workspaces
		// a scenario creates, so naming one here could only mislead.
		if strings.TrimSpace(a.Workspace) != "" {
			return fmt.Errorf("control %s applies to the coordinator, not to workspace %q", a.Kind, a.Workspace)
		}
	} else if !identifierPattern.MatchString(a.Workspace) {
		return fmt.Errorf("control %s: workspace %q must be a lowercase dotted or dashed identifier", a.Kind, a.Workspace)
	}
	switch a.Kind {
	case BackendCreateWorkspace:
		if strings.TrimSpace(a.Repository) == "" {
			return fmt.Errorf("control %s: a new workspace must declare the repository it is bound to", a.Kind)
		}
		if a.RequireTasks != 0 || a.RequireComments != 0 {
			return fmt.Errorf("control %s cannot require projected evidence; a new workspace has none yet", a.Kind)
		}
		if a.RequireComplete {
			// A workspace that was just created has no evidence at all, so
			// demanding complete coverage of it could only ever pass by
			// accident.
			return fmt.Errorf("control %s cannot require complete coverage; a new workspace has no evidence yet", a.Kind)
		}
	case BackendSyncWorkspace:
		if strings.TrimSpace(a.Repository) != "" {
			return fmt.Errorf("control %s takes no repository; the workspace already declares one", a.Kind)
		}
	case BackendSyncCoordinator:
		// The coordinator serves several repositories, so the one whose graph
		// it must hold is named rather than inferred from a workspace.
		if strings.TrimSpace(a.Repository) == "" {
			return fmt.Errorf("control %s must name the repository whose graph the coordinator indexes", a.Kind)
		}
	case BackendStopCoordinator, BackendStartCoordinator:
		// The service serves every repository this run configured, and
		// stopping or starting it carries no evidence of its own: what
		// recovery reached is asserted by the reads that follow it.
		if strings.TrimSpace(a.Repository) != "" {
			return fmt.Errorf("control %s applies to the whole service and takes no repository", a.Kind)
		}
		if a.RequireComplete || a.RequireTasks != 0 || a.RequireComments != 0 {
			return fmt.Errorf("control %s produces no projection evidence; assert recovery with the reads that follow it", a.Kind)
		}
	}
	return nil
}

// Placeholder is the closed set of runtime values a live scenario may
// reference from its argv or environment.
//
// It exists because a live run's coordinator, policy, and repositories are
// generated per run: the coordinator public key, the policy coordinate, the
// policy event ID, and both repository addresses are all ephemeral, and bd
// accepts the first three only as flags. A committed manifest cannot hold any
// of them, and inventing them at run time inside the harness would put backend
// identity into the corpus.
//
// The set is closed and contains no secret-bearing value. A signing key
// reaches a live command through the process environment and never through a
// manifest, so no placeholder can ever expand to one.
type Placeholder string

const (
	// PlaceholderRecipient is the coordinator public key a signed mutation is
	// addressed to.
	PlaceholderRecipient Placeholder = "recipient"
	// PlaceholderOperator is the public key of the actor a live run's commands
	// are signed by. It appears in exported provenance, so a golden must be
	// able to name it; it is a public key, and the secret half reaches a
	// command only through the process environment.
	PlaceholderOperator Placeholder = "operator"
	// PlaceholderPolicy is the source repository's policy coordinate.
	PlaceholderPolicy Placeholder = "policy"
	// PlaceholderPolicyEventID is the source repository's immutable policy
	// revision identifier.
	PlaceholderPolicyEventID Placeholder = "policy_event_id"
	// PlaceholderDestinationPolicy is the destination repository's policy
	// coordinate. An import cites the policy of the repository it writes to,
	// and a coordinator refuses one that names any other.
	PlaceholderDestinationPolicy Placeholder = "policy.destination"
	// PlaceholderDestinationPolicyEventID is the destination repository's
	// immutable policy revision identifier.
	PlaceholderDestinationPolicyEventID Placeholder = "policy_event_id.destination"
	// PlaceholderSourceRepo is the address of the workspace that authors state.
	PlaceholderSourceRepo Placeholder = "repo.source"
	// PlaceholderDestinationRepo is the address of the fresh workspace that
	// receives an import.
	PlaceholderDestinationRepo Placeholder = "repo.destination"
	// PlaceholderRestartRepo is a repository no other scenario writes to.
	//
	// Live scenarios share one coordinator and one relay set, so a scenario
	// that leaves tasks behind changes what every later scenario reads. The
	// round trip owns the source and destination repositories; a scenario that
	// needs to mutate state outside that story gets its own, rather than
	// silently appearing in someone else's listing.
	PlaceholderRestartRepo Placeholder = "repo.restart"
)

// PlaceholderTaskPrefix opens the one runtime family a scenario binds for
// itself. Every other placeholder names infrastructure the harness built, but
// a canonical task ID is minted by the product during the run: it is derived
// from the repository, the title, and the invocation instant, so a manifest
// cannot hold it and the harness cannot invent it without creating the task
// itself, which is the very thing under test.
//
// A bound value is always an identifier the product just printed, so it is no
// more secret than the golden that shows it, and it can only enter through a
// binding an earlier step declared.
const PlaceholderTaskPrefix = "task."

var boundTaskPattern = regexp.MustCompile(`^task\.[a-z0-9]+$`)

func (p Placeholder) Valid() bool {
	switch p {
	case PlaceholderRecipient, PlaceholderOperator, PlaceholderPolicy, PlaceholderPolicyEventID,
		PlaceholderDestinationPolicy, PlaceholderDestinationPolicyEventID,
		PlaceholderSourceRepo, PlaceholderDestinationRepo, PlaceholderRestartRepo:
		return true
	default:
		return p.Bound()
	}
}

// Bound reports whether the placeholder names a value an earlier step bound
// rather than one the workspace resolves.
func (p Placeholder) Bound() bool { return boundTaskPattern.MatchString(string(p)) }

// placeholderPattern matches one `{{name}}` reference.
var placeholderPattern = regexp.MustCompile(`\{\{([^{}]*)\}\}`)

// PlaceholderResolver supplies the runtime values a live scenario references.
// Only the live tier's workspace implements it; every other tier resolves
// nothing, and a manifest that referenced a placeholder there is rejected at
// load rather than expanded to an empty string.
type PlaceholderResolver interface {
	ResolvePlaceholder(Placeholder) (string, bool)
}

// ExpandPlaceholders substitutes every reference in one value.
//
// An unresolved reference is an error rather than an empty expansion: a bd
// invocation with an empty --recipient would fail deep inside the transport
// with a diagnostic about the wrong thing.
func ExpandPlaceholders(value string, resolver PlaceholderResolver) (string, error) {
	var failure error
	expanded := placeholderPattern.ReplaceAllStringFunc(value, func(match string) string {
		name := Placeholder(placeholderPattern.FindStringSubmatch(match)[1])
		if !name.Valid() {
			failure = fmt.Errorf("placeholder %s is not a recognized runtime value", match)
			return match
		}
		if resolver == nil {
			failure = fmt.Errorf("placeholder %s has no resolver in this tier", match)
			return match
		}
		resolved, ok := resolver.ResolvePlaceholder(name)
		if !ok || resolved == "" {
			failure = fmt.Errorf("placeholder %s was not resolved", match)
			return match
		}
		return resolved
	})
	if failure != nil {
		return "", failure
	}
	return expanded, nil
}

// referencedPlaceholders reports every reference in a value, valid or not.
func referencedPlaceholders(value string) []string {
	matches := placeholderPattern.FindAllStringSubmatch(value, -1)
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		names = append(names, match[1])
	}
	return names
}

// Stream names one captured output stream.
type Stream string

const (
	StreamStdout Stream = "stdout"
	StreamStderr Stream = "stderr"
)

func (s Stream) Valid() bool { return s == StreamStdout || s == StreamStderr }

// Assertion is what a coverage declaration claims a step proves about one
// cataloged command. The set is closed so a coverage report cannot be inflated
// by inventing an assertion name.
type Assertion string

const (
	AssertExit                Assertion = "exit"
	AssertStdout              Assertion = "stdout"
	AssertStderr              Assertion = "stderr"
	AssertJSONEnvelope        Assertion = "json-envelope"
	AssertState               Assertion = "state"
	AssertSemanticEquivalence Assertion = "semantic-equivalence"
)

func (a Assertion) Valid() bool {
	switch a {
	case AssertExit, AssertStdout, AssertStderr, AssertJSONEnvelope, AssertState, AssertSemanticEquivalence:
		return true
	default:
		return false
	}
}

// CoverageDeclaration claims that one step proves something about one
// cataloged command. The catalog key is the command path as the disposition
// matrix spells it, for example "dep add".
type CoverageDeclaration struct {
	Command string      `json:"command"`
	Asserts []Assertion `json:"asserts"`
}

// NormalizationKind is the closed set of permitted normalizations. Arbitrary
// regular expressions, blanket hash stripping, array reordering, and
// diagnostic removal are deliberately absent: a scenario must name the exact
// field it cannot pin, so undeclared volatility fails instead of hiding.
type NormalizationKind string

const (
	// NormalizeWorkspacePath replaces the exact canonical workspace root.
	NormalizeWorkspacePath NormalizationKind = "workspace-path"
	// NormalizeJSONPointer replaces one declared field of a single JSON object.
	NormalizeJSONPointer NormalizationKind = "json-pointer"
	// NormalizeJSONLPointer replaces one declared field in each JSONL record
	// that carries it. Its selector may be scoped to a single record type as
	// "manifest.comment:/id", which is the same vocabulary a semantic
	// comparison uses to scope an ignored field.
	NormalizeJSONLPointer NormalizationKind = "jsonl-pointer"
	// NormalizeRFC3339Field replaces one declared timestamp field that the
	// injected clock cannot fix. The existing value must parse as RFC 3339.
	NormalizeRFC3339Field NormalizationKind = "rfc3339-field"
	// NormalizeEventIDField replaces one declared event, revision, or evidence
	// identifier. The existing value must be a lowercase hex identifier.
	NormalizeEventIDField NormalizationKind = "event-id-field"
	// NormalizeJSONLOrder sorts a JSONL stream's records by their canonical
	// bytes.
	//
	// It is the one rule that changes a stream's shape rather than a value,
	// and it exists for exactly one situation: an interchange stream whose
	// record order is a function of per-run identifiers, which no committed
	// golden can predict. It hides order and nothing else -- a changed,
	// added, or dropped record still fails -- and the corpus already treats
	// interchange record order as insignificant, which is why the semantic
	// comparison sorts too. It must never be used to settle a stream whose
	// order is part of the contract, such as a listing.
	NormalizeJSONLOrder NormalizationKind = "jsonl-order"
	// NormalizeRuntimeValue replaces every occurrence of one named runtime
	// value. It is the only rule that reaches text output, and it can only
	// erase a value the harness generated or an earlier step bound: the
	// selector names it, the replacement is its own placeholder token, and a
	// stream that does not contain it fails rather than passing silently.
	NormalizeRuntimeValue NormalizationKind = "runtime-value"
)

func (k NormalizationKind) Valid() bool {
	switch k {
	case NormalizeWorkspacePath, NormalizeJSONPointer, NormalizeJSONLPointer,
		NormalizeRFC3339Field, NormalizeEventIDField, NormalizeRuntimeValue,
		NormalizeJSONLOrder:
		return true
	default:
		return false
	}
}

// needsSelector reports whether the kind addresses a specific field with a
// JSON pointer. A runtime-value rule selects by runtime name instead.
func (k NormalizationKind) needsSelector() bool {
	return k != NormalizeWorkspacePath && k != NormalizeRuntimeValue && k != NormalizeJSONLOrder
}

// Normalization is one declared, narrowly scoped replacement applied before
// golden comparison.
type Normalization struct {
	Stream Stream            `json:"stream"`
	Kind   NormalizationKind `json:"kind"`
	// Selector is an RFC 6901 JSON pointer for the field kinds and must be
	// empty for workspace-path.
	Selector string `json:"selector,omitempty"`
	// Replacement is the fixed token written in place of the volatile value.
	Replacement string `json:"replacement"`
}

// RuntimeBinding names one value a step's stdout produced, so a later step can
// pass it to bd and erase it from a golden.
//
// It exists for exactly one thing a live scenario cannot otherwise do: refer to
// a task the run itself created. Without it a live manifest can create tasks
// and can read them back in bulk, but can never name one -- so no dependency
// edge, no cycle refusal, and no single-task read can be certified live.
//
// The binding is narrow by construction: the name must be in the bound task
// family, the pointer addresses one field of the step's own JSON stdout, and a
// reference to an unbound name fails at load rather than expanding to nothing.
type RuntimeBinding struct {
	// Name is the runtime value this binding defines, without braces.
	Name Placeholder `json:"name"`
	// Pointer is an RFC 6901 pointer into the step's stdout JSON object.
	Pointer string `json:"pointer"`
}

func (b RuntimeBinding) validate() error {
	if !b.Name.Bound() {
		return fmt.Errorf("binding %q must name a %s value", b.Name, PlaceholderTaskPrefix)
	}
	if _, err := parsePointer(b.Pointer); err != nil {
		return fmt.Errorf("binding %s: %w", b.Name, err)
	}
	return nil
}

// Expectation is what a stream must contain. Exactly one of Golden and Empty
// is set: a missing fixture is never silently read as "expected empty".
type Expectation struct {
	// Golden is a corpus-relative fixture path.
	Golden string `json:"golden,omitempty"`
	// Empty asserts the stream is exactly empty.
	Empty bool `json:"empty,omitempty"`
}

// EnvDelta is the explicit environment change one step applies. Inheriting the
// ambient environment would make a scenario pass or fail based on the machine
// that ran it.
type EnvDelta struct {
	Set   map[string]string `json:"set,omitempty"`
	Unset []string          `json:"unset,omitempty"`
}

// SemanticJSONL asserts that this step's stdout carries the same interchange
// data as an earlier step's, ignoring only declared operational provenance.
// It is the export/import round-trip assertion and is never a substitute for
// a golden.
type SemanticJSONL struct {
	CompareWithStep string `json:"compare_with_step"`
	// IgnoreFields are RFC 6901 pointers, optionally scoped to one record type
	// as "manifest.dependency:/created_at".
	IgnoreFields []string `json:"ignore_fields,omitempty"`
	// IgnoreRecordTypes are record families that describe the transfer rather
	// than the data transferred.
	IgnoreRecordTypes []string `json:"ignore_record_types,omitempty"`
}

// StateAssertion pins workspace side effects a step may or may not have.
//
// It exists because some of the contract is filesystem behavior rather than
// output: `bd setup` must create a Manifest workspace and must leave a Beads
// projection byte-identical, and no amount of stdout comparison proves that.
// Paths are relative to the scenario workspace root.
type StateAssertion struct {
	// Unchanged files must exist before the step and be byte-identical after.
	Unchanged []string `json:"unchanged,omitempty"`
	// Exists files must exist after the step.
	Exists []string `json:"exists,omitempty"`
	// Absent files must not exist after the step.
	Absent []string `json:"absent,omitempty"`
}

func (s StateAssertion) empty() bool {
	return len(s.Unchanged) == 0 && len(s.Exists) == 0 && len(s.Absent) == 0
}

func (s StateAssertion) validate() error {
	for _, group := range [][]string{s.Unchanged, s.Exists, s.Absent} {
		for _, path := range group {
			if err := validRelativePath(path); err != nil {
				return fmt.Errorf("state: %w", err)
			}
		}
	}
	return nil
}

// Step is one bd invocation, or one backend control action, and everything
// asserted about it.
type Step struct {
	// ID is stable and unique within the scenario; failure artifacts and
	// cross-step references name it.
	ID string `json:"id"`
	// Argv excludes the executable name. Exactly one of Argv and Control is
	// present.
	Argv []string `json:"argv,omitempty"`
	// Control is the backend action this step performs instead of running a
	// command.
	Control *BackendAction `json:"control,omitempty"`
	// StdinFixture is a corpus-relative file piped to the command.
	StdinFixture string `json:"stdin_fixture,omitempty"`
	// StdinFromStep pipes an earlier command step's captured stdout into this
	// one. It exists so an export/import round trip feeds the real stream the
	// product produced rather than an authored copy of it, which would prove
	// only that the fixture and the golden agreed with each other.
	StdinFromStep string `json:"stdin_from_step,omitempty"`
	// Cwd is relative to the scenario workspace root.
	Cwd string `json:"cwd,omitempty"`
	// Env is the explicit environment delta for this step.
	Env EnvDelta `json:"env,omitempty"`
	// ExpectedExit is the required process exit code.
	ExpectedExit int         `json:"expected_exit"`
	Stdout       Expectation `json:"stdout"`
	Stderr       Expectation `json:"stderr"`
	// Binds records values this step's own stdout produced under runtime names
	// later steps may reference and normalize.
	Binds []RuntimeBinding `json:"binds,omitempty"`
	// Normalize declares the volatility this step is allowed to hide.
	Normalize []Normalization `json:"normalize,omitempty"`
	// SemanticJSONL optionally compares this step's stdout to an earlier one.
	SemanticJSONL *SemanticJSONL `json:"semantic_jsonl,omitempty"`
	// State pins the workspace side effects the step may or may not have.
	State StateAssertion `json:"state,omitempty"`
	// Coverage names the cataloged commands this step certifies.
	Coverage []CoverageDeclaration `json:"coverage"`
}

// Scenario is one workflow manifest.
type Scenario struct {
	Schema  string      `json:"schema"`
	Name    string      `json:"name"`
	Tier    Tier        `json:"tier"`
	Backend BackendSpec `json:"backend"`
	// Criteria are the human-readable acceptance criteria this scenario
	// certifies. They are required so a corpus entry can never be "some
	// commands run and did not crash".
	Criteria []string `json:"criteria"`
	Steps    []Step   `json:"steps"`

	// SourcePath is the manifest this scenario was decoded from. It is set by
	// LoadCorpus and never appears in a manifest.
	SourcePath string `json:"-"`
}

// Capture is the complete, sanitized record of one executed step. It is what a
// failure artifact contains and what comparison reads.
type Capture struct {
	StepID string   `json:"step_id"`
	Argv   []string `json:"argv"`
	Cwd    string   `json:"cwd"`
	// EnvSet is the applied environment delta with secret-bearing values
	// redacted.
	EnvSet map[string]string `json:"env_set,omitempty"`
	// EnvUnset lists the variables removed for the step.
	EnvUnset []string `json:"env_unset,omitempty"`
	// Control is the backend action this capture records, when the step
	// performed one instead of running a command.
	Control  *BackendAction `json:"control,omitempty"`
	Stdin    []byte         `json:"stdin,omitempty"`
	Stdout   []byte         `json:"stdout"`
	Stderr   []byte         `json:"stderr"`
	ExitCode int            `json:"exit_code"`
	// ExecError is the executor's own error, if any. It is distinct from a
	// non-zero exit: a command that exits 9 succeeded at running.
	ExecError string `json:"exec_error,omitempty"`
}

var (
	identifierPattern = regexp.MustCompile(`^[a-z0-9]+(?:[-.][a-z0-9]+)*$`)
	envNamePattern    = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	// redactedEnvNames are substrings whose values never appear in an
	// artifact. A corpus artifact is attached to CI output, so this is not
	// merely tidy.
	redactedEnvNames = []string{"SECRET", "NSEC", "PRIVATE", "PRIVKEY", "PASSWORD", "TOKEN", "KEY"}
)

// DecodeScenario decodes one manifest with unknown-field rejection and full
// validation. An unrecognized field is a contract drift signal, so it fails
// rather than being ignored.
func DecodeScenario(data []byte) (Scenario, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var scenario Scenario
	if err := decoder.Decode(&scenario); err != nil {
		return Scenario{}, fmt.Errorf("decode scenario: %w", err)
	}
	if decoder.More() {
		return Scenario{}, fmt.Errorf("decode scenario: a manifest must hold exactly one scenario")
	}
	if err := scenario.Validate(); err != nil {
		return Scenario{}, err
	}
	return scenario, nil
}

// Validate rejects every manifest the runner could not execute deterministically.
func (s Scenario) Validate() error {
	if s.Schema != ScenarioSchema {
		return fmt.Errorf("scenario schema = %q, want %q", s.Schema, ScenarioSchema)
	}
	if !identifierPattern.MatchString(s.Name) {
		return fmt.Errorf("scenario name %q must be a lowercase dotted or dashed identifier", s.Name)
	}
	if !s.Tier.Valid() {
		return fmt.Errorf("scenario %s: tier %q is not hermetic, process, or live", s.Name, s.Tier)
	}
	if err := s.Backend.validate(s.Tier); err != nil {
		return fmt.Errorf("scenario %s: %w", s.Name, err)
	}
	if len(s.Criteria) == 0 {
		return fmt.Errorf("scenario %s: at least one acceptance criterion is required", s.Name)
	}
	for _, criterion := range s.Criteria {
		if strings.TrimSpace(criterion) == "" {
			return fmt.Errorf("scenario %s: an acceptance criterion is blank", s.Name)
		}
	}
	if len(s.Steps) == 0 {
		return fmt.Errorf("scenario %s: at least one step is required", s.Name)
	}

	seen := map[string]int{}
	// commands records the preceding steps that actually produced a stream. A
	// control action produces none, so a reference to one would compare
	// against nothing and silently pass.
	commands := map[string]bool{}
	for index, step := range s.Steps {
		if _, duplicate := seen[step.ID]; duplicate {
			return fmt.Errorf("scenario %s: duplicate step ID %q", s.Name, step.ID)
		}
		if err := step.validate(); err != nil {
			return fmt.Errorf("scenario %s step %d: %w", s.Name, index, err)
		}
		if step.SemanticJSONL != nil {
			// A forward reference would compare against output that does not
			// exist yet, so the reference must already have run.
			if !commands[step.SemanticJSONL.CompareWithStep] {
				return fmt.Errorf("scenario %s step %s: semantic comparison references %q, which is not a preceding command step",
					s.Name, step.ID, step.SemanticJSONL.CompareWithStep)
			}
		}
		if step.StdinFromStep != "" && !commands[step.StdinFromStep] {
			return fmt.Errorf("scenario %s step %s: stdin_from_step references %q, which is not a preceding command step",
				s.Name, step.ID, step.StdinFromStep)
		}
		seen[step.ID] = index
		if step.Control == nil {
			commands[step.ID] = true
		}
	}
	if len(commands) == 0 {
		// A scenario of nothing but control actions would drive the backend
		// and certify no bd behavior at all.
		return fmt.Errorf("scenario %s: at least one step must run a command", s.Name)
	}
	if err := s.validatePlaceholders(); err != nil {
		return fmt.Errorf("scenario %s: %w", s.Name, err)
	}
	return nil
}

// validatePlaceholders confines runtime substitution to the live tier and to
// the closed vocabulary.
//
// Outside the live tier there is nothing to resolve against, so a reference
// would either expand to nothing or, worse, be passed through to bd as the
// literal text `{{recipient}}`. Failing at load names the real mistake.
func (s Scenario) validatePlaceholders() error {
	bound := map[Placeholder]string{}
	for _, step := range s.Steps {
		values := append([]string(nil), step.Argv...)
		for name, value := range step.Env.Set {
			values = append(values, name, value)
		}
		for _, value := range values {
			for _, reference := range referencedPlaceholders(value) {
				name := Placeholder(reference)
				if !name.Valid() {
					return fmt.Errorf("step %s references unknown runtime value {{%s}}", step.ID, reference)
				}
				if s.Tier != TierLive {
					return fmt.Errorf("step %s references {{%s}}, but only the live tier resolves runtime values",
						step.ID, reference)
				}
				// A forward reference would expand to nothing and reach bd as
				// an empty argument, which fails somewhere else entirely.
				if name.Bound() {
					if _, ok := bound[name]; !ok {
						return fmt.Errorf("step %s references {{%s}}, which no preceding step binds", step.ID, reference)
					}
				}
			}
			// A lone brace pair is almost always a typo for a placeholder, and
			// passing it to bd as a literal would produce a puzzling failure.
			if strings.Contains(value, "{{") || strings.Contains(value, "}}") {
				if len(referencedPlaceholders(value)) == 0 {
					return fmt.Errorf("step %s carries a malformed placeholder in %q", step.ID, value)
				}
			}
		}
		// A step's own bindings are in scope for its own normalizations, and
		// only for those: the runner binds before it compares, so a step may
		// erase from its golden the identifier it just read, while an argv
		// reference to a value bound later would still reach bd as an empty
		// argument. Some values can be bound nowhere else -- a command whose
		// coordinator was down is answered by no one, so the task it created
		// is first named by the read that proves it was recovered.
		for _, binding := range step.Binds {
			if s.Tier != TierLive {
				return fmt.Errorf("step %s binds %s, but only the live tier has runtime values", step.ID, binding.Name)
			}
			// Rebinding would make the same token mean different things in
			// different halves of one scenario.
			if previous, ok := bound[binding.Name]; ok {
				return fmt.Errorf("step %s rebinds {{%s}}, already bound by step %s", step.ID, binding.Name, previous)
			}
			bound[binding.Name] = step.ID
		}
		for _, normalization := range step.Normalize {
			if normalization.Kind != NormalizeRuntimeValue {
				continue
			}
			name := Placeholder(normalization.Selector)
			if s.Tier != TierLive {
				return fmt.Errorf("step %s erases runtime value %s, but only the live tier has runtime values",
					step.ID, name)
			}
			if _, ok := bound[name]; name.Bound() && !ok {
				return fmt.Errorf("step %s erases {{%s}}, which no preceding step and no binding of its own defines", step.ID, name)
			}
		}
	}
	return nil
}

func (b BackendSpec) validate(tier Tier) error {
	if !b.Profile.Valid() {
		return fmt.Errorf("backend profile %q is not recognized", b.Profile)
	}
	// A relay is the only backend that leaves the machine, and the live tier is
	// the only tier allowed to.
	if (b.Profile == ProfileRelay) != (tier == TierLive) {
		return fmt.Errorf("backend profile %q and tier %q disagree about relay access", b.Profile, tier)
	}
	return nil
}

func (s Step) validate() error {
	if !identifierPattern.MatchString(s.ID) {
		return fmt.Errorf("step ID %q must be a lowercase dotted or dashed identifier", s.ID)
	}
	// A step that carried both would have no defined meaning, and a step that
	// carried neither would silently do nothing while still being counted.
	runsCommand, runsControl := len(s.Argv) != 0, s.Control != nil
	if runsCommand == runsControl {
		return fmt.Errorf("a step must declare exactly one of argv and control")
	}
	// Both kinds pin the same things: a control action is not exempt from
	// declaring its streams and its exit, because an adapter that started
	// printing to stderr would otherwise pass unnoticed.
	if s.ExpectedExit < 0 || s.ExpectedExit > 125 {
		return fmt.Errorf("expected_exit %d is outside the usable exit-code range", s.ExpectedExit)
	}
	if err := s.Stdout.validate("stdout"); err != nil {
		return err
	}
	if err := s.Stderr.validate("stderr"); err != nil {
		return err
	}
	for _, normalization := range s.Normalize {
		if err := normalization.validate(); err != nil {
			return err
		}
	}
	for _, binding := range s.Binds {
		if err := binding.validate(); err != nil {
			return err
		}
	}
	if err := s.State.validate(); err != nil {
		return err
	}
	if runsControl {
		return s.validateControl()
	}
	return s.validateCommand()
}

// validateControl rejects everything a backend action cannot mean.
//
// The restrictions are not tidiness. A control step that declared coverage
// would let a live manifest claim a cataloged command was certified by an
// operation that never invoked bd, and that is precisely the inflation the
// coverage gate exists to prevent.
func (s Step) validateControl() error {
	if err := s.Control.validate(); err != nil {
		return err
	}
	if len(s.Coverage) != 0 {
		return fmt.Errorf("a control step runs no command, so it can certify no cataloged command; it declares %d",
			len(s.Coverage))
	}
	if s.StdinFixture != "" || s.StdinFromStep != "" {
		return fmt.Errorf("a control step reads no stdin")
	}
	if s.Cwd != "" {
		return fmt.Errorf("a control step runs in no working directory")
	}
	if len(s.Env.Set) != 0 || len(s.Env.Unset) != 0 {
		return fmt.Errorf("a control step launches no process, so it takes no environment delta")
	}
	if s.SemanticJSONL != nil {
		return fmt.Errorf("a control step produces no interchange stream to compare")
	}
	if len(s.Binds) != 0 {
		return fmt.Errorf("a control step produces no command output to bind from")
	}
	// State assertions are allowed and useful here: a workspace-create action
	// is exactly the thing whose evidence is a file on disk. They carry no
	// coverage declaration because there is no command to attribute them to.
	return nil
}

func (s Step) validateCommand() error {
	if s.Argv[0] == "bd" || s.Argv[0] == "manifest" {
		return fmt.Errorf("argv excludes the executable name, got %q first", s.Argv[0])
	}
	// Two stdin sources have no defined winner, so it is a manifest error
	// rather than a precedence rule nobody would remember.
	if s.StdinFixture != "" && s.StdinFromStep != "" {
		return fmt.Errorf("stdin_fixture and stdin_from_step are mutually exclusive")
	}
	if s.StdinFixture != "" {
		if err := validRelativePath(s.StdinFixture); err != nil {
			return fmt.Errorf("stdin_fixture: %w", err)
		}
	}
	if s.StdinFromStep != "" && !identifierPattern.MatchString(s.StdinFromStep) {
		return fmt.Errorf("stdin_from_step %q must name a step", s.StdinFromStep)
	}
	if s.Cwd != "" {
		if err := validRelativePath(s.Cwd); err != nil {
			return fmt.Errorf("cwd: %w", err)
		}
	}
	if err := s.Env.validate(); err != nil {
		return err
	}
	if s.SemanticJSONL != nil && strings.TrimSpace(s.SemanticJSONL.CompareWithStep) == "" {
		return fmt.Errorf("semantic_jsonl requires compare_with_step")
	}
	if err := validateCoverage(s.Coverage); err != nil {
		return err
	}
	// An assertion the step does not actually make would inflate the coverage
	// report, so the two are required to agree.
	for _, declaration := range s.Coverage {
		for _, assertion := range declaration.Asserts {
			switch {
			case assertion == AssertState && s.State.empty():
				return fmt.Errorf("command %q asserts state but the step pins none", declaration.Command)
			case assertion == AssertSemanticEquivalence && s.SemanticJSONL == nil:
				return fmt.Errorf("command %q asserts semantic equivalence but the step declares no comparison", declaration.Command)
			}
		}
	}
	if !s.State.empty() && !s.declaresAssertion(AssertState) {
		return fmt.Errorf("the step pins state but no coverage declaration asserts it")
	}
	if s.SemanticJSONL != nil && !s.declaresAssertion(AssertSemanticEquivalence) {
		return fmt.Errorf("the step compares streams but no coverage declaration asserts semantic equivalence")
	}
	return nil
}

func (e EnvDelta) validate() error {
	unset := map[string]bool{}
	for _, name := range e.Unset {
		if !envNamePattern.MatchString(name) {
			return fmt.Errorf("environment name %q is not a safe upper-case identifier", name)
		}
		if unset[name] {
			return fmt.Errorf("environment variable %q is unset twice", name)
		}
		unset[name] = true
	}
	for name := range e.Set {
		if !envNamePattern.MatchString(name) {
			return fmt.Errorf("environment name %q is not a safe upper-case identifier", name)
		}
		// Setting and unsetting the same variable has no defined winner, so it
		// is a manifest error rather than an ordering rule.
		if unset[name] {
			return fmt.Errorf("environment variable %q is both set and unset", name)
		}
	}
	return nil
}

func (e Expectation) validate(stream string) error {
	switch {
	case e.Empty && e.Golden != "":
		return fmt.Errorf("%s declares both a golden and an empty expectation", stream)
	case !e.Empty && e.Golden == "":
		// Silence is an assertion. Leaving it implicit would let a command that
		// unexpectedly stopped writing output pass.
		return fmt.Errorf("%s must declare either a golden or empty: true", stream)
	case e.Golden != "":
		if err := validRelativePath(e.Golden); err != nil {
			return fmt.Errorf("%s golden: %w", stream, err)
		}
	}
	return nil
}

func (n Normalization) validate() error {
	if !n.Stream.Valid() {
		return fmt.Errorf("normalization stream %q is not stdout or stderr", n.Stream)
	}
	if !n.Kind.Valid() {
		return fmt.Errorf("normalization kind %q is not permitted", n.Kind)
	}
	if n.Kind == NormalizeJSONLOrder {
		// It replaces nothing, so a token would be a fiction.
		if strings.TrimSpace(n.Replacement) != "" || strings.TrimSpace(n.Selector) != "" {
			return fmt.Errorf("normalization %s takes no selector and no replacement", n.Kind)
		}
		return nil
	}
	if strings.TrimSpace(n.Replacement) == "" {
		return fmt.Errorf("normalization %s requires a fixed replacement token", n.Kind)
	}
	switch {
	case n.Kind == NormalizeJSONLPointer:
		// A JSONL selector may name the record type it applies to, so a
		// field name two record families share can be erased on one.
		if _, _, err := scopedSelector(n.Selector); err != nil {
			return fmt.Errorf("normalization %s: %w", n.Kind, err)
		}
	case n.Kind.needsSelector():
		if !strings.HasPrefix(n.Selector, "/") {
			return fmt.Errorf("normalization %s requires a JSON pointer selector", n.Kind)
		}
	case n.Kind == NormalizeRuntimeValue:
		if !Placeholder(n.Selector).Valid() {
			return fmt.Errorf("normalization %s selector %q is not a runtime value", n.Kind, n.Selector)
		}
	case n.Selector != "":
		return fmt.Errorf("normalization %s takes no selector", n.Kind)
	}
	return nil
}

func validateCoverage(declarations []CoverageDeclaration) error {
	if len(declarations) == 0 {
		return fmt.Errorf("a step must declare the cataloged commands it covers")
	}
	seen := map[string]bool{}
	for _, declaration := range declarations {
		command := strings.TrimSpace(declaration.Command)
		if command == "" {
			return fmt.Errorf("a coverage declaration needs a catalog command key")
		}
		// Two declarations for one command in one step would double-count that
		// command in the coverage gate.
		if seen[command] {
			return fmt.Errorf("command %q is declared twice in the same step", command)
		}
		seen[command] = true
		if len(declaration.Asserts) == 0 {
			return fmt.Errorf("command %q declares no assertions", command)
		}
		asserted := map[Assertion]bool{}
		for _, assertion := range declaration.Asserts {
			if !assertion.Valid() {
				return fmt.Errorf("command %q declares unknown assertion %q", command, assertion)
			}
			if asserted[assertion] {
				return fmt.Errorf("command %q declares assertion %q twice", command, assertion)
			}
			asserted[assertion] = true
		}
	}
	return nil
}

// declaresAssertion reports whether any coverage declaration on the step makes
// the given assertion.
func (s Step) declaresAssertion(assertion Assertion) bool {
	for _, declaration := range s.Coverage {
		for _, declared := range declaration.Asserts {
			if declared == assertion {
				return true
			}
		}
	}
	return false
}

// CoveredCommands returns the catalog keys this scenario may be counted for by
// the mandatory coverage gate, sorted.
//
// A live scenario contributes nothing here, even though it declares coverage.
// The mandatory gate runs untagged, on every machine, with no Docker and no
// relays, so a live scenario is validated but not executed there. If its
// declarations counted, adding a live manifest would silently satisfy the gate
// for a command nothing had run — coverage on paper. Live declarations are
// supplemental evidence and are reported through DeclaredCommands.
func (s Scenario) CoveredCommands() []string {
	if s.Tier == TierLive {
		return nil
	}
	return s.DeclaredCommands()
}

// DeclaredCommands returns every catalog key the scenario declares, sorted,
// whatever its tier. It is the record of what a scenario claims to certify,
// including the live evidence the mandatory gate deliberately ignores.
func (s Scenario) DeclaredCommands() []string {
	seen := map[string]bool{}
	for _, step := range s.Steps {
		for _, declaration := range step.Coverage {
			seen[strings.TrimSpace(declaration.Command)] = true
		}
	}
	commands := make([]string, 0, len(seen))
	for command := range seen {
		commands = append(commands, command)
	}
	sort.Strings(commands)
	return commands
}

// validRelativePath rejects anything that could read or write outside the
// corpus or workspace it is resolved against.
func validRelativePath(path string) error {
	if path == "" {
		return fmt.Errorf("path is empty")
	}
	if filepath.IsAbs(path) || strings.HasPrefix(path, "/") {
		return fmt.Errorf("path %q must be relative", path)
	}
	cleaned := filepath.Clean(path)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path %q must stay inside its root", path)
	}
	return nil
}

// sanitizeEnv redacts secret-bearing values so a failure artifact can be
// attached to CI output without leaking configuration.
func sanitizeEnv(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	sanitized := make(map[string]string, len(values))
	for name, value := range values {
		sanitized[name] = value
		upper := strings.ToUpper(name)
		for _, forbidden := range redactedEnvNames {
			if strings.Contains(upper, forbidden) {
				sanitized[name] = "[redacted]"
				break
			}
		}
	}
	return sanitized
}
