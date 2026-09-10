package blossom

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"fiatjaf.com/nostr"
	"github.com/valyala/fasthttp"
)

// httpCall makes an HTTP request to the media server
func (c *Client) httpCall(
	ctx context.Context,
	method string,
	url string,
	contentType string,
	addAuthorization func() (string, error),
	body io.Reader,
	contentSize int64,
	result any,
) error {
	_ = ctx

	req := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(req)

	req.SetRequestURI(c.mediaserver + url)
	req.Header.SetMethod(method)
	req.Header.SetContentType(contentType)

	resp := fasthttp.AcquireResponse()
	defer fasthttp.ReleaseResponse(resp)

	if addAuthorization != nil {
		auth, err := addAuthorization()
		if err != nil {
			return fmt.Errorf("authorization failed: %w", err)
		}
		if auth != "" {
			req.Header.Add("Authorization", auth)
		}
	}

	if body != nil {
		req.SetBodyStream(body, int(contentSize))
	}

	var err error
	done := make(chan error, 1)
	go func() {
		if deadline, ok := ctx.Deadline(); ok {
			done <- c.httpClient.DoDeadline(req, resp, deadline)
		} else {
			done <- c.httpClient.Do(req, resp)
		}
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err = <-done:
	}

	if err != nil {
		return fmt.Errorf("failed to call %s: %w\n", url, err)
	}
	if resp.Header.StatusCode() >= 300 {
		reason := resp.Header.Peek("X-Reason")
		if len(reason) == 0 {
			reason = resp.Body()
			if len(reason) > 200 {
				reason = append(reason[0:199], []byte("…")...)
			}
		}
		return fmt.Errorf("%s returned an error (%d): %s", url, resp.StatusCode(), string(reason))
	}

	if result != nil {
		if raw, ok := result.(*[]byte); ok {
			*raw = append([]byte(nil), resp.Body()...)
		} else {
			return json.Unmarshal(resp.Body(), &result)
		}
	}

	return nil
}

// authorizationHeader creates a Nostr-signed authorization header
func (c *Client) authorizationHeader(
	ctx context.Context,
	modify func(*nostr.Event),
) (string, error) {
	evt := nostr.Event{
		CreatedAt: nostr.Now(),
		Kind:      24242,
		Tags: nostr.Tags{
			nostr.Tag{"expiration", strconv.FormatInt(int64(nostr.Now())+60, 10)},
		},
	}

	if modify != nil {
		modify(&evt)
	}

	if evt.Content == "" {
		evt.Content = "Blossom request"
	}

	if err := c.signer.SignEvent(ctx, &evt); err != nil {
		return "", fmt.Errorf("failed to sign authorization event: %w", err)
	}

	jevt, _ := json.Marshal(evt)
	return "Nostr " + base64.StdEncoding.EncodeToString(jevt), nil
}
