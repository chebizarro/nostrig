package formula

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// FileResolver resolves only local components beneath Root. It never performs
// network, environment, clock, or signer access.
type FileResolver struct {
	Root      string
	Published Resolver
}

func (resolver FileResolver) ResolveFormula(ctx context.Context, reference FormulaReference) (ResolvedFormula, error) {
	if err := ctx.Err(); err != nil {
		return ResolvedFormula{}, err
	}
	if reference.Path == "" {
		if resolver.Published == nil {
			return ResolvedFormula{}, domainError(CodeDecode, reference.Coordinate, "published formula resolution is unavailable")
		}
		return resolver.Published.ResolveFormula(ctx, reference)
	}
	root, err := canonicalRoot(resolver.Root)
	if err != nil {
		return ResolvedFormula{}, wrapError(CodePathEscape, reference.Path, "resolve formula root", err)
	}
	base := root
	if reference.Origin != "" && reference.Origin != "-" {
		origin, err := filepath.Abs(reference.Origin)
		if err != nil {
			return ResolvedFormula{}, wrapError(CodePathEscape, reference.Path, "resolve component origin", err)
		}
		base = filepath.Dir(origin)
	}
	candidate := reference.Path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(base, candidate)
	}
	candidate, err = filepath.Abs(candidate)
	if err != nil {
		return ResolvedFormula{}, wrapError(CodePathEscape, reference.Path, "resolve component path", err)
	}
	canonical, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return ResolvedFormula{}, wrapError(CodeDecode, reference.Path, "read component formula", err)
	}
	if !pathWithin(root, canonical) {
		return ResolvedFormula{}, domainError(CodePathEscape, reference.Path, "component escapes formula root")
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return ResolvedFormula{}, wrapError(CodeDecode, reference.Path, "inspect component formula", err)
	}
	if !info.Mode().IsRegular() {
		return ResolvedFormula{}, domainError(CodeDecode, reference.Path, "component formula must be a regular file")
	}
	body, err := readBoundedFile(canonical)
	if err != nil {
		return ResolvedFormula{}, err
	}
	format, err := DetectFormat("", canonical)
	if err != nil {
		return ResolvedFormula{}, err
	}
	source, err := DecodeSource(body, format, canonical)
	if err != nil {
		return ResolvedFormula{}, err
	}
	return ResolvedFormula{Source: source}, nil
}

func ReadSource(path, explicitFormat string, stdin io.Reader) (SourceFormula, SourceFormat, error) {
	format, err := DetectFormat(explicitFormat, path)
	if err != nil {
		return SourceFormula{}, "", err
	}
	origin := path
	var body []byte
	if path == "-" {
		origin = "-"
		if stdin == nil {
			return SourceFormula{}, "", domainError(CodeDecode, origin, "stdin is unavailable")
		}
		body, err = io.ReadAll(io.LimitReader(stdin, MaxSourceBytes+1))
	} else {
		absolute, absoluteErr := filepath.Abs(path)
		if absoluteErr != nil {
			return SourceFormula{}, "", wrapError(CodeDecode, path, "resolve formula path", absoluteErr)
		}
		canonical, canonicalErr := filepath.EvalSymlinks(absolute)
		if canonicalErr != nil {
			return SourceFormula{}, "", wrapError(CodeDecode, path, "resolve formula path", canonicalErr)
		}
		origin = canonical
		body, err = readBoundedFile(canonical)
	}
	if err != nil {
		return SourceFormula{}, "", wrapError(CodeDecode, origin, "read formula source", err)
	}
	if len(body) > MaxSourceBytes {
		return SourceFormula{}, "", domainError(CodeLimitExceeded, origin, "formula source exceeds %d bytes", MaxSourceBytes)
	}
	source, err := DecodeSource(body, format, origin)
	return source, format, err
}

func FormulaRoot(source SourceFormula, explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return canonicalRoot(explicit)
	}
	if source.Origin != "" && source.Origin != "-" {
		return canonicalRoot(filepath.Dir(source.Origin))
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return canonicalRoot(cwd)
}

func canonicalRoot(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("formula root is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("formula root is not a directory")
	}
	return filepath.Clean(canonical), nil
}

func pathWithin(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func readBoundedFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, MaxSourceBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxSourceBytes {
		return nil, domainError(CodeLimitExceeded, path, "formula source exceeds %d bytes", MaxSourceBytes)
	}
	return body, nil
}
