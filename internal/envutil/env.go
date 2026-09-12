// Package envutil centralizes Manifest environment variable compatibility.
package envutil

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

var (
	warnedLegacy  sync.Map
	warningWriter io.Writer = os.Stderr
)

// ManifestEnvName is the canonical environment variable name for the Manifest
// deployment environment. It controls production-mode enforcement across all
// daemon and signer paths.
const ManifestEnvName = "MANIFEST_ENV"

// Lookup returns the canonical environment value when present. For MANIFEST_*
// keys it falls back to the corresponding deprecated NOSTRIG_* key and emits a
// warning once per legacy key for the lifetime of the process.
func Lookup(key string) (string, bool) {
	if value, ok := os.LookupEnv(key); ok {
		return value, true
	}
	if !strings.HasPrefix(key, "MANIFEST_") {
		return "", false
	}

	legacyKey := "NOSTRIG_" + strings.TrimPrefix(key, "MANIFEST_")
	value, ok := os.LookupEnv(legacyKey)
	if !ok {
		return "", false
	}
	if _, loaded := warnedLegacy.LoadOrStore(legacyKey, struct{}{}); !loaded {
		fmt.Fprintf(warningWriter, "warning: %s is deprecated; use %s instead\n", legacyKey, key)
	}
	return value, true
}

// Get is the os.Getenv equivalent with MANIFEST_*/NOSTRIG_* compatibility.
func Get(key string) string {
	value, _ := Lookup(key)
	return value
}
