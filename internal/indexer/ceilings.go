package indexer

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// CeilingAdvisory reports that a repository's corpus is above a local advisory
// ceiling, and that the rebuild streamed it anyway.
//
// It is evidence rather than an error. The ceilings used to refuse, because the
// fold materialized the corpus and a rebuild above them would have exhausted
// this host's memory. The fold now streams, so the honest answer to "this
// repository is bigger than you expected" is to say so and do the work --
// refusing would deny an operator the one operation that repairs a projection,
// on the grounds of a bound that no longer binds.
type CeilingAdvisory struct {
	Repository string `json:"repository"`
	// Ceiling names which bound was passed: "events" or "bytes".
	Ceiling  string `json:"ceiling"`
	Limit    int64  `json:"limit"`
	Measured int64  `json:"measured"`
}

// Statement is the line an operator reads.
func (a CeilingAdvisory) Statement() string {
	return fmt.Sprintf("repository %s has %d retained %s, above the advisory ceiling of %d; rebuilding in streaming mode",
		a.Repository, a.Measured, a.Ceiling, a.Limit)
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

// assessRebuildCeilings reports which local advisory ceilings a corpus passes.
//
// Nothing is refused. The measurement is still a paged scan that never
// materializes the corpus, because an advisory that had to load the corpus to
// report on it would cost more than the bound it is advising about.
//
// A zero ceiling means unbounded, which remains the correct default: an
// operator who configured no ceiling has not asked to be warned.
func (i *Indexer) assessRebuildCeilings(ctx context.Context, repository string) ([]CeilingAdvisory, error) {
	if i.options.MaxRebuildEvents <= 0 && i.options.MaxRebuildBytes <= 0 {
		return nil, nil
	}
	measurement, err := i.measureCorpus(ctx, repository)
	if err != nil {
		return nil, err
	}
	var advisories []CeilingAdvisory
	if limit := i.options.MaxRebuildEvents; limit > 0 && measurement.EventCount > limit {
		advisories = append(advisories, CeilingAdvisory{
			Repository: repository, Ceiling: "events", Limit: limit, Measured: measurement.EventCount,
		})
	}
	if limit := i.options.MaxRebuildBytes; limit > 0 && measurement.RawBytes > limit {
		advisories = append(advisories, CeilingAdvisory{
			Repository: repository, Ceiling: "bytes", Limit: limit, Measured: measurement.RawBytes,
		})
	}
	return advisories, nil
}
