package blossom

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/keyer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func testKeySigner(t *testing.T) gonostr.Signer {
	t.Helper()
	skBytes, err := gonostr.HexDecodeString("92996316beebf94171065a714cbf164d1f56d7ad9b35b329d9fc97535bf25352")
	if err != nil {
		t.Fatalf("decode test key: %v", err)
	}
	var sk [32]byte
	copy(sk[:], skBytes)
	return keyer.NewPlainKeySigner(sk)
}

func testEpochKey() manifestnostr.TeamEpochKey {
	return manifestnostr.NewTeamEpochKey([32]byte{1, 2, 3, 4, 5, 6, 7, 8})
}

func testAttachmentEnvelope(t *testing.T, plaintext []byte, marker byte) protocol.AttachmentEnvelopeV1 {
	t.Helper()
	owner := strings.Repeat(string(marker), 64)
	repository := "30617:" + owner + ":attachment-tests"
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(plaintext)
	return protocol.AttachmentEnvelopeV1{
		Schema: protocol.SchemaAttachmentEnvelopeV1, Repository: repository,
		ID: strings.Repeat("b", 64), Team: team, Epoch: 7,
		PlaintextDigest: hex.EncodeToString(digest[:]),
	}
}

func mockBlossomServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	blobs := map[string][]byte{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/upload") {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			digest := sha256.Sum256(body)
			sha := hex.EncodeToString(digest[:])
			blobs[sha] = append([]byte(nil), body...)

			response := map[string]interface{}{
				"url":      "http://" + r.Host + "/" + sha,
				"sha256":   sha,
				"size":     len(body),
				"type":     r.Header.Get("Content-Type"),
				"uploaded": 1234567890,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(response)
			return
		}

		blobPath := strings.TrimPrefix(r.URL.Path, "/")
		if data, ok := blobs[blobPath]; ok && r.Method == "GET" {
			w.Write(data)
			return
		}

		http.NotFound(w, r)
	}))

	return srv, srv.URL
}

func TestNewClientRejectsEmptyURL(t *testing.T) {
	_, err := NewClient("", testKeySigner(t))
	if err == nil {
		t.Fatal("expected error for empty server URL")
	}
}

func TestNewClientRejectsNilSigner(t *testing.T) {
	_, err := NewClient("https://blossom.example", nil)
	if err == nil {
		t.Fatal("expected error for nil signer")
	}
}

func TestNewClientRejectsUnparseableURL(t *testing.T) {
	_, err := NewClient("://invalid", testKeySigner(t))
	if err == nil {
		t.Fatal("expected error for unparseable URL")
	}
}

func TestSealedUploadProducesValidatorCompatibleReference(t *testing.T) {
	srv, serverURL := mockBlossomServer(t)
	defer srv.Close()

	client, err := NewClient(serverURL, testKeySigner(t))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	plaintext := []byte("hello from manifest sealed blossom transport")
	envelope := testAttachmentEnvelope(t, plaintext, 'a')
	reference, err := client.Upload(context.Background(), envelope, plaintext, testEpochKey())
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	// These are requireBlossom's load-bearing checks in taskmodel/model.go:
	// lowercase 64-byte hex and an HTTP(S) URL whose final segment is that hash.
	if len(reference.SHA256) != 64 || strings.ToLower(reference.SHA256) != reference.SHA256 {
		t.Fatalf("SHA256 %q must be 64 lowercase hex", reference.SHA256)
	}
	if _, err := hex.DecodeString(reference.SHA256); err != nil {
		t.Fatalf("SHA256 %q is not valid hex: %v", reference.SHA256, err)
	}
	u, err := url.Parse(reference.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || path.Base(u.Path) != reference.SHA256 {
		t.Fatalf("URL %q must be a valid HTTP(S) URL ending in its sha256", reference.URL)
	}
	if !strings.HasSuffix(reference.URL, reference.SHA256) {
		t.Fatalf("URL %q does not end in its sha256 %q", reference.URL, reference.SHA256)
	}
	if reference.SizeBytes == 0 {
		t.Fatal("padme-bucketed size should not be zero for non-empty ciphertext")
	}
	if reference.Envelope != envelope {
		t.Fatalf("reference envelope = %#v, want %#v", reference.Envelope, envelope)
	}
}

func TestUploadRefusesValidatorIncompatibleURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		digest := sha256.Sum256(body)
		sha := hex.EncodeToString(digest[:])
		json.NewEncoder(w).Encode(map[string]interface{}{
			"url": "http://" + r.Host + "/not-the-ciphertext-digest", "sha256": sha,
			"size": len(body), "type": "application/octet-stream", "uploaded": 1234567890,
		})
	}))
	defer srv.Close()
	client, err := NewClient(srv.URL, testKeySigner(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("validator incompatible URL")
	envelope := testAttachmentEnvelope(t, plaintext, 'a')
	if _, err := client.Upload(context.Background(), envelope, plaintext, testEpochKey()); err == nil {
		t.Fatal("Upload accepted a URL that requireBlossom would reject")
	}
}

func TestUploadRefusesPlaintextDigestMismatch(t *testing.T) {
	srv, serverURL := mockBlossomServer(t)
	defer srv.Close()
	client, err := NewClient(serverURL, testKeySigner(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("the bytes the author selected")
	envelope := testAttachmentEnvelope(t, plaintext, 'a')
	envelope.PlaintextDigest = strings.Repeat("0", 64)
	if _, err := client.Upload(context.Background(), envelope, plaintext, testEpochKey()); err == nil {
		t.Fatal("Upload accepted plaintext that did not match the envelope digest")
	}
}

func TestSealedDownloadRoundTrip(t *testing.T) {
	srv, serverURL := mockBlossomServer(t)
	defer srv.Close()
	client, err := NewClient(serverURL, testKeySigner(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte{0, 1, 2, 3, 0xff, 'm', 'a', 'n', 'i', 'f', 'e', 's', 't'}
	envelope := testAttachmentEnvelope(t, plaintext, 'a')
	reference, err := client.Upload(context.Background(), envelope, plaintext, testEpochKey())
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	downloaded, err := client.Download(context.Background(), reference, testEpochKey())
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if !bytes.Equal(downloaded, plaintext) {
		t.Fatalf("downloaded content mismatch: got %x, want %x", downloaded, plaintext)
	}
}

func TestDownloadRefusesWrongCiphertextReference(t *testing.T) {
	srv, serverURL := mockBlossomServer(t)
	defer srv.Close()
	client, err := NewClient(serverURL, testKeySigner(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("content for hash-mismatch test")
	envelope := testAttachmentEnvelope(t, plaintext, 'a')
	reference, err := client.Upload(context.Background(), envelope, plaintext, testEpochKey())
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	wrong := *reference
	wrong.SHA256 = strings.Repeat("0", 64)
	if wrong.SHA256 == reference.SHA256 {
		t.Fatal("test invariant: wrong hash must differ from real hash")
	}
	if _, err := client.Download(context.Background(), &wrong, testEpochKey()); err == nil {
		t.Fatal("Download accepted a reference to different ciphertext")
	}
}

func TestDownloadInvalidHex(t *testing.T) {
	srv, serverURL := mockBlossomServer(t)
	defer srv.Close()
	client, err := NewClient(serverURL, testKeySigner(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("invalid reference test")
	reference := &Reference{
		SHA256:   "not-a-valid-hex-hash",
		Envelope: testAttachmentEnvelope(t, plaintext, 'a'),
	}
	if _, err := client.Download(context.Background(), reference, testEpochKey()); !errors.Is(err, ErrAttachmentEnvelope) {
		t.Fatalf("invalid reference error = %v, want ErrAttachmentEnvelope", err)
	}
}

// TestAttachmentEnvelopeFiveAxisScratchAndRevert proves that every member of
// the AAD emulation is independently load-bearing. Each scratch starts from the
// valid reference and changes only one public field; the ciphertext address and
// therefore its NIP-44 ciphertext and MAC remain untouched. Reusing the original
// reference after each scratch is the explicit revert and must still open.
func TestAttachmentEnvelopeFiveAxisScratchAndRevert(t *testing.T) {
	srv, serverURL := mockBlossomServer(t)
	defer srv.Close()
	client, err := NewClient(serverURL, testKeySigner(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("the provenance-bound attachment")
	envelope := testAttachmentEnvelope(t, plaintext, 'a')
	reference, err := client.Upload(context.Background(), envelope, plaintext, testEpochKey())
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	other := testAttachmentEnvelope(t, plaintext, 'c')

	axes := []struct {
		name    string
		scratch func(*protocol.AttachmentEnvelopeV1)
	}{
		{name: "repository", scratch: func(e *protocol.AttachmentEnvelopeV1) { e.Repository = other.Repository }},
		{name: "id", scratch: func(e *protocol.AttachmentEnvelopeV1) { e.ID = strings.Repeat("c", 64) }},
		{name: "team", scratch: func(e *protocol.AttachmentEnvelopeV1) { e.Team = other.Team }},
		{name: "epoch", scratch: func(e *protocol.AttachmentEnvelopeV1) { e.Epoch++ }},
		{name: "plaintext_digest", scratch: func(e *protocol.AttachmentEnvelopeV1) { e.PlaintextDigest = strings.Repeat("d", 64) }},
	}
	for _, axis := range axes {
		t.Run(axis.name, func(t *testing.T) {
			scratched := *reference
			axis.scratch(&scratched.Envelope)
			if scratched.SHA256 != reference.SHA256 {
				t.Fatal("scratch changed the ciphertext address")
			}
			if _, err := client.Download(context.Background(), &scratched, testEpochKey()); !errors.Is(err, ErrAttachmentEnvelope) {
				t.Fatalf("%s scratch error = %v, want ErrAttachmentEnvelope", axis.name, err)
			}

			reverted, err := client.Download(context.Background(), reference, testEpochKey())
			if err != nil {
				t.Fatalf("%s revert did not open: %v", axis.name, err)
			}
			if !bytes.Equal(reverted, plaintext) {
				t.Fatalf("%s revert plaintext = %q, want %q", axis.name, reverted, plaintext)
			}
		})
	}
}

func TestDownloadRefusesWrongEpochKey(t *testing.T) {
	srv, serverURL := mockBlossomServer(t)
	defer srv.Close()
	client, err := NewClient(serverURL, testKeySigner(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("wrong-key test")
	envelope := testAttachmentEnvelope(t, plaintext, 'a')
	reference, err := client.Upload(context.Background(), envelope, plaintext, testEpochKey())
	if err != nil {
		t.Fatal(err)
	}
	wrongKey := manifestnostr.NewTeamEpochKey([32]byte{9, 9, 9})
	if _, err := client.Download(context.Background(), reference, wrongKey); !errors.Is(err, ErrAttachmentEnvelope) {
		t.Fatalf("wrong epoch-key error = %v, want ErrAttachmentEnvelope", err)
	}
}