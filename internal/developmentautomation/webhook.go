package developmentautomation

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const DefaultWebhookBodyLimit int64 = 1 << 20
const MaximumWebhookBodyLimit int64 = 8 << 20

type WebhookTrigger struct {
	Provider          string
	RepositoryBinding string
	SourceName        string
}

func (t WebhookTrigger) key() string { return t.Provider + "\x00" + t.RepositoryBinding }

type WebhookTriggerQueue struct {
	ctx      context.Context
	interval time.Duration
	now      func() time.Time
	wake     chan WebhookTrigger
	mu       sync.Mutex
	pending  map[string]bool
	last     map[string]time.Time
}

func NewWebhookTriggerQueue(ctx context.Context, interval time.Duration, capacity int) (*WebhookTriggerQueue, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if interval <= 0 {
		return nil, errors.New("webhook coalesce interval must be positive")
	}
	if capacity < 1 {
		capacity = 1
	}
	return &WebhookTriggerQueue{ctx: ctx, interval: interval, now: time.Now, wake: make(chan WebhookTrigger, capacity), pending: map[string]bool{}, last: map[string]time.Time{}}, nil
}

func (q *WebhookTriggerQueue) Wake() <-chan WebhookTrigger { return q.wake }

// Enqueue coalesces all deliveries for one provider/repository pair until the
// ordinary source poll completes. It never carries webhook payload content.
func (q *WebhookTriggerQueue) Enqueue(trigger WebhookTrigger) bool {
	if q == nil || strings.TrimSpace(trigger.SourceName) == "" {
		return false
	}
	key := trigger.key()
	q.mu.Lock()
	if q.pending[key] {
		q.mu.Unlock()
		return false
	}
	q.pending[key] = true
	now := q.now()
	delay := q.last[key].Add(q.interval).Sub(now)
	if delay <= 0 {
		q.last[key] = now
		q.mu.Unlock()
		q.deliver(trigger)
		return true
	}
	q.mu.Unlock()
	time.AfterFunc(delay, func() {
		q.mu.Lock()
		if !q.pending[key] {
			q.mu.Unlock()
			return
		}
		q.last[key] = q.now()
		q.mu.Unlock()
		q.deliver(trigger)
	})
	return true
}

func (q *WebhookTriggerQueue) deliver(trigger WebhookTrigger) {
	select {
	case q.wake <- trigger:
	case <-q.ctx.Done():
	}
}

func (q *WebhookTriggerQueue) Complete(trigger WebhookTrigger) {
	if q == nil {
		return
	}
	q.mu.Lock()
	delete(q.pending, trigger.key())
	q.mu.Unlock()
}

type webhookRoute struct {
	provider string
	binding  string
	source   string
	secret   string
}

type WebhookReceiver struct {
	queue       *WebhookTriggerQueue
	routes      map[string]webhookRoute
	maxBody     int64
	logger      func(string)
	now         func() time.Time
	mu          sync.Mutex
	lastDropLog map[string]time.Time
}

func NewWebhookReceiver(ctx context.Context, config WebhookConfig, sources []SourceBinding, logger func(string)) (*WebhookReceiver, error) {
	interval, err := config.CoalesceInterval()
	if err != nil || interval <= 0 {
		return nil, errors.New("webhook coalesce interval must be positive")
	}
	maxBody := config.MaxBodyBytes
	if maxBody == 0 {
		maxBody = DefaultWebhookBodyLimit
	}
	if maxBody < 1 || maxBody > MaximumWebhookBodyLimit {
		return nil, errors.New("webhook body limit is invalid")
	}
	queue, err := NewWebhookTriggerQueue(ctx, interval, len(config.Bindings))
	if err != nil {
		return nil, err
	}
	receiver := &WebhookReceiver{queue: queue, routes: map[string]webhookRoute{}, maxBody: maxBody, logger: logger, now: time.Now, lastDropLog: map[string]time.Time{}}
	for _, binding := range config.Bindings {
		provider := strings.ToLower(strings.TrimSpace(binding.Provider))
		repository := strings.TrimSpace(binding.RepositoryBinding)
		sourceName := ""
		for _, source := range sources {
			if source.Source == provider && source.Reference == repository {
				if sourceName != "" {
					return nil, errors.New("webhook binding matches multiple observation sources")
				}
				sourceName = source.Name
			}
		}
		if sourceName == "" {
			return nil, errors.New("webhook binding has no configured observation source")
		}
		secret, err := readOwnerOnlyWebhookSecret(binding.SecretFile)
		if err != nil {
			return nil, err
		}
		key := provider + "\x00" + repository
		if _, duplicate := receiver.routes[key]; duplicate {
			return nil, errors.New("duplicate webhook route")
		}
		receiver.routes[key] = webhookRoute{provider: provider, binding: repository, source: sourceName, secret: secret}
	}
	return receiver, nil
}

func (r *WebhookReceiver) Wake() <-chan WebhookTrigger     { return r.queue.Wake() }
func (r *WebhookReceiver) Complete(trigger WebhookTrigger) { r.queue.Complete(trigger) }

func (r *WebhookReceiver) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		r.drop("content-type")
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	provider, binding, ok := webhookPath(request.URL.Path)
	if !ok {
		r.drop("route")
		http.NotFound(w, request)
		return
	}
	route, ok := r.routes[provider+"\x00"+binding]
	if !ok {
		r.drop("unconfigured")
		http.NotFound(w, request)
		return
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, r.maxBody+1))
	if err != nil {
		r.drop("body")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > r.maxBody {
		r.drop("oversize")
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !json.Valid(body) {
		r.drop("body")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if !supportedWebhookEvent(provider, request.Header) {
		r.drop("event")
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !verifyWebhook(provider, route.secret, request.Header, body) {
		r.drop("signature")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.queue.Enqueue(WebhookTrigger{Provider: provider, RepositoryBinding: binding, SourceName: route.source})
	w.WriteHeader(http.StatusAccepted)
}

func webhookPath(path string) (string, string, bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 3 || parts[0] != "webhooks" {
		return "", "", false
	}
	provider := strings.ToLower(strings.TrimSpace(parts[1]))
	binding := strings.TrimSpace(parts[2])
	if binding == "" || (provider != "gitea" && provider != "github" && provider != "gitlab") {
		return "", "", false
	}
	return provider, binding, true
}

func supportedWebhookEvent(provider string, header http.Header) bool {
	var value string
	var allowed map[string]bool
	switch provider {
	case "gitea":
		value = strings.ToLower(strings.TrimSpace(header.Get("X-Gitea-Event")))
		allowed = map[string]bool{"push": true, "pull_request": true, "status": true}
	case "github":
		value = strings.ToLower(strings.TrimSpace(header.Get("X-GitHub-Event")))
		allowed = map[string]bool{"push": true, "pull_request": true, "status": true, "check_run": true}
	case "gitlab":
		value = strings.ToLower(strings.TrimSpace(header.Get("X-Gitlab-Event")))
		allowed = map[string]bool{"push hook": true, "merge request hook": true, "pipeline hook": true, "job hook": true}
	}
	return allowed[value]
}

func verifyWebhook(provider, secret string, header http.Header, body []byte) bool {
	switch provider {
	case "gitea":
		return verifyHMACHeader(header.Get("X-Gitea-Signature"), secret, body, false)
	case "github":
		return verifyHMACHeader(header.Get("X-Hub-Signature-256"), secret, body, true)
	case "gitlab":
		provided := sha256.Sum256([]byte(header.Get("X-Gitlab-Token")))
		expected := sha256.Sum256([]byte(secret))
		return subtle.ConstantTimeCompare(provided[:], expected[:]) == 1
	default:
		return false
	}
}

func verifyHMACHeader(value, secret string, body []byte, requirePrefix bool) bool {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "sha256=") {
		value = strings.TrimPrefix(value, "sha256=")
	} else if requirePrefix {
		return false
	}
	provided, err := hex.DecodeString(value)
	if err != nil || len(provided) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}

func (r *WebhookReceiver) drop(reason string) {
	if r == nil || r.logger == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if previous := r.lastDropLog[reason]; !previous.IsZero() && now.Sub(previous) < time.Minute {
		return
	}
	r.lastDropLog[reason] = now
	r.logger("webhook delivery dropped: " + reason)
}

func readOwnerOnlyWebhookSecret(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("webhook secret file is required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("cannot inspect webhook secret file")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("webhook secret file must be a regular owner-only file")
	}
	if info.Size() > 64<<10 {
		return "", errors.New("webhook secret file is too large")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("cannot read webhook secret file")
	}
	secret := strings.TrimSpace(string(raw))
	if secret == "" {
		return "", errors.New("webhook secret file is empty")
	}
	return secret, nil
}

func ValidateWebhookListen(address string, allowExternal bool) error {
	host, _, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil {
		return errors.New("webhook listen address must be host:port")
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return nil
	}
	if !allowExternal {
		return errors.New("non-loopback webhook listen requires allow_external acknowledgement")
	}
	return nil
}
