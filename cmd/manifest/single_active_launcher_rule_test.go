package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The rule this file pins (nostrig-fc7r).
//
// `manifest serve` is a single-active process per repository/authority
// identity. Two of them sharing one state directory would each fold the same
// task and each publish a latest-wins kind-30900 projection for it, so the
// deployment story depends on exactly one running.
//
// The guard is `--instance-lock`, an flock(LOCK_EX) taken before the process
// dials the relay -- and it is OPT-IN. acquireInstanceLock("") returns a no-op
// lock, so a serve invocation that omits the flag gets no exclusion at all.
// That is a deliberate choice (a developer running `manifest serve` against a
// scratch directory should not need it), but it means the production guarantee
// lives in the shipped launchers rather than in the binary.
//
// So the thing that can silently break the constraint is an edit to a launcher:
// someone rewrites the Compose command or adds a new unit file and drops the
// flag, and nothing fails until two hosts are folding one task. This test walks
// every launcher in the repository and fails on any that starts `serve` without
// `--instance-lock`.
//
// The decision this pins is in docs/designs/coordinator-mutation-exclusion.md.
func TestShippedServeLaunchersTakeTheInstanceLock(t *testing.T) {
	root := filepath.Join("..", "..")
	launchers := discoverLauncherFiles(t, root)
	if len(launchers) < 4 {
		t.Fatalf("expected the Dockerfile, Compose file, and systemd units among launchers, found %v", launchers)
	}

	// A launcher states its command one of these ways. Anything else is prose.
	invocationPrefixes := []string{"ExecStart=", "CMD ", "CMD[", "ENTRYPOINT ", "ENTRYPOINT[", "command:"}
	serveToken := regexp.MustCompile(`(^|[\s"'\[,])serve($|[\s"'\],])`)

	checked := 0
	for _, launcher := range launchers {
		body, err := os.ReadFile(filepath.Join(root, launcher))
		if err != nil {
			t.Fatal(err)
		}
		for number, line := range strings.Split(string(body), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			invocation := false
			for _, prefix := range invocationPrefixes {
				if strings.HasPrefix(trimmed, prefix) {
					invocation = true
					break
				}
			}
			if !invocation || !serveToken.MatchString(trimmed) {
				continue
			}
			checked++
			if !strings.Contains(trimmed, "--instance-lock") {
				t.Errorf("%s:%d starts serve without --instance-lock, so two of these can run against one state directory:\n\t%s",
					launcher, number+1, trimmed)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no serve invocation was found in any launcher; the rule matched nothing and would never fail")
	}
}

// The opt-in half of the rule above, stated as an assertion rather than a
// comment: an empty path is a no-op lock, which is exactly why the launchers
// have to pass a real one.
func TestEmptyInstanceLockPathIsANoOpGuard(t *testing.T) {
	first, err := acquireInstanceLock("")
	if err != nil {
		t.Fatalf("empty instance lock path should be permitted: %v", err)
	}
	defer first.Close()
	second, err := acquireInstanceLock("")
	if err != nil {
		t.Fatalf("empty instance lock path excluded a second holder; update docs/designs/coordinator-mutation-exclusion.md: %v", err)
	}
	defer second.Close()
}

// discoverLauncherFiles finds the shipped process launchers by shape rather
// than by a hardcoded list, so a newly added unit file is covered the day it
// lands instead of the day someone remembers to extend this test.
func discoverLauncherFiles(t *testing.T, root string) []string {
	t.Helper()
	launchers := []string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		if entry.IsDir() {
			switch relative {
			case ".git", "third_party", "web", "node_modules", "gen":
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		switch {
		case name == "Dockerfile" || strings.HasPrefix(name, "Dockerfile."):
		case strings.HasPrefix(name, "docker-compose") && (strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")):
		case strings.HasSuffix(name, ".service"):
		default:
			return nil
		}
		launchers = append(launchers, relative)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return launchers
}
