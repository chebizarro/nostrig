package beads

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Invocation is one command execution request. It is fully explicit: an
// executor never inherits argv, cwd, or environment from the harness process.
type Invocation struct {
	StepID string
	// Argv excludes the executable name; the executor supplies that.
	Argv []string
	// Dir is the absolute working directory.
	Dir string
	// Env are the variables to set for this invocation.
	Env map[string]string
	// Unset are the variables to remove for this invocation.
	Unset []string
	// Stdin is piped to the command; nil means an empty stdin.
	Stdin []byte
}

// Executor runs one invocation and reports everything it produced.
//
// The seam exists so the same scenario certifies both the in-process Cobra
// tree, which cmd/bd can reach because it is package main, and a real built
// binary. An executor owns execution only: it never compares or normalizes.
type Executor interface {
	Execute(ctx context.Context, invocation Invocation) (Capture, error)
}

// BackendController performs the explicit control actions a scenario declares
// between commands.
//
// It is a separate interface from Workspace, asserted for only when a control
// step is actually reached, so the hermetic and process tiers stay exactly as
// they are: their workspaces perform no control actions, and a manifest that
// asked them to fails with a clear diagnostic instead of silently doing
// nothing. The controller owns the operation; the runner owns only its order
// and the comparison of what it produced.
type BackendController interface {
	ExecuteControl(ctx context.Context, workspace Workspace, action BackendAction) (Capture, error)
}

// Workspace is one scenario's isolated filesystem root.
type Workspace interface {
	// Root is the absolute workspace directory.
	Root() string
	// Env is the base environment every step in the scenario receives.
	Env() map[string]string
	// Close releases the workspace.
	Close() error
}

// WorkspaceFactory builds the workspace a scenario runs in, including any
// seeded index its backend declares.
type WorkspaceFactory interface {
	Create(ctx context.Context, scenario Scenario) (Workspace, error)
}

// RunOptions configures one corpus run.
type RunOptions struct {
	// CorpusRoot is where manifests, stdin fixtures, and goldens live.
	CorpusRoot string
	// Factory builds each scenario's workspace.
	Factory WorkspaceFactory
	// Update rewrites goldens instead of comparing them. The caller is
	// responsible for having checked EnsureUpdateAllowed first.
	Update bool
	// ContinueAfterFailure runs the remaining steps after one fails. It is off
	// by default: later steps usually depend on the state a failed step was
	// supposed to establish, so their failures would be noise.
	ContinueAfterFailure bool
}

// StepResult is one executed step and what comparison found.
type StepResult struct {
	Step    Step
	Capture Capture
	// NormalizedStdout and NormalizedStderr are what was actually compared.
	NormalizedStdout []byte
	NormalizedStderr []byte
	// Failures are human-readable comparison failures. Empty means the step
	// met every expectation it declared.
	Failures []string
}

// ScenarioResult is the complete record of one scenario run.
type ScenarioResult struct {
	Scenario Scenario
	Steps    []StepResult
	// Aborted is set when the run stopped early, either because the context
	// was cancelled or because a step failed and the run does not continue.
	Aborted bool
	// Err is a harness-level error: a workspace that could not be built, an
	// executor that could not run, or a cancelled context. It is distinct from
	// a comparison failure, which is a product signal.
	Err error
}

// Failed reports whether any step failed comparison or the run errored.
func (r ScenarioResult) Failed() bool {
	if r.Err != nil {
		return true
	}
	for _, step := range r.Steps {
		if len(step.Failures) != 0 {
			return true
		}
	}
	return false
}

// FailureSummary renders every failure, scenario- and step-qualified.
func (r ScenarioResult) FailureSummary() string {
	summary := ""
	if r.Err != nil {
		summary += fmt.Sprintf("scenario %s: %v\n", r.Scenario.Name, r.Err)
	}
	for _, step := range r.Steps {
		for _, failure := range step.Failures {
			summary += fmt.Sprintf("scenario %s step %s: %s\n", r.Scenario.Name, step.Step.ID, failure)
		}
	}
	return summary
}

// Runner executes scenarios. It owns step order and comparison and nothing
// else: it builds no evidence, runs no command itself, and knows no bd syntax.
type Runner struct{}

// Run executes one scenario end to end.
//
// Cancellation stops before the next command rather than mid-command, and
// every completed capture is retained, so an interrupted run still explains
// how far the workflow got.
func (Runner) Run(ctx context.Context, scenario Scenario, executor Executor, options RunOptions) (result ScenarioResult) {
	result = ScenarioResult{Scenario: scenario}
	if err := scenario.Validate(); err != nil {
		result.Err = err
		return result
	}
	if executor == nil {
		result.Err = errors.New("a scenario needs an executor")
		return result
	}
	if options.Factory == nil {
		result.Err = errors.New("a scenario needs a workspace factory")
		return result
	}

	workspace, err := options.Factory.Create(ctx, scenario)
	if err != nil {
		result.Err = fmt.Errorf("create workspace: %w", err)
		return result
	}
	defer func() {
		if closeErr := workspace.Close(); closeErr != nil && result.Err == nil {
			result.Err = fmt.Errorf("close workspace: %w", closeErr)
		}
	}()

	// Runtime values start as whatever the harness generated for this run and
	// grow only through bindings a step declares. A scenario cannot introduce
	// one any other way.
	runtime := resolvedRuntimeValues(workspace)
	normalizeCtx := NormalizeContext{WorkspaceRoot: workspace.Root(), Runtime: runtime}
	captured := map[string][]byte{}

	for _, step := range scenario.Steps {
		if ctx.Err() != nil {
			result.Aborted, result.Err = true, ctx.Err()
			return result
		}
		// Digests are taken before the step runs, because "unchanged" can only
		// be proved against the bytes that were there beforehand.
		before, err := digestState(workspace.Root(), step.State.Unchanged)
		if err != nil {
			result.Aborted, result.Err = true, fmt.Errorf("step %s: %w", step.ID, err)
			return result
		}

		var capture Capture
		if step.Control != nil {
			capture, err = runControl(ctx, step, workspace)
		} else {
			capture, err = runCommand(ctx, step, workspace, executor, options.CorpusRoot, captured, runtime)
		}
		if err != nil {
			// A control action that could not be performed leaves the backend
			// in an unknown state, so it aborts on exactly the same terms an
			// executor failure does rather than being compared as an outcome.
			result.Aborted, result.Err = true, fmt.Errorf("step %s: %w", step.ID, err)
			return result
		}
		capture.StepID = step.ID

		// Bindings are applied before comparison, so this step may erase the
		// value it just bound from its own golden. A binding that cannot be
		// read still records the step, because the capture it could not read
		// is exactly what explains the failure.
		if err := bindRuntimeValues(step, capture, runtime); err != nil {
			failed := StepResult{Step: step, Capture: capture, Failures: []string{err.Error()}}
			result.Steps = append(result.Steps, failed)
			result.Aborted, result.Err = true, fmt.Errorf("step %s: %w", step.ID, err)
			return result
		}
		stepResult := StepResult{Step: step, Capture: capture}
		stepResult.evaluate(step, capture, captured, normalizeCtx, options)
		stepResult.Failures = append(stepResult.Failures, verifyState(workspace.Root(), step.State, before)...)
		if step.Control == nil {
			captured[step.ID] = capture.Stdout
		}
		result.Steps = append(result.Steps, stepResult)

		if len(stepResult.Failures) != 0 && !options.ContinueAfterFailure {
			result.Aborted = true
			return result
		}
	}
	return result
}

// runCommand builds and executes one bd invocation.
func runCommand(ctx context.Context, step Step, workspace Workspace, executor Executor,
	corpusRoot string, captured map[string][]byte, runtime map[string]string) (Capture, error) {
	invocation, err := buildInvocation(step, workspace, corpusRoot, captured, runtime)
	if err != nil {
		return Capture{}, err
	}
	capture, err := executor.Execute(ctx, invocation)
	if err != nil {
		return capture, fmt.Errorf("execute: %w", err)
	}
	// The record is built here, not by the executor: an executor that forgot
	// to redact would otherwise write a secret into a retained artifact.
	capture.EnvSet = sanitizeEnv(invocation.Env)
	capture.EnvUnset = invocation.Unset
	return capture, nil
}

// resolvedRuntimeValues snapshots the runtime values the workspace itself
// resolves, so a normalization can erase the coordinator key or a repository
// address from text output by name.
func resolvedRuntimeValues(workspace Workspace) map[string]string {
	values := map[string]string{}
	resolver, ok := workspace.(PlaceholderResolver)
	if !ok {
		return values
	}
	for _, name := range []Placeholder{
		PlaceholderRecipient, PlaceholderOperator, PlaceholderPolicy, PlaceholderPolicyEventID,
		PlaceholderDestinationPolicy, PlaceholderDestinationPolicyEventID,
		PlaceholderSourceRepo, PlaceholderDestinationRepo,
	} {
		if resolved, ok := resolver.ResolvePlaceholder(name); ok && resolved != "" {
			values[string(name)] = resolved
		}
	}
	return values
}

// bindRuntimeValues records the values a step's stdout produced.
//
// A binding that cannot be read is a hard failure rather than an empty value:
// the later steps that reference it would otherwise pass an empty argument to
// bd, and the run would fail somewhere unrelated to the missing binding.
func bindRuntimeValues(step Step, capture Capture, runtime map[string]string) error {
	for _, binding := range step.Binds {
		document, _, err := decodeJSONObject(capture.Stdout)
		if err != nil {
			return fmt.Errorf("bind %s: stdout is not one JSON object: %w", binding.Name, err)
		}
		value, err := valueAtPointer(document, binding.Pointer)
		if err != nil {
			return fmt.Errorf("bind %s: %w", binding.Name, err)
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return fmt.Errorf("bind %s: %s is %T, want a non-empty string", binding.Name, binding.Pointer, value)
		}
		runtime[string(binding.Name)] = text
	}
	return nil
}

// runtimeResolver resolves the workspace's own values and whatever the run has
// bound so far, in that order of definition. Bindings never shadow the
// workspace: the two families are disjoint by construction.
type runtimeResolver struct {
	workspace PlaceholderResolver
	runtime   map[string]string
}

func (r runtimeResolver) ResolvePlaceholder(name Placeholder) (string, bool) {
	if name.Bound() {
		value, ok := r.runtime[string(name)]
		return value, ok
	}
	if r.workspace == nil {
		return "", false
	}
	return r.workspace.ResolvePlaceholder(name)
}

// runControl performs one backend action through the workspace's controller.
func runControl(ctx context.Context, step Step, workspace Workspace) (Capture, error) {
	controller, ok := workspace.(BackendController)
	if !ok {
		return Capture{}, fmt.Errorf("control %s: this tier's workspace performs no backend control actions",
			step.Control.Kind)
	}
	action := *step.Control
	// The repository a live workspace is bound to is generated per run, so a
	// control action references it exactly as a command's argv does.
	resolver, _ := workspace.(PlaceholderResolver)
	expanded, err := ExpandPlaceholders(action.Repository, resolver)
	if err != nil {
		return Capture{}, fmt.Errorf("control %s repository: %w", action.Kind, err)
	}
	action.Repository = expanded
	capture, err := controller.ExecuteControl(ctx, workspace, action)
	if err != nil {
		return capture, fmt.Errorf("control %s on workspace %s: %w",
			step.Control.Kind, step.Control.Workspace, err)
	}
	// The resolved action is recorded in place of argv, and no environment is
	// claimed: a control step launches no process, so reporting one would be a
	// fiction a reader of the artifact would have to disbelieve.
	capture.Control = &action
	capture.Argv, capture.EnvSet, capture.EnvUnset, capture.Stdin = nil, nil, nil, nil
	return capture, nil
}

// evaluate compares one capture against everything its step declared.
func (r *StepResult) evaluate(step Step, capture Capture, previous map[string][]byte,
	normalizeCtx NormalizeContext, options RunOptions) {
	if capture.ExitCode != step.ExpectedExit {
		r.Failures = append(r.Failures, fmt.Sprintf("exit = %d, want %d (stderr %q)",
			capture.ExitCode, step.ExpectedExit, capture.Stderr))
	}

	streams := []struct {
		stream      Stream
		payload     []byte
		expectation Expectation
		normalized  *[]byte
	}{
		{StreamStdout, capture.Stdout, step.Stdout, &r.NormalizedStdout},
		{StreamStderr, capture.Stderr, step.Stderr, &r.NormalizedStderr},
	}
	for _, entry := range streams {
		normalized, err := Normalize(entry.payload, entry.stream, step.Normalize, normalizeCtx)
		if err != nil {
			r.Failures = append(r.Failures, err.Error())
			continue
		}
		*entry.normalized = normalized

		if options.Update {
			if err := UpdateGolden(options.CorpusRoot, entry.expectation, normalized); err != nil {
				r.Failures = append(r.Failures, fmt.Sprintf("%s: %v", entry.stream, err))
			}
			continue
		}
		if err := CompareGolden(options.CorpusRoot, entry.expectation, normalized); err != nil {
			r.Failures = append(r.Failures, fmt.Sprintf("%s: %v", entry.stream, err))
		}
	}

	if step.SemanticJSONL == nil {
		return
	}
	reference, ok := previous[step.SemanticJSONL.CompareWithStep]
	if !ok {
		r.Failures = append(r.Failures, fmt.Sprintf("semantic comparison references step %q, which produced no capture",
			step.SemanticJSONL.CompareWithStep))
		return
	}
	if err := CompareSemanticJSONL(reference, capture.Stdout, SemanticOptions{
		IgnoreFields:      step.SemanticJSONL.IgnoreFields,
		IgnoreRecordTypes: step.SemanticJSONL.IgnoreRecordTypes,
	}); err != nil {
		r.Failures = append(r.Failures, fmt.Sprintf("semantic comparison with %s: %v",
			step.SemanticJSONL.CompareWithStep, err))
	}
}

// digestState hashes the files a step promises not to change.
func digestState(root string, paths []string) (map[string]string, error) {
	digests := make(map[string]string, len(paths))
	for _, relative := range paths {
		resolved, err := resolveCorpusPath(root, relative)
		if err != nil {
			return nil, err
		}
		body, err := os.ReadFile(resolved)
		if err != nil {
			return nil, fmt.Errorf("state: %q must exist before the step: %w", relative, err)
		}
		digests[relative] = fmt.Sprintf("%x", sha256.Sum256(body))
	}
	return digests, nil
}

// verifyState checks the workspace side effects a step declared.
func verifyState(root string, assertion StateAssertion, before map[string]string) []string {
	var failures []string
	for _, relative := range assertion.Unchanged {
		resolved, err := resolveCorpusPath(root, relative)
		if err != nil {
			failures = append(failures, fmt.Sprintf("state: %v", err))
			continue
		}
		body, err := os.ReadFile(resolved)
		if err != nil {
			failures = append(failures, fmt.Sprintf("state: %q must still exist: %v", relative, err))
			continue
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(body)); got != before[relative] {
			failures = append(failures, fmt.Sprintf("state: %q changed", relative))
		}
	}
	for _, relative := range assertion.Exists {
		resolved, err := resolveCorpusPath(root, relative)
		if err != nil {
			failures = append(failures, fmt.Sprintf("state: %v", err))
			continue
		}
		if _, err := os.Stat(resolved); err != nil {
			failures = append(failures, fmt.Sprintf("state: %q must exist after the step: %v", relative, err))
		}
	}
	for _, relative := range assertion.Absent {
		resolved, err := resolveCorpusPath(root, relative)
		if err != nil {
			failures = append(failures, fmt.Sprintf("state: %v", err))
			continue
		}
		if _, err := os.Stat(resolved); err == nil {
			failures = append(failures, fmt.Sprintf("state: %q must not exist after the step", relative))
		}
	}
	return failures
}

func buildInvocation(step Step, workspace Workspace, corpusRoot string,
	captured map[string][]byte, runtime map[string]string) (Invocation, error) {
	dir := workspace.Root()
	if step.Cwd != "" {
		resolved, err := resolveCorpusPath(workspace.Root(), step.Cwd)
		if err != nil {
			return Invocation{}, fmt.Errorf("cwd: %w", err)
		}
		dir = resolved
	}

	// The workspace resolves runtime values only in the live tier; elsewhere it
	// is nil and the manifest was already refused any reference at load.
	workspaceResolver, _ := workspace.(PlaceholderResolver)
	var resolver PlaceholderResolver = runtimeResolver{workspace: workspaceResolver, runtime: runtime}
	argv := make([]string, 0, len(step.Argv))
	for _, argument := range step.Argv {
		expanded, err := ExpandPlaceholders(argument, resolver)
		if err != nil {
			return Invocation{}, fmt.Errorf("argv: %w", err)
		}
		argv = append(argv, expanded)
	}

	env := map[string]string{}
	for name, value := range workspace.Env() {
		env[name] = value
	}
	for name, value := range step.Env.Set {
		expanded, err := ExpandPlaceholders(value, resolver)
		if err != nil {
			return Invocation{}, fmt.Errorf("env %s: %w", name, err)
		}
		env[name] = expanded
	}

	var stdin []byte
	switch {
	case step.StdinFixture != "":
		path, err := resolveCorpusPath(corpusRoot, step.StdinFixture)
		if err != nil {
			return Invocation{}, fmt.Errorf("stdin_fixture: %w", err)
		}
		if stdin, err = os.ReadFile(path); err != nil {
			return Invocation{}, fmt.Errorf("stdin_fixture: %w", err)
		}
	case step.StdinFromStep != "":
		// The raw captured stdout, not the normalized form: normalization
		// exists to make a golden comparable, and feeding a redacted stream
		// back into the product would import placeholder tokens.
		previous, ok := captured[step.StdinFromStep]
		if !ok {
			return Invocation{}, fmt.Errorf("stdin_from_step: %q produced no capture", step.StdinFromStep)
		}
		stdin = append([]byte(nil), previous...)
	}

	return Invocation{
		StepID: step.ID,
		Argv:   argv,
		Dir:    filepath.Clean(dir),
		Env:    env,
		Unset:  append([]string(nil), step.Env.Unset...),
		Stdin:  stdin,
	}, nil
}
