// Package workspace owns Manifest workspace configuration, discovery, and
// precedence resolution. It deliberately has no dependency on Cobra or SQLite.
package workspace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"

	"github.com/chebizarro/nostrig/internal/relaypolicy"
)

const (
	SchemaV1          = "manifest.workspace.v1"
	DefaultIndexPath  = ".manifest/index.db"
	maxConfigBytes    = 64 << 10
	maxRelays         = 16
	maxBlossomServers = 16
)

var (
	signerReferencePattern = regexp.MustCompile(`^env:MANIFEST_[A-Z0-9_]+$`)
	eventIDPattern         = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// EnvReferenceError identifies a fail-closed non-secret env:MANIFEST_* reference
// failure without ever including the dereferenced value.
type EnvReferenceError struct {
	Field     string
	Reference string
	Detail    string
}

// EnvReference is a fail-closed, clearable resolved env reference.
// Callers must call Clear() once the resolved value is no longer needed so
// that sensitive material is zeroed out of the process image.
type EnvReference struct {
	field     string
	reference string
	value     string
	cleared   bool
}

// ResolveEnvReferenceCleared validates and dereferences a non-secret env
// reference, returning an EnvReference whose value can be cleared.
func ResolveEnvReferenceCleared(field, reference string, lookup LookupEnv) (*EnvReference, error) {
	reference, err := normalizeEnvReference(field, reference, true)
	if err != nil {
		return nil, err
	}
	if lookup == nil {
		return nil, &EnvReferenceError{Field: field, Reference: reference, Detail: "environment lookup is required"}
	}
	name := strings.TrimPrefix(reference, "env:")
	value, ok := lookup(name)
	if !ok || strings.TrimSpace(value) == "" {
		return nil, &EnvReferenceError{Field: field, Reference: reference, Detail: fmt.Sprintf("%s is unset or empty", name)}
	}
	return &EnvReference{
		field:     field,
		reference: reference,
		value:     strings.TrimSpace(value),
	}, nil
}

// Value returns the resolved value. After Clear() is called, Value returns
// a typed EnvReferenceError with Detail "cleared".
func (r *EnvReference) Value() (string, error) {
	if r.cleared {
		return "", &EnvReferenceError{Field: r.field, Reference: r.reference, Detail: "cleared"}
	}
	return r.value, nil
}

// Clear zeroes the stored value and marks the reference as cleared.
// Subsequent calls to Value() return an error. Clear is idempotent.
func (r *EnvReference) Clear() {
	// Go strings are immutable; overwriting the reference lets the GC reclaim
	// the old backing array. For production-grade zeroing, an unsafe path that
	// overwrites the backing memory would be needed, but the primary defence
	// here is fail-closed: after Clear(), Value() refuses with a typed error.
	r.value = ""
	r.cleared = true
}

func (e *EnvReferenceError) Error() string {
	if e.Reference == "" {
		return fmt.Sprintf("%s: %s", e.Field, e.Detail)
	}
	return fmt.Sprintf("%s %q: %s", e.Field, e.Reference, e.Detail)
}

// Config is the strict, versioned .manifest/workspace.json contract.
type Config struct {
	BoardRelayURL                string          `json:"board_relay_url,omitempty"`
	BoardGrantPubkey             string          `json:"board_grant_pubkey,omitempty"`
	BoardOwnerPubkey             string          `json:"board_owner_pubkey,omitempty"`
	Schema                       string          `json:"schema"`
	RepositoryAddr               string          `json:"repository_addr"`
	Relays                       []string        `json:"relays"`
	BlossomServers               []string        `json:"blossom_servers,omitempty"`
	SignerRef                    string          `json:"signer_ref,omitempty"`
	IndexPath                    string          `json:"index_path"`
	NotificationWorkerSignerRef  string          `json:"notification_worker_signer_ref,omitempty"`
	NotificationRelayPublishURLs []string        `json:"notification_relay_publish_urls,omitempty"`
	NotificationPolicyPin        string          `json:"notification_policy_pin,omitempty"`
	NotificationAdapters         []AdapterConfig `json:"notification_adapters,omitempty"`
	// The coordinator secret is the epoch-authority key and must never be placed
	// in workspace configuration. The env reference may resolve to a local secret
	// outside production; production requires a future remote decrypter capability.
	NotificationCoordinatorCapabilityRef string `json:"notification_coordinator_capability_ref,omitempty"`

	// NotificationCoordinatorCanaryProbe opts in to the negative-capability
	// sign_event canary at boot. It defaults to false because the owner has not
	// decided whether the probe is required in production (correction memo open
	// question Q5, nostrig-bsyh).
	NotificationCoordinatorCanaryProbe bool `json:"notification_coordinator_canary_probe,omitempty"`

	NotificationPublishMaxAttempts int `json:"notification_publish_max_attempts,omitempty"`
}

// DecodeConfig rejects unknown fields, duplicate top-level fields, trailing
// JSON, and invalid values. Returned values are canonicalized.
func DecodeConfig(r io.Reader) (Config, error) {
	if r == nil {
		return Config{}, fmt.Errorf("workspace config reader is required")
	}
	body, err := io.ReadAll(io.LimitReader(r, maxConfigBytes+1))
	if err != nil {
		return Config{}, fmt.Errorf("read workspace config: %w", err)
	}
	if len(body) > maxConfigBytes {
		return Config{}, fmt.Errorf("workspace config exceeds %d bytes", maxConfigBytes)
	}
	if err := rejectDuplicateTopLevelFields(body); err != nil {
		return Config{}, err
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var config Config
	if err := decoder.Decode(&config); err != nil {
		return Config{}, fmt.Errorf("decode workspace config: %w", err)
	}
	if err := requireJSONEOF(decoder); err != nil {
		return Config{}, err
	}
	return NormalizeConfig(config)
}

// EncodeConfig writes the canonical representation with a trailing newline.
func EncodeConfig(w io.Writer, config Config) error {
	canonical, err := NormalizeConfig(config)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(canonical); err != nil {
		return fmt.Errorf("encode workspace config: %w", err)
	}
	return nil
}

// ValidateConfig validates config without changing the caller's value.
func ValidateConfig(config Config) error {
	_, err := NormalizeConfig(config)
	return err
}

// NormalizeConfig validates and returns the canonical v1 representation.
func NormalizeConfig(config Config) (Config, error) {
	if strings.TrimSpace(config.Schema) != SchemaV1 {
		return Config{}, fmt.Errorf("unsupported workspace schema %q", config.Schema)
	}
	repository, err := normalizeRepository(config.RepositoryAddr)
	if err != nil {
		return Config{}, err
	}
	relays, err := normalizeRelaySet(config.Relays, true)
	if err != nil {
		return Config{}, err
	}
	blossomServers, err := normalizeBlossomServers(config.BlossomServers)
	if err != nil {
		return Config{}, err
	}
	signerRef, err := normalizeEnvReference("signer_ref", config.SignerRef, false)
	if err != nil {
		return Config{}, err
	}
	indexPath, err := normalizeWorkspaceIndexPath(config.IndexPath)
	if err != nil {
		return Config{}, err
	}
	workerSignerRef, err := normalizeEnvReference("notification_worker_signer_ref", config.NotificationWorkerSignerRef, false)
	if err != nil {
		return Config{}, err
	}
	publishURLs, err := normalizeRelaySet(config.NotificationRelayPublishURLs, false)
	if err != nil {
		return Config{}, fmt.Errorf("notification_relay_publish_urls: %w", err)
	}
	policyPin, err := normalizePolicyPin("notification_policy_pin", config.NotificationPolicyPin, false)
	if err != nil {
		return Config{}, err
	}
	capabilityRef, err := normalizeEnvReference("notification_coordinator_capability_ref", config.NotificationCoordinatorCapabilityRef, false)
	if err != nil {
		return Config{}, err
	}
	adapters, err := normalizeAdapterConfigs(config.NotificationAdapters)
	if err != nil {
		return Config{}, err
	}
	maxAttempts := config.NotificationPublishMaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 10
	}
	if maxAttempts < 0 {
		return Config{}, fmt.Errorf("notification_publish_max_attempts must not be negative")
	}
	return Config{
		Schema:                               SchemaV1,
		BoardRelayURL:                        config.BoardRelayURL,
		BoardGrantPubkey:                     config.BoardGrantPubkey,
		BoardOwnerPubkey:                     config.BoardOwnerPubkey,
		RepositoryAddr:                       repository,
		Relays:                               relays,
		BlossomServers:                       blossomServers,
		SignerRef:                            signerRef,
		IndexPath:                            indexPath,
		NotificationWorkerSignerRef:          workerSignerRef,
		NotificationRelayPublishURLs:         publishURLs,
		NotificationPolicyPin:                policyPin,
		NotificationAdapters:                 adapters,
		NotificationCoordinatorCapabilityRef: capabilityRef,
		NotificationCoordinatorCanaryProbe:   config.NotificationCoordinatorCanaryProbe,
		NotificationPublishMaxAttempts:       maxAttempts,
	}, nil
}

func normalizeEnvReference(field, value string, required bool) (string, error) {
	reference := strings.TrimSpace(value)
	if reference == "" {
		if required {
			return "", &EnvReferenceError{Field: field, Detail: "an env:MANIFEST_* reference is required"}
		}
		return "", nil
	}
	if !signerReferencePattern.MatchString(reference) {
		return "", &EnvReferenceError{
			Field: field, Reference: reference,
			Detail: "must be an env:MANIFEST_* reference; raw secrets are refused",
		}
	}
	return reference, nil
}

func normalizePolicyPin(field, value string, required bool) (string, error) {
	pin := strings.ToLower(strings.TrimSpace(value))
	if pin == "" {
		if required {
			return "", fmt.Errorf("%s is required", field)
		}
		return "", nil
	}
	if !eventIDPattern.MatchString(pin) {
		return "", fmt.Errorf("%s must be a 64-character hex event ID, got %q", field, value)
	}
	return pin, nil
}

// ResolveEnvReference validates and dereferences a non-secret env reference.
// Errors name only the field and reference, never the resolved secret or token.
func ResolveEnvReference(field, reference string, lookup LookupEnv) (string, error) {
	reference, err := normalizeEnvReference(field, reference, true)
	if err != nil {
		return "", err
	}
	if lookup == nil {
		return "", &EnvReferenceError{Field: field, Reference: reference, Detail: "environment lookup is required"}
	}
	name := strings.TrimPrefix(reference, "env:")
	value, ok := lookup(name)
	if !ok || strings.TrimSpace(value) == "" {
		return "", &EnvReferenceError{Field: field, Reference: reference, Detail: fmt.Sprintf("%s is unset or empty", name)}
	}
	return strings.TrimSpace(value), nil
}

func normalizeRepository(value string) (string, error) {
	coordinate, err := nip34.ParseRepositoryAddress(strings.TrimSpace(value))
	if err != nil {
		return "", fmt.Errorf("repository_addr: %w", err)
	}
	return nip34.RepoAddress(strings.ToLower(coordinate.Owner), coordinate.RepoID), nil
}

func normalizeWorkspaceIndexPath(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = DefaultIndexPath
	}
	if filepath.IsAbs(value) || filepath.VolumeName(value) != "" {
		return "", fmt.Errorf("index_path must be workspace-relative")
	}
	clean := filepath.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("index_path must not escape the workspace")
	}
	return filepath.ToSlash(clean), nil
}

func normalizeRelaySet(values []string, required bool) ([]string, error) {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		normalized, err := normalizeRelayURL(value)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		result = append(result, normalized)
	}
	if required && len(result) == 0 {
		return nil, fmt.Errorf("at least one relay is required")
	}
	if len(result) > maxRelays {
		return nil, fmt.Errorf("at most %d relays are allowed", maxRelays)
	}
	sort.Strings(result)
	return result, nil
}

func normalizeRelayURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("relay URL must not be empty")
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("invalid relay URL %q: %w", value, err)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "ws" && parsed.Scheme != "wss" {
		return "", fmt.Errorf("relay URL %q must use ws or wss", value)
	}
	if parsed.Opaque != "" || parsed.Hostname() == "" {
		return "", fmt.Errorf("relay URL %q must include a host", value)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("relay URL %q must not contain credentials, query parameters, or fragments", value)
	}
	if err := relaypolicy.Check(value); err != nil {
		return "", err
	}
	hostname := strings.ToLower(parsed.Hostname())
	if port := parsed.Port(); port != "" {
		parsed.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		parsed.Host = "[" + hostname + "]"
	} else {
		parsed.Host = hostname
	}
	if parsed.Path == "/" {
		parsed.Path = ""
	}
	parsed.RawPath = ""
	return parsed.String(), nil
}

func rejectDuplicateTopLevelFields(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil {
		return fmt.Errorf("decode workspace config: %w", err)
	}
	delimiter, ok := token.(json.Delim)
	if !ok || delimiter != '{' {
		return fmt.Errorf("decode workspace config: top-level value must be an object")
	}
	seen := map[string]struct{}{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("decode workspace config: %w", err)
		}
		key, ok := token.(string)
		if !ok {
			return fmt.Errorf("decode workspace config: object key must be a string")
		}
		if _, exists := seen[key]; exists {
			return fmt.Errorf("decode workspace config: duplicate field %q", key)
		}
		seen[key] = struct{}{}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return fmt.Errorf("decode workspace config field %q: %w", key, err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return fmt.Errorf("decode workspace config: %w", err)
	}
	return requireJSONEOF(decoder)
}

func normalizeBlossomServers(values []string) ([]string, error) {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		normalized, err := normalizeBlossomServerURL(value)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		result = append(result, normalized)
	}
	if len(result) > maxBlossomServers {
		return nil, fmt.Errorf("at most %d blossom servers are allowed", maxBlossomServers)
	}
	sort.Strings(result)
	return result, nil
}

func normalizeBlossomServerURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("blossom server URL must not be empty")
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("invalid blossom server URL %q: %w", value, err)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("blossom server URL %q must use http or https", value)
	}
	if parsed.Opaque != "" || parsed.Hostname() == "" {
		return "", fmt.Errorf("blossom server URL %q must include a host", value)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("blossom server URL %q must not contain credentials, query parameters, or fragments", value)
	}
	hostname := strings.ToLower(parsed.Hostname())
	if port := parsed.Port(); port != "" {
		parsed.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		parsed.Host = "[" + hostname + "]"
	} else {
		parsed.Host = hostname
	}
	if parsed.Path == "/" {
		parsed.Path = ""
	}
	parsed.RawPath = ""
	return parsed.String(), nil
}

func requireJSONEOF(decoder *json.Decoder) error {
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode workspace config: trailing JSON value")
		}
		return fmt.Errorf("decode workspace config: trailing data: %w", err)
	}
	return nil
}
