package boardclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"git.sharegap.net/cascadia/cascadia-go/board"
	"github.com/coder/websocket"
)

func TestClaimRequiresOKAndFreshVerifiedGrant(t *testing.T) {
	for _, tc := range []struct {
		name               string
		ok, after, success bool
	}{
		{"grant before OK", true, false, true},
		{"OK before grant", true, true, true},
		{"OK without grant", true, false, false},
		{"grant without OK", false, true, false},
		{"negative OK after grant", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker, issuer, forger := nostr.Generate(), nostr.Generate(), nostr.Generate()
			holder := nostr.GetPublicKey(worker)
			grantAuthor := nostr.GetPublicKey(issuer)
			ref := "30900:" + holder.Hex() + ":test"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow()
				ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
				defer cancel()
				read := func() nostr.Envelope {
					_, b, err := c.Read(ctx)
					if err != nil {
						t.Errorf("read: %v", err)
						return nil
					}
					v, err := nostr.ParseMessage(string(b))
					if err != nil {
						t.Errorf("parse: %v", err)
					}
					return v
				}
				send := func(e nostr.Envelope) {
					b, err := e.MarshalJSON()
					if err == nil {
						err = c.Write(ctx, websocket.MessageText, b)
					}
					if err != nil {
						t.Errorf("send: %v", err)
					}
				}
				req, ok := read().(*nostr.ReqEnvelope)
				if !ok {
					t.Error("expected REQ before claim")
					return
				}
				sub := req.SubscriptionID
				grant := func(sk nostr.SecretKey, grantee nostr.PubKey, stamp, expiry nostr.Timestamp) *nostr.EventEnvelope {
					e := nostr.Event{Kind: board.StateKind, CreatedAt: stamp, Tags: nostr.Tags{
						{"domain", "manifest"}, {"schema", board.GrantSchema}, {"d", ref}, {"a", ref},
						{"p", grantee.Hex()}, {"expiration", strconv.FormatInt(int64(expiry), 10)},
					}}
					if err := e.Sign(sk); err != nil {
						t.Errorf("sign test grant: %v", err)
					}
					return &nostr.EventEnvelope{SubscriptionID: &sub, Event: e}
				}
				stored := grant(issuer, holder, nostr.Now(), nostr.Now()+30)
				send(stored)
				end := nostr.EOSEEnvelope(sub)
				send(&end)
				claim, ok := read().(*nostr.EventEnvelope)
				if !ok || claim.Kind != board.ClaimKind {
					t.Error("expected claim EVENT")
					return
				}
				fresh := grant(issuer, holder, claim.CreatedAt+1, claim.CreatedAt+60)
				ack := &nostr.OKEnvelope{EventID: claim.ID, OK: tc.ok, Reason: "test relay"}
				if tc.success {
					if tc.after {
						send(ack)
						send(fresh)
					} else {
						send(fresh)
						send(ack)
					}
				} else if tc.ok {
					send(ack)
					send(stored) // previous snapshot ID, replayed after EOSE
					send(grant(forger, holder, claim.CreatedAt+2, claim.CreatedAt+60))
					send(grant(issuer, holder, claim.CreatedAt+2, claim.CreatedAt-1))
				} else {
					send(fresh)
					if !tc.after {
						send(ack)
					}
				}
				_ = c.Close(websocket.StatusNormalClosure, "script complete")
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			c, err := Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), func(_ context.Context, e *nostr.Event) error { return e.Sign(worker) })
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, g, ok, err := c.Claim(ctx, ref, grantAuthor, holder)
			if ok != tc.ok || (err == nil) != tc.success || (g.Kind != 0) != tc.success {
				t.Fatalf("OK=%v grant=%v err=%v; want OK=%v success=%v", ok, g.Kind != 0, err, tc.ok, tc.success)
			}
		})
	}
}

func TestQueryAuthenticatesAndWaitsForRelayEOSE(t *testing.T) {
	key := nostr.Generate()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		read := func() nostr.Envelope {
			_, b, err := c.Read(ctx)
			if err != nil {
				t.Errorf("read: %v", err)
				return nil
			}
			e, err := nostr.ParseMessage(string(b))
			if err != nil {
				t.Errorf("parse: %v", err)
			}
			return e
		}
		send := func(e nostr.Envelope) {
			b, err := e.MarshalJSON()
			if err == nil {
				err = c.Write(ctx, websocket.MessageText, b)
			}
			if err != nil {
				t.Errorf("write: %v", err)
			}
		}
		req, ok := read().(*nostr.ReqEnvelope)
		if !ok {
			t.Error("expected unauthenticated REQ")
			return
		}
		challenge := "board-auth-test"
		send(&nostr.AuthEnvelope{Challenge: &challenge})
		send(&nostr.ClosedEnvelope{SubscriptionID: req.SubscriptionID, Reason: "auth-required: login"})
		auth, ok := read().(*nostr.AuthEnvelope)
		if !ok || auth.Event.Kind != nostr.KindClientAuthentication || !auth.Event.CheckID() ||
			!auth.Event.VerifySignature() || auth.Event.PubKey != nostr.GetPublicKey(key) ||
			board.TagValue(auth.Event, "challenge") != challenge || board.TagValue(auth.Event, "relay") != "ws://"+r.Host {
			t.Error("expected a signed, challenge-bound AUTH event")
			return
		}
		send(&nostr.OKEnvelope{EventID: auth.Event.ID, OK: true})
		retry, ok := read().(*nostr.ReqEnvelope)
		if !ok || retry.SubscriptionID != req.SubscriptionID || len(retry.Filters) != 1 ||
			!nostr.FilterEqual(req.Filters[0], retry.Filters[0]) {
			t.Error("expected the same REQ after AUTH OK")
			return
		}
		end := nostr.EOSEEnvelope(retry.SubscriptionID)
		send(&end)
		if close, ok := read().(*nostr.CloseEnvelope); !ok || string(*close) != retry.SubscriptionID {
			t.Error("expected CLOSE after EOSE")
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), func(_ context.Context, e *nostr.Event) error { return e.Sign(key) })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	events, err := c.Query(ctx, []nostr.Filter{{Kinds: []nostr.Kind{board.StateKind}}})
	if err != nil || len(events) != 0 {
		t.Fatalf("query returned %d events, err=%v", len(events), err)
	}
}

// Follow keeps delivering after the stored events: the relay here sends one
// stored event, the end of stored events, then a new event, and only then
// closes the subscription.
func TestFollowDeliversStoredThenLiveEventsUntilTheRelayCloses(t *testing.T) {
	key := nostr.Generate()
	event := func(content string) nostr.Event {
		e := nostr.Event{Kind: board.StateKind, CreatedAt: nostr.Now(), Content: content}
		if err := e.Sign(key); err != nil {
			t.Fatal(err)
		}
		return e
	}
	old, fresh, foreign := event("stored"), event("live"), event("not asked for")
	foreign.Kind = nostr.KindTextNote
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Errorf("read: %v", err)
			return
		}
		parsed, err := nostr.ParseMessage(string(b))
		req, ok := parsed.(*nostr.ReqEnvelope)
		if err != nil || !ok {
			t.Errorf("expected REQ, got %v, %v", parsed, err)
			return
		}
		end := nostr.EOSEEnvelope(req.SubscriptionID)
		for _, env := range []nostr.Envelope{
			&nostr.EventEnvelope{SubscriptionID: &req.SubscriptionID, Event: old}, &end,
			&nostr.EventEnvelope{SubscriptionID: &req.SubscriptionID, Event: foreign},
			&nostr.EventEnvelope{SubscriptionID: &req.SubscriptionID, Event: fresh},
			&nostr.ClosedEnvelope{SubscriptionID: req.SubscriptionID, Reason: "error: shutting down"},
		} {
			data, err := env.MarshalJSON()
			if err == nil {
				err = c.Write(ctx, websocket.MessageText, data)
			}
			if err != nil {
				t.Errorf("write: %v", err)
			}
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), func(_ context.Context, e *nostr.Event) error { return e.Sign(key) })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var got []string
	err = c.Follow(ctx, nostr.Filter{Kinds: []nostr.Kind{board.StateKind}},
		func(e nostr.Event) error { got = append(got, e.Content); return nil },
		func() error { got = append(got, "<end of stored>"); return nil })
	if refusal, ok := err.(Rejection); !ok || refusal != "error: shutting down" {
		t.Fatalf("Follow = %v, want the relay's reason for closing", err)
	}
	if strings.Join(got, ",") != "stored,<end of stored>,live" {
		t.Fatalf("delivered %v", got)
	}
}
