package beads

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// BinaryEnv names the environment variable holding the built bd binary.
//
// It is deliberately in the MANIFEST_ namespace rather than the more obvious
// BD_COMPAT_BINARY: bd accepts no BD_* configuration at all and warns on stderr
// about every BD_* variable it sees, so a harness variable in that namespace
// would inject a warning into the output of every command it ran.
const BinaryEnv = "MANIFEST_COMPAT_BD_BINARY"

// processEnvAllowlist is the only ambient environment a child process
// inherits.
//
// The hermetic tier isolates configuration by unsetting Manifest variables in
// its own process; a child process is isolated the other way round, by starting
// from nothing and adding back the few variables a program needs to run at all.
// Anything else a scenario needs, it declares.
var processEnvAllowlist = []string{"PATH", "LANG", "LC_ALL", "TZ", "TMPDIR", "SYSTEMROOT"}

// ProcessExecutor runs each step as a real operating-system process.
//
// This is the tier that certifies what the in-process tier cannot: argv passed
// without shell interpretation, the working directory, the environment a child
// actually receives, stdin as a pipe, stdout and stderr as genuinely separate
// streams, and the exit status the shell observes.
type ProcessExecutor struct {
	// Binary is the absolute path to the built bd executable.
	Binary string
	// Home is a disposable HOME for every child, so a developer's real home
	// directory can never supply configuration.
	Home string
}

// NewProcessExecutor validates the binary and prepares a disposable HOME.
func NewProcessExecutor(binary, home string) (*ProcessExecutor, error) {
	resolved, err := ResolveBinary(binary)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(home) == "" {
		return nil, errors.New("a disposable HOME is required")
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, err
	}
	return &ProcessExecutor{Binary: resolved, Home: home}, nil
}

// ResolveBinary checks that the configured path is a regular executable file.
//
// A missing or non-executable path is reported rather than silently producing
// "exit 127 from the shell", which would look like a bd behavior.
func ResolveBinary(binary string) (string, error) {
	trimmed := strings.TrimSpace(binary)
	if trimmed == "" {
		return "", fmt.Errorf("%s is not set", BinaryEnv)
	}
	absolute, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("%s: %w", BinaryEnv, err)
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s: %s is not a regular file", BinaryEnv, absolute)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s: %s is not executable", BinaryEnv, absolute)
	}
	return absolute, nil
}

// Execute runs one step and captures everything the process produced.
func (e *ProcessExecutor) Execute(ctx context.Context, invocation Invocation) (Capture, error) {
	// The child environment is checked before launch rather than after a
	// confusing failure: a malformed name is silently dropped by the operating
	// system on some platforms and rejected on others, so the same manifest
	// would certify different environments depending on where it ran.
	environment, err := e.childEnvironment(invocation)
	if err != nil {
		return Capture{StepID: invocation.StepID}, fmt.Errorf("step %s: %w", invocation.StepID, err)
	}

	// exec.CommandContext, not a shell: argv reaches the program exactly as the
	// scenario wrote it, with no word splitting, globbing, or quoting.
	command := exec.CommandContext(ctx, e.Binary, invocation.Argv...)
	command.Dir = invocation.Dir
	command.Env = environment
	command.Stdin = bytes.NewReader(invocation.Stdin)

	// Separate buffers: merging them would destroy the contract that a result
	// goes to stdout and a diagnostic goes to stderr.
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	// EnvSet and EnvUnset are deliberately left empty. The applied environment
	// carries the live signing key in the live tier, and the runner is the one
	// place that records it, through sanitizeEnv. An executor that populated
	// them here would write the raw value into every retained artifact.
	capture := Capture{
		StepID: invocation.StepID,
		Argv:   invocation.Argv,
		Cwd:    invocation.Dir,
		Stdin:  invocation.Stdin,
	}
	runErr := command.Run()
	capture.Stdout = stdout.Bytes()
	capture.Stderr = stderr.Bytes()

	switch {
	case runErr == nil:
		capture.ExitCode = 0
	case ctx.Err() != nil:
		// A cancelled run is not a bd outcome. The streams collected so far are
		// retained, but the capture is reported as an execution failure so a
		// timeout can never be normalized into a passing exit code.
		capture.ExecError = ctx.Err().Error()
		return capture, fmt.Errorf("step %s was cancelled: %w", invocation.StepID, ctx.Err())
	default:
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			// The program could not be started or was killed by a signal.
			capture.ExecError = runErr.Error()
			return capture, fmt.Errorf("step %s: %w", invocation.StepID, runErr)
		}
		if exitErr.ExitCode() < 0 {
			capture.ExecError = exitErr.String()
			return capture, fmt.Errorf("step %s was terminated by a signal: %s", invocation.StepID, exitErr)
		}
		capture.ExitCode = exitErr.ExitCode()
	}
	return capture, nil
}

// childEnvironment builds the child's environment from the allowlist, the
// disposable HOME, and the step's declared delta.
func (e *ProcessExecutor) childEnvironment(invocation Invocation) ([]string, error) {
	values := map[string]string{"HOME": e.Home}
	for _, name := range processEnvAllowlist {
		if value, ok := os.LookupEnv(name); ok {
			values[name] = value
		}
	}
	for name, value := range invocation.Env {
		if !envNamePattern.MatchString(name) {
			return nil, fmt.Errorf("environment name %q is not a safe upper-case identifier", name)
		}
		// A NUL cannot survive the C-string environment block, and an embedded
		// newline would corrupt anything parsing the child's environment.
		if strings.ContainsAny(value, "\x00\n") {
			return nil, fmt.Errorf("environment variable %q holds an unusable control character", name)
		}
		values[name] = value
	}
	for _, name := range invocation.Unset {
		delete(values, name)
	}

	// Sorted so a captured environment is stable and diffable.
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)

	environment := make([]string, 0, len(names))
	for _, name := range names {
		environment = append(environment, name+"="+values[name])
	}
	return environment, nil
}
