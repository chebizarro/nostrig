package indexer

import (
	"context"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ErrRebuildCeilingExceeded reports a rebuild refused before it started.
var ErrRebuildCeilingExceeded = errors.New("rebuild resource ceiling exceeded")

// CeilingError states the ceiling that refused a rebuild and what the corpus
// measured, so an operator can tell "raise the ceiling" from "this repository
// has grown past what this host can fold".
type CeilingError struct {
	Repository string
	// Ceiling names which bound was hit: "events" or "bytes".
	Ceiling  string
	Limit    int64
	Measured int64
}

func (e *CeilingError) Error() string {
	return fmt.Sprintf("%s: repository %s has %d retained %s, above the configured ceiling of %d; the index is unchanged",
		ErrRebuildCeilingExceeded, e.Repository, e.Measured, e.Ceiling, e.Limit)
}

func (e *CeilingError) Unwrap() error { return ErrRebuildCeilingExceeded }

// IsRebuildCeilingExceeded reports whether err is a pre-flight ceiling refusal.
func IsRebuildCeilingExceeded(err error) bool {
	return errors.Is(err, ErrRebuildCeilingExceeded)
}

// CorpusMeasurement is what a pre-flight scan measured.
type CorpusMeasurement struct {
	Repository string `json:"repository"`
	EventCount int64  `json:"event_count"`
	RawBytes   int64  `json:"raw_bytes"`
}

// measureCorpus counts the retained corpus without materializing it.
//
// It exists so a ceiling can be enforced BEFORE any memory is committed to the
// fold. Measuring by loading the corpus and then checking its size would be a
// ceiling that has to be exceeded to be enforced, which is not a ceiling.
//
// The scan is paged, so measuring a corpus larger than the host can fold does
// not itself require folding it.
func (i *Indexer) measureCorpus(ctx context.Context, repository string) (CorpusMeasurement, error) {
	measurement := CorpusMeasurement{Repository: repository}
	const page = 512
	query := indexstore.ValidEventQuery{Limit: page}
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			events, err := tx.ListValidEvents(ctx, repository, query)
			if err != nil {
				return err
			}
			if len(events) == 0 {
				return nil
			}
			for _, event := range events {
				measurement.EventCount++
				measurement.RawBytes += int64(len(event.Raw))
			}
			last := events[len(events)-1]
			query.AfterCreatedAt, query.AfterEventID = last.CreatedAt, last.EventID
			if len(events) < page {
				return nil
			}
		}
	})
	if err != nil {
		return CorpusMeasurement{}, err
	}
	return measurement, nil
}

// checkRebuildCeilings refuses a rebuild whose corpus exceeds the configured
// bounds.
//
// The refusal happens before the staging generation is created, so a refused
// rebuild leaves the index in exactly one documented state: unchanged, with the
// previous generation still serving. There is no half-rebuilt state to
// describe because there is no state to clean up.
//
// A zero ceiling means unbounded, which is the correct default for a local
// resource bound: an operator who never configured one has not asked for their
// rebuilds to start failing.
func (i *Indexer) checkRebuildCeilings(ctx context.Context, repository string) (CorpusMeasurement, error) {
	if i.options.MaxRebuildEvents <= 0 && i.options.MaxRebuildBytes <= 0 {
		return CorpusMeasurement{Repository: repository}, nil
	}
	measurement, err := i.measureCorpus(ctx, repository)
	if err != nil {
		return CorpusMeasurement{}, err
	}
	if limit := i.options.MaxRebuildEvents; limit > 0 && measurement.EventCount > limit {
		return measurement, &CeilingError{
			Repository: repository, Ceiling: "events", Limit: limit, Measured: measurement.EventCount,
		}
	}
	if limit := i.options.MaxRebuildBytes; limit > 0 && measurement.RawBytes > limit {
		return measurement, &CeilingError{
			Repository: repository, Ceiling: "bytes", Limit: limit, Measured: measurement.RawBytes,
		}
	}
	return measurement, nil
}
