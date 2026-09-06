package identitydaemon

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type ClientConfig struct {
	Issuer           string `json:"issuer" yaml:"issuer"`
	ClientID         string `json:"client_id" yaml:"client_id"`
	ClientSecretFile string `json:"client_secret_file" yaml:"client_secret_file"`
}
type Config struct {
	Listen        string         `json:"listen" yaml:"listen"`
	PublicBaseURL string         `json:"public_base_url" yaml:"public_base_url"`
	JournalPath   string         `json:"journal_path" yaml:"journal_path"`
	Clients       []ClientConfig `json:"clients" yaml:"clients"`
	FlowTTL       time.Duration  `json:"-" yaml:"-"`
}
type ResolvedClient struct{ Issuer, ClientID, ClientSecret string }

// ResolveClients intersects local relying-party coordinates with the issuer
// allowlist carried by owner-signed identity-authority state. Local config can
// supply a client ID and secret but can never add an allowed issuer.
func ResolveClients(config Config, authority protocol.IdentityAuthorityV1) (map[string]ResolvedClient, error) {
	allowed := map[string]bool{}
	for _, v := range authority.OIDCIssuers {
		allowed[v] = true
	}
	out := map[string]ResolvedClient{}
	for _, v := range config.Clients {
		if !allowed[v.Issuer] {
			return nil, errors.New("OIDC client issuer is not allowed by signed identity-authority state")
		}
		if !opaque(v.ClientID, 512) {
			return nil, errors.New("OIDC client_id is invalid")
		}
		secret, err := ReadOwnerOnlySecret(v.ClientSecretFile)
		if err != nil {
			return nil, err
		}
		if _, dup := out[v.Issuer]; dup {
			return nil, errors.New("OIDC client issuer is repeated")
		}
		out[v.Issuer] = ResolvedClient{Issuer: v.Issuer, ClientID: v.ClientID, ClientSecret: secret}
	}
	if len(out) == 0 {
		return nil, errors.New("no signed-allowlisted OIDC clients are configured")
	}
	return out, nil
}

// ReadOwnerOnlySecret never includes file contents or a path in errors.
func ReadOwnerOnlySecret(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("OIDC client secret file is required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("OIDC client secret file cannot be read")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 || info.Size() > 64<<10 {
		return "", errors.New("OIDC client secret file must be a bounded regular owner-only file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("OIDC client secret file cannot be read")
	}
	secret := strings.TrimSpace(string(raw))
	if !opaque(secret, 64<<10) {
		return "", errors.New("OIDC client secret is invalid")
	}
	return secret, nil
}

func (c Config) Redacted() Config {
	out := c
	out.Clients = append([]ClientConfig(nil), c.Clients...)
	return out
}
