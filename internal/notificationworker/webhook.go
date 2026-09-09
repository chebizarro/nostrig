package notificationworker

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	// WebhookSignatureFramingV1 is the domain separator for webhook request
	// signatures. It is operational adapter framing, not canonical Nostr state.
	WebhookSignatureFramingV1 = "manifest-notification-webhook-v1"
	WebhookSignatureHeader    = "X-Manifest-Webhook-Signature"
	WebhookTimestampHeader    = "X-Manifest-Webhook-Timestamp"
	WebhookIdempotencyHeader  = "X-Manifest-Webhook-Idempotency-Key"
	WebhookUserAgent          = "manifest-notification-webhook/1"

	DefaultWebhookRequestTimeout = 10 * time.Second
	MinWebhookRequestTimeout     = time.Second
	MaxWebhookRequestTimeout     = 30 * time.Second
	MinWebhookSecretBytes        = 32
	MaxWebhookSecretBytes        = 1024
	MaxWebhookTargets            = 256
	MaxWebhookEndpointBytes      = 2048
	MaxWebhookResponseHeaders    = 32 << 10
)

// WebhookTargetConfig is one operator-owned mapping from a signed opaque route
// reference to an external endpoint and secret. Neither Endpoint nor Secret is
// canonical state, sent in the request body, or included in delivery errors.
type WebhookTargetConfig struct {
	TargetRef string
	Endpoint  string
	Secret    []byte
}

// WebhookAdapterConfig is an immutable webhook egress allowlist.
//
// AllowedOrigins contains exact HTTPS origins. Targets may use different paths
// and queries within those origins, but redirects are never followed.
type WebhookAdapterConfig struct {
	AllowedOrigins []string
	Targets        []WebhookTargetConfig
	RequestTimeout time.Duration
}

type compiledWebhookTarget struct {
	endpoint *url.URL
	host     string
	port     string
	secret   []byte
}

type webhookResolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

type webhookDialer interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}

type webhookDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type webhookDependencies struct {
	resolver webhookResolver
	dialer   webhookDialer
	now      func() time.Time
	rootCAs  *x509.CertPool
	// doer is a hermetic test seam. Production always uses the pinned transport
	// assembled after address validation.
	doer webhookDoer
}

// WebhookAdapter posts redacted AdapterMessage values to explicitly configured
// targets. Its compiled target map and copied secrets are immutable, so one
// adapter is safe for concurrent delivery attempts.
type WebhookAdapter struct {
	targets map[string]compiledWebhookTarget
	timeout time.Duration
	deps    webhookDependencies
	channel protocol.NotificationChannelV1
	render  func(AdapterMessage) ([]byte, error)
}

// NewWebhookAdapter constructs the production webhook adapter. It deliberately
// ignores HTTP_PROXY and HTTPS_PROXY: a proxy that resolves the destination
// itself would bypass the adapter's connection-time address policy.
func NewWebhookAdapter(config WebhookAdapterConfig) (*WebhookAdapter, error) {
	return newWebhookAdapter(config, webhookDependencies{
		resolver: net.DefaultResolver,
		dialer:   &net.Dialer{Timeout: DefaultWebhookRequestTimeout, KeepAlive: -1},
		now:      time.Now,
	})
}

func newWebhookAdapter(config WebhookAdapterConfig, deps webhookDependencies) (*WebhookAdapter, error) {
	return newWebhookAdapterForChannel(config, deps, protocol.NotificationChannelWebhook, func(message AdapterMessage) ([]byte, error) {
		return json.Marshal(message)
	})
}

func newWebhookAdapterForChannel(config WebhookAdapterConfig, deps webhookDependencies, channel protocol.NotificationChannelV1, render func(AdapterMessage) ([]byte, error)) (*WebhookAdapter, error) {
	if deps.resolver == nil || deps.dialer == nil || deps.now == nil {
		return nil, fmt.Errorf("webhook adapter dependencies are incomplete")
	}
	if !channel.Valid() || channel == protocol.NotificationChannelInbox || render == nil {
		return nil, fmt.Errorf("webhook adapter channel is invalid")
	}
	timeout := config.RequestTimeout
	if timeout == 0 {
		timeout = DefaultWebhookRequestTimeout
	}
	if timeout < MinWebhookRequestTimeout || timeout > MaxWebhookRequestTimeout {
		return nil, fmt.Errorf("webhook request timeout must be between %s and %s", MinWebhookRequestTimeout, MaxWebhookRequestTimeout)
	}
	if len(config.Targets) == 0 || len(config.Targets) > MaxWebhookTargets {
		return nil, fmt.Errorf("webhook adapter requires between 1 and %d targets", MaxWebhookTargets)
	}
	if len(config.AllowedOrigins) == 0 {
		return nil, fmt.Errorf("webhook adapter requires an explicit HTTPS origin allowlist")
	}

	allowed := make(map[string]struct{}, len(config.AllowedOrigins))
	for index, raw := range config.AllowedOrigins {
		origin, err := canonicalWebhookOrigin(raw)
		if err != nil {
			return nil, fmt.Errorf("webhook allowed origin %d is invalid: %w", index, err)
		}
		if _, duplicate := allowed[origin]; duplicate {
			return nil, fmt.Errorf("webhook allowed origin %d is repeated", index)
		}
		allowed[origin] = struct{}{}
	}

	targets := make(map[string]compiledWebhookTarget, len(config.Targets))
	for index, target := range config.Targets {
		if !protocol.OpaqueReference(target.TargetRef, protocol.MaxNotificationTargetRefBytes) {
			return nil, fmt.Errorf("webhook target %d has an invalid opaque target_ref", index)
		}
		if _, duplicate := targets[target.TargetRef]; duplicate {
			return nil, fmt.Errorf("webhook target %d repeats a target_ref", index)
		}
		if len(target.Secret) == 0 && channel != protocol.NotificationChannelSlack {
			return nil, fmt.Errorf("webhook target %d requires a signing secret", index)
		}
		if len(target.Secret) != 0 && (len(target.Secret) < MinWebhookSecretBytes || len(target.Secret) > MaxWebhookSecretBytes) {
			return nil, fmt.Errorf("webhook target %d secret must be between %d and %d bytes", index, MinWebhookSecretBytes, MaxWebhookSecretBytes)
		}
		endpoint, host, port, origin, err := canonicalWebhookEndpoint(target.Endpoint)
		if err != nil {
			return nil, fmt.Errorf("webhook target %d endpoint is invalid: %w", index, err)
		}
		if _, ok := allowed[origin]; !ok {
			return nil, fmt.Errorf("webhook target %d endpoint origin is not allowlisted", index)
		}
		targets[target.TargetRef] = compiledWebhookTarget{
			endpoint: endpoint, host: host, port: port, secret: append([]byte(nil), target.Secret...),
		}
	}
	return &WebhookAdapter{targets: targets, timeout: timeout, deps: deps, channel: channel, render: render}, nil
}

func (a *WebhookAdapter) Channel() protocol.NotificationChannelV1 {
	if a == nil {
		return ""
	}
	return a.channel
}

// Deliver signs and posts one redacted message. targetRef is used only for the
// local allowlist lookup and is never copied into the body, headers, or errors.
func (a *WebhookAdapter) Deliver(ctx context.Context, targetRef string, message AdapterMessage) error {
	if a == nil {
		return Permanent(errors.New("webhook adapter is not configured"))
	}
	target, ok := a.targets[targetRef]
	if !ok {
		return Permanent(errors.New("webhook target is not configured"))
	}
	if message.Channel != a.channel || !validWebhookMessage(message) {
		return Permanent(errors.New("webhook message is invalid"))
	}

	attemptCtx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	addresses, err := publicWebhookAddresses(attemptCtx, a.deps.resolver, target.host)
	if err != nil {
		if errors.Is(err, errWebhookAddressRejected) {
			return Permanent(errors.New("webhook endpoint address was rejected"))
		}
		return errors.New("webhook endpoint resolution failed")
	}
	body, err := a.render(message)
	if err != nil {
		return Permanent(errors.New("webhook message encoding failed"))
	}
	request, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, target.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return Permanent(errors.New("webhook request construction failed"))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", WebhookUserAgent)
	request.Header.Set(WebhookIdempotencyHeader, message.IdempotencyKey)
	if len(target.secret) != 0 {
		timestamp := a.deps.now().UTC().Unix()
		if timestamp <= 0 {
			return Permanent(errors.New("webhook signing clock is invalid"))
		}
		request.Header.Set(WebhookTimestampHeader, strconv.FormatInt(timestamp, 10))
		request.Header.Set(WebhookSignatureHeader, webhookSignature(target.secret, timestamp, body))
	}

	var response *http.Response
	if a.deps.doer != nil {
		response, err = a.deps.doer.Do(request)
	} else {
		transport := a.transportFor(target, addresses)
		client := &http.Client{
			Transport: transport,
			Timeout:   a.timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		response, err = client.Do(request)
		transport.CloseIdleConnections()
	}
	if err != nil {
		return classifyWebhookRequestError(attemptCtx, err)
	}
	if response == nil {
		return errors.New("webhook request failed")
	}
	if response.Body != nil {
		_ = response.Body.Close()
	}
	return classifyWebhookStatus(response.StatusCode)
}

func (a *WebhookAdapter) transportFor(target compiledWebhookTarget, addresses []netip.Addr) *http.Transport {
	pinned := &pinnedWebhookDialer{host: target.host, port: target.port, addresses: addresses, dialer: a.deps.dialer}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: a.deps.rootCAs, ServerName: target.host}
	return &http.Transport{
		Proxy:       nil,
		DialContext: pinned.DialContext,
		DialTLSContext: func(ctx context.Context, network, authority string) (net.Conn, error) {
			connection, err := pinned.DialContext(ctx, network, authority)
			if err != nil {
				return nil, err
			}
			secured := tls.Client(connection, tlsConfig.Clone())
			if err := secured.HandshakeContext(ctx); err != nil {
				_ = connection.Close()
				// Do not wrap the TLS library error: certificate names and peer
				// protocol details are external data that must not reach the DLQ.
				return nil, errWebhookTLSHandshake
			}
			return secured, nil
		},
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxConnsPerHost:        1,
		MaxResponseHeaderBytes: MaxWebhookResponseHeaders,
		ResponseHeaderTimeout:  a.timeout,
		ExpectContinueTimeout:  time.Second,
		TLSClientConfig:        tlsConfig,
	}
}

func webhookSignature(secret []byte, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "%s\n%d\n", WebhookSignatureFramingV1, timestamp)
	_, _ = mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func classifyWebhookStatus(status int) error {
	switch {
	case status >= 200 && status <= 299:
		return nil
	case status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests:
		return fmt.Errorf("webhook returned retryable HTTP %d", status)
	case status >= 500 && status <= 599:
		return fmt.Errorf("webhook returned retryable HTTP %d", status)
	case status >= 300 && status <= 499:
		return Permanent(fmt.Errorf("webhook returned HTTP %d", status))
	default:
		return Permanent(fmt.Errorf("webhook returned unexpected HTTP %d", status))
	}
}

func classifyWebhookRequestError(ctx context.Context, err error) error {
	if errors.Is(err, errWebhookTLSHandshake) {
		return Permanent(errors.New("webhook TLS validation failed"))
	}
	if ctx.Err() != nil {
		return errors.New("webhook request timed out or was cancelled")
	}
	var certificateInvalid x509.CertificateInvalidError
	var hostnameInvalid x509.HostnameError
	var unknownAuthority x509.UnknownAuthorityError
	var verification *tls.CertificateVerificationError
	var recordHeader tls.RecordHeaderError
	if errors.As(err, &certificateInvalid) || errors.As(err, &hostnameInvalid) ||
		errors.As(err, &unknownAuthority) || errors.As(err, &verification) || errors.As(err, &recordHeader) {
		return Permanent(errors.New("webhook TLS validation failed"))
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return errors.New("webhook request timed out")
	}
	return errors.New("webhook connection failed")
}

func validWebhookMessage(message AdapterMessage) bool {
	return lowerHexString(message.IdempotencyKey, 64) &&
		lowerHexString(message.RecipientPrefix, 8) && lowerHexString(message.SourcePrefix, 8) &&
		message.Rule.Valid() && message.OccurredAt > 0 && message.Attempt > 0
}

func lowerHexString(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, current := range value {
		if (current < '0' || current > '9') && (current < 'a' || current > 'f') {
			return false
		}
	}
	return true
}

func canonicalWebhookOrigin(raw string) (string, error) {
	endpoint, _, _, origin, err := canonicalWebhookEndpoint(raw)
	if err != nil {
		return "", err
	}
	if endpoint.Path != "" && endpoint.Path != "/" {
		return "", fmt.Errorf("an allowed origin must not contain a path")
	}
	if endpoint.RawQuery != "" {
		return "", fmt.Errorf("an allowed origin must not contain a query")
	}
	return origin, nil
}

func canonicalWebhookEndpoint(raw string) (*url.URL, string, string, string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > MaxWebhookEndpointBytes {
		return nil, "", "", "", fmt.Errorf("endpoint must be a bounded canonical absolute URL")
	}
	endpoint, err := url.Parse(raw)
	if err != nil || !endpoint.IsAbs() || endpoint.Scheme != "https" || endpoint.Opaque != "" || endpoint.Host == "" {
		return nil, "", "", "", fmt.Errorf("endpoint must be an absolute HTTPS URL")
	}
	if endpoint.User != nil {
		return nil, "", "", "", fmt.Errorf("endpoint must not contain user information")
	}
	if endpoint.Fragment != "" {
		return nil, "", "", "", fmt.Errorf("endpoint must not contain a fragment")
	}
	host := strings.ToLower(endpoint.Hostname())
	if err := validateWebhookHost(host); err != nil {
		return nil, "", "", "", err
	}
	port := endpoint.Port()
	if port == "" {
		port = "443"
	} else {
		parsed, err := strconv.ParseUint(port, 10, 16)
		if err != nil || parsed == 0 {
			return nil, "", "", "", fmt.Errorf("endpoint port is invalid")
		}
		port = strconv.FormatUint(parsed, 10)
	}
	if strings.Contains(host, ":") {
		if endpoint.Port() == "" {
			endpoint.Host = "[" + host + "]"
		} else {
			endpoint.Host = net.JoinHostPort(host, port)
		}
	} else if endpoint.Port() == "" {
		endpoint.Host = host
	} else {
		endpoint.Host = net.JoinHostPort(host, port)
	}
	origin := "https://" + net.JoinHostPort(host, port)
	return endpoint, host, port, origin, nil
}

func validateWebhookHost(host string) error {
	if host == "" || len(host) > 253 || strings.HasSuffix(host, ".") || strings.Contains(host, "%") {
		return fmt.Errorf("endpoint host is not canonical")
	}
	if address, err := netip.ParseAddr(host); err == nil {
		if !publicWebhookAddress(address) {
			return fmt.Errorf("endpoint IP address is not public")
		}
		return nil
	}
	numericAddressLike := true
	for _, current := range host {
		if current > 127 {
			return fmt.Errorf("endpoint host must use canonical ASCII labels")
		}
		if (current < '0' || current > '9') && current != '.' {
			numericAddressLike = false
		}
	}
	// Reject legacy IPv4 spellings such as 127.1, octal components, and a
	// single decimal integer. Different resolvers interpret those forms
	// differently, which is incompatible with an auditable SSRF boundary.
	if numericAddressLike {
		return fmt.Errorf("endpoint host must not use a legacy numeric address")
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("endpoint host label is invalid")
		}
		for _, current := range label {
			if (current < 'a' || current > 'z') && (current < '0' || current > '9') && current != '-' {
				return fmt.Errorf("endpoint host label is invalid")
			}
		}
	}
	if host == "localhost" {
		return fmt.Errorf("endpoint host is reserved for local use")
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".home.arpa", ".test", ".invalid", ".example"} {
		if strings.HasSuffix(host, suffix) {
			return fmt.Errorf("endpoint host is reserved for local or documentation use")
		}
	}
	return nil
}

var (
	errWebhookResolutionFailed = errors.New("webhook endpoint resolution failed")
	errWebhookAddressRejected  = errors.New("webhook endpoint address rejected")
	errWebhookTLSHandshake     = errors.New("webhook TLS handshake failed")
	publicIPv6WebhookPrefix    = netip.MustParsePrefix("2000::/3")
	blockedWebhookPrefixes     = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("3fff::/20"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}
)

func publicWebhookAddresses(ctx context.Context, resolver webhookResolver, host string) ([]netip.Addr, error) {
	if address, err := netip.ParseAddr(host); err == nil {
		address = address.Unmap()
		if !publicWebhookAddress(address) {
			return nil, errWebhookAddressRejected
		}
		return []netip.Addr{address}, nil
	}
	addresses, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, errWebhookResolutionFailed
	}
	unique := make(map[netip.Addr]struct{}, len(addresses))
	for _, address := range addresses {
		address = address.Unmap()
		if !publicWebhookAddress(address) {
			return nil, errWebhookAddressRejected
		}
		unique[address] = struct{}{}
	}
	out := make([]netip.Addr, 0, len(unique))
	for address := range unique {
		out = append(out, address)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Less(out[j]) })
	return out, nil
}

func publicWebhookAddress(address netip.Addr) bool {
	address = address.Unmap()
	if address.Is6() && !publicIPv6WebhookPrefix.Contains(address) {
		// IANA currently allocates global IPv6 unicast from 2000::/3. Go's
		// IsGlobalUnicast also accepts reserved space outside that allocation.
		return false
	}
	if !address.IsValid() || !address.IsGlobalUnicast() || address.IsPrivate() ||
		address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() ||
		address.IsMulticast() || address.IsUnspecified() {
		return false
	}
	for _, prefix := range blockedWebhookPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

type pinnedWebhookDialer struct {
	host      string
	port      string
	addresses []netip.Addr
	dialer    webhookDialer
}

func (d *pinnedWebhookDialer) DialContext(ctx context.Context, network, authority string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(authority)
	if err != nil || !strings.EqualFold(host, d.host) || port != d.port {
		return nil, errors.New("webhook dial authority was rejected")
	}
	var attempted bool
	for _, address := range d.addresses {
		if network == "tcp4" && !address.Is4() {
			continue
		}
		if network == "tcp6" && !address.Is6() {
			continue
		}
		attempted = true
		connection, err := d.dialer.DialContext(ctx, network, net.JoinHostPort(address.String(), port))
		if err == nil {
			return connection, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if !attempted {
		return nil, errors.New("webhook has no approved address for the requested network")
	}
	return nil, errors.New("webhook connection failed")
}
