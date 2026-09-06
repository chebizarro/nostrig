package identitydaemon

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type OIDCClient struct {
	Issuer, ClientID, ClientSecret, RedirectURI string
	HTTP                                        HTTPDoer
	Now                                         func() time.Time
}
type ProviderMetadata struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}
type TokenClaims struct {
	Issuer, Subject, Nonce string
	Audience               []string
	ExpiresAt              time.Time
}

func PKCEChallenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}
func (c OIDCClient) AuthorizationURL(metadata ProviderMetadata, state, nonce, verifier string) (string, error) {
	if err := c.validateMetadata(metadata); err != nil {
		return "", err
	}
	if !opaque(state, 256) || !opaque(nonce, 256) || len(verifier) < 43 || len(verifier) > 128 {
		return "", errors.New("OIDC state, nonce, or PKCE verifier is invalid")
	}
	u, _ := url.Parse(metadata.AuthorizationEndpoint)
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.ClientID)
	q.Set("redirect_uri", c.RedirectURI)
	q.Set("scope", "openid")
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", PKCEChallenge(verifier))
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c OIDCClient) Discover(ctx context.Context) (ProviderMetadata, error) {
	if c.HTTP == nil {
		return ProviderMetadata{}, errors.New("OIDC HTTP client is required")
	}
	endpoint := strings.TrimRight(c.Issuer, "/") + "/.well-known/openid-configuration"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return ProviderMetadata{}, errors.New("OIDC discovery failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ProviderMetadata{}, fmt.Errorf("OIDC discovery returned HTTP %d", resp.StatusCode)
	}
	var m ProviderMetadata
	if err = decodeBounded(resp.Body, &m); err != nil {
		return m, errors.New("OIDC discovery response is invalid")
	}
	if err = c.validateMetadata(m); err != nil {
		return m, err
	}
	return m, nil
}
func (c OIDCClient) validateMetadata(m ProviderMetadata) error {
	if m.Issuer != c.Issuer {
		return errors.New("OIDC discovery issuer mismatch")
	}
	for _, e := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.JWKSURI} {
		if err := requireSameOrigin(c.Issuer, e); err != nil {
			return err
		}
	}
	return nil
}

func (c OIDCClient) Exchange(ctx context.Context, m ProviderMetadata, code, verifier, expectedNonce string) (TokenClaims, error) {
	if err := c.validateMetadata(m); err != nil {
		return TokenClaims{}, err
	}
	if !opaque(code, 4096) || len(verifier) < 43 {
		return TokenClaims{}, errors.New("OIDC code or PKCE verifier is invalid")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.RedirectURI}, "client_id": {c.ClientID}, "code_verifier": {verifier}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.ClientSecret != "" {
		req.SetBasicAuth(c.ClientID, c.ClientSecret)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return TokenClaims{}, errors.New("OIDC token exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return TokenClaims{}, fmt.Errorf("OIDC token endpoint returned HTTP %d", resp.StatusCode)
	}
	var token struct {
		IDToken string `json:"id_token"`
	}
	if err = decodeBounded(resp.Body, &token); err != nil || token.IDToken == "" {
		return TokenClaims{}, errors.New("OIDC token response is invalid")
	}
	return c.VerifyIDToken(ctx, m, token.IDToken, expectedNonce)
}

func (c OIDCClient) VerifyIDToken(ctx context.Context, m ProviderMetadata, raw, nonce string) (TokenClaims, error) {
	if err := c.validateMetadata(m); err != nil {
		return TokenClaims{}, err
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return TokenClaims{}, errors.New("ID token is malformed")
	}
	decode := func(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }
	headerRaw, e := decode(parts[0])
	if e != nil {
		return TokenClaims{}, errors.New("ID token header is malformed")
	}
	payload, e := decode(parts[1])
	if e != nil {
		return TokenClaims{}, errors.New("ID token claims are malformed")
	}
	sig, e := decode(parts[2])
	if e != nil {
		return TokenClaims{}, errors.New("ID token signature is malformed")
	}
	var header struct{ Alg, Kid string }
	if json.Unmarshal(headerRaw, &header) != nil || header.Kid == "" || (header.Alg != "RS256" && header.Alg != "ES256") {
		return TokenClaims{}, errors.New("ID token algorithm is not accepted")
	}
	key, err := c.fetchKey(ctx, m.JWKSURI, header.Kid, header.Alg)
	if err != nil {
		return TokenClaims{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	switch k := key.(type) {
	case *rsa.PublicKey:
		err = rsa.VerifyPKCS1v15(k, crypto.SHA256, digest[:], sig)
	case *ecdsa.PublicKey:
		if len(sig) != 64 || !ecdsa.Verify(k, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			err = errors.New("bad signature")
		}
	default:
		err = errors.New("unsupported key")
	}
	if err != nil {
		return TokenClaims{}, errors.New("ID token signature is invalid")
	}
	var claims struct {
		Iss   string          `json:"iss"`
		Sub   string          `json:"sub"`
		Aud   json.RawMessage `json:"aud"`
		Exp   json.Number     `json:"exp"`
		Nonce string          `json:"nonce"`
	}
	d := json.NewDecoder(strings.NewReader(string(payload)))
	d.UseNumber()
	if d.Decode(&claims) != nil {
		return TokenClaims{}, errors.New("ID token claims are invalid")
	}
	aud, err := parseAudience(claims.Aud)
	if err != nil {
		return TokenClaims{}, err
	}
	exp, err := strconv.ParseInt(string(claims.Exp), 10, 64)
	if err != nil {
		return TokenClaims{}, errors.New("ID token exp is invalid")
	}
	now := time.Now().UTC()
	if c.Now != nil {
		now = c.Now().UTC()
	}
	if claims.Iss != c.Issuer {
		return TokenClaims{}, errors.New("ID token issuer mismatch")
	}
	if !contains(aud, c.ClientID) {
		return TokenClaims{}, errors.New("ID token audience mismatch")
	}
	if time.Unix(exp, 0).Before(now) || exp <= 0 {
		return TokenClaims{}, errors.New("ID token is expired")
	}
	if claims.Nonce != nonce || nonce == "" {
		return TokenClaims{}, errors.New("ID token nonce mismatch")
	}
	if !opaque(claims.Sub, 1024) {
		return TokenClaims{}, errors.New("ID token subject is invalid")
	}
	return TokenClaims{Issuer: claims.Iss, Subject: claims.Sub, Nonce: claims.Nonce, Audience: aud, ExpiresAt: time.Unix(exp, 0)}, nil
}

func (c OIDCClient) fetchKey(ctx context.Context, endpoint, kid, alg string) (any, error) {
	if err := requireSameOrigin(c.Issuer, endpoint); err != nil {
		return nil, err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, errors.New("OIDC JWKS fetch failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("OIDC JWKS returned HTTP %d", resp.StatusCode)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if decodeBounded(resp.Body, &set) != nil {
		return nil, errors.New("OIDC JWKS is invalid")
	}
	for _, raw := range set.Keys {
		var k struct{ Kty, Kid, Alg, N, E, Crv, X, Y string }
		if json.Unmarshal(raw, &k) != nil || k.Kid != kid || k.Alg != "" && k.Alg != alg {
			continue
		}
		if alg == "RS256" && k.Kty == "RSA" {
			n, _ := base64.RawURLEncoding.DecodeString(k.N)
			eb, _ := base64.RawURLEncoding.DecodeString(k.E)
			if len(n) == 0 || len(eb) == 0 || len(eb) > 4 {
				continue
			}
			ei := 0
			for _, b := range eb {
				ei = ei<<8 | int(b)
			}
			return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: ei}, nil
		}
		if alg == "ES256" && k.Kty == "EC" && k.Crv == "P-256" {
			x, _ := base64.RawURLEncoding.DecodeString(k.X)
			y, _ := base64.RawURLEncoding.DecodeString(k.Y)
			key := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
			if key.Curve.IsOnCurve(key.X, key.Y) {
				return key, nil
			}
		}
	}
	return nil, errors.New("ID token signing key was not found")
}
func decodeBounded(r io.Reader, out any) error {
	d := json.NewDecoder(io.LimitReader(r, 1<<20))
	return d.Decode(out)
}
func parseAudience(raw json.RawMessage) ([]string, error) {
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}, nil
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil || len(many) == 0 {
		return nil, errors.New("ID token audience is invalid")
	}
	return many, nil
}
func contains(v []string, w string) bool {
	for _, s := range v {
		if s == w {
			return true
		}
	}
	return false
}
