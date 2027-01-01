// Package boardclient implements the single-relay NIP-01/NIP-42 board session.
package boardclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"fiatjaf.com/nostr"
	"git.sharegap.net/cascadia/cascadia-go/board"
	"github.com/coder/websocket"
)

type Sign func(context.Context, *nostr.Event) error

type Incomplete struct{ Err error }

func (e Incomplete) Error() string { return e.Err.Error() }
func (e Incomplete) Unwrap() error { return e.Err }

// ClaimLost means a fresh verified grant named another key.
type ClaimLost struct{}

func (ClaimLost) Error() string { return "board granted the task to another claimant" }

type Rejection string

func (r Rejection) Error() string { return string(r) }

type Client struct {
	conn        *websocket.Conn
	url         string
	sign        Sign
	authID      nostr.ID
	authPending bool
	sequence    int
}

func Dial(ctx context.Context, url string, sign Sign) (*Client, error) {
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(1 << 20)
	return &Client{conn: conn, url: url, sign: sign}, nil
}

func (c *Client) Close() { _ = c.conn.CloseNow() }

func (c *Client) send(ctx context.Context, env nostr.Envelope) error {
	data, err := env.MarshalJSON()
	if err != nil {
		return err
	}
	return c.conn.Write(ctx, websocket.MessageText, data)
}

// exchange retries only an explicitly auth-required operation, after AUTH OK.
// The same signed event and ID are reused; transport failures never replay writes.
func (c *Client) exchange(ctx context.Context, request nostr.Envelope, receive func(nostr.Envelope) (done bool, err error)) error {
	if err := c.send(ctx, request); err != nil {
		return err
	}
	retry, retried := false, false
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			return err
		}
		if !json.Valid(data) {
			return fmt.Errorf("invalid JSON from board relay")
		}
		env, err := nostr.ParseMessage(string(data))
		if err != nil {
			return err
		}
		switch m := env.(type) {
		case *nostr.AuthEnvelope:
			if m.Challenge == nil || *m.Challenge == "" {
				return fmt.Errorf("invalid relay AUTH challenge")
			}
			ev := nostr.Event{Kind: nostr.KindClientAuthentication, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"relay", c.url}, {"challenge", *m.Challenge}}}
			if err := c.sign(ctx, &ev); err != nil {
				return err
			}
			c.authID, c.authPending = ev.ID, true
			if err := c.send(ctx, &nostr.AuthEnvelope{Event: ev}); err != nil {
				return err
			}
			continue
		case *nostr.OKEnvelope:
			if m.EventID == c.authID && c.authPending {
				c.authPending = false
				if !m.OK {
					return Rejection(m.Reason)
				}
				if retry {
					retry = false
					if err := c.send(ctx, request); err != nil {
						return err
					}
				}
				continue
			}
		}
		done, err := receive(env)
		if refused, ok := err.(Rejection); ok && strings.HasPrefix(string(refused), "auth-required:") && !retried && c.authID != (nostr.ID{}) {
			retried = true
			if c.authPending {
				retry = true
			} else if err := c.send(ctx, request); err != nil {
				return err
			}
			continue
		}
		if done || err != nil {
			return err
		}
	}
}

// stream opens a subscription and hands each verified matching event to event.
// It ends when event fails, the relay closes the subscription, or the relay
// reports the end of stored events and atEOSE says to stop there.
func (c *Client) stream(ctx context.Context, filter nostr.Filter, atEOSE bool, event func(nostr.Event) error, stored func() error) (string, error) {
	c.sequence++
	id := fmt.Sprintf("board-%d", c.sequence)
	err := c.exchange(ctx, &nostr.ReqEnvelope{SubscriptionID: id, Filters: []nostr.Filter{filter}}, func(env nostr.Envelope) (bool, error) {
		switch m := env.(type) {
		case *nostr.EventEnvelope:
			if m.SubscriptionID != nil && *m.SubscriptionID == id &&
				filter.Matches(m.Event) && m.CheckID() && m.VerifySignature() {
				return false, event(m.Event)
			}
		case *nostr.EOSEEnvelope:
			if string(*m) == id {
				return atEOSE, stored()
			}
		case *nostr.ClosedEnvelope:
			if m.SubscriptionID == id {
				return true, Rejection(m.Reason)
			}
		}
		return false, nil
	})
	return id, err
}

func (c *Client) subscribe(ctx context.Context, filter nostr.Filter) (string, []nostr.Event, error) {
	events := []nostr.Event{}
	seen := map[nostr.ID]bool{}
	id, err := c.stream(ctx, filter, true, func(e nostr.Event) error {
		if !seen[e.ID] {
			events = append(events, e)
			seen[e.ID] = true
		}
		return nil
	}, func() error { return nil })
	return id, events, err
}

// Follow hands handle every event matching filter: the stored ones, then
// stored is called once, then each new one as the relay sends it. It returns
// only with the reason it stopped: ctx ended, the connection or the
// subscription was closed, or handle or stored failed. A relay keeps no
// position for a reader, so the caller resumes with a filter that starts where
// it left off; stored events come in no promised order, so a position is safe
// to record only from stored on.
func (c *Client) Follow(ctx context.Context, filter nostr.Filter, handle func(nostr.Event) error, stored func() error) error {
	_, err := c.stream(ctx, filter, false, handle, stored)
	return err
}

func (c *Client) Query(ctx context.Context, filters []nostr.Filter) ([]nostr.Event, error) {
	// The relay and the vendored envelope codec support one filter per REQ.
	// Each filter must independently reach EOSE before projecting the result.
	var events []nostr.Event
	for _, filter := range filters {
		id, batch, err := c.subscribe(ctx, filter)
		if err != nil {
			return nil, err
		}
		events = append(events, batch...)
		close := nostr.CloseEnvelope(id)
		_ = c.send(ctx, &close)
	}
	return events, nil
}

func (c *Client) Publish(ctx context.Context, event nostr.Event) (bool, error) {
	return c.publish(ctx, event, "", nil)
}

func (c *Client) publish(ctx context.Context, event nostr.Event, subscription string, grant func(nostr.Event) bool) (bool, error) {
	acknowledged, granted := false, grant == nil
	err := c.exchange(ctx, &nostr.EventEnvelope{Event: event}, func(env nostr.Envelope) (bool, error) {
		switch m := env.(type) {
		case *nostr.OKEnvelope:
			if m.EventID == event.ID {
				if !m.OK {
					return true, Rejection(m.Reason)
				}
				acknowledged = true
			}
		case *nostr.EventEnvelope:
			if grant != nil && m.SubscriptionID != nil && *m.SubscriptionID == subscription {
				granted = grant(m.Event)
			}
		case *nostr.ClosedEnvelope:
			if subscription != "" && m.SubscriptionID == subscription {
				return true, fmt.Errorf("grant subscription closed: %s", m.Reason)
			}
		}
		return acknowledged && granted, nil
	})
	return acknowledged, err
}

func (c *Client) Claim(ctx context.Context, ref string, issuer, holder nostr.PubKey) (event, grant nostr.Event, acknowledged bool, err error) {
	id, history, err := c.subscribe(ctx, nostr.Filter{Kinds: []nostr.Kind{board.StateKind}, Authors: []nostr.PubKey{issuer}, Tags: nostr.TagMap{"d": {ref}}})
	if err != nil {
		return event, grant, false, Incomplete{fmt.Errorf("grant backfill: %w", err)}
	}
	seen := map[nostr.ID]bool{}
	for _, old := range history {
		seen[old.ID] = true
	}
	event, err = board.NewClaim(nostr.Now(), ref)
	if err != nil {
		return
	}
	if err = c.sign(ctx, &event); err != nil {
		return
	}
	var latest nostr.Event
	acknowledged, err = c.publish(ctx, event, id, func(e nostr.Event) bool {
		if !seen[e.ID] && e.CreatedAt >= event.CreatedAt && validGrant(e, ref, issuer) &&
			(latest.Kind == 0 || nostr.IsOlder(latest, e)) {
			latest = e
		}
		return latest.Kind != 0 && board.Expiration(latest) > nostr.Now()
	})
	if err == nil && board.Expiration(latest) <= nostr.Now() {
		err = fmt.Errorf("grant expired before claim completed")
	}
	if err == nil {
		if board.TagValue(latest, "p") != holder.Hex() {
			err = ClaimLost{}
		} else {
			grant = latest
		}
	}
	return
}

func validGrant(e nostr.Event, ref string, issuer nostr.PubKey) bool {
	_, err := nostr.PubKeyFromHex(board.TagValue(e, "p"))
	return err == nil && e.PubKey == issuer && board.IsGrant(e) && board.ValidAddressTags(e) &&
		board.TagValue(e, "a") == ref && board.TagValue(e, "d") == ref && e.CheckID() && e.VerifySignature()
}
