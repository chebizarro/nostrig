package cliapp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// SignerOptions is explicit signer configuration. Empty fields fall back to the
// existing Manifest environment variables.
//
// The compatibility shell deliberately exposes no flag for any of these: a bd
// invocation inherits the signer from the environment exactly as the native
// command does, so a secret can never appear in a bd command line or in shell
// history.
type SignerOptions struct {
	PrivateKey       string
	BunkerURL        string
	ClientSecretKey  string
	OperationTimeout time.Duration
}

// ResolveSigner selects exactly one signing identity.
//
// Signet/NIP-46 and a local-dev raw key are mutually exclusive, and a raw key is
// refused outright in production. Both binaries resolve identity through this
// one function so a compatibility caller cannot obtain a weaker signer than the
// native command would.
func ResolveSigner(ctx context.Context, options SignerOptions, required bool) (nip34.Signer, bool, error) {
	bunkerURL := strings.TrimSpace(options.BunkerURL)
	if bunkerURL == "" {
		bunkerURL = strings.TrimSpace(envutil.Get("MANIFEST_SIGNER_BUNKER_URL"))
	}
	key, err := ResolvePrivateKey(options.PrivateKey)
	if err != nil {
		return nil, false, err
	}
	production := IsProductionEnv()
	if bunkerURL != "" && key != "" {
		return nil, false, fmt.Errorf("configure either Signet/NIP-46 (--signer-bunker-url) or local-dev --private-key, not both")
	}
	if key != "" {
		if production {
			return nil, false, fmt.Errorf("raw --private-key/NOSTR_PRIVATE_KEY is forbidden when MANIFEST_ENV=production; use --signer-bunker-url")
		}
		signer, err := nip34.NewPrivateKeySigner(key)
		if err != nil {
			return nil, false, err
		}
		return signer, true, ctx.Err()
	}
	if bunkerURL != "" {
		if err := refuseInlineBunkerSecret(bunkerURL); err != nil {
			return nil, false, err
		}
		clientSecretKey, err := ResolveClientSecretKey(options.ClientSecretKey)
		if err != nil {
			return nil, false, err
		}
		connectSecret, err := ResolveConnectSecret()
		if err != nil {
			return nil, false, err
		}
		if connectSecret != "" && clientSecretKey == "" {
			return nil, false, Usage("signer_client_key_required", fmt.Errorf(
				"a connect secret pairs one client key with the bunker; set MANIFEST_SIGNER_CLIENT_SECRET_KEY or MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE as well"))
		}
		pairingURL, err := pairingBunkerURL(bunkerURL, connectSecret)
		if err != nil {
			return nil, false, err
		}
		signer, err := nip34.ConnectNIP46SignerWithTimeout(ctx, pairingURL, clientSecretKey, options.OperationTimeout)
		if err != nil {
			return nil, false, withoutSecret(err, connectSecret)
		}
		return signer, true, ctx.Err()
	}
	if required {
		// An absent signer is a configuration problem the operator can fix, not
		// an internal failure. Classifying it keeps the exit code in the usage
		// family (as bd forget already did for a missing relay) instead of
		// reporting exit 1 with an "internal" code that names nothing
		// actionable.
		if production {
			return nil, false, Usage("signer_required",
				fmt.Errorf("production signing requires --signer-bunker-url or MANIFEST_SIGNER_BUNKER_URL"))
		}
		return nil, false, Usage("signer_required",
			fmt.Errorf("signing requires --signer-bunker-url/MANIFEST_SIGNER_BUNKER_URL or local-dev --private-key/NOSTR_PRIVATE_KEY"))
	}
	return nil, false, nil
}

// ContextVMSigner narrows a signer to the NIP-59 encryption capability the
// ContextVM transport requires.
func ContextVMSigner(signer nip34.Signer) (casnostr.Signer, error) {
	keyer, ok := signer.(casnostr.Signer)
	if !ok {
		return nil, fmt.Errorf("signer does not support ContextVM NIP-59 encryption")
	}
	return keyer, nil
}

// PublicKeyFromSigner reads the signer's own public key.
func PublicKeyFromSigner(ctx context.Context, signer nip34.Signer) (string, error) {
	provider, ok := signer.(nip34.PublicKeyProvider)
	if !ok {
		return "", fmt.Errorf("signer cannot provide a public key; set --claimer explicitly")
	}
	pub, err := provider.PublicKey(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(pub) == "" {
		return "", fmt.Errorf("signer returned empty public key")
	}
	return pub, nil
}

// RequireSignerPublicKey fails before publication when the active identity is
// not the one that signed the queued request.
func RequireSignerPublicKey(ctx context.Context, signer nip34.Signer, expected string) error {
	want := strings.ToLower(strings.TrimSpace(expected))
	if want == "" {
		return Usage("signer_expectation_required", fmt.Errorf("an expected signer public key is required"))
	}
	actual, err := PublicKeyFromSigner(ctx, signer)
	if err != nil {
		return err
	}
	if strings.ToLower(strings.TrimSpace(actual)) != want {
		return Usage("signer_mismatch",
			fmt.Errorf("the resolved signer does not match the identity that queued this mutation"))
	}
	return nil
}

// ResolvePrivateKey reads the local-dev key from the flag or NOSTR_PRIVATE_KEY.
func ResolvePrivateKey(privateKey string) (string, error) {
	key := strings.TrimSpace(privateKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("NOSTR_PRIVATE_KEY"))
	}
	return normalizeSecretKey(key)
}

// ResolveClientSecretKey reads the NIP-46 client secret, optionally from a file
// so it never needs to appear in the environment of a long-lived process.
func ResolveClientSecretKey(clientSecretKey string) (string, error) {
	key := strings.TrimSpace(clientSecretKey)
	if key == "" {
		key = strings.TrimSpace(envutil.Get("MANIFEST_SIGNER_CLIENT_SECRET_KEY"))
	}
	if key == "" {
		key = strings.TrimSpace(envutil.Get("MANIFEST_SIGNER_SECRET_KEY"))
	}
	if key == "" {
		path := strings.TrimSpace(envutil.Get("MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE"))
		if path != "" {
			value, err := readSecretFile("MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE", path)
			if err != nil {
				return "", err
			}
			key = value
		}
	}
	return normalizeSecretKey(key)
}

// ResolveConnectSecret reads the one-time NIP-46 connect secret that pairs this
// client key with the bunker: MANIFEST_SIGNER_CONNECT_SECRET, or the file
// MANIFEST_SIGNER_CONNECT_SECRET_FILE names. It is optional. A bunker that
// pairs a client on its first connect needs it once; a paired client may go
// on presenting its own spent secret, so a service keeps the same
// configuration across restarts.
func ResolveConnectSecret() (string, error) {
	if secret := strings.TrimSpace(envutil.Get("MANIFEST_SIGNER_CONNECT_SECRET")); secret != "" {
		return secret, nil
	}
	path := strings.TrimSpace(envutil.Get("MANIFEST_SIGNER_CONNECT_SECRET_FILE"))
	if path == "" {
		return "", nil
	}
	return readSecretFile("MANIFEST_SIGNER_CONNECT_SECRET_FILE", path)
}

// pairingBunkerURL joins the connect secret to the bunker URL, in memory, for
// the one call that connects. The URL a caller configures never carries it
// (see refuseInlineBunkerSecret).
func pairingBunkerURL(bunkerURL, connectSecret string) (string, error) {
	if connectSecret == "" {
		return bunkerURL, nil
	}
	parsed, err := url.Parse(bunkerURL)
	if err != nil {
		return "", Usage("bunker_url_invalid", fmt.Errorf("--signer-bunker-url is not a valid URL: %w", err))
	}
	query := parsed.Query()
	query.Set("secret", connectSecret)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// withoutSecret keeps a connect secret out of an error's text: the NIP-46
// client quotes the address it was given when it cannot use it.
func withoutSecret(err error, secret string) error {
	if err == nil || secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "[connect secret]"))
}

// readSecretFile reads a NIP-46 secret (the client key or the connect secret)
// from the file the named variable points at, and refuses the two states that
// make the file worth less than no file at all.
//
// A secret readable by group or other is normally shared with other processes
// on the host. systemd credentials are the exception: systemd exposes them in
// its access-controlled CREDENTIALS_DIRECTORY as root:root 0440 and grants the
// service access to that directory. Accept that exact group-read-only mode only
// for a file inside the credential directory; an operator running the CLI by
// hand still gets the owner-only rule.
// An empty file is a secret that was never written -- a failed provisioning
// step, a truncated mount -- and continuing with an empty client key would
// silently establish a session no operator intended (nostrig-vkl).
func readSecretFile(variable, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", Usage("signer_secret_file_unreadable",
			fmt.Errorf("read %s: %w", variable, err))
	}
	if info.IsDir() {
		return "", Usage("signer_secret_file_unreadable",
			fmt.Errorf("%s %s is a directory", variable, path))
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 && !isSystemdCredential(path, mode) {
		return "", Usage("signer_secret_file_permissive", fmt.Errorf(
			"%s %s is mode %04o and readable beyond its owner; set it to 0400 or load it with systemd credentials",
			variable, path, mode))
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return "", Usage("signer_secret_file_unreadable",
			fmt.Errorf("read %s: %w", variable, err))
	}
	secret := strings.TrimSpace(string(contents))
	if secret == "" {
		return "", Usage("signer_secret_file_empty",
			fmt.Errorf("%s %s is empty", variable, path))
	}
	return secret, nil
}

func isSystemdCredential(path string, mode os.FileMode) bool {
	if mode != 0o440 {
		return false
	}
	credentialDir := strings.TrimSpace(os.Getenv("CREDENTIALS_DIRECTORY"))
	if credentialDir == "" {
		return false
	}
	realDir, err := filepath.EvalSymlinks(credentialDir)
	if err != nil {
		return false
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realDir, realPath)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// refuseInlineBunkerSecret rejects a connect secret carried in the bunker URL.
//
// A URL is an argument and an environment variable: it appears in `ps`, in
// shell history, in container inspection, in a systemd unit, and in any log
// that records how a process was started. A NIP-46 connect secret carried there
// is disclosed to everything that can read those, which is why the secret has
// its own file with its own permissions. Refusing is the whole protection:
// accepting the URL and hoping nothing reads it is what this restores
// (nostrig-vkl).
func refuseInlineBunkerSecret(bunkerURL string) error {
	parsed, err := url.Parse(bunkerURL)
	if err != nil {
		return Usage("bunker_url_invalid", fmt.Errorf("--signer-bunker-url is not a valid URL: %w", err))
	}
	for key := range parsed.Query() {
		if strings.EqualFold(strings.TrimSpace(key), "secret") {
			return Usage("bunker_secret_inline", fmt.Errorf(
				"the bunker URL carries an inline secret=, which is disclosed by process listings and environment dumps; "+
					"remove it and supply the connect secret through MANIFEST_SIGNER_CONNECT_SECRET_FILE, a file readable only by its owner"))
		}
	}
	return nil
}

func normalizeSecretKey(key string) (string, error) { return strings.TrimSpace(key), nil }

// IsProductionEnv reports whether raw local-dev keys must be refused.
func IsProductionEnv() bool {
	env := strings.ToLower(strings.TrimSpace(envutil.Get(envutil.ManifestEnvName)))
	return env == "production" || env == "prod"
}

// RelaysWithEnv falls back to the existing relay environment variables only
// when no relay was supplied explicitly.
func RelaysWithEnv(relays []string) []string {
	out := append([]string(nil), relays...)
	if len(CleanStrings(out)) == 0 {
		out = append(out, splitEnvList(os.Getenv("NOSTR_RELAYS"))...)
		out = append(out, splitEnvList(os.Getenv("NOSTR_RELAY"))...)
	}
	return CleanStrings(out)
}

// CleanStrings trims, drops empties, and deduplicates while preserving order.
func CleanStrings(input []string) []string {
	seen := make(map[string]struct{}, len(input))
	out := make([]string, 0, len(input))
	for _, value := range input {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func splitEnvList(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == '\t'
	})
}
