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
)

const (
	SchemaV1         = "manifest.workspace.v1"
	DefaultIndexPath = ".manifest/index.db"
	maxConfigBytes   = 64 << 10
	maxRelays           = 16
	maxBlossomServers   = 16
)

var signerReferencePattern = regexp.MustCompile(`^env:MANIFEST_[A-Z0-9_]+$`)

// Config is the strict, versioned .manifest/workspace.json contract.
type Config struct {
	Schema         string   `json:"schema"`
	RepositoryAddr string   `json:"repository_addr"`
	Relays         []string `json:"relays"`
	BlossomServers []string `json:"blossom_servers,omitempty"`
	SignerRef      string   `json:"signer_ref,omitempty"`
	IndexPath      string   `json:"index_path"`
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
	signerRef := strings.TrimSpace(config.SignerRef)
	if signerRef != "" && !signerReferencePattern.MatchString(signerRef) {
		return Config{}, fmt.Errorf("signer_ref must be empty or an env:MANIFEST_* reference")
	}
	indexPath, err := normalizeWorkspaceIndexPath(config.IndexPath)
	if err != nil {
		return Config{}, err
	}
	return Config{
		Schema:         SchemaV1,
		RepositoryAddr: repository,
		Relays:         relays,
		BlossomServers: blossomServers,
		SignerRef:      signerRef,
		IndexPath:      indexPath,
	}, nil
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
