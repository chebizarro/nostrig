package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/envutil"
)

// ValueSource identifies the winning precedence tier for a resolved field.
type ValueSource string

const (
	SourceDefault     ValueSource = "default"
	SourceWorkspace   ValueSource = "workspace"
	SourceEnvironment ValueSource = "environment"
	SourceFlag        ValueSource = "flag"
)

// Overrides uses pointers so explicitly supplied empty values remain visible.
type Overrides struct {
	RepositoryAddr                       *string
	Relays                               *[]string
	SignerRef                            *string
	IndexPath                            *string
	NotificationWorkerSignerRef          *string
	NotificationRelayPublishURLs         *[]string
	NotificationPolicyPin                *string
	NotificationCoordinatorCapabilityRef *string
}

type LookupEnv func(string) (string, bool)

type ResolveOptions struct {
	StartDir      string
	LookupEnv     LookupEnv
	Discovery     *Discovery
	SkipDiscovery bool
	Overrides     Overrides
}

type ResolvedSources struct {
	RepositoryAddr                       ValueSource `json:"repository_addr"`
	Relays                               ValueSource `json:"relays"`
	SignerRef                            ValueSource `json:"signer_ref"`
	IndexPath                            ValueSource `json:"index_path"`
	NotificationWorkerSignerRef          ValueSource `json:"notification_worker_signer_ref"`
	NotificationRelayPublishURLs         ValueSource `json:"notification_relay_publish_urls"`
	NotificationPolicyPin                ValueSource `json:"notification_policy_pin"`
	NotificationAdapters                 ValueSource `json:"notification_adapters"`
	NotificationCoordinatorCapabilityRef ValueSource `json:"notification_coordinator_capability_ref"`
	NotificationCoordinatorCanaryProbe   ValueSource `json:"notification_coordinator_canary_probe"`
}

// Resolved is canonical command configuration. IndexPath is absolute.
type Resolved struct {
	RepositoryAddr                       string          `json:"repository_addr"`
	Relays                               []string        `json:"relays"`
	SignerRef                            string          `json:"signer_ref"`
	IndexPath                            string          `json:"index_path"`
	NotificationWorkerSignerRef          string          `json:"notification_worker_signer_ref"`
	NotificationRelayPublishURLs         []string        `json:"notification_relay_publish_urls"`
	NotificationPolicyPin                string          `json:"notification_policy_pin"`
	NotificationAdapters                 []AdapterConfig `json:"notification_adapters"`
	NotificationCoordinatorCapabilityRef string          `json:"notification_coordinator_capability_ref"`
	NotificationCoordinatorCanaryProbe   bool            `json:"notification_coordinator_canary_probe"`
	Sources                              ResolvedSources `json:"sources"`
	Workspace                            *Discovery      `json:"workspace,omitempty"`
	Config                               *Config         `json:"-"`
}

// Resolve applies flag > environment > workspace > default precedence. A
// discovered corrupt workspace is never masked by a higher tier.
func Resolve(options ResolveOptions) (Resolved, error) {
	start, err := canonicalDirectory(options.StartDir)
	if err != nil {
		return Resolved{}, err
	}
	lookup := options.LookupEnv
	if lookup == nil {
		lookup = envutil.Lookup
	}

	var discovery *Discovery
	if options.Discovery != nil {
		copy := *options.Discovery
		discovery = &copy
	} else if !options.SkipDiscovery {
		found, discoverErr := Discover(start)
		if discoverErr == nil {
			discovery = &found
		} else if !errors.Is(discoverErr, ErrWorkspaceNotFound) {
			return Resolved{}, discoverErr
		}
	}

	var config *Config
	if discovery != nil {
		loaded, loadErr := LoadConfig(discovery.ConfigPath)
		if loadErr != nil {
			return Resolved{}, loadErr
		}
		config = &loaded
	}
	resolved := Resolved{Workspace: discovery, Config: config}

	if options.Overrides.RepositoryAddr != nil {
		value := strings.TrimSpace(*options.Overrides.RepositoryAddr)
		if value == "" {
			return Resolved{}, fmt.Errorf("explicit repository address must not be empty")
		}
		resolved.RepositoryAddr, err = normalizeRepository(value)
		resolved.Sources.RepositoryAddr = SourceFlag
	} else if value, ok := lookup("MANIFEST_REPO_ADDR"); ok {
		if strings.TrimSpace(value) == "" {
			return Resolved{}, fmt.Errorf("MANIFEST_REPO_ADDR must not be empty when set")
		}
		resolved.RepositoryAddr, err = normalizeRepository(value)
		resolved.Sources.RepositoryAddr = SourceEnvironment
	} else if config != nil {
		resolved.RepositoryAddr = config.RepositoryAddr
		resolved.Sources.RepositoryAddr = SourceWorkspace
	} else {
		resolved.Sources.RepositoryAddr = SourceDefault
	}
	if err != nil {
		return Resolved{}, err
	}

	if options.Overrides.Relays != nil {
		if len(*options.Overrides.Relays) == 0 {
			return Resolved{}, fmt.Errorf("explicit relay set must not be empty")
		}
		resolved.Relays, err = normalizeRelaySet(*options.Overrides.Relays, true)
		resolved.Sources.Relays = SourceFlag
	} else if values, present := relayEnvironment(lookup); present {
		resolved.Relays, err = normalizeRelaySet(values, true)
		resolved.Sources.Relays = SourceEnvironment
	} else if config != nil {
		resolved.Relays = append([]string(nil), config.Relays...)
		resolved.Sources.Relays = SourceWorkspace
	} else {
		resolved.Sources.Relays = SourceDefault
	}
	if err != nil {
		return Resolved{}, err
	}

	if options.Overrides.NotificationRelayPublishURLs != nil {
		if len(*options.Overrides.NotificationRelayPublishURLs) == 0 {
			return Resolved{}, fmt.Errorf("explicit notification relay publish URL set must not be empty")
		}
		resolved.NotificationRelayPublishURLs, err = normalizeRelaySet(*options.Overrides.NotificationRelayPublishURLs, true)
		resolved.Sources.NotificationRelayPublishURLs = SourceFlag
	} else if value, ok := lookup("MANIFEST_NOTIFICATION_RELAY_PUBLISH_URLS"); ok {
		resolved.NotificationRelayPublishURLs, err = normalizeRelaySet(splitList(value), true)
		resolved.Sources.NotificationRelayPublishURLs = SourceEnvironment
	} else if config != nil && len(config.NotificationRelayPublishURLs) > 0 {
		resolved.NotificationRelayPublishURLs = append([]string(nil), config.NotificationRelayPublishURLs...)
		resolved.Sources.NotificationRelayPublishURLs = SourceWorkspace
	} else {
		resolved.NotificationRelayPublishURLs = append([]string(nil), resolved.Relays...)
		resolved.Sources.NotificationRelayPublishURLs = SourceDefault
	}
	if err != nil {
		return Resolved{}, fmt.Errorf("notification_relay_publish_urls: %w", err)
	}
	if config != nil && len(config.NotificationAdapters) > 0 {
		resolved.NotificationAdapters = append([]AdapterConfig(nil), config.NotificationAdapters...)
		resolved.Sources.NotificationAdapters = SourceWorkspace
	} else {
		resolved.Sources.NotificationAdapters = SourceDefault
	}

	if options.Overrides.SignerRef != nil {
		value := strings.TrimSpace(*options.Overrides.SignerRef)
		if value == "" {
			return Resolved{}, fmt.Errorf("explicit signer reference must not be empty")
		}
		if !signerReferencePattern.MatchString(value) {
			return Resolved{}, fmt.Errorf("signer reference must be an env:MANIFEST_* reference")
		}
		resolved.SignerRef = value
		resolved.Sources.SignerRef = SourceFlag
	} else if value, ok := lookup("MANIFEST_SIGNER_REF"); ok {
		value = strings.TrimSpace(value)
		if value == "" || !signerReferencePattern.MatchString(value) {
			return Resolved{}, fmt.Errorf("MANIFEST_SIGNER_REF must be a non-empty env:MANIFEST_* reference")
		}
		resolved.SignerRef = value
		resolved.Sources.SignerRef = SourceEnvironment
	} else if config != nil {
		resolved.SignerRef = config.SignerRef
		resolved.Sources.SignerRef = SourceWorkspace
	} else {
		resolved.Sources.SignerRef = SourceDefault
	}

	if options.Overrides.NotificationWorkerSignerRef != nil {
		resolved.NotificationWorkerSignerRef, err = normalizeEnvReference(
			"notification_worker_signer_ref", *options.Overrides.NotificationWorkerSignerRef, true)
		resolved.Sources.NotificationWorkerSignerRef = SourceFlag
	} else if value, ok := lookup("MANIFEST_NOTIFICATION_WORKER_SIGNER_REF"); ok {
		resolved.NotificationWorkerSignerRef, err = normalizeEnvReference(
			"MANIFEST_NOTIFICATION_WORKER_SIGNER_REF", value, true)
		resolved.Sources.NotificationWorkerSignerRef = SourceEnvironment
	} else if config != nil {
		resolved.NotificationWorkerSignerRef = config.NotificationWorkerSignerRef
		resolved.Sources.NotificationWorkerSignerRef = SourceWorkspace
	} else {
		resolved.Sources.NotificationWorkerSignerRef = SourceDefault
	}
	if err != nil {
		return Resolved{}, err
	}

	if options.Overrides.NotificationPolicyPin != nil {
		resolved.NotificationPolicyPin, err = normalizePolicyPin(
			"notification_policy_pin", *options.Overrides.NotificationPolicyPin, true)
		resolved.Sources.NotificationPolicyPin = SourceFlag
	} else if value, ok := lookup("MANIFEST_NOTIFICATION_POLICY_PIN"); ok {
		resolved.NotificationPolicyPin, err = normalizePolicyPin(
			"MANIFEST_NOTIFICATION_POLICY_PIN", value, true)
		resolved.Sources.NotificationPolicyPin = SourceEnvironment
	} else if config != nil {
		resolved.NotificationPolicyPin = config.NotificationPolicyPin
		resolved.Sources.NotificationPolicyPin = SourceWorkspace
	} else {
		resolved.Sources.NotificationPolicyPin = SourceDefault
	}
	if err != nil {
		return Resolved{}, err
	}

	if options.Overrides.NotificationCoordinatorCapabilityRef != nil {
		resolved.NotificationCoordinatorCapabilityRef, err = normalizeEnvReference(
			"notification_coordinator_capability_ref", *options.Overrides.NotificationCoordinatorCapabilityRef, true)
		resolved.Sources.NotificationCoordinatorCapabilityRef = SourceFlag
	} else if value, ok := lookup("MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY_REF"); ok {
		resolved.NotificationCoordinatorCapabilityRef, err = normalizeEnvReference(
			"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY_REF", value, true)
		resolved.Sources.NotificationCoordinatorCapabilityRef = SourceEnvironment
	} else if config != nil {
		resolved.NotificationCoordinatorCapabilityRef = config.NotificationCoordinatorCapabilityRef
		resolved.Sources.NotificationCoordinatorCapabilityRef = SourceWorkspace
	} else {
		resolved.Sources.NotificationCoordinatorCapabilityRef = SourceDefault
	}
	if err != nil {
		return Resolved{}, err
	}

	if value, ok := lookup("MANIFEST_NOTIFICATION_COORDINATOR_CANARY_PROBE"); ok {
		parsed, parseErr := strconv.ParseBool(strings.TrimSpace(value))
		if parseErr != nil {
			return Resolved{}, fmt.Errorf("MANIFEST_NOTIFICATION_COORDINATOR_CANARY_PROBE must be a boolean: %w", parseErr)
		}
		resolved.NotificationCoordinatorCanaryProbe = parsed
		resolved.Sources.NotificationCoordinatorCanaryProbe = SourceEnvironment
	} else if config != nil {
		resolved.NotificationCoordinatorCanaryProbe = config.NotificationCoordinatorCanaryProbe
		resolved.Sources.NotificationCoordinatorCanaryProbe = SourceWorkspace
	} else {
		resolved.Sources.NotificationCoordinatorCanaryProbe = SourceDefault
	}

	if options.Overrides.IndexPath != nil {
		resolved.IndexPath, err = invocationIndexPath(start, *options.Overrides.IndexPath, "explicit index path")
		resolved.Sources.IndexPath = SourceFlag
	} else if value, ok := lookup("MANIFEST_INDEX_DB"); ok {
		resolved.IndexPath, err = invocationIndexPath(start, value, "MANIFEST_INDEX_DB")
		resolved.Sources.IndexPath = SourceEnvironment
	} else if config != nil && discovery != nil {
		resolved.IndexPath, err = ResolveIndexPath(discovery.Root, config.IndexPath)
		resolved.Sources.IndexPath = SourceWorkspace
	} else {
		resolved.Sources.IndexPath = SourceDefault
		if discovery != nil {
			resolved.IndexPath, err = ResolveIndexPath(discovery.Root, DefaultIndexPath)
		}
	}
	if err != nil {
		return Resolved{}, err
	}
	return resolved, nil
}

func LoadConfig(path string) (Config, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Config{}, fmt.Errorf("inspect workspace config %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return Config{}, fmt.Errorf("workspace config %s must be a regular non-symlink file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open workspace config %s: %w", path, err)
	}
	defer file.Close()
	config, err := DecodeConfig(file)
	if err != nil {
		return Config{}, fmt.Errorf("workspace config %s: %w", path, err)
	}
	return config, nil
}

func invocationIndexPath(start, value, label string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s must not be empty", label)
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(start, value)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", label, err)
	}
	return filepath.Clean(absolute), nil
}

func relayEnvironment(lookup LookupEnv) ([]string, bool) {
	if value, ok := lookup("MANIFEST_RELAYS"); ok {
		return splitList(value), true
	}
	var values []string
	present := false
	for _, key := range []string{"NOSTR_RELAYS", "NOSTR_RELAY"} {
		if value, ok := lookup(key); ok {
			present = true
			values = append(values, splitList(value)...)
		}
	}
	return values, present
}

func splitList(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == '\t'
	})
}
