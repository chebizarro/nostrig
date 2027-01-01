// Package relaypolicy says which relays Manifest may contact.
//
// Configuration, flags and events written by others name whatever relays
// their authors like. Most public relays are fine; the few that reject or
// rate-limit this fleet, need payment, or are gone are never contacted,
// whoever lists them.
package relaypolicy

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	gonostr "fiatjaf.com/nostr"
)

// ErrPublicRelay is returned instead of a connection to a refused relay.
var ErrPublicRelay = errors.New("relay is refused: it rejects or rate-limits this fleet, is paid, or is gone")

// publicDomains are relay operators this fleet does not use. A relay on one
// of these domains, or on a subdomain of one, is refused. Checked 2027-01-01.
var publicDomains = []string{
	// Reject or rate-limit this fleet's pushes.
	"damus.io",
	"nos.lol",
	// Writes need payment.
	"nostr.wine",
	"nostr.land",
	// Did not answer, or answered with nothing.
	"nostr.band",
	"nostr.mom",
	"nostr.bg",
	"current.fyi",
	"wellorder.net",
	"nostr.info",
}

// Public reports whether relayURL is served by a refused relay operator.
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

// Allowed returns relayURLs without the refused relays, in order.
func Allowed(relayURLs []string) []string {
	out := make([]string, 0, len(relayURLs))
	for _, relayURL := range relayURLs {
		if !Public(relayURL) {
			out = append(out, relayURL)
		}
	}
	return out
}

// Check returns ErrPublicRelay for a refused relay.
func Check(relayURL string) error {
	if Public(relayURL) {
		return fmt.Errorf("%w: %s", ErrPublicRelay, relayURL)
	}
	return nil
}
