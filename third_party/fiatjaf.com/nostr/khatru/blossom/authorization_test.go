package blossom

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"fiatjaf.com/nostr"
)

func TestReadAuthorizationRejectsMalformedExpirationTag(t *testing.T) {
	event := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      24242,
		Content:   "malformed expiration test",
		Tags:      nostr.Tags{{"expiration"}},
	}
	var privateKey [32]byte
	privateKey[31] = 3
	if err := event.Sign(privateKey); err != nil {
		t.Fatalf("sign authorization event: %v", err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal authorization event: %v", err)
	}
	request := httptest.NewRequest(http.MethodPut, "/upload", nil)
	request.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(encoded))

	server := BlossomServer{}
	auth, err := server.readAuthorization(request)

	if auth != nil {
		t.Fatalf("authorization = %+v, want nil", auth)
	}
	if err == nil || err.Error() != "invalid \"expiration\" tag" {
		t.Fatalf("error = %v, want %q", err, "invalid \"expiration\" tag")
	}
}

func TestReadAuthorizationRejectsNonNumericExpirationTag(t *testing.T) {
	event := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      24242,
		Content:   "non-numeric expiration test",
		Tags:      nostr.Tags{{"expiration", "not-a-number"}},
	}
	var privateKey [32]byte
	privateKey[31] = 4
	if err := event.Sign(privateKey); err != nil {
		t.Fatalf("sign authorization event: %v", err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal authorization event: %v", err)
	}
	request := httptest.NewRequest(http.MethodPut, "/upload", nil)
	request.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(encoded))

	server := BlossomServer{}
	auth, err := server.readAuthorization(request)

	if auth != nil {
		t.Fatalf("authorization = %+v, want nil", auth)
	}
	if err == nil || err.Error() != "invalid \"expiration\" tag value" {
		t.Fatalf("error = %v, want %q", err, "invalid \"expiration\" tag value")
	}
}

func TestReadAuthorizationRejectsFarFutureEvent(t *testing.T) {
	event := nostr.Event{
		CreatedAt: nostr.Now() + nostr.Timestamp(maxAuthLifetimeSeconds) + 1,
		Kind:      24242,
		Content:   "far-future event",
		Tags: nostr.Tags{
			{"expiration", strconv.FormatInt(int64(nostr.Now())+600, 10)},
		},
	}
	var privateKey [32]byte
	privateKey[31] = 5
	if err := event.Sign(privateKey); err != nil {
		t.Fatalf("sign authorization event: %v", err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal authorization event: %v", err)
	}
	request := httptest.NewRequest(http.MethodPut, "/upload", nil)
	request.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(encoded))

	server := BlossomServer{}
	auth, err := server.readAuthorization(request)

	if auth != nil {
		t.Fatalf("authorization = %+v, want nil", auth)
	}
	if err == nil || err.Error() != "event created too far in the future" {
		t.Fatalf("error = %v, want %q", err, "event created too far in the future")
	}
}

func TestReadAuthorizationRejectsFarPastEvent(t *testing.T) {
	event := nostr.Event{
		CreatedAt: nostr.Now() - nostr.Timestamp(maxAuthLifetimeSeconds) - 1,
		Kind:      24242,
		Content:   "far-past event",
		Tags: nostr.Tags{
			{"expiration", strconv.FormatInt(int64(nostr.Now())+60, 10)},
		},
	}
	var privateKey [32]byte
	privateKey[31] = 6
	if err := event.Sign(privateKey); err != nil {
		t.Fatalf("sign authorization event: %v", err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal authorization event: %v", err)
	}
	request := httptest.NewRequest(http.MethodPut, "/upload", nil)
	request.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(encoded))

	server := BlossomServer{}
	auth, err := server.readAuthorization(request)

	if auth != nil {
		t.Fatalf("authorization = %+v, want nil", auth)
	}
	if err == nil || err.Error() != "event created too far in the past" {
		t.Fatalf("error = %v, want %q", err, "event created too far in the past")
	}
}

func TestReadAuthorizationRejectsReplay(t *testing.T) {
	event := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      24242,
		Content:   "replay test",
		Tags: nostr.Tags{
			{"expiration", strconv.FormatInt(int64(nostr.Now())+60, 10)},
		},
	}
	var privateKey [32]byte
	privateKey[31] = 7
	if err := event.Sign(privateKey); err != nil {
		t.Fatalf("sign authorization event: %v", err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal authorization event: %v", err)
	}

	server := BlossomServer{ReplayCache: NewReplayCache()}

	// first request must succeed
	request1 := httptest.NewRequest(http.MethodPut, "/upload", nil)
	request1.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(encoded))
	auth, err := server.readAuthorization(request1)
	if auth == nil || err != nil {
		t.Fatalf("first request: auth = %+v, err = %v, want success", auth, err)
	}

	// second request with same token must be rejected as replay
	request2 := httptest.NewRequest(http.MethodPut, "/upload", nil)
	request2.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(encoded))
	auth, err = server.readAuthorization(request2)
	if auth != nil {
		t.Fatalf("authorization = %+v, want nil", auth)
	}
	if err == nil || err.Error() != "duplicate event: replay detected" {
		t.Fatalf("error = %v, want %q", err, "duplicate event: replay detected")
	}
}

func TestReadAuthorizationPermitsWithoutReplayCache(t *testing.T) {
	event := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      24242,
		Content:   "no-replay-cache test",
		Tags: nostr.Tags{
			{"expiration", strconv.FormatInt(int64(nostr.Now())+60, 10)},
		},
	}
	var privateKey [32]byte
	privateKey[31] = 8
	if err := event.Sign(privateKey); err != nil {
		t.Fatalf("sign authorization event: %v", err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal authorization event: %v", err)
	}

	// server without replay cache must not reject
	server := BlossomServer{}
	request := httptest.NewRequest(http.MethodPut, "/upload", nil)
	request.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(encoded))
	auth, err := server.readAuthorization(request)
	if auth == nil || err != nil {
		t.Fatalf("auth = %+v, err = %v, want success", auth, err)
	}
}
