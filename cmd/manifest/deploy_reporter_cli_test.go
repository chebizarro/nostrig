package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"git.sharegap.net/cascadia/cascadia-go/board"
	"github.com/chebizarro/nostrig/internal/boardclient"
	"github.com/chebizarro/nostrig/internal/deployreport"
	"github.com/coder/websocket"
)

// The whole path against the real board relay: the reporter authenticates to
// Bahia's relay with its own key, hears a failed run among good ones, and the
// task it files is one the board offers to the ops role. Bahia's relay is a
// scripted stand-in that refuses the read until the reader has authenticated,
// as the production relay does, and closes the subscription when it has sent
// everything, which ends the command.
func TestDeployReporterFilesAnOpsTaskOnTheRealBoard(t *testing.T) {
	owner, grant, reporter, bahia := nostr.Generate(), nostr.Generate(), nostr.Generate(), nostr.Generate()
	ctx, boardURL := startBoardRelay(t, owner, grant, map[string][]nostr.SecretKey{"clerk": {reporter}, "ops": {owner}})

	const failed = "01a2c895-bb86-7815-a0c6-93deb16be8ea"
	record := func(run, status string) nostr.Event {
		e := nostr.Event{Kind: board.StateKind, CreatedAt: nostr.Now(), Tags: nostr.Tags{
			{"d", "deployment:run:" + run}, {"t", "deployment-run"}, {"run", run}, {"status", status}, {"unit", "bahia-relay"},
		}, Content: `{"deployment_unit_key":"bahia-relay","exit_code":1}`}
		if err := e.Sign(bahia); err != nil {
			t.Fatal(err)
		}
		return e
	}
	bahiaRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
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
		send := func(envelopes ...nostr.Envelope) {
			for _, e := range envelopes {
				b, err := e.MarshalJSON()
				if err == nil {
					err = c.Write(ctx, websocket.MessageText, b)
				}
				if err != nil {
					t.Errorf("write: %v", err)
				}
			}
		}
		req, ok := read().(*nostr.ReqEnvelope)
		if !ok {
			t.Error("expected a REQ")
			return
		}
		challenge := "bahia-relay-test"
		send(&nostr.AuthEnvelope{Challenge: &challenge},
			&nostr.ClosedEnvelope{SubscriptionID: req.SubscriptionID, Reason: "auth-required: this relay requires NIP-42 authentication to read fleet state"})
		auth, ok := read().(*nostr.AuthEnvelope)
		if !ok || !auth.Event.CheckID() || !auth.Event.VerifySignature() || auth.Event.PubKey != nostr.GetPublicKey(reporter) ||
			board.TagValue(auth.Event, "challenge") != challenge {
			t.Error("expected the reporter to authenticate with its own key")
			return
		}
		send(&nostr.OKEnvelope{EventID: auth.Event.ID, OK: true})
		again, ok := read().(*nostr.ReqEnvelope)
		if !ok || len(again.Filters) != 1 || !slices.Equal(again.Filters[0].Authors, []nostr.PubKey{nostr.GetPublicKey(bahia)}) ||
			!slices.Equal(again.Filters[0].Tags["t"], []string{"deployment-run"}) {
			t.Errorf("expected the REQ again, for Bahia's deployment runs; got %v", again)
			return
		}
		end := nostr.EOSEEnvelope(again.SubscriptionID)
		event := func(e nostr.Event) nostr.Envelope {
			return &nostr.EventEnvelope{SubscriptionID: &again.SubscriptionID, Event: e}
		}
		send(&end, event(record("01a2c6c8-40af-71b8-884e-ef586b00d67a", "succeeded")), event(record(failed, "failed")),
			&nostr.ClosedEnvelope{SubscriptionID: again.SubscriptionID, Reason: "error: relay is shutting down"})
	}))
	defer bahiaRelay.Close()

	t.Setenv("NOSTR_PRIVATE_KEY", reporter.Hex())
	checkpoint := filepath.Join(t.TempDir(), "position")
	cmd := newRootCmd()
	var log bytes.Buffer
	cmd.SetOut(&log)
	cmd.SetErr(&log)
	cmd.SetArgs([]string{"deploy-reporter", "--source-relay", "ws" + strings.TrimPrefix(bahiaRelay.URL, "http"),
		"--deployer", nostr.GetPublicKey(bahia).Hex(), "--checkpoint", checkpoint})
	started := nostr.Now()
	err := cmd.ExecuteContext(ctx)
	if err == nil || !strings.Contains(err.Error(), "relay is shutting down") {
		t.Fatalf("the command ended with %v, want the relay's reason for closing\n%s", err, log.String())
	}

	want, _ := deployreport.TaskID(failed)
	ref := "30900:" + nostr.GetPublicKey(reporter).Hex() + ":" + want
	reader, err := boardclient.Dial(ctx, boardURL, func(_ context.Context, e *nostr.Event) error { return e.Sign(owner) })
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	events, err := reader.Query(ctx, []nostr.Filter{{Kinds: []nostr.Kind{board.StateKind, board.ListKind}}})
	if err != nil {
		t.Fatal(err)
	}
	state := board.Project(events, nostr.GetPublicKey(owner), nostr.GetPublicKey(grant), nostr.Now())
	if !slices.Equal(state.Ready["ops"], []string{ref}) {
		t.Fatalf("the board offers ops %v, want the one task %s\n%s", state.Ready["ops"], ref, log.String())
	}
	if task := state.Tasks[ref]; !strings.HasPrefix(task.Content, "Deploy failed: bahia-relay (run 01a2c895)") {
		t.Fatalf("task text = %q", task.Content)
	}
	position, err := os.ReadFile(checkpoint)
	if at, parseErr := strconv.ParseInt(strings.TrimSpace(string(position)), 10, 64); err != nil || parseErr != nil || at < int64(started) {
		t.Fatalf("checkpoint = %q (%v, %v), want a time from this run on", position, err, parseErr)
	}
}
