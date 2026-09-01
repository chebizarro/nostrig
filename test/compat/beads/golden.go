package beads

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ScenarioDir is the corpus subdirectory holding scenario manifests. Keeping
// manifests in their own directory means LoadCorpus can accept plain .json
// without having to guess whether an input fixture is a manifest.
const ScenarioDir = "scenarios"

// GoldenDir is the corpus subdirectory holding expected stream fixtures.
const GoldenDir = "golden"

// InputDir is the corpus subdirectory holding stdin and file inputs.
const InputDir = "inputs"

// ArtifactDirEnv names the directory failure artifacts are written to.
const ArtifactDirEnv = "MANIFEST_COMPAT_ARTIFACT_DIR"

// DefaultArtifactDir is used when ArtifactDirEnv is unset.
const DefaultArtifactDir = "build/compat-failures"

// LoadCorpus decodes every scenario under root, in stable name order.
//
// Loading validates more than decoding does: a stdin fixture a scenario names
// must exist, because a missing input would otherwise be silently read as an
// empty stdin.
func LoadCorpus(root string) ([]Scenario, error) {
	var scenarios []Scenario
	err := filepath.WalkDir(filepath.Join(root, ScenarioDir), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scenario, err := DecodeScenario(data)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		scenario.SourcePath = path
		// A manifest whose name and file disagree makes failure output point
		// at the wrong file.
		if base := strings.TrimSuffix(entry.Name(), ".json"); base != scenario.Name {
			return fmt.Errorf("%s: scenario name %q does not match its file name", path, scenario.Name)
		}
		for _, step := range scenario.Steps {
			if step.StdinFixture == "" {
				continue
			}
			resolved, err := resolveCorpusPath(root, step.StdinFixture)
			if err != nil {
				return fmt.Errorf("%s step %s: %w", path, step.ID, err)
			}
			if _, err := os.Stat(resolved); err != nil {
				return fmt.Errorf("%s step %s: stdin fixture: %w", path, step.ID, err)
			}
		}
		scenarios = append(scenarios, scenario)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(scenarios, func(i, j int) bool {
		if scenarios[i].Name == scenarios[j].Name {
			return scenarios[i].SourcePath < scenarios[j].SourcePath
		}
		return scenarios[i].Name < scenarios[j].Name
	})
	// Two scenarios sharing a name would collide in coverage reporting and in
	// artifact paths.
	for index := 1; index < len(scenarios); index++ {
		if scenarios[index].Name == scenarios[index-1].Name {
			return nil, fmt.Errorf("duplicate scenario name %q in %s and %s", scenarios[index].Name,
				scenarios[index-1].SourcePath, scenarios[index].SourcePath)
		}
	}
	return scenarios, nil
}

// CompareGolden compares one normalized stream against its expectation.
func CompareGolden(root string, expectation Expectation, actual []byte) error {
	if expectation.Empty {
		if len(actual) != 0 {
			return fmt.Errorf("stream must be empty, got %d bytes:\n%s", len(actual), actual)
		}
		return nil
	}
	path, err := resolveCorpusPath(root, expectation.Golden)
	if err != nil {
		return err
	}
	want, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("golden %s does not exist; run the corpus test locally with -update to author it", expectation.Golden)
		}
		return err
	}
	if !bytes.Equal(want, actual) {
		return fmt.Errorf("golden %s mismatch\n--- want ---\n%s\n--- got ---\n%s", expectation.Golden, want, actual)
	}
	return nil
}

// UpdateGolden rewrites one fixture atomically, so an interrupted refresh can
// never leave a half-written expectation that a later run would trust.
func UpdateGolden(root string, expectation Expectation, actual []byte) error {
	if expectation.Empty {
		// There is no file to refresh; an empty expectation is declared in the
		// manifest, and a non-empty stream is a real failure.
		if len(actual) != 0 {
			return fmt.Errorf("stream is declared empty but produced %d bytes; fix the scenario, not the golden", len(actual))
		}
		return nil
	}
	path, err := resolveCorpusPath(root, expectation.Golden)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".golden-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(actual); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporary.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

// EnsureUpdateAllowed refuses a refresh in CI.
//
// A CI job that could rewrite its own expectations proves nothing, so the
// refresh path is local-only by construction rather than by convention.
func EnsureUpdateAllowed(lookupEnv func(string) string) error {
	if strings.TrimSpace(lookupEnv("CI")) != "" {
		return errors.New("golden refresh is local-only: CI must never rewrite the expectations it verifies")
	}
	return nil
}

// OrphanedGoldens lists fixture files under root that no scenario references.
// An orphan is usually the residue of a deleted step, and leaving it in place
// makes the corpus look broader than it is.
func OrphanedGoldens(root string, scenarios []Scenario) ([]string, error) {
	used := map[string]bool{}
	for _, scenario := range scenarios {
		for _, step := range scenario.Steps {
			for _, expectation := range []Expectation{step.Stdout, step.Stderr} {
				if expectation.Golden == "" {
					continue
				}
				path, err := resolveCorpusPath(root, expectation.Golden)
				if err != nil {
					return nil, err
				}
				used[path] = true
			}
		}
	}

	goldenRoot := filepath.Join(root, GoldenDir)
	var orphans []string
	err := filepath.WalkDir(goldenRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if entry.IsDir() {
			return nil
		}
		// Both sides are compared as absolute paths: the corpus root is
		// relative when the corpus package tests itself and absolute when
		// cmd/bd drives it, and "golden/x" must match either way.
		absolute, absErr := filepath.Abs(path)
		if absErr != nil {
			return absErr
		}
		if used[absolute] {
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		orphans = append(orphans, relative)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(orphans)
	return orphans, nil
}

// ArtifactDir resolves where failure artifacts are written.
func ArtifactDir(lookupEnv func(string) string) string {
	if configured := strings.TrimSpace(lookupEnv(ArtifactDirEnv)); configured != "" {
		return configured
	}
	return DefaultArtifactDir
}

// WriteFailureArtifacts records every capture of a failed scenario so a CI
// failure can be diagnosed without rerunning it.
func WriteFailureArtifacts(dir string, result ScenarioResult) error {
	base := filepath.Join(dir, result.Scenario.Name)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	for index, step := range result.Steps {
		prefix := filepath.Join(base, fmt.Sprintf("%02d-%s", index, step.Capture.StepID))
		if err := os.WriteFile(prefix+".stdout", step.Capture.Stdout, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(prefix+".stderr", step.Capture.Stderr, 0o644); err != nil {
			return err
		}
		// The capture is written with its environment already sanitized, so an
		// artifact is safe to attach to a build.
		metadata, err := json.MarshalIndent(struct {
			Capture  Capture  `json:"capture"`
			Failures []string `json:"failures,omitempty"`
		}{Capture: step.Capture, Failures: step.Failures}, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(prefix+".json", metadata, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// resolveCorpusPath keeps every fixture read or written inside the corpus.
func resolveCorpusPath(root, relative string) (string, error) {
	if err := validRelativePath(relative); err != nil {
		return "", err
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	resolved := filepath.Join(absoluteRoot, filepath.Clean(relative))
	if resolved != absoluteRoot && !strings.HasPrefix(resolved, absoluteRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes the corpus root", relative)
	}
	return resolved, nil
}
