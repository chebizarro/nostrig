package blossom

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"fiatjaf.com/nostr"
)

func TestHandleUploadVerifiesAuthorizationXTag(t *testing.T) {
	authorizedBody := []byte("authorized blossom upload")
	authorizedHash := sha256.Sum256(authorizedBody)
	authorizedHashHex := nostr.HexEncodeToString(authorizedHash[:])
	otherHash := sha256.Sum256([]byte("other blossom upload"))
	otherHashHex := nostr.HexEncodeToString(otherHash[:])

	tests := []struct {
		name       string
		body       []byte
		xTags      []string
		wantStatus int
		wantStored bool
	}{
		{
			name:       "matching x tag",
			body:       authorizedBody,
			xTags:      []string{authorizedHashHex},
			wantStatus: http.StatusOK,
			wantStored: true,
		},
		{
			name:       "matching second x tag",
			body:       authorizedBody,
			xTags:      []string{otherHashHex, authorizedHashHex},
			wantStatus: http.StatusOK,
			wantStored: true,
		},
		{
			name:       "captured header with different body",
			body:       []byte("different blossom upload"),
			xTags:      []string{authorizedHashHex},
			wantStatus: http.StatusForbidden,
			wantStored: false,
		},
		{
			name:       "missing x tag",
			body:       authorizedBody,
			wantStatus: http.StatusForbidden,
			wantStored: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := NewMemoryBlobIndex()
			blobStored := false
			server := BlossomServer{
				ServiceURL: "https://blossom.example",
				Store:      store,
				StoreBlob: func(ctx context.Context, sha256 string, ext string, body []byte) error {
					blobStored = true
					return nil
				},
			}

			request := httptest.NewRequest(http.MethodPut, "/upload", bytes.NewReader(test.body))
			request.Header.Set("Authorization", uploadAuthorization(t, test.xTags...))
			request.Header.Set("Content-Length", strconv.Itoa(len(test.body)))
			request.Header.Set("Content-Type", "application/octet-stream")
			response := httptest.NewRecorder()

			server.handleUpload(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; reason: %s", response.Code, test.wantStatus, response.Header().Get("X-Reason"))
			}
			if blobStored != test.wantStored {
				t.Fatalf("StoreBlob called = %t, want %t", blobStored, test.wantStored)
			}

			bodyHash := sha256.Sum256(test.body)
			_, err := store.Get(request.Context(), nostr.HexEncodeToString(bodyHash[:]))
			if gotStored := err == nil; gotStored != test.wantStored {
				t.Fatalf("descriptor stored = %t, want %t", gotStored, test.wantStored)
			}
			if !test.wantStored {
				const wantReason = "blob hash does not match any \"x\" tag in authorization event"
				if reason := response.Header().Get("X-Reason"); reason != wantReason {
					t.Fatalf("X-Reason = %q, want %q", reason, wantReason)
				}
			}
		})
	}
}

func TestHandleUploadAcceptsShortReads(t *testing.T) {
	body := bytes.Repeat([]byte("short-read blossom upload "), 4)
	hash := sha256.Sum256(body)
	hashHex := nostr.HexEncodeToString(hash[:])
	var storedBody []byte
	server := BlossomServer{
		ServiceURL: "https://blossom.example",
		Store:      NewMemoryBlobIndex(),
		StoreBlob: func(ctx context.Context, sha256 string, ext string, body []byte) error {
			storedBody = append([]byte(nil), body...)
			return nil
		},
	}

	request := httptest.NewRequest(http.MethodPut, "/upload", bytes.NewReader(body))
	request.Body = io.NopCloser(&maxChunkReader{reader: bytes.NewReader(body), max: 7})
	request.Header.Set("Authorization", uploadAuthorization(t, hashHex))
	request.Header.Set("Content-Length", strconv.Itoa(len(body)))
	request.Header.Set("Content-Type", "application/octet-stream")
	response := httptest.NewRecorder()

	server.handleUpload(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; reason: %s", response.Code, http.StatusOK, response.Header().Get("X-Reason"))
	}
	if !bytes.Equal(storedBody, body) {
		t.Fatalf("stored body = %q, want %q", storedBody, body)
	}
}

type maxChunkReader struct {
	reader io.Reader
	max    int
}

func (r *maxChunkReader) Read(p []byte) (int, error) {
	if len(p) > r.max {
		p = p[:r.max]
	}
	return r.reader.Read(p)
}

func TestHandleReportReceivesRequestBody(t *testing.T) {
	report := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      nostr.KindReporting,
		Content:   "reported blossom content",
	}
	var privateKey [32]byte
	privateKey[31] = 2
	if err := report.Sign(privateKey); err != nil {
		t.Fatalf("sign report event: %v", err)
	}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report event: %v", err)
	}

	var received nostr.Event
	server := BlossomServer{
		ReceiveReport: func(ctx context.Context, reportEvt nostr.Event) error {
			received = reportEvt
			return nil
		},
	}
	request := httptest.NewRequest(http.MethodPut, "/report", bytes.NewReader(body))
	response := httptest.NewRecorder()

	server.handleReport(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; reason: %s", response.Code, http.StatusOK, response.Header().Get("X-Reason"))
	}
	if received.ID != report.ID || received.Content != report.Content {
		t.Fatalf("received report = %+v, want ID %q and content %q", received, report.ID, report.Content)
	}
}

func TestHandleReportRejectsOversizedBody(t *testing.T) {
	server := BlossomServer{}
	request := httptest.NewRequest(http.MethodPut, "/report", bytes.NewReader(bytes.Repeat([]byte("x"), maxReportBodyBytes+1)))
	response := httptest.NewRecorder()

	server.handleReport(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if reason := response.Header().Get("X-Reason"); reason != "can't read request body" {
		t.Fatalf("X-Reason = %q, want %q", reason, "can't read request body")
	}
}

func uploadAuthorization(t *testing.T, hashes ...string) string {
	t.Helper()

	event := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      24242,
		Content:   "authorize test upload",
		Tags: nostr.Tags{
			{"expiration", strconv.FormatInt(int64(nostr.Now())+60, 10)},
			{"t", "upload"},
		},
	}
	for _, hash := range hashes {
		event.Tags = append(event.Tags, nostr.Tag{"x", hash})
	}

	var privateKey [32]byte
	privateKey[31] = 1
	if err := event.Sign(privateKey); err != nil {
		t.Fatalf("sign authorization event: %v", err)
	}

	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal authorization event: %v", err)
	}
	return "Nostr " + base64.StdEncoding.EncodeToString(encoded)
}
