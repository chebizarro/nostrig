package blossom

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

	auth, err := readAuthorization(request)

	if auth != nil {
		t.Fatalf("authorization = %+v, want nil", auth)
	}
	if err == nil || err.Error() != "invalid \"expiration\" tag" {
		t.Fatalf("error = %v, want %q", err, "invalid \"expiration\" tag")
	}
}
