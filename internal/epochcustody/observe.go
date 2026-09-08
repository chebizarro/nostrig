package epochcustody

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// WrapFetcher is the relay read custody needs. *nostr.Client satisfies it.
type WrapFetcher interface {
	Fetch(ctx context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error)
}

// AdoptedEpoch names one key this observation took into custody. It carries no
// material, which is what makes it safe to render.
type AdoptedEpoch struct {
	Team            string `json:"team"`
	Epoch           uint64 `json:"epoch"`
	RotationEventID string `json:"rotation_event_id"`
}

// ObserveResult is the redacted summary of one sync.
//
// Every field is a count or a public coordinate. There is deliberately no
// field that could carry a key, a ciphertext, or a relay error containing one.
type ObserveResult struct {
	// Examined is how many gift wraps addressed to this key were fetched.
	Examined int `json:"examined"`
	// Adopted is how many epoch keys were newly sealed into custody.
	Adopted int `json:"adopted"`
	// Ignored is how many wraps were not epoch-key deliveries at all. Gift wrap
	// is a shared envelope -- notification delivery uses it too -- so a wrap
	// this workspace cannot interpret as a distribution is ordinary traffic
	// rather than a failure.
	Ignored int `json:"ignored"`
	// Unusable is how many wraps were addressed here, looked like epoch
	// deliveries, and still could not be adopted. The commonest cause by far is
	// expiry: see the note on Observe.
	Unusable int            `json:"unusable"`
	Epochs   []AdoptedEpoch `json:"epochs"`
}

// Observe fetches the gift wraps addressed to this workspace's key, unwraps the
// epoch-key deliveries among them, and takes each into custody.
//
// It is the missing half of the distribution machinery. TeamKeyDistributor had
// two production callers before this; TeamKeyReceiver had none, so a key could
// be sent and never received by anything but a test.
//
// A LIMITATION THAT IS NOT THIS FUNCTION'S TO FIX, stated here because it
// decides when a sync must be run: an epoch delivery carries NotAfter, and
// the rotation command sets it to 24 hours after the rotation (anchored to
// protocol.MaxTeamKeyDistributionLifetimeSeconds). TeamKeyReceiver refuses
// an expired delivery. A member whose CLI does not sync within that window
// therefore cannot obtain that epoch's key from the relay at all, and must
// wait for the next rotation. That window is a property of the rotation
// command, not of custody, and widening it is a separate change with its
// own argument to make; custody's job is to make the key durable once
// obtained, which is exactly why adopting into a local store matters rather
// than re-fetching on demand.
func Observe(ctx context.Context, fetcher WrapFetcher, relays []string, custodian *Custodian, now time.Time) (ObserveResult, error) {
	result := ObserveResult{}
	if fetcher == nil {
		return result, fmt.Errorf("%w: epoch sync requires a relay client", ErrIntegrity)
	}
	if custodian == nil {
		return result, fmt.Errorf("%w: epoch sync requires custody", ErrIntegrity)
	}
	if len(relays) == 0 {
		return result, fmt.Errorf("%w: epoch sync requires at least one relay", ErrIntegrity)
	}
	decryptor, ok := custodian.sealer.(nip34.NIP44Decryptor)
	if !ok {
		return result, fmt.Errorf("%w: configured signer does not support NIP-44 decryption", ErrIntegrity)
	}
	receiver, err := nip34.NewTeamKeyReceiver(decryptor)
	if err != nil {
		return result, err
	}
	self, err := custodian.sealer.GetPublicKey(ctx)
	if err != nil {
		return result, err
	}

	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindGiftWrap)},
		Tags:  gonostr.TagMap{protocol.TagPubKey: []string{self.Hex()}},
	}
	wraps, err := fetcher.Fetch(ctx, relays, filter)
	if err != nil {
		return result, fmt.Errorf("fetch epoch deliveries: %w", err)
	}

	seen := map[string]struct{}{}
	for _, wrap := range wraps {
		if wrap == nil {
			continue
		}
		result.Examined++
		received, err := receiver.Receive(ctx, wrap, now)
		if err != nil {
			// Two different facts share this branch and are separated by the
			// counts, not by the error: a wrap that is not an epoch delivery is
			// ordinary traffic, and one that is but did not open is a real
			// miss. Neither error is propagated, because a single unreadable
			// wrap must not abort a sync that can still adopt the rest.
			if isForeignEnvelope(err) {
				result.Ignored++
			} else {
				result.Unusable++
			}
			continue
		}
		if received.Duplicate {
			continue
		}
		identity := recordIdentity(received.Team, received.Epoch, received.Recipient)
		if _, done := seen[identity]; done {
			continue
		}
		seen[identity] = struct{}{}
		if _, err := custodian.Adopt(ctx, received); err != nil {
			result.Unusable++
			continue
		}
		result.Adopted++
		result.Epochs = append(result.Epochs, AdoptedEpoch{
			Team: received.Team, Epoch: received.Epoch, RotationEventID: received.Rotation,
		})
	}
	sort.Slice(result.Epochs, func(i, j int) bool {
		if result.Epochs[i].Team != result.Epochs[j].Team {
			return result.Epochs[i].Team < result.Epochs[j].Team
		}
		return result.Epochs[i].Epoch < result.Epochs[j].Epoch
	})
	return result, nil
}

// isForeignEnvelope reports whether a wrap simply was not an epoch-key
// delivery.
//
// The receiver returns one wrapped error per rejection reason, and the two that
// mean "this envelope is somebody else's kind of message" are the failure to
// unwrap at all -- a wrap sealed to a different key that a relay served anyway
// -- and a payload that decodes to some other security operation. Everything
// else is a delivery meant for this workspace that did not work, which is
// worth counting separately so a sync that adopts nothing can say whether it
// saw nothing or failed at everything.
func isForeignEnvelope(err error) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	for _, foreign := range []string{
		"unwrap epoch delivery",
		"validate epoch delivery",
		"decode epoch delivery",
		"is not a key distribution",
		"addressed to another recipient",
	} {
		if strings.Contains(message, foreign) {
			return true
		}
	}
	return false
}
