package developmentautomation

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	generatedBranchPrefix = "manifest/"
	maxBranchNameBytes    = 120
)

// BranchNameInput contains only immutable task identity and projected display data.
type BranchNameInput struct {
	Repository            string `json:"repository"`
	CanonicalTaskID       string `json:"canonical_task_id"`
	Title                 string `json:"title"`
	CertifiedDisplayAlias string `json:"certified_display_alias,omitempty"`
}

// GeneratedBranch is the structurally parseable portion of a generated name.
// Reference and title share a hyphen-delimited stem and cannot be recovered
// independently without the task projection that supplied the reference.
type GeneratedBranch struct {
	Name          string `json:"name"`
	ReferenceSlug string `json:"reference_slug"`
	Identity8     string `json:"identity8"`
}

// GenerateBranchName returns the frozen development-automation branch suggestion.
func GenerateBranchName(input BranchNameInput) (string, error) {
	if input.Repository == "" {
		return "", errors.New("repository is required")
	}
	if input.CanonicalTaskID == "" {
		return "", errors.New("canonical task ID is required")
	}
	reference := input.CertifiedDisplayAlias
	if reference == "" {
		reference = "task"
	}
	if err := validateBranchAtom(reference); err != nil {
		return "", fmt.Errorf("certified display alias: %w", err)
	}
	title := titleSlug(input.Title)
	identity := branchIdentity8(input.Repository, input.CanonicalTaskID)
	fixed := len(generatedBranchPrefix) + len(reference) + 1 + 1 + len(identity)
	available := maxBranchNameBytes - fixed
	if available < 1 {
		return "", errors.New("certified display alias leaves no room for a title slug")
	}
	if len(title) > available {
		title = strings.TrimRight(title[:available], "-")
		if title == "" {
			title = "work"
			if len(title) > available {
				return "", errors.New("certified display alias leaves no room for the default title slug")
			}
		}
	}
	name := generatedBranchPrefix + reference + "-" + title + "-" + identity
	if err := validateGitBranchName(name); err != nil {
		return "", err
	}
	return name, nil
}

// ParseGeneratedBranch validates the frozen outer shape. The reference/title
// boundary is intentionally not guessed because both components may contain '-'.
func ParseGeneratedBranch(name string) (GeneratedBranch, error) {
	if err := validateGitBranchName(name); err != nil {
		return GeneratedBranch{}, err
	}
	if !strings.HasPrefix(name, generatedBranchPrefix) {
		return GeneratedBranch{}, errors.New("generated branch must start with manifest/")
	}
	body := strings.TrimPrefix(name, generatedBranchPrefix)
	cut := strings.LastIndexByte(body, '-')
	if cut <= 0 || cut == len(body)-1 {
		return GeneratedBranch{}, errors.New("generated branch is missing its identity suffix")
	}
	stem, identity := body[:cut], body[cut+1:]
	if len(identity) != 8 || !isLowerHex(identity) {
		return GeneratedBranch{}, errors.New("generated branch identity must be 8 lowercase hexadecimal characters")
	}
	if !strings.Contains(stem, "-") {
		return GeneratedBranch{}, errors.New("generated branch is missing its title slug")
	}
	return GeneratedBranch{Name: name, ReferenceSlug: stem, Identity8: identity}, nil
}

func branchIdentity8(repository, canonicalTaskID string) string {
	h := sha256.New()
	var frame [4]byte
	for _, value := range []string{repository, canonicalTaskID} {
		binary.BigEndian.PutUint32(frame[:], uint32(len([]byte(value))))
		_, _ = h.Write(frame[:])
		_, _ = h.Write([]byte(value))
	}
	return hex.EncodeToString(h.Sum(nil))[:8]
}

func titleSlug(title string) string {
	var out strings.Builder
	separator := true
	for _, r := range title {
		var b byte
		switch {
		case r >= 'A' && r <= 'Z':
			b = byte(r + ('a' - 'A'))
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b = byte(r)
		default:
			if !separator && out.Len() > 0 {
				out.WriteByte('-')
			}
			separator = true
			continue
		}
		out.WriteByte(b)
		separator = false
	}
	result := strings.Trim(out.String(), "-")
	if result == "" {
		return "work"
	}
	return result
}

func validateBranchAtom(value string) error {
	if value == "" || value == "." || value == ".." {
		return errors.New("empty, dot, and dot-dot spellings are forbidden")
	}
	if strings.Contains(value, "/") {
		return errors.New("branch component cannot contain a slash")
	}
	return validateGitSpelling(value)
}

func validateGitBranchName(name string) error {
	if name == "" || !utf8.ValidString(name) {
		return errors.New("branch name must be nonempty valid UTF-8")
	}
	if len([]byte(name)) > maxBranchNameBytes {
		return fmt.Errorf("branch name exceeds %d UTF-8 bytes", maxBranchNameBytes)
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return errors.New("branch name contains an empty path segment")
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") {
			return errors.New("branch name contains a forbidden path segment")
		}
		if err := validateGitSpelling(segment); err != nil {
			return err
		}
	}
	return nil
}

func validateGitSpelling(value string) error {
	lower := strings.ToLower(value)
	if strings.Contains(value, "@{") || strings.Contains(value, "\\") || strings.Contains(value, "..") {
		return errors.New("branch name contains a forbidden Git spelling")
	}
	if strings.HasSuffix(value, ".") || strings.HasSuffix(lower, ".lock") {
		return errors.New("branch name has a forbidden Git suffix")
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[", r) {
			return errors.New("branch name contains a forbidden Git character")
		}
	}
	return nil
}

func isLowerHex(value string) bool {
	for _, r := range value {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}
