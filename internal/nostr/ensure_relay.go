package nostr

import (
	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/relaypolicy"
)

// ensureRelay is the one place this package opens a relay connection. A
// well-known public relay is refused before the pool is asked.
func ensureRelay(pool *gonostr.Pool, relayURL string) (*gonostr.Relay, error) {
	if err := relaypolicy.Check(relayURL); err != nil {
		return nil, err
	}
	return pool.EnsureRelay(relayURL)
}
