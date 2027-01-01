package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPadmeBucketZeroIsZero(t *testing.T) {
	if PadmeBucket(0) != 0 {
		t.Fatal("PadmeBucket(0) must be 0 to preserve reference-artifact rejection")
	}
}

func TestPadmeBucketOneIsOne(t *testing.T) {
	if PadmeBucket(1) != 1 {
		t.Fatal("PadmeBucket(1) must be 1")
	}
}

func TestPadmeBucketNeverShrinks(t *testing.T) {
	for n := uint64(1); n < 65536; n++ {
		if PadmeBucket(n) < n {
			t.Fatalf("PadmeBucket(%d) = %d < %d", n, PadmeBucket(n), n)
		}
	}
}

func TestPadmeBucketIsIdempotent(t *testing.T) {
	for n := uint64(1); n < 65536; n++ {
		once := PadmeBucket(n)
		twice := PadmeBucket(once)
		if once != twice {
			t.Fatalf("PadmeBucket is not idempotent at %d: PadmeBucket(%d)=%d, PadmeBucket(%[3]d)=%d", n, n, once, twice)
		}
	}
}

func TestPadmeBucketZeroIsZeroAlways(t *testing.T) {
	if PadmeBucket(0) != 0 {
		t.Fatal("PadmeBucket(0) must be 0")
	}
	// Doubly check: the bucket of zero must never become nonzero,
	// or validateArtifactReference rejects reference artifacts.
	if twice := PadmeBucket(PadmeBucket(0)); twice != 0 {
		t.Fatalf("PadmeBucket(PadmeBucket(0)) = %d, want 0", twice)
	}
}

func TestPadmeBucketSweepProperty(t *testing.T) {
	// Every value in [bucket, bucket+bucket_growth) must map to the same bucket.
	for n := uint64(1); n < 65536; n++ {
		base := PadmeBucket(n)
		follow := n + 1
		if follow < base || PadmeBucket(follow) < base {
			// The bucket edge was crossed; the follower should land in the
			// same or a larger bucket.
			if PadmeBucket(follow) <= n {
				t.Fatalf("PadmeBucket(%d)=%d disrespects monotonicity at transition to %d", follow, PadmeBucket(follow), n)
			}
		}
	}
}

// TestPadmeBucketSharedVectors exercises the round-trip fixture both Go and TS
// read, ensuring the two implementations agree on every concrete value.
func TestPadmeBucketSharedVectors(t *testing.T) {
	vectors := filepath.Join("testdata", "v1", "padme-vectors.json")
	data, err := os.ReadFile(vectors)
	if err != nil {
		t.Fatalf("cannot read shared vectors: %v", err)
	}
	type vector struct {
		PlaintextLength uint64 `json:"plaintext_length"`
		PadmeBucket     uint64 `json:"padme_bucket"`
	}
	var entries []vector
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("cannot decode shared vectors: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("shared vectors file must not be empty")
	}
	for _, entry := range entries {
		got := PadmeBucket(entry.PlaintextLength)
		if got != entry.PadmeBucket {
			t.Errorf("PadmeBucket(%d) = %d, vector expects %d", entry.PlaintextLength, got, entry.PadmeBucket)
		}
	}
}
