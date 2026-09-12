package blossom

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"fiatjaf.com/nostr"
	"github.com/mailru/easyjson"
)

const (
	maxAuthLifetimeSeconds = 5 * 60
)

type ReplayCache struct {
	mu    sync.Mutex
	cache map[string]nostr.Timestamp
}

func NewReplayCache() *ReplayCache {
	return &ReplayCache{
		cache: make(map[string]nostr.Timestamp),
	}
}

func (rc *ReplayCache) CheckAndRecord(id string) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	if _, exists := rc.cache[id]; exists {
		return false
	}
	rc.cache[id] = nostr.Now()
	return true
}

func (rc *ReplayCache) expire(olderThan nostr.Timestamp) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	for id, seen := range rc.cache {
		if seen < olderThan {
			delete(rc.cache, id)
		}
	}
}

func (bs BlossomServer) readAuthorization(r *http.Request) (*nostr.Event, error) {
	token := r.Header.Get("Authorization")
	if !strings.HasPrefix(token, "Nostr ") {
		return nil, nil
	}

	eventj, err := base64.StdEncoding.DecodeString(token[6:])
	if err != nil {
		return nil, fmt.Errorf("invalid base64 token")
	}
	var evt nostr.Event
	if err := easyjson.Unmarshal(eventj, &evt); err != nil {
		return nil, fmt.Errorf("broken event")
	}
	if evt.Kind != 24242 || !evt.CheckID() {
		return nil, fmt.Errorf("invalid event")
	}
	if !evt.VerifySignature() {
		return nil, fmt.Errorf("invalid signature")
	}

	expirationTag := evt.Tags.Find("expiration")
	if expirationTag == nil {
		return nil, fmt.Errorf("missing \"expiration\" tag")
	}
	if len(expirationTag) < 2 {
		return nil, fmt.Errorf("invalid \"expiration\" tag")
	}
	expiration, err := strconv.ParseInt(expirationTag[1], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid \"expiration\" tag value")
	}
	if nostr.Timestamp(expiration) < nostr.Now() {
		return nil, fmt.Errorf("event expired")
	}

	now := nostr.Now()
	maxAge := nostr.Timestamp(maxAuthLifetimeSeconds)
	if evt.CreatedAt < now-maxAge {
		return nil, fmt.Errorf("event created too far in the past")
	}
	if evt.CreatedAt > now+maxAge {
		return nil, fmt.Errorf("event created too far in the future")
	}

	if bs.ReplayCache != nil {
		if !bs.ReplayCache.CheckAndRecord(evt.ID.Hex()) {
			return nil, fmt.Errorf("duplicate event: replay detected")
		}
	}

	return &evt, nil
}
