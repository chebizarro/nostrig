package blossom

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"

	"fiatjaf.com/nostr"
)

// Download downloads a file from the media server by its hash.
func (c *Client) Download(ctx context.Context, hash [32]byte) ([]byte, error) {
	hhash := hex.EncodeToString(hash[:])

	var body []byte
	err := c.httpCall(ctx, "GET", hhash, "", func() (string, error) {
		return c.authorizationHeader(ctx, func(evt *nostr.Event) {
			evt.Content = "Download blob"
			evt.Tags = append(evt.Tags, nostr.Tag{"t", "get"})
			evt.Tags = append(evt.Tags, nostr.Tag{"x", hhash})
		})
	}, nil, 0, &body)
	if err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", hash, err)
	}
	return body, nil
}

// DownloadToFile downloads a file from the media server and saves it to the specified path.
func (c *Client) DownloadToFile(ctx context.Context, hash [32]byte, filePath string) error {
	body, err := c.Download(ctx, hash)
	if err != nil {
		return err
	}

	file, err := os.OpenFile(filePath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("failed to create file %s for %s: %w", filePath, hash, err)
	}
	defer file.Close()

	if _, err := file.Write(body); err != nil {
		return fmt.Errorf("failed to write to file %s for %s: %w", filePath, hash, err)
	}

	return nil
}

// DownloadStream downloads a blob with a streaming io.ReadCloser instead of
// buffering the entire response in memory. It uses a properly-configured
// net/http client (shared timeout, NOT DefaultClient) because fasthttp
// buffers responses and cannot provide a streaming body.
//
// The caller MUST close the returned ReadCloser.
func (c *Client) DownloadStream(ctx context.Context, hash [32]byte) (io.ReadCloser, *BlobDescriptor, error) {
	hhash := hex.EncodeToString(hash[:])

	req, err := http.NewRequestWithContext(ctx, "GET", c.mediaserver+hhash, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create request: %w", err)
	}

	authHeader, err := c.authorizationHeader(ctx, func(evt *nostr.Event) {
		evt.Content = "Download blob"
		evt.Tags = append(evt.Tags, nostr.Tag{"t", "get"})
		evt.Tags = append(evt.Tags, nostr.Tag{"x", hhash})
	})
	if err != nil {
		return nil, nil, fmt.Errorf("authorization failed: %w", err)
	}
	req.Header.Add("Authorization", authHeader)

	resp, err := c.httpClientStd.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to call %s for %s: %w", c.mediaserver, hash, err)
	}

	if resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, nil, fmt.Errorf("%s is not present in %s: %d", hash, c.mediaserver, resp.StatusCode)
	}

	return resp.Body, nil, nil
}
