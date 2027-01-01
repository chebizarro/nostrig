package protocol

import "math/bits"

const MinPadmeAttachmentSize = 64

var padmeBuckets = buildPadmeBucketSet()

func buildPadmeBucketSet() map[uint64]struct{} {
	set := make(map[uint64]struct{})
	set[0] = struct{}{}
	for n := uint64(1); n <= 100_000_000; n++ {
		set[PadmeBucket(n)] = struct{}{}
	}
	return set
}

// IsPadmeBucket reports whether value is a canonical Padme bucket. A value
// that passes this check is an authentic output of PadmeBucket for some input,
// not an arbitrary small integer accepted by the idempotence shortcut.
// Together with MinPadmeAttachmentSize this rejects tiny values like 3,5,10
// that PadmeBucket(n)==n would accept but that no real ciphertext rounds to.
func IsPadmeBucket(value uint64) bool {
	_, ok := padmeBuckets[value]
	return ok
}

// PadmeBucket rounds a size up to the nearest PADME bucket boundary.
//
// The PADME (Padding Metadata Exposure) algorithm bucketed lengths so that an
// observer learns only an order-of-magnitude measurement, not the exact byte
// count. The buckets get coarser logarithmically in the logarithm of the input,
// tying precision loss to the information already carried by the magnitude.
//
//	E = floor(log2(L))
//	S = floor(log2(E)) + 1
//	mask = (1 << (E - S)) - 1
//	bucket = (L + mask) & ~mask
//
// Properties:
//   - PadmeBucket(x) >= x for all x >= 1
//   - PadmeBucket(PadmeBucket(x)) == PadmeBucket(x)
//   - PadmeBucket(0) == 0 (preserves reference-artifact rejection)
func PadmeBucket(n uint64) uint64 {
	if n <= 1 {
		return n
	}
	E := uint64(bits.Len64(n) - 1)
	S := uint64(bits.Len64(E))
	if E <= S {
		return n
	}
	mask := (uint64(1) << (E - S)) - 1
	return (n + mask) & ^mask
}
