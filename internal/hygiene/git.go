package hygiene

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
)

const (
	// DefaultMaxCommits bounds one reachable-history scan.
	DefaultMaxCommits = 100_000
	// DefaultMaxGitOutputBytes bounds parsed `git log` output at 64 MiB.
	DefaultMaxGitOutputBytes = 64 << 20
	// MaxGitCommits and MaxGitOutputBytes are hard ceilings. They exist so a
	// caller-supplied bound can never overflow the `+1` probe used to detect
	// truncation, and so no configuration can ask for an unbounded scan.
	MaxGitCommits     = 10_000_000
	MaxGitOutputBytes = 1 << 32
	// maxGitStderrBytes caps captured diagnostic text. Git failure messages are
	// short; anything larger is noise we must not accumulate.
	maxGitStderrBytes = 8 << 10
)

// ScanReason is the closed vocabulary explaining why a Git scan could not prove
// complete evidence. An empty reason means the scan was complete.
type ScanReason string

const (
	ScanGitUnavailable      ScanReason = "git_unavailable"
	ScanNotARepository      ScanReason = "not_a_repository"
	ScanShallowHistory      ScanReason = "shallow_history"
	ScanCommitLimitExceeded ScanReason = "commit_limit_exceeded"
	ScanOutputLimitExceeded ScanReason = "output_limit_exceeded"
	ScanMalformedOutput     ScanReason = "malformed_output"
	ScanCommandFailed       ScanReason = "command_failed"
	ScanAmbiguousIdentifier ScanReason = "ambiguous_identifier"
)

// GitScanRequest is one bounded, read-only reachable-history scan.
type GitScanRequest struct {
	Root           string   `json:"root"`
	Identifiers    []string `json:"identifiers"`
	MaxCommits     int      `json:"max_commits,omitempty"`
	MaxOutputBytes int64    `json:"max_output_bytes,omitempty"`
}

// GitScanResult reports matched identifiers and explicit scan evidence. It
// deliberately carries commit hashes and matched identifiers only, never
// unrelated commit text.
type GitScanResult struct {
	Root           string              `json:"root"`
	Complete       bool                `json:"complete"`
	Reason         ScanReason          `json:"reason,omitempty"`
	Detail         string              `json:"detail,omitempty"`
	Shallow        bool                `json:"shallow"`
	ScannedCommits int                 `json:"scanned_commits"`
	Matches        map[string][]string `json:"matches"`
}

// GitHistoryScanner is the narrow seam Doctor and Orphans use to observe Git.
type GitHistoryScanner interface {
	Scan(context.Context, GitScanRequest) (GitScanResult, error)
}

// CommandGitScanner runs the real `git` binary read-only. It never fetches,
// writes, or mutates the repository it inspects.
type CommandGitScanner struct {
	// Executable overrides the git binary; empty means "git" on PATH.
	Executable string
}

func (s CommandGitScanner) binary() string {
	if strings.TrimSpace(s.Executable) != "" {
		return s.Executable
	}
	return "git"
}

// Scan enumerates commits reachable from current local refs. Unreachable
// objects and reflogs are deliberately excluded: an orphan report must describe
// history a reviewer can actually reach. Merge commits are included.
func (s CommandGitScanner) Scan(ctx context.Context, request GitScanRequest) (GitScanResult, error) {
	root := strings.TrimSpace(request.Root)
	if root == "" {
		root = "."
	}
	maxCommits := request.MaxCommits
	if maxCommits <= 0 {
		maxCommits = DefaultMaxCommits
	}
	if maxCommits > MaxGitCommits {
		return GitScanResult{}, fmt.Errorf("git scan commit bound %d exceeds the maximum %d", maxCommits, MaxGitCommits)
	}
	maxBytes := request.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxGitOutputBytes
	}
	if maxBytes > MaxGitOutputBytes {
		return GitScanResult{}, fmt.Errorf("git scan output bound %d exceeds the maximum %d", maxBytes, MaxGitOutputBytes)
	}
	result := GitScanResult{Root: root, Matches: map[string][]string{}}

	if _, err := exec.LookPath(s.binary()); err != nil {
		result.Reason, result.Detail = ScanGitUnavailable, err.Error()
		return result, nil
	}
	if output, err := s.run(ctx, root, maxBytes, "rev-parse", "--is-inside-work-tree"); err != nil {
		if ctx.Err() != nil {
			return GitScanResult{}, ctx.Err()
		}
		if errors.Is(err, errGitOutputLimit) {
			result.Reason, result.Detail = ScanOutputLimitExceeded, outputLimitDetail(maxBytes)
			return result, nil
		}
		result.Reason, result.Detail = ScanNotARepository, gitFailureDetail(output, err)
		return result, nil
	}
	shallow, err := s.run(ctx, root, maxBytes, "rev-parse", "--is-shallow-repository")
	if err != nil {
		if ctx.Err() != nil {
			return GitScanResult{}, ctx.Err()
		}
		if errors.Is(err, errGitOutputLimit) {
			result.Reason, result.Detail = ScanOutputLimitExceeded, outputLimitDetail(maxBytes)
			return result, nil
		}
		result.Reason, result.Detail = ScanCommandFailed, gitFailureDetail(shallow, err)
		return result, nil
	}
	result.Shallow = strings.TrimSpace(string(shallow)) == "true"

	// One extra commit distinguishes "exactly at the bound" from "truncated".
	body, err := s.run(ctx, root, maxBytes, "--no-pager", "log", "--all", "-z",
		fmt.Sprintf("--max-count=%d", maxCommits+1), "--format=%H%x00%B")
	if err != nil {
		if ctx.Err() != nil {
			return GitScanResult{}, ctx.Err()
		}
		if errors.Is(err, errGitOutputLimit) {
			result.Reason, result.Detail = ScanOutputLimitExceeded, outputLimitDetail(maxBytes)
			return result, nil
		}
		result.Reason, result.Detail = ScanCommandFailed, gitFailureDetail(body, err)
		return result, nil
	}

	commits, err := parseGitLog(body)
	if err != nil {
		result.Reason, result.Detail = ScanMalformedOutput, err.Error()
		return result, nil
	}
	result.ScannedCommits = len(commits)
	if len(commits) > maxCommits {
		result.ScannedCommits = maxCommits
		result.Reason = ScanCommitLimitExceeded
		result.Detail = fmt.Sprintf("reachable history exceeds %d commits", maxCommits)
		return result, nil
	}

	matches := make(map[string]map[string]struct{}, len(request.Identifiers))
	for _, commit := range commits {
		for _, identifier := range request.Identifiers {
			if identifier == "" || !containsIdentifier(commit.message, identifier) {
				continue
			}
			if matches[identifier] == nil {
				matches[identifier] = make(map[string]struct{})
			}
			matches[identifier][commit.hash] = struct{}{}
		}
	}
	for identifier, hashes := range matches {
		sorted := make([]string, 0, len(hashes))
		for hash := range hashes {
			sorted = append(sorted, hash)
		}
		sort.Strings(sorted)
		result.Matches[identifier] = sorted
	}
	if result.Shallow {
		// Matches are real, but absence of a match proves nothing.
		result.Reason = ScanShallowHistory
		result.Detail = "shallow repository; unfetched history cannot be scanned"
		return result, nil
	}
	result.Complete = true
	return result, nil
}

var errGitOutputLimit = errors.New("git output limit exceeded")

func (s CommandGitScanner) run(ctx context.Context, root string, maxBytes int64, args ...string) ([]byte, error) {
	full := append([]string{"-C", root}, args...)
	command := exec.CommandContext(ctx, s.binary(), full...)
	// A hygiene scan must never block on credentials, hooks, or a pager.
	command.Env = append(command.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_PAGER=cat")
	command.Stdin = nil
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// Stderr is captured for diagnostics but must be bounded too: a runaway
	// hook or error loop cannot be allowed to grow this buffer without limit.
	var stderr bytes.Buffer
	command.Stderr = &limitedWriter{buffer: &stderr, remaining: maxGitStderrBytes}
	if err := command.Start(); err != nil {
		return nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(stdout, maxBytes+1))
	truncated := int64(len(body)) > maxBytes
	if truncated {
		_ = command.Process.Kill()
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := command.Wait()
	switch {
	case truncated:
		return nil, errGitOutputLimit
	case readErr != nil:
		return nil, readErr
	case waitErr != nil:
		return append(body, stderr.Bytes()...), waitErr
	}
	return body, nil
}

// limitedWriter accepts at most a fixed number of bytes and silently discards
// the rest, so a bounded scan cannot be turned into unbounded memory growth.
type limitedWriter struct {
	buffer    *bytes.Buffer
	remaining int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.remaining > 0 {
		chunk := p
		if len(chunk) > w.remaining {
			chunk = chunk[:w.remaining]
		}
		w.buffer.Write(chunk)
		w.remaining -= len(chunk)
	}
	return len(p), nil
}

func outputLimitDetail(maxBytes int64) string {
	return fmt.Sprintf("git output exceeded %d bytes", maxBytes)
}

func gitFailureDetail(output []byte, err error) string {
	detail := strings.TrimSpace(string(output))
	if detail == "" {
		return err.Error()
	}
	if len(detail) > 512 {
		detail = detail[:512]
	}
	return detail
}

type gitCommit struct {
	hash    string
	message string
}

// parseGitLog decodes `git log -z --format=%H%x00%B` output. Git forbids NUL in
// commit messages, so the record grammar is unambiguous. Commit hashes are
// deduplicated because `--all` can reach the same commit from several refs.
func parseGitLog(body []byte) ([]gitCommit, error) {
	fields := strings.Split(string(body), "\x00")
	// A trailing terminator produces one empty final field.
	if len(fields) != 0 && fields[len(fields)-1] == "" {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("git log produced %d NUL-delimited fields, want an even hash/message count", len(fields))
	}
	commits := make([]gitCommit, 0, len(fields)/2)
	seen := make(map[string]struct{}, len(fields)/2)
	for index := 0; index < len(fields); index += 2 {
		hash := strings.TrimSpace(fields[index])
		if !validCommitHash(hash) {
			return nil, fmt.Errorf("git log produced an invalid commit hash %q", truncateForError(hash))
		}
		if _, duplicate := seen[hash]; duplicate {
			continue
		}
		seen[hash] = struct{}{}
		commits = append(commits, gitCommit{hash: hash, message: fields[index+1]})
	}
	return commits, nil
}

func validCommitHash(value string) bool {
	if len(value) < 40 || len(value) > 64 {
		return false
	}
	for index := 0; index < len(value); index++ {
		char := value[index]
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}

func truncateForError(value string) string {
	if len(value) > 64 {
		return value[:64] + "..."
	}
	return value
}

// containsIdentifier reports a byte-exact, case-sensitive occurrence bounded on
// both sides by a character outside the identifier grammar. The boundary set is
// frozen so `task-12` never matches `task-123` and `abc` never matches
// `task:abc` (the latter is scanned under its own `task:` identifier).
func containsIdentifier(text, identifier string) bool {
	if identifier == "" {
		return false
	}
	for offset := 0; ; {
		index := strings.Index(text[offset:], identifier)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(identifier)
		leftOK := start == 0 || isIdentifierBoundary(text[start-1])
		rightOK := end == len(text) || isIdentifierBoundary(text[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
}

// isIdentifierBoundary reports whether a byte terminates an identifier. The
// grammar `[A-Za-z0-9._:/-]` is frozen: widening it would create false
// negatives and narrowing it would create false positives.
func isIdentifierBoundary(char byte) bool {
	switch {
	case char >= 'A' && char <= 'Z', char >= 'a' && char <= 'z', char >= '0' && char <= '9':
		return false
	case char == '.', char == '_', char == ':', char == '/', char == '-':
		return false
	default:
		return true
	}
}
