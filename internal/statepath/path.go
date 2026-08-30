// Package statepath resolves canonical Manifest state paths with legacy fallback.
package statepath

import (
	"os"
	"path/filepath"
)

const (
	CanonicalDir = ".manifest"
	LegacyDir    = ".nostrig"
)

// PreferredFile returns the canonical .manifest path unless only the legacy
// .nostrig file already exists. This lets existing deployments continue using
// their current durable state without making the legacy location the default.
func PreferredFile(root, name string) string {
	canonical := filepath.Join(root, CanonicalDir, name)
	if _, err := os.Stat(canonical); err == nil {
		return canonical
	}
	legacy := filepath.Join(root, LegacyDir, name)
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	return canonical
}
