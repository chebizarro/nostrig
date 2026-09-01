package bdcompat

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/workspace"
)

// canonicalEnvironmentKeys is the complete set of environment variables the
// compatibility shell reads. Anything absent from this list is ignored, so the
// shell can never widen Manifest's configuration surface by accident.
var canonicalEnvironmentKeys = []string{
	"MANIFEST_REPO_ADDR",
	"MANIFEST_RELAYS",
	"MANIFEST_SIGNER_REF",
	"MANIFEST_INDEX_DB",
	"NOSTR_RELAYS",
	"NOSTR_RELAY",
}

// legacyEnvironmentAliases is the only accepted deprecated spelling. Manifest
// already supports NOSTRIG_REPO_ADDR; the shell does not invent new aliases for
// index paths, signers, recipients, or policy.
var legacyEnvironmentAliases = map[string]string{
	"MANIFEST_REPO_ADDR": "NOSTRIG_REPO_ADDR",
}

// AcceptedEnvironmentKeys returns the canonical variables the shell reads.
func AcceptedEnvironmentKeys() []string {
	out := append([]string(nil), canonicalEnvironmentKeys...)
	sort.Strings(out)
	return out
}

// AcceptedLegacyEnvironmentKeys returns the deprecated spellings still honored,
// each mapped to its canonical replacement.
func AcceptedLegacyEnvironmentKeys() map[string]string {
	out := make(map[string]string, len(legacyEnvironmentAliases))
	for canonical, legacy := range legacyEnvironmentAliases {
		out[legacy] = canonical
	}
	return out
}

// AcceptedBeadsEnvironmentKeys is intentionally empty. No BD_* variable is
// established by the frozen bd 1.0.3 inventory, and accepting one would let an
// environment variable redirect signing identity or task authority. In
// particular BD_ACTOR cannot override a cryptographic signer and a BD_DB-style
// path cannot make .beads authoritative.
func AcceptedBeadsEnvironmentKeys() []string { return nil }

// ConfigRequest is the compatibility shell's configuration input. Set booleans
// keep explicitly supplied empty values visible so strict validation cannot be
// bypassed by an empty flag.
type ConfigRequest struct {
	StartDir string
	// LookupEnv reads raw process environment. Nil selects os.LookupEnv. The
	// allowlist and deprecation policy are applied on top of it, so this is
	// never envutil.Lookup: that helper would silently widen the legacy alias
	// surface to every MANIFEST_* key.
	LookupEnv func(string) (string, bool)
	// Environ is the raw environment used only to warn about ignored BD_*
	// variables. Nil selects os.Environ.
	Environ []string

	RepositoryAddr    string
	RepositoryAddrSet bool
	Relays            []string
	RelaysSet         bool
	SignerRef         string
	SignerRefSet      bool
	IndexPath         string
	IndexPathSet      bool
}

// ResolvedConfig is canonical Manifest configuration for one bd invocation.
type ResolvedConfig struct {
	RepositoryAddr string                    `json:"repository_addr"`
	Relays         []string                  `json:"relays,omitempty"`
	SignerRef      string                    `json:"signer_ref,omitempty"`
	IndexPath      string                    `json:"index_path,omitempty"`
	Sources        workspace.ResolvedSources `json:"sources"`
	Workspace      *workspace.Discovery      `json:"workspace,omitempty"`
	// BeadsHint is location-only evidence that a Beads projection exists. It is
	// never configuration or task authority.
	BeadsHint *workspace.BeadsHint `json:"beads_hint,omitempty"`
	Warnings  []string             `json:"warnings,omitempty"`
}

// ResolveConfig implements the compatibility discovery contract:
//
//  1. Strict .manifest discovery runs first. A malformed, unsafe, or symlinked
//     marker is a hard failure and is never masked by a fallback.
//  2. Only workspace.ErrWorkspaceNotFound permits probing for a .beads hint.
//  3. A .beads marker locates a likely workspace root and nothing else. It
//     supplies no repository, relay, signer, task, or index data, and the
//     projection file is never opened.
//  4. Without a workspace, flags and the allowlisted environment must supply a
//     complete configuration; otherwise the caller gets actionable
//     initialization guidance.
//
// Precedence is flags, then canonical MANIFEST_*, then the one accepted
// deprecated alias, then workspace config, then safe defaults.
func ResolveConfig(request ConfigRequest) (ResolvedConfig, error) {
	start := request.StartDir
	lookupBase := request.LookupEnv
	if lookupBase == nil {
		lookupBase = os.LookupEnv
	}
	var warnings []string
	lookup := compatibilityLookup(lookupBase, func(warning string) {
		warnings = appendUnique(warnings, warning)
	})
	warnings = appendUnique(warnings, ignoredBeadsEnvironmentWarnings(request.Environ)...)

	overrides := cliapp.WorkspaceOverrides(cliapp.WorkspaceOverrideRequest{
		RepositoryAddr: request.RepositoryAddr, RepositoryAddrSet: request.RepositoryAddrSet,
		Relays: request.Relays, RelaysSet: request.RelaysSet,
		SignerRef: request.SignerRef, SignerRefSet: request.SignerRefSet,
		IndexPath: request.IndexPath, IndexPathSet: request.IndexPathSet,
	})

	discovery, discoverErr := workspace.Discover(start)
	switch {
	case discoverErr == nil:
		resolved, err := workspace.Resolve(workspace.ResolveOptions{
			StartDir: start, LookupEnv: lookup, Discovery: &discovery, Overrides: overrides,
		})
		if err != nil {
			return ResolvedConfig{}, configError(err)
		}
		return newResolvedConfig(resolved, nil, warnings), nil

	case errors.Is(discoverErr, workspace.ErrWorkspaceNotFound):
		// Only a missing workspace permits compatibility probing. A corrupt or
		// unsafe .manifest marker falls through to the default branch below.
		hint, hintErr := workspace.DiscoverBeadsHint(start)
		var beadsHint *workspace.BeadsHint
		if hintErr == nil {
			beadsHint = &hint
			warnings = appendUnique(warnings, fmt.Sprintf(
				"detected a Beads compatibility marker at %s; it is a projection, not Manifest configuration or task state",
				hint.DirectoryPath))
		} else if !errors.Is(hintErr, workspace.ErrBeadsHintNotFound) {
			return ResolvedConfig{}, configError(hintErr)
		}

		resolved, err := workspace.Resolve(workspace.ResolveOptions{
			StartDir: start, LookupEnv: lookup, SkipDiscovery: true, Overrides: overrides,
		})
		if err != nil {
			return ResolvedConfig{}, configError(err)
		}
		config := newResolvedConfig(resolved, beadsHint, warnings)
		if err := requireInitialized(config, beadsHint); err != nil {
			return ResolvedConfig{}, err
		}
		return config, nil

	default:
		return ResolvedConfig{}, configError(discoverErr)
	}
}

func requireInitialized(config ResolvedConfig, hint *workspace.BeadsHint) error {
	missing := make([]string, 0, 2)
	if strings.TrimSpace(config.RepositoryAddr) == "" {
		missing = append(missing, "--repo-addr or MANIFEST_REPO_ADDR")
	}
	if strings.TrimSpace(config.IndexPath) == "" {
		missing = append(missing, "--index-db or MANIFEST_INDEX_DB")
	}
	if len(missing) == 0 {
		return nil
	}
	detail := "no Manifest workspace was found"
	if hint != nil {
		detail = fmt.Sprintf(
			"no Manifest workspace was found; %s is a Beads compatibility projection and is never read as task state",
			hint.DirectoryPath)
	}
	return cliapp.Usage("workspace_uninitialized", fmt.Errorf("%s: missing %s",
		detail, strings.Join(missing, " and ")))
}

// configError preserves fail-closed semantics: a corrupt or unsafe workspace is
// an integrity failure, not a usage nudge that suggests a fallback.
func configError(err error) error {
	if err == nil {
		return nil
	}
	if cliapp.Classify(err) != cliapp.ErrorInternal {
		return err
	}
	return cliapp.Outcome(cliapp.ErrorUsage, "workspace_config_invalid",
		"repair .manifest/workspace.json or reinitialize the workspace with manifest init", err)
}

func newResolvedConfig(resolved workspace.Resolved, hint *workspace.BeadsHint, warnings []string) ResolvedConfig {
	return ResolvedConfig{
		RepositoryAddr: resolved.RepositoryAddr,
		Relays:         append([]string(nil), resolved.Relays...),
		SignerRef:      resolved.SignerRef,
		IndexPath:      resolved.IndexPath,
		Sources:        resolved.Sources,
		Workspace:      resolved.Workspace,
		BeadsHint:      hint,
		Warnings:       append([]string(nil), warnings...),
	}
}

// compatibilityLookup restricts environment reads to the allowlist and applies
// the single accepted deprecated alias, warning once per legacy key.
func compatibilityLookup(base func(string) (string, bool), warn func(string)) workspace.LookupEnv {
	allowed := make(map[string]struct{}, len(canonicalEnvironmentKeys))
	for _, key := range canonicalEnvironmentKeys {
		allowed[key] = struct{}{}
	}
	return func(key string) (string, bool) {
		if _, ok := allowed[key]; !ok {
			return "", false
		}
		if value, ok := base(key); ok {
			return value, true
		}
		legacy, ok := legacyEnvironmentAliases[key]
		if !ok {
			return "", false
		}
		value, ok := base(legacy)
		if !ok {
			return "", false
		}
		if warn != nil {
			warn(fmt.Sprintf("%s is deprecated; use %s instead", legacy, key))
		}
		return value, true
	}
}

func ignoredBeadsEnvironmentWarnings(environ []string) []string {
	if environ == nil {
		environ = os.Environ()
	}
	var keys []string
	for _, entry := range environ {
		name, _, found := strings.Cut(entry, "=")
		if !found || !strings.HasPrefix(name, "BD_") {
			continue
		}
		keys = append(keys, name)
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	return []string{fmt.Sprintf(
		"ignoring unsupported Beads environment variable(s) %s; Manifest accepts no BD_* configuration",
		strings.Join(keys, ", "))}
}

func appendUnique(existing []string, values ...string) []string {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		duplicate := false
		for _, present := range existing {
			if present == value {
				duplicate = true
				break
			}
		}
		if !duplicate {
			existing = append(existing, value)
		}
	}
	return existing
}
