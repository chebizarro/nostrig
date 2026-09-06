package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// volatileProjectionKeys are the fields two indexes are expected to disagree
// about even when they hold the same projection.
//
// A generation identity names one crash-isolated rebuild attempt on one
// machine, and a row revision counts how many times that machine replaced a row.
// Neither is derived from the signed corpus, so including them would make the
// comparison always fail and prove nothing. Everything else -- every snapshot,
// frontier, conflict, dependency, comment, and completeness digest, in every
// projection family the snapshot carries -- is compared byte for byte.
var volatileProjectionKeys = map[string]struct{}{
	"projection_generation": {},
	"generation_id":         {},
	"row_revision":          {},
}

// ProjectionFingerprint is the reconstruction proof's comparable artifact.
type ProjectionFingerprint struct {
	Repository string `json:"repository"`
	// Generation is reported for diagnostics and is excluded from Bytes.
	Generation string `json:"generation"`
	Present    bool   `json:"present"`
	Digest     string `json:"digest"`
	Bytes      []byte `json:"-"`
}

// Fingerprint renders the active projection generation as canonical bytes.
//
// It reads the whole repository projection snapshot rather than a summary
// because the criterion is about reconstruction, not about tasks: a rebuild that
// re-derived every task correctly and lost a saved view, an app registration, or
// a project's health has not reconstructed the workspace, and a comparison that
// looked only at tasks would call that a pass.
func Fingerprint(ctx context.Context, store indexstore.Store, repository string) (ProjectionFingerprint, error) {
	if store == nil {
		return ProjectionFingerprint{}, fmt.Errorf("index store is required")
	}
	fingerprint := ProjectionFingerprint{Repository: repository}
	var snapshot indexstore.RepositoryProjectionSnapshot
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !found {
			return err
		}
		fingerprint.Generation, fingerprint.Present = generation, true
		snapshot, err = tx.RepositoryProjectionSnapshot(ctx, repository, generation)
		return err
	})
	if err != nil {
		return ProjectionFingerprint{}, err
	}
	if !fingerprint.Present {
		fingerprint.Bytes = []byte("null")
		fingerprint.Digest = payloadDigest(fingerprint.Bytes)
		return fingerprint, nil
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return ProjectionFingerprint{}, err
	}
	canonical, err := canonicalizeProjection(raw)
	if err != nil {
		return ProjectionFingerprint{}, err
	}
	fingerprint.Bytes = canonical
	fingerprint.Digest = payloadDigest(canonical)
	return fingerprint, nil
}

// canonicalizeProjection strips volatile local metadata and re-encodes with
// sorted object keys. Numbers are decoded as json.Number so an exact integer
// survives the round trip: a float64 detour would silently rewrite a large
// timestamp and make two identical projections compare equal for the wrong
// reason.
func canonicalizeProjection(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(stripVolatile(value))
}

func stripVolatile(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		output := make(map[string]any, len(typed))
		for key, member := range typed {
			if _, volatile := volatileProjectionKeys[key]; volatile {
				continue
			}
			output[key] = stripVolatile(member)
		}
		return output
	case []any:
		output := make([]any, 0, len(typed))
		for _, member := range typed {
			output = append(output, stripVolatile(member))
		}
		return output
	default:
		return value
	}
}
