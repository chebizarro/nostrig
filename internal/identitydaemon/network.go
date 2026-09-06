package identitydaemon

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"time"
)

type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type PinnedClientFactory struct {
	Resolver interface {
		LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
	}
	Dialer interface {
		DialContext(context.Context, string, string) (net.Conn, error)
	}
	Timeout time.Duration
}

// Client returns an HTTPS-only, proxy-free client pinned to the issuer's
// already-validated public addresses. Redirects are returned, never followed.
func (f PinnedClientFactory) Client(ctx context.Context, issuer string) (HTTPDoer, error) {
	u, host, port, origin, err := canonicalHTTPS(issuer)
	if err != nil || u.RawQuery != "" {
		return nil, errors.New("OIDC issuer must be a canonical HTTPS origin")
	}
	resolver := f.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dialer := f.Dialer
	if dialer == nil {
		dialer = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: -1}
	}
	addresses, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, errors.New("OIDC issuer resolution failed")
	}
	uniq := map[netip.Addr]struct{}{}
	for _, a := range addresses {
		a = a.Unmap()
		if !publicAddress(a) {
			return nil, errors.New("OIDC issuer resolved to a non-public address")
		}
		uniq[a] = struct{}{}
	}
	approved := make([]netip.Addr, 0, len(uniq))
	for a := range uniq {
		approved = append(approved, a)
	}
	sort.Slice(approved, func(i, j int) bool { return approved[i].Less(approved[j]) })
	pinned := &pinnedDialer{host: host, port: port, addresses: approved, dialer: dialer}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	transport := &http.Transport{Proxy: nil, DialContext: pinned.DialContext, TLSClientConfig: tlsConfig, DisableKeepAlives: true, DisableCompression: true, MaxConnsPerHost: 1, MaxResponseHeaderBytes: 32 << 10, ResponseHeaderTimeout: 10 * time.Second}
	timeout := f.Timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	return &originClient{origin: origin, client: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type originClient struct {
	origin string
	client *http.Client
}

func (c *originClient) Do(req *http.Request) (*http.Response, error) {
	_, _, _, origin, err := canonicalHTTPS(req.URL.String())
	if err != nil || origin != c.origin {
		return nil, errors.New("OIDC request origin was rejected")
	}
	resp, err := c.client.Do(req)
	if err == nil && resp != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, errors.New("OIDC redirects are refused")
	}
	return resp, err
}

type pinnedDialer struct {
	host, port string
	addresses  []netip.Addr
	dialer     interface {
		DialContext(context.Context, string, string) (net.Conn, error)
	}
}

func (d *pinnedDialer) DialContext(ctx context.Context, network, authority string) (net.Conn, error) {
	h, p, e := net.SplitHostPort(authority)
	if e != nil || !strings.EqualFold(h, d.host) || p != d.port {
		return nil, errors.New("OIDC dial authority was rejected")
	}
	for _, a := range d.addresses {
		if network == "tcp4" && !a.Is4() || network == "tcp6" && !a.Is6() {
			continue
		}
		c, e := d.dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), p))
		if e == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, errors.New("OIDC connection failed")
}

func canonicalHTTPS(raw string) (*url.URL, string, string, string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > 512 {
		return nil, "", "", "", errors.New("URL is not canonical")
	}
	u, e := url.Parse(raw)
	if e != nil || !u.IsAbs() || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, "", "", "", errors.New("URL must be absolute HTTPS")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasSuffix(host, ".") || strings.Contains(host, "%") {
		return nil, "", "", "", errors.New("host is not canonical")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	origin := "https://" + net.JoinHostPort(host, port)
	return u, host, port, origin, nil
}
func publicAddress(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	blocked := []string{"0.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "::1/128", "64:ff9b::/96", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "ff00::/8"}
	for _, s := range blocked {
		if netip.MustParsePrefix(s).Contains(a) {
			return false
		}
	}
	if a.Is6() && !netip.MustParsePrefix("2000::/3").Contains(a) {
		return false
	}
	return true
}

func requireSameOrigin(issuer, endpoint string) error {
	_, _, _, a, e := canonicalHTTPS(issuer)
	if e != nil {
		return e
	}
	_, _, _, b, e := canonicalHTTPS(endpoint)
	if e != nil || a != b {
		return fmt.Errorf("OIDC endpoint origin differs from allowlisted issuer")
	}
	return nil
}
