package workspace

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxGitControlBytes = 4 << 10

type gitBoundary struct {
	root       string
	gitDir     string
	commonDir  string
	mainRoot   string
	linkedRoot string
}

func inspectGitBoundary(root string) (gitBoundary, bool, error) {
	controlPath := filepath.Join(root, ".git")
	info, err := os.Lstat(controlPath)
	if errors.Is(err, os.ErrNotExist) {
		return gitBoundary{}, false, nil
	}
	if err != nil {
		return gitBoundary{}, false, fmt.Errorf("inspect %s: %w", controlPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return gitBoundary{}, false, fmt.Errorf("git control path %s must not be a symlink", controlPath)
	}
	if info.IsDir() {
		gitDir, err := filepath.EvalSymlinks(controlPath)
		if err != nil {
			return gitBoundary{}, false, fmt.Errorf("resolve git directory %s: %w", controlPath, err)
		}
		return gitBoundary{root: root, gitDir: gitDir, commonDir: gitDir, mainRoot: root}, true, nil
	}
	if !info.Mode().IsRegular() {
		return gitBoundary{}, false, fmt.Errorf("git control path %s must be a directory or regular file", controlPath)
	}

	line, err := readSmallControlFile(controlPath)
	if err != nil {
		return gitBoundary{}, false, err
	}
	if !strings.HasPrefix(line, "gitdir:") {
		return gitBoundary{}, false, fmt.Errorf("malformed git control file %s: expected gitdir:", controlPath)
	}
	gitDirValue := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDirValue == "" {
		return gitBoundary{}, false, fmt.Errorf("malformed git control file %s: empty gitdir", controlPath)
	}
	gitDir := gitDirValue
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(root, gitDir)
	}
	gitDir, err = filepath.EvalSymlinks(filepath.Clean(gitDir))
	if err != nil {
		return gitBoundary{}, false, fmt.Errorf("resolve gitdir from %s: %w", controlPath, err)
	}
	if stat, err := os.Stat(gitDir); err != nil || !stat.IsDir() {
		if err == nil {
			err = fmt.Errorf("not a directory")
		}
		return gitBoundary{}, false, fmt.Errorf("invalid gitdir %s: %w", gitDir, err)
	}

	boundary := gitBoundary{root: root, gitDir: gitDir, commonDir: gitDir, linkedRoot: root}
	commonPath := filepath.Join(gitDir, "commondir")
	commonInfo, err := os.Lstat(commonPath)
	if errors.Is(err, os.ErrNotExist) {
		return boundary, true, nil
	}
	if err != nil {
		return gitBoundary{}, false, fmt.Errorf("inspect %s: %w", commonPath, err)
	}
	if commonInfo.Mode()&os.ModeSymlink != 0 || !commonInfo.Mode().IsRegular() {
		return gitBoundary{}, false, fmt.Errorf("git commondir %s must be a regular non-symlink file", commonPath)
	}
	commonValue, err := readSmallControlFile(commonPath)
	if err != nil {
		return gitBoundary{}, false, err
	}
	if commonValue == "" {
		return gitBoundary{}, false, fmt.Errorf("malformed git commondir %s: empty path", commonPath)
	}
	commonDir := commonValue
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitDir, commonDir)
	}
	commonDir, err = filepath.EvalSymlinks(filepath.Clean(commonDir))
	if err != nil {
		return gitBoundary{}, false, fmt.Errorf("resolve commondir from %s: %w", commonPath, err)
	}
	boundary.commonDir = commonDir
	if filepath.Base(commonDir) == ".git" {
		candidate := filepath.Dir(commonDir)
		candidateGit, evalErr := filepath.EvalSymlinks(filepath.Join(candidate, ".git"))
		if evalErr == nil && filepath.Clean(candidateGit) == filepath.Clean(commonDir) {
			boundary.mainRoot = candidate
		}
	}
	return boundary, true, nil
}

func readSmallControlFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open git control file %s: %w", path, err)
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, maxGitControlBytes+1))
	if err != nil {
		return "", fmt.Errorf("read git control file %s: %w", path, err)
	}
	if len(body) > maxGitControlBytes {
		return "", fmt.Errorf("git control file %s exceeds %d bytes", path, maxGitControlBytes)
	}
	line := strings.TrimSpace(string(body))
	if strings.ContainsAny(line, "\r\n") {
		return "", fmt.Errorf("git control file %s must contain exactly one line", path)
	}
	return line, nil
}
