package nostr

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
)

const (
	beadsSuffixLen      = 8
	beadsPrefixMaxTotal = 8 // including trailing '-'
)

// NormalizeBeadsPrefix normalizes a raw prefix into a beads identifier prefix.
//
// Rules:
// - lowercases
// - keeps only [a-z0-9-]
// - ensures first rune is a letter (prepending "r" if needed)
// - trims leading/trailing hyphens
// - enforces max length so that after appending trailing hyphen total length ≤ 8
// - ensures it ends with a single hyphen
//
// Returns "" if normalization fails.
func NormalizeBeadsPrefix(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.ToLower(raw)

	var b strings.Builder
	b.Grow(len(raw))

	lastWasDash := false
	for _, r := range raw {
		isAllowed := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-'
		if !isAllowed {
			continue
		}
		if r == '-' {
			if lastWasDash {
				continue
			}
			lastWasDash = true
			b.WriteRune('-')
			continue
		}
		lastWasDash = false
		b.WriteRune(r)
	}

	core := strings.Trim(b.String(), "-")
	if core == "" {
		return ""
	}

	if core[0] < 'a' || core[0] > 'z' {
		core = "r" + core
		core = strings.Trim(core, "-")
		if core == "" {
			return ""
		}
	}

	maxCoreLen := beadsPrefixMaxTotal - 1 // reserve space for trailing '-'
	if maxCoreLen <= 0 {
		return ""
	}
	if len(core) > maxCoreLen {
		core = core[:maxCoreLen]
		core = strings.Trim(core, "-")
		if core == "" {
			return ""
		}
	}

	if core[0] < 'a' || core[0] > 'z' {
		// In case truncation exposed a non-letter at the front (unlikely, but safe).
		core = "r" + core
		if len(core) > maxCoreLen {
			core = core[:maxCoreLen]
		}
		core = strings.Trim(core, "-")
		if core == "" {
			return ""
		}
	}

	return core + "-"
}

// DefaultBeadsPrefix derives a reasonable default prefix from repo context.
// - candidate from SanitizeSlug(repoID)
// - if empty, uses first 8 chars of owner hex
// - passes through NormalizeBeadsPrefix
// - falls back to "repo-" if still empty
func DefaultBeadsPrefix(repoID, owner string) string {
	candidate := SanitizeSlug(repoID)

	if strings.TrimSpace(candidate) == "" {
		owner = strings.ToLower(strings.TrimSpace(owner))
		if owner != "" {
			if len(owner) > beadsPrefixMaxTotal {
				owner = owner[:beadsPrefixMaxTotal]
			}
			candidate = owner
		}
	}

	prefix := NormalizeBeadsPrefix(candidate)
	if prefix == "" {
		return "repo-"
	}
	return prefix
}

func validateBeadsPrefix(prefix string) (string, error) {
	norm := NormalizeBeadsPrefix(prefix)
	if norm == "" {
		return "", fmt.Errorf("invalid prefix %q", prefix)
	}
	return norm, nil
}

func beadsHashSuffix(input string) string {
	sum := sha256.Sum256([]byte(input))

	// 36^8 fits within uint64: 2,821,109,907,456
	const mod uint64 = 2821109907456

	v := binary.BigEndian.Uint64(sum[:8])
	v = v % mod

	s := strings.ToLower(strconv.FormatUint(v, 36))
	if len(s) < beadsSuffixLen {
		s = strings.Repeat("0", beadsSuffixLen-len(s)) + s
	}

	// Ensure at least one digit to satisfy hash-like heuristics.
	if !hasDigit(s) {
		d := byte('0' + (sum[8] % 10))
		s = s[:beadsSuffixLen-1] + string(d)
	}

	return s
}

// DisplayAlias is the parsed stable display form. Root is the immutable root
// segment and Ordinals are positive sibling reservations beneath it.
type DisplayAlias struct {
	Root     string
	Prefix   string
	Suffix   string
	Ordinals []uint64
}

const (
	DisplayAliasMaxDepth  = 16
	DisplayAliasMaxLength = 256
)

// ParseDisplayAlias validates authoritative root and nested display syntax.
// Imported roots may use a 4-16 character lowercase alphanumeric suffix; newly
// allocated roots use the existing eight-character candidate helper below.
func ParseDisplayAlias(value string) (DisplayAlias, error) {
	if value == "" || strings.TrimSpace(value) != value || len(value) > DisplayAliasMaxLength {
		return DisplayAlias{}, fmt.Errorf("display alias must be trimmed, non-empty, and at most %d bytes", DisplayAliasMaxLength)
	}
	parts := strings.Split(value, ".")
	if len(parts)-1 > DisplayAliasMaxDepth {
		return DisplayAlias{}, fmt.Errorf("display alias depth exceeds %d", DisplayAliasMaxDepth)
	}
	root := parts[0]
	dash := strings.LastIndexByte(root, '-')
	if dash < 1 || dash == len(root)-1 {
		return DisplayAlias{}, fmt.Errorf("display alias root %q is malformed", root)
	}
	prefix, suffix := root[:dash+1], root[dash+1:]
	if NormalizeBeadsPrefix(prefix) != prefix || len(suffix) < 4 || len(suffix) > 16 {
		return DisplayAlias{}, fmt.Errorf("display alias root %q is malformed", root)
	}
	for _, r := range suffix {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return DisplayAlias{}, fmt.Errorf("display alias root suffix is not lowercase alphanumeric")
		}
	}
	parsed := DisplayAlias{Root: root, Prefix: prefix, Suffix: suffix}
	for _, part := range parts[1:] {
		if part == "" || part[0] == '0' {
			return DisplayAlias{}, fmt.Errorf("display alias ordinal %q is not a positive canonical integer", part)
		}
		ordinal, err := strconv.ParseUint(part, 10, 64)
		if err != nil || ordinal == 0 {
			return DisplayAlias{}, fmt.Errorf("display alias ordinal %q is not a positive canonical integer", part)
		}
		parsed.Ordinals = append(parsed.Ordinals, ordinal)
	}
	return parsed, nil
}

// Parent returns the lexical parent alias for a nested display alias.
func (a DisplayAlias) Parent() string {
	if len(a.Ordinals) == 0 {
		return ""
	}
	parts := make([]string, 1, len(a.Ordinals))
	parts[0] = a.Root
	for _, ordinal := range a.Ordinals[:len(a.Ordinals)-1] {
		parts = append(parts, strconv.FormatUint(ordinal, 10))
	}
	return strings.Join(parts, ".")
}

// DisplayAliasRootCandidate returns one deterministic coordinator collision
// candidate. The probe is part of the hash input; callers must still reserve
// the result atomically before advertising it.
func DisplayAliasRootCandidate(prefix, repository, taskID, allocationID string, probe uint64) (string, error) {
	norm, err := validateBeadsPrefix(prefix)
	if err != nil {
		return "", fmt.Errorf("display alias: %w", err)
	}
	for _, required := range []struct{ name, value string }{
		{"repository", repository}, {"task ID", taskID}, {"allocation ID", allocationID},
	} {
		if strings.TrimSpace(required.value) == "" {
			return "", fmt.Errorf("display alias %s is required", required.name)
		}
	}
	candidate := norm + beadsHashSuffix(strings.Join([]string{repository, taskID, allocationID, strconv.FormatUint(probe, 10)}, "\x00"))
	if _, err := ParseDisplayAlias(candidate); err != nil {
		return "", err
	}
	return candidate, nil
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

// BeadsEpicID returns a spec-compliant epic ID: "<prefix><suffix>" where prefix ends with "-"
// and suffix is a short base36 hash of the repo address.
func BeadsEpicID(prefix, repoOwnerPubKey, repoID string) (string, error) {
	norm, err := validateBeadsPrefix(prefix)
	if err != nil {
		return "", fmt.Errorf("beads epic id: %w", err)
	}

	repoOwnerPubKey = strings.TrimSpace(repoOwnerPubKey)
	repoID = strings.TrimSpace(repoID)
	if repoOwnerPubKey == "" {
		return "", fmt.Errorf("beads epic id: repo owner pubkey is required")
	}
	if repoID == "" {
		return "", fmt.Errorf("beads epic id: repo id is required")
	}

	repoAddr := RepoAddress(repoOwnerPubKey, repoID)
	suffix := beadsHashSuffix(repoAddr)
	return norm + suffix, nil
}

// BeadsIssueID returns a spec-compliant issue ID: "<prefix><suffix>" where prefix ends with "-"
// and suffix is a short base36 hash of "<repoAddr>:<eventID>".
func BeadsIssueID(prefix, repoAddr, eventID string) (string, error) {
	norm, err := validateBeadsPrefix(prefix)
	if err != nil {
		return "", fmt.Errorf("beads issue id: %w", err)
	}

	repoAddr = strings.TrimSpace(repoAddr)
	eventID = strings.TrimSpace(eventID)
	if repoAddr == "" {
		return "", fmt.Errorf("beads issue id: repo address is required")
	}
	if eventID == "" {
		return "", fmt.Errorf("beads issue id: event id is required")
	}

	suffix := beadsHashSuffix(repoAddr + ":" + eventID)
	return norm + suffix, nil
}
