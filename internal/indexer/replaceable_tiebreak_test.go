package indexer

import "testing"

// TestReplaceableEntityWinsNIP01TieBreak pins the NIP-01 replaceable-event
// resolution rule so it cannot silently drift back to "highest ID wins" (the
// pre-nostrig-rvgl behaviour). The rule must stay identical to the web mirror
// in web/src/domain/protocol/validate.ts supersedes().
func TestReplaceableEntityWinsNIP01TieBreak(t *testing.T) {
	// replaceableEntityWins(current..., candidate...) reports whether the
	// candidate supersedes the current revision.
	cases := []struct {
		name        string
		currentAt   int64
		currentID   string
		candidateAt int64
		candidateID string
		want        bool
	}{
		{"newer created_at wins regardless of id", 10, "0000", 20, "ffff", true},
		{"older created_at never wins", 20, "ffff", 10, "0000", false},
		{"tie: lower candidate id wins", 10, "bbbb", 10, "aaaa", true},
		{"tie: higher candidate id loses", 10, "aaaa", 10, "bbbb", false},
		{"identical revision does not replace itself", 10, "aaaa", 10, "aaaa", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := replaceableEntityWins(tc.currentAt, tc.currentID, tc.candidateAt, tc.candidateID); got != tc.want {
				t.Fatalf("replaceableEntityWins(%d,%q,%d,%q) = %v, want %v",
					tc.currentAt, tc.currentID, tc.candidateAt, tc.candidateID, got, tc.want)
			}
		})
	}
}
