package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
)

// corpusDigestAccumulator computes the evidence frontier's corpus digest.
//
// It is a running hash over event identities in the archive's canonical
// (created_at, event_id) order, never a hash of a buffered set, so the same
// digest is computable while streaming a corpus of any size. Order is part of
// the digest by construction, which is exactly what makes it a frontier claim:
// a restore that dropped, added, or reordered a single event cannot reproduce
// it, and a restore that replayed the same history in the same order can.
type corpusDigestAccumulator struct{ digest hash.Hash }

func newCorpusDigest() *corpusDigestAccumulator {
	return &corpusDigestAccumulator{digest: sha256.New()}
}

func (a *corpusDigestAccumulator) add(eventID string) {
	a.digest.Write([]byte(eventID))
	a.digest.Write([]byte("\n"))
}

func (a *corpusDigestAccumulator) sum() string {
	return hex.EncodeToString(a.digest.Sum(nil))
}
