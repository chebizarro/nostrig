package indexstore

import (
	"bytes"
	"encoding/json"
)

// ReplaceableEntityWins reports whether a candidate revision of a NIP-01
// replaceable entity supersedes the current one: the later created_at wins, and
// on an equal created_at the LOWEST event ID is retained.
//
// This is the single canonical Go statement of the rule -- the mirror of
// web/src/domain/protocol/validate.ts supersedes(). It lives here, in the shared
// store layer, because every replaceable winner selection and revision-floor
// comparison in higher layers must agree with it or a same-second pair of
// revisions can resolve one way in the live fold and another in a
// rebuild/compaction (divergent ProjectionDigest, and for repository/team policy
// a silently flipped authorization outcome on generation swap). The indexer
// (live fold, rebuild, compaction, the durable policy floor), coordination
// (PolicyLoader candidate selection and floor) and the sqlcore floor ratchet all
// route through this one function -- directly, or via the
// indexer.replaceableEntityWins delegator that
// TestReplaceableEntityWinsNIP01TieBreak pins. It must not drift back to
// "highest ID wins".
func ReplaceableEntityWins(currentCreatedAt int64, currentEventID string, candidateCreatedAt int64, candidateEventID string) bool {
	if currentCreatedAt != candidateCreatedAt {
		return currentCreatedAt < candidateCreatedAt
	}
	return currentEventID > candidateEventID
}

// GenerationScopedFields are the projection fields that identify WHICH
// generation built a row rather than WHAT the row says.
//
// They are listed once, here, because two different consumers need the same
// answer and had independently defined it: the backup package compares a
// restored workspace against the one it reconstructed, and the indexer compares
// a served generation against an independently recomputed one. Both are asking
// "are these the same projections", both must ignore exactly these fields, and
// two copies of that list would eventually disagree about one of them --
// producing either a comparison that always fails or, worse, one that quietly
// stops comparing something.
var GenerationScopedFields = []string{
	"projection_generation",
	"generation_id",
	"row_revision",
}

func generationScopedSet() map[string]struct{} {
	set := make(map[string]struct{}, len(GenerationScopedFields))
	for _, field := range GenerationScopedFields {
		set[field] = struct{}{}
	}
	return set
}

// StripGenerationScopedFields re-encodes JSON with the generation-scoped fields
// removed and object keys sorted.
//
// Numbers are decoded as json.Number so exact integers survive the round trip: a
// float64 detour would silently rewrite a large timestamp and let two different
// projections compare equal for the wrong reason.
func StripGenerationScopedFields(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(stripGenerationScoped(value, generationScopedSet()))
}

func stripGenerationScoped(value any, scoped map[string]struct{}) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, member := range typed {
			if _, drop := scoped[key]; drop {
				continue
			}
			out[key] = stripGenerationScoped(member, scoped)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, member := range typed {
			out = append(out, stripGenerationScoped(member, scoped))
		}
		return out
	default:
		return value
	}
}
