package sqlcore

import (
	"context"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// The helpers below are part of the storage contract rather than any one
// backend's implementation of it: they encode how the shared schema spells an
// absent value, and how a generation row is read back. They are exported so a
// backend package's tests can assert against the same conventions the store
// writes with, instead of restating them and drifting.

// NullableBytes renders an empty byte slice as SQL NULL.
func NullableBytes(input []byte) any { return nullableBytes(input) }

// NullableInt32 renders a zero as SQL NULL.
func NullableInt32(input *int32) any { return nullableInt32(input) }

// NullableInt64 renders a zero as SQL NULL.
func NullableInt64(input *int64) any { return nullableInt64(input) }

// GenerationRecord reads one generation row.
func GenerationRecord(ctx context.Context, q Queryer, repository, generationID string) (indexstore.GenerationRecord, bool, error) {
	return generationRecord(ctx, q, repository, generationID)
}
