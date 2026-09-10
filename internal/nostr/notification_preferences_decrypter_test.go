package nostr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

func remoteCoordinatorStubServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestNewRemoteCoordinatorDecrypterValidatesTransportURL(t *testing.T) {
	var coordinator gonostr.SecretKey
	coordinator[31] = 72
	pubkey := coordinator.Public().Hex()
	for name, transportURL := range map[string]string{
		"empty":     "",
		"relative":  "/decrypt",
		"ftp":       "ftp://example.com/decrypt",
		"no-scheme": "example.com/decrypt",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewRemoteCoordinatorDecrypter(transportURL, pubkey); err == nil {
				t.Fatalf("transport URL %q was accepted", transportURL)
			}
		})
	}
	if _, err := NewRemoteCoordinatorDecrypter("https://example.com", ""); err == nil {
		t.Fatal("empty pubkey was accepted")
	}
	if _, err := NewRemoteCoordinatorDecrypter("https://example.com", strings.ToUpper(pubkey)); err == nil {
		t.Fatal("uppercase pubkey was accepted")
	}
}

func TestRemoteCoordinatorDecrypterRoundTrip(t *testing.T) {
	var coordinator gonostr.SecretKey
	coordinator[31] = 72
	server := remoteCoordinatorStubServer(t, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/decrypt" || request.Method != http.MethodPost {
			http.Error(writer, "bad request", http.StatusBadRequest)
			return
		}
		var body remoteDecryptRequest
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"plaintext":"` + body.Ciphertext + `"}`))
	})
	decrypter, err := NewRemoteCoordinatorDecrypter(server.URL, coordinator.Public().Hex())
	if err != nil {
		t.Fatal(err)
	}
	got, err := decrypter.Decrypt(context.Background(), "ciphertext-value", coordinator.Public())
	if err != nil {
		t.Fatal(err)
	}
	if got != "ciphertext-value" {
		t.Fatalf("plaintext = %q, want %q", got, "ciphertext-value")
	}
	advertised, err := decrypter.CoordinatorPubkey()
	if err != nil {
		t.Fatal(err)
	}
	if advertised.Hex() != coordinator.Public().Hex() {
		t.Fatalf("CoordinatorPubkey = %s, want %s", advertised.Hex(), coordinator.Public().Hex())
	}
}

func TestRemoteCoordinatorDecrypterUnavailable(t *testing.T) {
	var coordinator gonostr.SecretKey
	coordinator[31] = 72
	server := remoteCoordinatorStubServer(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`{"plaintext":"ok"}`))
	})
	decrypter, err := NewRemoteCoordinatorDecrypter(server.URL, coordinator.Public().Hex())
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	if _, err := decrypter.Decrypt(context.Background(), "ciphertext", coordinator.Public()); err == nil {
		t.Fatal("unavailable remote decrypter returned no error")
	}
}

func TestRemoteCoordinatorDecrypterRefuses(t *testing.T) {
	var coordinator gonostr.SecretKey
	coordinator[31] = 72
	server := remoteCoordinatorStubServer(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusForbidden)
		_, _ = writer.Write([]byte(`{"error":"policy pin mismatch"}`))
	})
	decrypter, err := NewRemoteCoordinatorDecrypter(server.URL, coordinator.Public().Hex())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decrypter.Decrypt(context.Background(), "ciphertext", coordinator.Public()); err == nil {
		t.Fatal("refusing remote decrypter returned no error")
	}
}

func TestRemoteCoordinatorDecrypterTimeout(t *testing.T) {
	var coordinator gonostr.SecretKey
	coordinator[31] = 72
	server := remoteCoordinatorStubServer(t, func(writer http.ResponseWriter, request *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = writer.Write([]byte(`{"plaintext":"late"}`))
	})
	decrypter, err := NewRemoteCoordinatorDecrypter(server.URL, coordinator.Public().Hex())
	if err != nil {
		t.Fatal(err)
	}
	decrypter.client.Timeout = 20 * time.Millisecond
	if _, err := decrypter.Decrypt(context.Background(), "ciphertext", coordinator.Public()); err == nil {
		t.Fatal("timed-out remote decrypter returned no error")
	}
}
