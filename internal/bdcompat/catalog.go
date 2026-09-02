// Package bdcompat owns the Beads compatibility contract: the frozen command
// disposition catalog, configuration discovery policy, presentation mapping,
// and the stable bd output/exit envelopes.
//
// The package deliberately owns no transport, persistence, or mutation
// semantics. Everything it describes is executed by the shared, CLI-neutral
// services in internal/cliapp and the existing Manifest domain packages, so
// `bd` and `manifest` can never fork behavior.
package bdcompat

import (
	"fmt"
	"sort"
	"strings"
)

// Disposition is how a Beads 1.0.3 command is served by the compatibility
// shell. There are exactly three possibilities and no implicit fourth: a
// command is either translated onto a shared service, aliased onto another
// cataloged command's service, or fails deterministically.
type Disposition string

const (
	// DispositionImplement translates bd syntax onto a shared service.
	DispositionImplement Disposition = "implement"
	// DispositionAlias is thin delegation: bd syntax is forwarded to an existing
	// shared service or native command with no compatibility-specific logic
	// beyond argument translation and rendering.
	DispositionAlias Disposition = "alias"
	// DispositionStub is a recognized bd command with no landed Manifest
	// backend. It always fails with ExitNotImplemented and never emits stdout.
	DispositionStub Disposition = "stub-with-error"
)

// OutputMode is a supported rendering for a cataloged command.
type OutputMode string

const (
	// OutputText is the deterministic tab-separated human rendering.
	OutputText OutputMode = "text"
	// OutputJSON is a single manifest.bd.command.v1 object.
	OutputJSON OutputMode = "json"
	// OutputJSONL is the deliberate streaming exception used by export.
	OutputJSONL OutputMode = "jsonl"
	// OutputNone means the command never writes stdout.
	OutputNone OutputMode = "none"
)

// WorkItem identifies the sequential implementation item that lands a command.
// Item 1 lands only the contract plus stubs; 2, 3, and 4 land behavior.
type WorkItem int

const (
	// ItemContract is the extraction, skeleton, config, and disposition item.
	ItemContract WorkItem = 1
	// ItemReads is the read/graph/history/hygiene item.
	ItemReads WorkItem = 2
	// ItemMutations is the task/dependency/comment/note/memory mutation item.
	ItemMutations WorkItem = 3
	// ItemComposition is the formula/molecule/interchange/setup/docs item.
	ItemComposition WorkItem = 4
)

// CommandSpec is one frozen row of the disposition matrix. It is data, not
// behavior: registration, contract tests, and documentation all read it so a
// command can never be served by an uncataloged path.
type CommandSpec struct {
	// Path is the bd command path, for example {"dep", "add"}.
	Path []string `json:"path"`
	// Summary is the short bd help line.
	Summary string `json:"summary"`
	// Disposition is implement, alias, or stub-with-error.
	Disposition Disposition `json:"disposition"`
	// SharedService names the shared cliapp/domain service that performs the
	// work. It is empty only for stubs.
	SharedService string `json:"shared_service,omitempty"`
	// ServiceOperation is the stable taskfabric CLI operation used for
	// mutations. It must resolve through taskfabric.MethodNameForCLIOperation;
	// read-only and stub commands leave it empty.
	ServiceOperation string `json:"service_operation,omitempty"`
	// NativeAlternative is the equivalent native Manifest invocation.
	NativeAlternative string `json:"native_alternative,omitempty"`
	// OutputModes are the renderings this command supports.
	OutputModes []OutputMode `json:"output_modes"`
	// ExitCodes are the outcomes this command may produce, excluding the
	// universal internal/usage/cancellation outcomes.
	ExitCodes []int `json:"exit_codes"`
	// Divergence documents intentional differences from bd 1.0.3. Manifest
	// never claims wire or byte compatibility with bd internals.
	Divergence string `json:"divergence,omitempty"`
	// StubDiagnostic is the deterministic stub failure message.
	StubDiagnostic string `json:"stub_diagnostic,omitempty"`
	// StubRemediation points at the native alternative or the reason no
	// backend exists.
	StubRemediation string `json:"stub_remediation,omitempty"`
	// NoWorkspace marks a command that does not require a resolved Manifest
	// workspace. The zero value requires one, so a new command fails closed
	// rather than silently running unconfigured. A command marked here must
	// acquire configuration itself on any path that actually needs it.
	NoWorkspace bool `json:"no_workspace,omitempty"`
	// Item is the work item that lands the command's behavior.
	Item WorkItem `json:"item"`
}

// Name is the space-joined catalog key for the command.
func (s CommandSpec) Name() string { return strings.Join(s.Path, " ") }

// IsStub reports whether the command must fail with ExitNotImplemented.
func (s CommandSpec) IsStub() bool { return s.Disposition == DispositionStub }

// CommandCatalog is the frozen, validated set of recognized bd commands.
type CommandCatalog struct {
	specs []CommandSpec
	index map[string]int
}

// Catalog returns the frozen catalog. It panics on an invalid catalog because
// an inconsistent compatibility contract is a programming error, not a runtime
// condition; ValidateSpecs is exported so tests report the failure precisely.
func Catalog() *CommandCatalog {
	catalog, err := NewCatalog(commandSpecs())
	if err != nil {
		panic(fmt.Sprintf("bdcompat: invalid command catalog: %v", err))
	}
	return catalog
}

// NewCatalog validates specs and builds a lookup index.
func NewCatalog(specs []CommandSpec) (*CommandCatalog, error) {
	if err := ValidateSpecs(specs); err != nil {
		return nil, err
	}
	catalog := &CommandCatalog{specs: make([]CommandSpec, 0, len(specs)), index: make(map[string]int, len(specs))}
	for _, spec := range specs {
		catalog.index[spec.Name()] = len(catalog.specs)
		catalog.specs = append(catalog.specs, cloneSpec(spec))
	}
	return catalog, nil
}

// Specs returns every cataloged command sorted by name.
func (c *CommandCatalog) Specs() []CommandSpec {
	if c == nil {
		return nil
	}
	out := make([]CommandSpec, 0, len(c.specs))
	for _, spec := range c.specs {
		out = append(out, cloneSpec(spec))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Lookup resolves a command path, for example Lookup("dep", "add").
func (c *CommandCatalog) Lookup(path ...string) (CommandSpec, bool) {
	if c == nil {
		return CommandSpec{}, false
	}
	position, ok := c.index[strings.Join(path, " ")]
	if !ok {
		return CommandSpec{}, false
	}
	return cloneSpec(c.specs[position]), true
}

// Stubs returns the cataloged commands that must fail deterministically.
func (c *CommandCatalog) Stubs() []CommandSpec {
	var out []CommandSpec
	for _, spec := range c.Specs() {
		if spec.IsStub() {
			out = append(out, spec)
		}
	}
	return out
}

// MutationOperations returns the stable taskfabric CLI operations referenced by
// the catalog, sorted and deduplicated. The taskfabric contract test asserts
// every one resolves to a registered method descriptor.
func (c *CommandCatalog) MutationOperations() []string {
	seen := make(map[string]struct{})
	var out []string
	for _, spec := range c.Specs() {
		for _, operation := range spec.serviceOperations() {
			if _, ok := seen[operation]; ok {
				continue
			}
			seen[operation] = struct{}{}
			out = append(out, operation)
		}
	}
	sort.Strings(out)
	return out
}

func (s CommandSpec) serviceOperations() []string {
	if strings.TrimSpace(s.ServiceOperation) == "" {
		return nil
	}
	return strings.Split(s.ServiceOperation, "|")
}

// ValidateSpecs enforces the catalog invariants that keep the compatibility
// contract honest.
func ValidateSpecs(specs []CommandSpec) error {
	if len(specs) == 0 {
		return fmt.Errorf("command catalog must not be empty")
	}
	seen := make(map[string]CommandSpec, len(specs))
	for _, spec := range specs {
		if len(spec.Path) == 0 {
			return fmt.Errorf("command catalog entry requires a path")
		}
		for _, token := range spec.Path {
			if token == "" || token != strings.ToLower(token) || strings.ContainsAny(token, " \t") {
				return fmt.Errorf("command path token %q must be a non-empty lowercase word", token)
			}
		}
		name := spec.Name()
		if _, duplicate := seen[name]; duplicate {
			return fmt.Errorf("duplicate command catalog entry %q", name)
		}
		if strings.TrimSpace(spec.Summary) == "" {
			return fmt.Errorf("command %q requires a summary", name)
		}
		if spec.Item < ItemContract || spec.Item > ItemComposition {
			return fmt.Errorf("command %q has an out-of-range work item %d", name, spec.Item)
		}
		if len(spec.OutputModes) == 0 {
			return fmt.Errorf("command %q requires at least one output mode", name)
		}
		for _, mode := range spec.OutputModes {
			switch mode {
			case OutputText, OutputJSON, OutputJSONL, OutputNone:
			default:
				return fmt.Errorf("command %q has an unknown output mode %q", name, mode)
			}
		}
		if err := validateDisposition(name, spec); err != nil {
			return err
		}
		if err := validateExitCodes(name, spec); err != nil {
			return err
		}
		seen[name] = spec
	}
	return nil
}

func validateDisposition(name string, spec CommandSpec) error {
	switch spec.Disposition {
	case DispositionImplement, DispositionAlias:
		if strings.TrimSpace(spec.SharedService) == "" {
			return fmt.Errorf("command %q must name the shared service that performs the work", name)
		}
		if spec.StubDiagnostic != "" || spec.StubRemediation != "" {
			return fmt.Errorf("command %q is served, so it must not carry stub diagnostics", name)
		}
		if strings.TrimSpace(spec.NativeAlternative) == "" {
			return fmt.Errorf("command %q must name a native Manifest alternative", name)
		}
		if spec.Item == ItemContract {
			return fmt.Errorf("command %q is served and cannot land in the contract item", name)
		}
		for _, mode := range spec.OutputModes {
			if mode == OutputNone {
				return fmt.Errorf("command %q is served and must emit output", name)
			}
		}
	case DispositionStub:
		if strings.TrimSpace(spec.StubDiagnostic) == "" || strings.TrimSpace(spec.StubRemediation) == "" {
			return fmt.Errorf("stub command %q requires a diagnostic and a remediation", name)
		}
		if spec.SharedService != "" || spec.ServiceOperation != "" {
			return fmt.Errorf("stub command %q must not claim a backend", name)
		}
		if spec.Item != ItemContract {
			return fmt.Errorf("stub command %q must land with the contract item", name)
		}
		if len(spec.OutputModes) != 2 || spec.OutputModes[0] != OutputNone || spec.OutputModes[1] != OutputJSON {
			return fmt.Errorf("stub command %q must declare output modes {none, json}", name)
		}
	default:
		return fmt.Errorf("command %q has an unknown disposition %q", name, spec.Disposition)
	}
	return nil
}

func validateExitCodes(name string, spec CommandSpec) error {
	if len(spec.ExitCodes) == 0 {
		return fmt.Errorf("command %q requires declared exit codes", name)
	}
	seen := make(map[int]struct{}, len(spec.ExitCodes))
	for _, code := range spec.ExitCodes {
		if _, ok := seen[code]; ok {
			return fmt.Errorf("command %q declares duplicate exit code %d", name, code)
		}
		seen[code] = struct{}{}
		if !knownExitCode(code) {
			return fmt.Errorf("command %q declares unmapped exit code %d", name, code)
		}
	}
	if spec.IsStub() {
		if len(spec.ExitCodes) != 1 || spec.ExitCodes[0] != ExitNotImplemented {
			return fmt.Errorf("stub command %q must declare exactly exit %d", name, ExitNotImplemented)
		}
		return nil
	}
	// A row that names a service operation publishes a command to a
	// coordinator and waits for an answer. The answer may never arrive -- the
	// coordinator may be down, or restarting -- and the caller is then told
	// exactly that, with ExitTimeout. Omitting it from the row does not make
	// the outcome impossible; it makes the frozen surface understate what a
	// caller must handle, which is how `bd create` came to produce an exit
	// code its own catalog row denied.
	if strings.TrimSpace(spec.ServiceOperation) != "" {
		if _, ok := seen[ExitTimeout]; !ok {
			return fmt.Errorf("coordinated command %q must declare exit %d: it waits for a response that may never arrive",
				name, ExitTimeout)
		}
	}
	if _, ok := seen[ExitSuccess]; !ok {
		return fmt.Errorf("served command %q must declare exit %d", name, ExitSuccess)
	}
	if _, ok := seen[ExitNotImplemented]; ok {
		return fmt.Errorf("served command %q must not declare exit %d", name, ExitNotImplemented)
	}
	return nil
}

func cloneSpec(spec CommandSpec) CommandSpec {
	out := spec
	out.Path = append([]string(nil), spec.Path...)
	out.OutputModes = append([]OutputMode(nil), spec.OutputModes...)
	out.ExitCodes = append([]int(nil), spec.ExitCodes...)
	return out
}
