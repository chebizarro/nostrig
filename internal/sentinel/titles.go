// Package sentinel defines values shared across layers that signal unusual
// state, such as redaction or sealing, without importing any domain package.
package sentinel

var sentinelTitles = map[string]bool{
	"[purged]": true,
}

// IsSentinelTitle reports whether a title is a redaction or sealing sentinel
// that must not be overwritten by external sources.
func IsSentinelTitle(s string) bool {
	return sentinelTitles[s]
}
