package liveacceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// DiagnosticSchema versions the snapshot so a retained artifact stays readable
// when the shape changes.
const DiagnosticSchema = "manifest.live-acceptance.diagnostics.v1"

// RedactedToken is the fixed value written in place of anything secret-bearing.
// A fixed token is used rather than omission so an artifact records that a
// value existed and was removed.
const RedactedToken = "[redacted]"

// redactedNameFragments are substrings whose values never reach an artifact.
// The list matches the corpus harness deliberately: a live run writes both
// kinds of artifact into the same retained directory, and one being stricter
// than the other would be a false sense of safety.
var redactedNameFragments = []string{"SECRET", "NSEC", "PRIVATE", "PRIVKEY", "PASSWORD", "TOKEN", "KEY", "BUNKER"}

// keyMaterialPattern matches the encodings a signing key actually appears in.
// It is a last-resort tripwire on the fully encoded snapshot, not the primary
// defense, which is that a secret is never placed in a snapshot at all.
var keyMaterialPattern = regexp.MustCompile(`(?i)(nsec1[0-9a-z]{20,}|bunker://)`)

// loopbackHosts are the only hosts whose address survives redaction intact. A
// disposable container on this machine is not sensitive; a remote relay URL
// can name infrastructure that should not be published in a CI artifact.
var loopbackHosts = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true, "0.0.0.0": true}

// WorkspaceDiagnostic is the safe per-workspace record.
type WorkspaceDiagnostic struct {
	Name             string `json:"name"`
	Repository       string `json:"repository,omitempty"`
	IndexPresent     bool   `json:"index_present"`
	CoverageState    string `json:"coverage_state,omitempty"`
	OpenGaps         int    `json:"open_gaps,omitempty"`
	ActiveGeneration string `json:"active_generation,omitempty"`
}

// DiagnosticSnapshot is everything a live failure needs and nothing a secret
// could hide in.
//
// It records state, counts, and identifiers only. Request bodies, event
// content, signed payloads, and raw environments are deliberately absent: a
// retained CI artifact is world-readable to anyone with build access, and the
// evidence that explains a live failure is which stage was reached, not what
// was said on the wire.
type DiagnosticSnapshot struct {
	Schema          string                `json:"schema"`
	CapturedAt      time.Time             `json:"captured_at"`
	Scenario        string                `json:"scenario,omitempty"`
	ServiceState    string                `json:"service_state,omitempty"`
	ServiceError    string                `json:"service_error,omitempty"`
	ReadyAddr       string                `json:"ready_addr,omitempty"`
	Relays          []string              `json:"relays,omitempty"`
	Actors          []ActorIdentity       `json:"actors,omitempty"`
	Workspaces      []WorkspaceDiagnostic `json:"workspaces,omitempty"`
	JournalPath     string                `json:"journal_path,omitempty"`
	JournalCommands int                   `json:"journal_commands"`
	OutboxPath      string                `json:"outbox_path,omitempty"`
	OutboxEntries   int                   `json:"outbox_entries"`
	Environment     map[string]string     `json:"environment,omitempty"`
	Notes           []string              `json:"notes,omitempty"`
}

// WriteDiagnostics redacts the snapshot and writes it as indented JSON.
//
// Redaction is applied here rather than trusted to the caller, because the
// caller is a failing test that is already in trouble. The encoded body is
// then re-checked for key material and the write is refused outright if any is
// found: writing a partially redacted artifact would be worse than writing
// none, since it would look reviewed.
func WriteDiagnostics(path string, snapshot DiagnosticSnapshot) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return errors.New("a diagnostics path is required")
	}
	snapshot.Schema = DiagnosticSchema
	if snapshot.CapturedAt.IsZero() {
		snapshot.CapturedAt = time.Now().UTC()
	}
	snapshot.CapturedAt = snapshot.CapturedAt.UTC()
	snapshot.Environment = RedactEnvironment(snapshot.Environment)
	snapshot.Relays = RedactURLs(snapshot.Relays)

	body, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return fmt.Errorf("encode diagnostics: %w", err)
	}
	if match := keyMaterialPattern.Find(body); match != nil {
		return fmt.Errorf("refusing to write diagnostics: the snapshot carries key material (%s)",
			keyMaterialPattern.ReplaceAllString(string(match), "<key material>"))
	}
	if err := os.MkdirAll(filepath.Dir(trimmed), 0o700); err != nil {
		return err
	}
	return os.WriteFile(trimmed, append(body, '\n'), 0o600)
}

// RedactEnvironment replaces every secret-bearing value with a fixed token,
// keeping the names so an artifact still shows what was configured.
func RedactEnvironment(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	redacted := make(map[string]string, len(values))
	for name, value := range values {
		redacted[name] = redactValue(name, value)
	}
	return redacted
}

// RedactURL keeps a loopback relay address intact and reduces anything else to
// its scheme, because a live suite may legitimately point at infrastructure
// whose address is not for publication.
func RedactURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return RedactedToken
	}
	if parsed.User != nil {
		// Credentials in a URL are never safe to retain, whatever the host.
		return parsed.Scheme + "://" + RedactedToken
	}
	if loopbackHosts[parsed.Hostname()] {
		return parsed.Scheme + "://" + parsed.Host + parsed.Path
	}
	return parsed.Scheme + "://" + RedactedToken
}

// RedactURLs applies RedactURL across a set, preserving order.
func RedactURLs(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	redacted := make([]string, 0, len(raw))
	for _, value := range raw {
		redacted = append(redacted, RedactURL(value))
	}
	return redacted
}

// CountJSONArray reports how many entries a JSON document's array holds,
// either the whole document when field is empty or one named top-level field.
//
// A missing file counts zero and is not an error: the durable journal and
// outbox are written lazily, and "the service never wrote an outbox" is itself
// a diagnostic worth recording rather than a reason to fail writing the
// snapshot.
func CountJSONArray(path, field string) (int, error) {
	raw, err := os.ReadFile(strings.TrimSpace(path))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(field) == "" {
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return 0, fmt.Errorf("%s is not a JSON array: %w", path, err)
		}
		return len(entries), nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return 0, fmt.Errorf("%s is not a JSON object: %w", path, err)
	}
	value, ok := document[field]
	if !ok {
		return 0, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(value, &entries); err != nil {
		return 0, fmt.Errorf("%s field %q is not an array: %w", path, field, err)
	}
	return len(entries), nil
}

// RedactedNames lists the environment names whose values were removed, sorted.
// It exists so a failure message can say what was withheld.
func RedactedNames(values map[string]string) []string {
	var names []string
	for name, value := range values {
		if redactValue(name, value) == RedactedToken {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func redactValue(name, value string) string {
	upper := strings.ToUpper(name)
	for _, fragment := range redactedNameFragments {
		if strings.Contains(upper, fragment) {
			return RedactedToken
		}
	}
	// A safely named variable can still hold a key if a caller misconfigured
	// it, so the value is checked as well as the name.
	if keyMaterialPattern.MatchString(value) {
		return RedactedToken
	}
	return value
}
