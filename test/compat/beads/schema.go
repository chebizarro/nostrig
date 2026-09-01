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

// BackendKind is the evidence a scenario runs against.
type BackendKind string

const (
	// BackendSeededIndex is a deterministic on-disk index built by
	// internal/testsupport/bdfixture.
	BackendSeededIndex BackendKind = "seeded-index"
	// BackendEmptyWorkspace is a bare directory with no Manifest configuration,
	// used to certify discovery and initialization behavior.
	BackendEmptyWorkspace BackendKind = "empty-workspace"
	// BackendRelay is real relay infrastructure and is valid only in the live
	// tier.
	BackendRelay BackendKind = "relay"
)

// BackendSpec selects the evidence a scenario runs against.
type BackendSpec struct {
	Kind BackendKind `json:"kind"`
	// Fixture names the shared seed a seeded-index backend uses.
	Fixture string `json:"fixture,omitempty"`
	// Complete records whether the seeded index carries proven coverage. An
	// incomplete index is the offline/unproven-evidence case.
	Complete bool `json:"complete,omitempty"`
	// DryRun declares that mutation steps must not publish. It is a scenario
	// assertion, not a flag: the step's own argv still carries --dry-run.
	DryRun bool `json:"dry_run,omitempty"`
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
	// that carries it.
	NormalizeJSONLPointer NormalizationKind = "jsonl-pointer"
	// NormalizeRFC3339Field replaces one declared timestamp field that the
	// injected clock cannot fix. The existing value must parse as RFC 3339.
	NormalizeRFC3339Field NormalizationKind = "rfc3339-field"
	// NormalizeEventIDField replaces one declared event, revision, or evidence
	// identifier. The existing value must be a lowercase hex identifier.
	NormalizeEventIDField NormalizationKind = "event-id-field"
)

func (k NormalizationKind) Valid() bool {
	switch k {
	case NormalizeWorkspacePath, NormalizeJSONPointer, NormalizeJSONLPointer,
		NormalizeRFC3339Field, NormalizeEventIDField:
		return true
	default:
		return false
	}
}

// needsSelector reports whether the kind addresses a specific field.
func (k NormalizationKind) needsSelector() bool { return k != NormalizeWorkspacePath }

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
	CompareWithStep string   `json:"compare_with_step"`
	IgnoreFields    []string `json:"ignore_fields,omitempty"`
}

// Step is one bd invocation and everything asserted about it.
type Step struct {
	// ID is stable and unique within the scenario; failure artifacts and
	// cross-step references name it.
	ID string `json:"id"`
	// Argv excludes the executable name.
	Argv []string `json:"argv"`
	// StdinFixture is a corpus-relative file piped to the command.
	StdinFixture string `json:"stdin_fixture,omitempty"`
	// Cwd is relative to the scenario workspace root.
	Cwd string `json:"cwd,omitempty"`
	// Env is the explicit environment delta for this step.
	Env EnvDelta `json:"env,omitempty"`
	// ExpectedExit is the required process exit code.
	ExpectedExit int         `json:"expected_exit"`
	Stdout       Expectation `json:"stdout"`
	Stderr       Expectation `json:"stderr"`
	// Normalize declares the volatility this step is allowed to hide.
	Normalize []Normalization `json:"normalize,omitempty"`
	// SemanticJSONL optionally compares this step's stdout to an earlier one.
	SemanticJSONL *SemanticJSONL `json:"semantic_jsonl,omitempty"`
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
	Stdin    []byte   `json:"stdin,omitempty"`
	Stdout   []byte   `json:"stdout"`
	Stderr   []byte   `json:"stderr"`
	ExitCode int      `json:"exit_code"`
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
			if _, ok := seen[step.SemanticJSONL.CompareWithStep]; !ok {
				return fmt.Errorf("scenario %s step %s: semantic comparison references %q, which does not precede it",
					s.Name, step.ID, step.SemanticJSONL.CompareWithStep)
			}
		}
		seen[step.ID] = index
	}
	return nil
}

func (b BackendSpec) validate(tier Tier) error {
	switch b.Kind {
	case BackendSeededIndex:
		if strings.TrimSpace(b.Fixture) == "" {
			return fmt.Errorf("a seeded-index backend must name a fixture")
		}
		if tier == TierLive {
			return fmt.Errorf("the live tier reads relay evidence, not a seeded index")
		}
	case BackendEmptyWorkspace:
		if b.Fixture != "" {
			return fmt.Errorf("an empty-workspace backend must not name a fixture")
		}
	case BackendRelay:
		if tier != TierLive {
			return fmt.Errorf("a relay backend is only valid in the live tier")
		}
	default:
		return fmt.Errorf("backend kind %q is not recognized", b.Kind)
	}
	return nil
}

func (s Step) validate() error {
	if !identifierPattern.MatchString(s.ID) {
		return fmt.Errorf("step ID %q must be a lowercase dotted or dashed identifier", s.ID)
	}
	if len(s.Argv) == 0 {
		return fmt.Errorf("argv is required")
	}
	if s.Argv[0] == "bd" || s.Argv[0] == "manifest" {
		return fmt.Errorf("argv excludes the executable name, got %q first", s.Argv[0])
	}
	if s.ExpectedExit < 0 || s.ExpectedExit > 125 {
		return fmt.Errorf("expected_exit %d is outside the usable exit-code range", s.ExpectedExit)
	}
	if s.StdinFixture != "" {
		if err := validRelativePath(s.StdinFixture); err != nil {
			return fmt.Errorf("stdin_fixture: %w", err)
		}
	}
	if s.Cwd != "" {
		if err := validRelativePath(s.Cwd); err != nil {
			return fmt.Errorf("cwd: %w", err)
		}
	}
	if err := s.Env.validate(); err != nil {
		return err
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
	if s.SemanticJSONL != nil && strings.TrimSpace(s.SemanticJSONL.CompareWithStep) == "" {
		return fmt.Errorf("semantic_jsonl requires compare_with_step")
	}
	return validateCoverage(s.Coverage)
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
	if strings.TrimSpace(n.Replacement) == "" {
		return fmt.Errorf("normalization %s requires a fixed replacement token", n.Kind)
	}
	if n.Kind.needsSelector() {
		if !strings.HasPrefix(n.Selector, "/") {
			return fmt.Errorf("normalization %s requires a JSON pointer selector", n.Kind)
		}
	} else if n.Selector != "" {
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

// CoveredCommands returns every catalog key the scenario declares, sorted. The
// catalog-coverage gate consumes it.
func (s Scenario) CoveredCommands() []string {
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
