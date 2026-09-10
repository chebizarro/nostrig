package nostr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"
)

// LocalCoordinatorDecrypter adapts a raw coordinator secret to Decrypter.
// Production workers should prefer an operator-owned remote implementation.
type LocalCoordinatorDecrypter struct {
	secret gonostr.SecretKey
}

// NewLocalCoordinatorDecrypter keeps the compatibility path explicit while
// preventing the wrapped secret from being serialized as public struct data.
func NewLocalCoordinatorDecrypter(secret gonostr.SecretKey) LocalCoordinatorDecrypter {
	return LocalCoordinatorDecrypter{secret: secret}
}

func (d LocalCoordinatorDecrypter) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("decrypt notification interests: context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	conversation, err := nip44.GenerateConversationKey(sender, d.secret)
	if err != nil {
		return "", fmt.Errorf("derive notification interest conversation key: %w", err)
	}
	return nip44.Decrypt(ciphertext, conversation)
}

func (d LocalCoordinatorDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) {
	return d.secret.Public(), nil
}

// remoteDecryptRequest is the POST body sent to the remote coordinator
// decrypter's /decrypt endpoint.
type remoteDecryptRequest struct {
	Ciphertext   string `json:"ciphertext"`
	SenderPubkey string `json:"sender_pubkey"`
}

// remoteDecryptResponse is the successful JSON envelope returned by the
// remote coordinator decrypter.
type remoteDecryptResponse struct {
	Plaintext string `json:"plaintext"`
}

// remoteDecryptError is the JSON error envelope the remote decrypter returns
// on any failure.
type remoteDecryptError struct {
	Error string `json:"error"`
}

// RemoteCoordinatorDecrypter forwards NIP-44 decrypt requests to an
// operator-owned service. The transport URL and the coordinator public key
// it is bound to are both pinned at construction time so the worker never
// negotiates an identity at runtime.
type RemoteCoordinatorDecrypter struct {
	transportURL      string
	coordinatorPubkey gonostr.PubKey
	client            *http.Client
}

// NewRemoteCoordinatorDecrypter pins the transport URL and the coordinator
// public key this capability is bound to. The URL must be an absolute
// https:// (or http:// for local development) address.
func NewRemoteCoordinatorDecrypter(transportURL string, coordinatorPubkey string) (*RemoteCoordinatorDecrypter, error) {
	transportURL = strings.TrimSpace(transportURL)
	if transportURL == "" {
		return nil, fmt.Errorf("remote coordinator decrypter requires a transport URL")
	}
	parsed, err := url.Parse(transportURL)
	if err != nil || !parsed.IsAbs() || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, fmt.Errorf("remote coordinator decrypter requires an absolute http(s) transport URL, got %q", transportURL)
	}
	coordinatorPubkey = strings.TrimSpace(coordinatorPubkey)
	if len(coordinatorPubkey) != 64 || coordinatorPubkey != strings.ToLower(coordinatorPubkey) {
		return nil, fmt.Errorf("remote coordinator decrypter requires a lowercase 64-hex pubkey, got %q", coordinatorPubkey)
	}
	pk, err := gonostr.PubKeyFromHex(coordinatorPubkey)
	if err != nil {
		return nil, fmt.Errorf("remote coordinator decrypter pubkey: %w", err)
	}
	return &RemoteCoordinatorDecrypter{
		transportURL:      transportURL,
		coordinatorPubkey: pk,
		client:            &http.Client{Timeout: 15 * time.Second},
	}, nil
}

func (d *RemoteCoordinatorDecrypter) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	if d == nil {
		return "", fmt.Errorf("remote coordinator decrypter is nil")
	}
	if ctx == nil {
		return "", fmt.Errorf("decrypt notification interests: context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	body := remoteDecryptRequest{
		Ciphertext:   ciphertext,
		SenderPubkey: sender.Hex(),
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("marshal remote decrypt request: %w", err)
	}
	endpoint := strings.TrimRight(d.transportURL, "/") + "/decrypt"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("build remote decrypt request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("remote coordinator decrypt: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read remote decrypt response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var errEnvelope remoteDecryptError
		if json.Unmarshal(respBody, &errEnvelope) == nil && errEnvelope.Error != "" {
			return "", fmt.Errorf("remote coordinator refused decrypt (status %d): %s", resp.StatusCode, errEnvelope.Error)
		}
		return "", fmt.Errorf("remote coordinator refused decrypt (status %d)", resp.StatusCode)
	}
	var envelope remoteDecryptResponse
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return "", fmt.Errorf("decode remote decrypt response: %w", err)
	}
	if strings.TrimSpace(envelope.Plaintext) == "" {
		return "", fmt.Errorf("remote coordinator returned empty plaintext")
	}
	return envelope.Plaintext, nil
}

func (d *RemoteCoordinatorDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) {
	if d == nil {
		return gonostr.PubKey{}, fmt.Errorf("remote coordinator decrypter is nil")
	}
	return d.coordinatorPubkey, nil
}
