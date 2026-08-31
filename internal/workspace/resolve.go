package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	RepositoryAddr *string
	Relays         *[]string
	SignerRef      *string
	IndexPath      *string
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
	RepositoryAddr ValueSource `json:"repository_addr"`
	Relays         ValueSource `json:"relays"`
	SignerRef      ValueSource `json:"signer_ref"`
	IndexPath      ValueSource `json:"index_path"`
}

// Resolved is canonical command configuration. IndexPath is absolute.
type Resolved struct {
	RepositoryAddr string          `json:"repository_addr"`
	Relays         []string        `json:"relays"`
	SignerRef      string          `json:"signer_ref"`
	IndexPath      string          `json:"index_path"`
	Sources        ResolvedSources `json:"sources"`
	Workspace      *Discovery      `json:"workspace,omitempty"`
	Config         *Config         `json:"-"`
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
