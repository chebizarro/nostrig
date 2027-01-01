// Package relaypolicy says which relays Manifest may contact.
//
// The fleet talks to its own relays. Configuration, flags and events written
// by others name whatever relays their authors like; the well-known public
// ones are never contacted, whoever lists them.
package relaypolicy

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	gonostr "fiatjaf.com/nostr"
)

// ErrPublicRelay is returned instead of a connection to a well-known public relay.
var ErrPublicRelay = errors.New("well-known public relay is never contacted")

// publicDomains are operators of open public relays. A relay on one of these
// domains, or on a subdomain of one, is refused.
var publicDomains = []string{
	"damus.io",
	"nos.lol",
	"primal.net",
	"nostr.wine",
	"nostr.band",
	"snort.social",
	"nostr.mom",
	"offchain.pub",
	"nostr.bg",
	"purplepag.es",
	"nostr.land",
	"current.fyi",
	"wellorder.net",
	"mostr.pub",
	"nostr.oxtr.dev",
	"bitcoiner.social",
	"nostr.info",
	"nostrplebs.com",
}

// Public reports whether relayURL is served by a well-known public relay operator.
func Public(relayURL string) bool {
	parsed, err := url.Parse(gonostr.NormalizeURL(relayURL))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	for _, domain := range publicDomains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// Allowed returns relayURLs without the well-known public relays, in order.
func Allowed(relayURLs []string) []string {
	out := make([]string, 0, len(relayURLs))
	for _, relayURL := range relayURLs {
		if !Public(relayURL) {
			out = append(out, relayURL)
		}
	}
	return out
}

// Check returns ErrPublicRelay for a well-known public relay.
func Check(relayURL string) error {
	if Public(relayURL) {
		return fmt.Errorf("%w: %s", ErrPublicRelay, relayURL)
	}
	return nil
}
