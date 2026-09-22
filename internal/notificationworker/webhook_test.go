package notificationworker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/netpolicy"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var testWebhookPublicAddress = netip.MustParseAddr("93.184.216.34")

type scriptedWebhookResolver struct {
	mu      sync.Mutex
	answers [][]netip.Addr
	err     error
	calls   int
}

func (r *scriptedWebhookResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	if len(r.answers) == 0 {
		return nil, nil
	}
	index := r.calls - 1
	if index >= len(r.answers) {
		index = len(r.answers) - 1
	}
	return append([]netip.Addr(nil), r.answers[index]...), nil
}

type recordingWebhookDialer struct {
	mu          sync.Mutex
	authorities []string
	err         error
}

func (d *recordingWebhookDialer) DialContext(_ context.Context, _, authority string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.authorities = append(d.authorities, authority)
	if d.err != nil {
		return nil, d.err
	}
	return nil, errors.New("test dialer has no connection")
}

type capturedWebhookRequest struct {
	method string
	url    string
	header http.Header
	body   []byte
}

type recordingWebhookDoer struct {
	mu       sync.Mutex
	status   int
	err      error
	requests []capturedWebhookRequest
	body     io.ReadCloser
}

func (d *recordingWebhookDoer) Do(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requests = append(d.requests, capturedWebhookRequest{
		method: request.Method, url: request.URL.String(), header: request.Header.Clone(), body: body,
	})
	if d.err != nil {
		return nil, d.err
	}
	responseBody := d.body
	if responseBody == nil {
		responseBody = io.NopCloser(strings.NewReader("remote response must not be persisted"))
	}
	return &http.Response{StatusCode: d.status, Body: responseBody}, nil
}

func webhookTestConfig(secret []byte) WebhookAdapterConfig {
	return WebhookAdapterConfig{
		AllowedOrigins: []string{"https://hooks.acme.dev"},
		Targets: []WebhookTargetConfig{{
			TargetRef: "ops/primary", Endpoint: "https://hooks.acme.dev/v1/notify?token=endpoint-secret", Secret: secret,
		}},
	}
}

func webhookTestMessage() AdapterMessage {
	return AdapterMessage{
		IdempotencyKey: strings.Repeat("a", 64), RecipientPrefix: "bbbbbbbb",
		Rule: protocol.NotificationRuleTaskAssigned, Channel: protocol.NotificationChannelWebhook,
		SourcePrefix: "cccccccc", OccurredAt: 1700000000, Attempt: 1,
	}
}

func newTestWebhookAdapter(t *testing.T, config WebhookAdapterConfig, resolver *scriptedWebhookResolver, doer webhookDoer) *WebhookAdapter {
	t.Helper()
	if resolver == nil {
		resolver = &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress}}}
	}
	adapter, err := newWebhookAdapter(config, webhookDependencies{
		resolver: resolver,
		dialer:   &recordingWebhookDialer{err: errors.New("unused test dialer")},
		now:      func() time.Time { return time.Unix(1700000100, 0) },
		doer:     doer,
	})
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func TestWebhookAdapterConfigurationIsAnExactHTTPSAllowlist(t *testing.T) {
	secret := []byte(strings.Repeat("s", MinWebhookSecretBytes))
	valid := webhookTestConfig(secret)
	if _, err := NewWebhookAdapter(valid); err != nil {
		t.Fatalf("valid webhook config was rejected: %v", err)
	}

	tests := map[string]WebhookAdapterConfig{
		"no targets":        {AllowedOrigins: valid.AllowedOrigins},
		"no allowlist":      {Targets: valid.Targets},
		"weak secret":       webhookTestConfig([]byte("weak")),
		"non https":         {AllowedOrigins: []string{"http://hooks.acme.dev"}, Targets: valid.Targets},
		"userinfo":          {AllowedOrigins: valid.AllowedOrigins, Targets: []WebhookTargetConfig{{TargetRef: "ops/primary", Endpoint: "https://user:pass@hooks.acme.dev/hook", Secret: secret}}},
		"fragment":          {AllowedOrigins: valid.AllowedOrigins, Targets: []WebhookTargetConfig{{TargetRef: "ops/primary", Endpoint: "https://hooks.acme.dev/hook#secret", Secret: secret}}},
		"local name":        {AllowedOrigins: []string{"https://localhost"}, Targets: []WebhookTargetConfig{{TargetRef: "ops/primary", Endpoint: "https://localhost/hook", Secret: secret}}},
		"private literal":   {AllowedOrigins: []string{"https://127.0.0.1"}, Targets: []WebhookTargetConfig{{TargetRef: "ops/primary", Endpoint: "https://127.0.0.1/hook", Secret: secret}}},
		"short ipv4":        {AllowedOrigins: []string{"https://127.1"}, Targets: []WebhookTargetConfig{{TargetRef: "ops/primary", Endpoint: "https://127.1/hook", Secret: secret}}},
		"decimal ipv4":      {AllowedOrigins: []string{"https://2130706433"}, Targets: []WebhookTargetConfig{{TargetRef: "ops/primary", Endpoint: "https://2130706433/hook", Secret: secret}}},
		"origin mismatch":   {AllowedOrigins: []string{"https://other.acme.dev"}, Targets: valid.Targets},
		"wildcard origin":   {AllowedOrigins: []string{"https://*.acme.dev"}, Targets: valid.Targets},
		"origin path":       {AllowedOrigins: []string{"https://hooks.acme.dev/private"}, Targets: valid.Targets},
		"url shaped target": {AllowedOrigins: valid.AllowedOrigins, Targets: []WebhookTargetConfig{{TargetRef: "https://hooks.acme.dev", Endpoint: "https://hooks.acme.dev/hook", Secret: secret}}},
		"too short timeout": {AllowedOrigins: valid.AllowedOrigins, Targets: valid.Targets, RequestTimeout: time.Millisecond},
		"too long timeout":  {AllowedOrigins: valid.AllowedOrigins, Targets: valid.Targets, RequestTimeout: time.Minute},
		"duplicate target":  {AllowedOrigins: valid.AllowedOrigins, Targets: []WebhookTargetConfig{valid.Targets[0], valid.Targets[0]}},
		"duplicate origin":  {AllowedOrigins: []string{"https://hooks.acme.dev", "https://hooks.acme.dev:443"}, Targets: valid.Targets},
	}
	for name, config := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := NewWebhookAdapter(config); err == nil {
				t.Fatal("unsafe webhook configuration was accepted")
			}
		})
	}
}

func TestWebhookAdapterSignsOnlyTheRedactedMessage(t *testing.T) {
	secret := []byte(strings.Repeat("k", MinWebhookSecretBytes))
	originalSecret := append([]byte(nil), secret...)
	doer := &recordingWebhookDoer{status: http.StatusNoContent}
	adapter := newTestWebhookAdapter(t, webhookTestConfig(secret), nil, doer)
	for index := range secret {
		secret[index] = 'x'
	}

	message := webhookTestMessage()
	if err := adapter.Deliver(context.Background(), "ops/primary", message); err != nil {
		t.Fatal(err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("requests=%d", len(doer.requests))
	}
	request := doer.requests[0]
	if request.method != http.MethodPost || request.url != "https://hooks.acme.dev/v1/notify?token=endpoint-secret" {
		t.Fatalf("request=%+v", request)
	}
	expectedBody := `{"idempotency_key":"` + message.IdempotencyKey + `","recipient_prefix":"bbbbbbbb","rule":"task-assigned","channel":"webhook","source_prefix":"cccccccc","occurred_at":1700000000,"attempt":1}`
	if string(request.body) != expectedBody {
		t.Fatalf("body=%s", request.body)
	}
	mac := hmac.New(sha256.New, originalSecret)
	_, _ = fmt.Fprintf(mac, "%s\n%d\n", WebhookSignatureFramingV1, int64(1700000100))
	_, _ = mac.Write(request.body)
	expectedSignature := "v1=" + hex.EncodeToString(mac.Sum(nil))
	if request.header.Get(WebhookSignatureHeader) != expectedSignature ||
		request.header.Get(WebhookTimestampHeader) != "1700000100" ||
		request.header.Get(WebhookIdempotencyHeader) != message.IdempotencyKey ||
		request.header.Get("Content-Type") != "application/json" || request.header.Get("User-Agent") != WebhookUserAgent {
		t.Fatalf("headers=%v", request.header)
	}
	encodedHeaders := fmt.Sprint(request.header)
	for _, forbidden := range []string{"ops/primary", "endpoint-secret", string(originalSecret)} {
		if strings.Contains(string(request.body), forbidden) || strings.Contains(encodedHeaders, forbidden) {
			t.Fatalf("webhook request disclosed %q", forbidden)
		}
	}
}

func TestWebhookTargetRefIsNeverInterpretedAsAURL(t *testing.T) {
	doer := &recordingWebhookDoer{status: http.StatusNoContent}
	adapter := newTestWebhookAdapter(t, webhookTestConfig([]byte(strings.Repeat("s", 32))), nil, doer)
	err := adapter.Deliver(context.Background(), "https://169.254.169.254/latest/meta-data", webhookTestMessage())
	if err == nil || !isPermanentAdapterError(err) || len(doer.requests) != 0 {
		t.Fatalf("dynamic target resolution err=%v requests=%d", err, len(doer.requests))
	}
	if strings.Contains(err.Error(), "169.254") {
		t.Fatalf("unknown target error leaked its value: %v", err)
	}
}

func TestWebhookAddressPolicyRejectsEveryNonPublicClass(t *testing.T) {
	tests := map[string]bool{
		"8.8.8.8":              true,
		"2606:4700:4700::1111": true,
		"0.0.0.0":              false,
		"10.0.0.1":             false,
		"100.64.0.1":           false,
		"127.0.0.1":            false,
		"169.254.169.254":      false,
		"172.16.0.1":           false,
		"192.168.1.1":          false,
		"192.0.2.1":            false,
		"198.18.0.1":           false,
		"198.51.100.1":         false,
		"203.0.113.1":          false,
		"224.0.0.1":            false,
		"240.0.0.1":            false,
		"::":                   false,
		"::1":                  false,
		"::ffff:127.0.0.1":     false,
		"::7f00:1":             false,
		"64:ff9b::7f00:1":      false,
		"2001:db8::1":          false,
		"3fff::1":              false,
		"5f00::1":              false,
		"fec0::1":              false,
		"fc00::1":              false,
		"fe80::1":              false,
		"ff02::1":              false,
	}
	for raw, want := range tests {
		t.Run(raw, func(t *testing.T) {
			if got := netpolicy.PublicUnicast(netip.MustParseAddr(raw)); got != want {
				t.Fatalf("netpolicy.PublicUnicast(%s)=%t want %t", raw, got, want)
			}
		})
	}
}

func TestWebhookResolutionFailsClosedForMixedAnswersAndRebinding(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	doer := &recordingWebhookDoer{status: http.StatusServiceUnavailable}
	mixed := &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress, netip.MustParseAddr("fec0::1")}}}
	adapter := newTestWebhookAdapter(t, webhookTestConfig(secret), mixed, doer)
	err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage())
	if err == nil || !isPermanentAdapterError(err) || len(doer.requests) != 0 {
		t.Fatalf("mixed DNS answer err=%v requests=%d", err, len(doer.requests))
	}

	rebinding := &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress}, {netip.MustParseAddr("169.254.169.254")}}}
	doer = &recordingWebhookDoer{status: http.StatusServiceUnavailable}
	adapter = newTestWebhookAdapter(t, webhookTestConfig(secret), rebinding, doer)
	if err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage()); err == nil || isPermanentAdapterError(err) {
		t.Fatalf("first public attempt err=%v", err)
	}
	err = adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage())
	if err == nil || !isPermanentAdapterError(err) || len(doer.requests) != 1 {
		t.Fatalf("rebound attempt err=%v requests=%d", err, len(doer.requests))
	}
}

type redirectWebhookDialer struct {
	mu          sync.Mutex
	destination string
	authorities []string
}

func (d *redirectWebhookDialer) DialContext(ctx context.Context, network, authority string) (net.Conn, error) {
	d.mu.Lock()
	d.authorities = append(d.authorities, authority)
	d.mu.Unlock()
	return (&net.Dialer{}).DialContext(ctx, network, d.destination)
}

func TestWebhookTransportDialsPinnedIPAndPreservesHostAndSNI(t *testing.T) {
	var gotHost, gotSNI string
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		gotHost = request.Host
		gotSNI = request.TLS.ServerName
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	resolver := &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress}}}
	dialer := &redirectWebhookDialer{destination: server.Listener.Addr().String()}
	adapter, err := newWebhookAdapter(WebhookAdapterConfig{
		AllowedOrigins: []string{"https://example.com"},
		Targets: []WebhookTargetConfig{{
			TargetRef: "ops/primary", Endpoint: "https://example.com/hook", Secret: []byte(strings.Repeat("s", 32)),
		}},
	}, webhookDependencies{resolver: resolver, dialer: dialer, now: func() time.Time { return time.Unix(1700000100, 0) }, rootCAs: roots})
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage()); err != nil {
		t.Fatal(err)
	}
	if len(dialer.authorities) != 1 || dialer.authorities[0] != "93.184.216.34:443" {
		t.Fatalf("actual dial authorities=%v", dialer.authorities)
	}
	if gotHost != "example.com" || gotSNI != "example.com" {
		t.Fatalf("host=%q SNI=%q", gotHost, gotSNI)
	}
}

func webhookAdapterForTLSServer(t *testing.T, server *httptest.Server, host string) *WebhookAdapter {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	adapter, err := newWebhookAdapter(WebhookAdapterConfig{
		AllowedOrigins: []string{"https://" + host},
		Targets: []WebhookTargetConfig{{
			TargetRef: "ops/primary", Endpoint: "https://" + host + "/hook", Secret: []byte(strings.Repeat("s", 32)),
		}},
	}, webhookDependencies{
		resolver: &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress}}},
		dialer:   &redirectWebhookDialer{destination: server.Listener.Addr().String()},
		now:      func() time.Time { return time.Unix(1700000100, 0) }, rootCAs: roots,
	})
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func TestWebhookTLSHandshakeFailuresArePermanentAndControlled(t *testing.T) {
	t.Run("invalid hostname", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer server.Close()
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		adapter := webhookAdapterForTLSServer(t, server, "hooks.acme.dev")
		err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage())
		if err == nil || !isPermanentAdapterError(err) || err.Error() != "webhook TLS validation failed" {
			t.Fatalf("invalid-certificate classification=%v", err)
		}
	})

	t.Run("unsupported protocol", func(t *testing.T) {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.TLS = &tls.Config{MaxVersion: tls.VersionTLS11}
		server.StartTLS()
		defer server.Close()
		adapter := webhookAdapterForTLSServer(t, server, "example.com")
		err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage())
		if err == nil || !isPermanentAdapterError(err) || err.Error() != "webhook TLS validation failed" {
			t.Fatalf("protocol classification=%v", err)
		}
	})
}

func TestWebhookTransportNeverFollowsRedirects(t *testing.T) {
	var requests int
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests++
		writer.Header().Set("Location", "https://169.254.169.254/latest/meta-data")
		writer.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	dialer := &redirectWebhookDialer{destination: server.Listener.Addr().String()}
	adapter, err := newWebhookAdapter(WebhookAdapterConfig{
		AllowedOrigins: []string{"https://example.com"},
		Targets: []WebhookTargetConfig{{
			TargetRef: "ops/primary", Endpoint: "https://example.com/hook", Secret: []byte(strings.Repeat("s", 32)),
		}},
	}, webhookDependencies{
		resolver: &scriptedWebhookResolver{answers: [][]netip.Addr{{testWebhookPublicAddress}}},
		dialer:   dialer, now: func() time.Time { return time.Unix(1700000100, 0) }, rootCAs: roots,
	})
	if err != nil {
		t.Fatal(err)
	}
	deliveryErr := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage())
	if deliveryErr == nil || !isPermanentAdapterError(deliveryErr) || requests != 1 || len(dialer.authorities) != 1 {
		t.Fatalf("redirect err=%v requests=%d dials=%v", deliveryErr, requests, dialer.authorities)
	}
}

func TestPinnedWebhookDialerNeverRediscoversTheHostname(t *testing.T) {
	recorder := &recordingWebhookDialer{err: errors.New("connection refused")}
	dialer := &pinnedWebhookDialer{
		host: "hooks.acme.dev", port: "443", addresses: []netip.Addr{testWebhookPublicAddress}, dialer: recorder,
	}
	if _, err := dialer.DialContext(context.Background(), "tcp", "hooks.acme.dev:443"); err == nil {
		t.Fatal("recording dial unexpectedly succeeded")
	}
	if len(recorder.authorities) != 1 || recorder.authorities[0] != "93.184.216.34:443" {
		t.Fatalf("dial authorities=%v", recorder.authorities)
	}
	if _, err := dialer.DialContext(context.Background(), "tcp", "other.acme.dev:443"); err == nil {
		t.Fatal("authority substitution was accepted")
	}
	if len(recorder.authorities) != 1 {
		t.Fatalf("authority substitution reached dialer: %v", recorder.authorities)
	}
}

func TestWebhookHTTPClassificationReusesAdapterRetryAndDeadLetter(t *testing.T) {
	for _, testCase := range []struct {
		status    int
		permanent bool
		ok        bool
	}{
		{http.StatusNoContent, false, true},
		{http.StatusRequestTimeout, false, false},
		{http.StatusTooEarly, false, false},
		{http.StatusTooManyRequests, false, false},
		{http.StatusServiceUnavailable, false, false},
		{http.StatusFound, true, false},
		{http.StatusBadRequest, true, false},
	} {
		err := classifyWebhookStatus(testCase.status)
		if (err == nil) != testCase.ok || (err != nil && isPermanentAdapterError(err) != testCase.permanent) {
			t.Errorf("status %d err=%v permanent=%t", testCase.status, err, err != nil && isPermanentAdapterError(err))
		}
	}

	ctx := context.Background()
	secret := []byte(strings.Repeat("s", 32))
	doer := &recordingWebhookDoer{status: http.StatusServiceUnavailable}
	adapter := newTestWebhookAdapter(t, webhookTestConfig(secret), nil, doer)
	registry, err := NewAdapterRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	feed := newStubFeed("gen-1")
	job := indexstore.NotificationAdapterJob{
		Repository: "30617:" + hex64(0xaa) + ":manifest", ProjectionGeneration: "gen-1",
		Recipient: hex64(0xbb), IdempotencyKey: hex64(0xcc), Channel: protocol.NotificationChannelWebhook,
		TargetRef: "ops/primary", Rule: protocol.NotificationRuleTaskAssigned, SourceEventID: hex64(0xdd),
		OccurredAt: 100, State: indexstore.NotificationAdapterPending, CreatedAt: 100, UpdatedAt: 100,
	}
	delivered, dead, err := DrainAdapterJobs(ctx, feed, registry, []indexstore.NotificationAdapterJob{job}, time.Unix(200, 0))
	if err != nil || delivered != 0 || dead != 0 || len(feed.jobs) != 1 {
		t.Fatalf("retry drain delivered=%d dead=%d jobs=%v err=%v", delivered, dead, feed.jobs, err)
	}
	retry := feed.jobs[0]
	if retry.State != indexstore.NotificationAdapterPending || retry.Attempts != 1 || retry.NextAttemptAt != 201 {
		t.Fatalf("retry=%+v", retry)
	}
	doer.status = http.StatusNoContent
	feed.jobs = nil
	delivered, dead, err = DrainAdapterJobs(ctx, feed, registry, []indexstore.NotificationAdapterJob{retry}, time.Unix(201, 0))
	if err != nil || delivered != 1 || dead != 0 || feed.jobs[0].State != indexstore.NotificationAdapterDelivered {
		t.Fatalf("success drain delivered=%d dead=%d jobs=%v err=%v", delivered, dead, feed.jobs, err)
	}

	job.TargetRef = "ops/missing"
	feed.jobs = nil
	if _, dead, err = DrainAdapterJobs(ctx, feed, registry, []indexstore.NotificationAdapterJob{job}, time.Unix(200, 0)); err != nil || dead != 1 || feed.jobs[0].State != indexstore.NotificationAdapterDead {
		t.Fatalf("missing target dead=%d jobs=%v err=%v", dead, feed.jobs, err)
	}
}

func TestWebhookFailuresAndResponsesDoNotLeakRemoteData(t *testing.T) {
	secret := []byte(strings.Repeat("z", 32))
	resolver := &scriptedWebhookResolver{err: errors.New("lookup hooks.acme.dev via 10.0.0.1: token=secret")}
	adapter := newTestWebhookAdapter(t, webhookTestConfig(secret), resolver, &recordingWebhookDoer{status: http.StatusNoContent})
	if err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage()); err == nil || strings.Contains(err.Error(), "acme") || strings.Contains(err.Error(), "10.0.0.1") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("resolver error was not controlled: %v", err)
	}

	remoteBody := &closeOnlyWebhookBody{content: "remote-api-key=secret"}
	doer := &recordingWebhookDoer{status: http.StatusBadRequest, body: remoteBody}
	adapter = newTestWebhookAdapter(t, webhookTestConfig(secret), nil, doer)
	err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage())
	if err == nil || !isPermanentAdapterError(err) || strings.Contains(err.Error(), "secret") || remoteBody.read || !remoteBody.closed {
		t.Fatalf("response handling err=%v body=%+v", err, remoteBody)
	}

	rawTLS := errors.New("x509: certificate is valid for secret.internal, not hooks.acme.dev")
	tlsError := x509HostnameErrorForTest(rawTLS)
	classified := classifyWebhookRequestError(context.Background(), tlsError)
	if classified == nil || !isPermanentAdapterError(classified) || strings.Contains(classified.Error(), "internal") || strings.Contains(classified.Error(), "acme") {
		t.Fatalf("TLS error was not controlled: %v", classified)
	}
}

// x509HostnameErrorForTest returns a real typed certificate-name error without
// making its sensitive names part of the adapter's returned error.
func x509HostnameErrorForTest(_ error) error {
	return x509.HostnameError{Certificate: &x509.Certificate{}, Host: "secret.internal"}
}

type closeOnlyWebhookBody struct {
	content string
	read    bool
	closed  bool
}

func (b *closeOnlyWebhookBody) Read([]byte) (int, error) {
	b.read = true
	return 0, errors.New(b.content)
}
func (b *closeOnlyWebhookBody) Close() error {
	b.closed = true
	return nil
}

func TestWebhookAdapterIsSafeForConcurrentDelivery(t *testing.T) {
	doer := &recordingWebhookDoer{status: http.StatusNoContent}
	adapter := newTestWebhookAdapter(t, webhookTestConfig([]byte(strings.Repeat("s", 32))), nil, doer)
	var group sync.WaitGroup
	for index := 0; index < 32; index++ {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := adapter.Deliver(context.Background(), "ops/primary", webhookTestMessage()); err != nil {
				t.Errorf("concurrent delivery: %v", err)
			}
		}()
	}
	group.Wait()
	if len(doer.requests) != 32 {
		t.Fatalf("requests=%d", len(doer.requests))
	}
}
