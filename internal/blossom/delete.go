package blossom

import (
	"context"
	"errors"
	"fmt"

	vendored "fiatjaf.com/nostr/nipb0/blossom"
)

var ErrBlobSignerUnavailable = errors.New("blossom delete: signer is unavailable")

// Delete removes a ciphertext blob from one Blossom server under a kind-24242
// authorization event with t=delete and x=<digest>.
//
// The signer must be the uploader's: khatru gates handleDelete on the stored
// descriptor's uploader (third_party/.../khatru/blossom/handlers.go:337).
// A blob uploaded under a key this workspace does not hold is not deletable
// here, and Delete surfaces a typed error rather than an opaque 401.
func (c *Client) Delete(ctx context.Context, digest string) error {
	if c == nil || c.inner == nil {
		return fmt.Errorf("blossom delete: client is nil")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if err := c.inner.Delete(ctx, digest); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("blossom delete %q: %w", digest, err)
	}
	return nil
}

// List retrieves blobs from the Blossom server for the configured signer.
func (c *Client) List(ctx context.Context) ([]vendored.BlobDescriptor, error) {
	if c == nil || c.inner == nil {
		return nil, fmt.Errorf("blossom list: client is nil")
	}
	return c.inner.List(ctx)
}
