package nostr

import (
	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/relaypolicy"
)

// ensureRelay is the one place this package opens a relay connection. A
// refused relay is turned away before the pool is asked.
func ensureRelay(pool *gonostr.Pool, relayURL string) (*gonostr.Relay, error) {
	if err := relaypolicy.Check(relayURL); err != nil {
		return nil, err
	}
	return pool.EnsureRelay(relayURL)
}
