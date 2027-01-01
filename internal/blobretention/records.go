package blobretention

import (
	"context"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type SweptAttribution struct {
	Signal   string
	RecordID string
	SweptAt  int64
}

// AcceptedBlobSweepRecords reads every authorized blob-sweep record from the
// retained corpus (not a projection table), mirrors AcceptedCompactionRecords
// exactly. A record this workspace did not authorize is silently excluded.
func AcceptedBlobSweepRecords(ctx context.Context, store indexstore.Store, repository string) ([]AcceptedBlobSweepRecord, error) {
	var records []AcceptedBlobSweepRecord
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		inputs, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{
			Repository:         repository,
			OperationSelectors: []string{string(protocol.OpRetentionBlobSweep)},
		})
		if err != nil {
			return err
		}
		for _, input := range inputs {
			record, err := decodeBlobSweepReplayInput(input)
			if err != nil {
				continue
			}
			if !input.Authorization.Effective {
				continue
			}
			records = append(records, AcceptedBlobSweepRecord{
				Record:  *record,
				EventID: input.Event.EventID,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].EventID < records[j].EventID
	})
	return records, nil
}

type AcceptedBlobSweepRecord struct {
	Record  protocol.BlobSweepRecordV1
	EventID string
}

func decodeBlobSweepReplayInput(input indexstore.ReplayInput) (*protocol.BlobSweepRecordV1, error) {
	if input.Event.OperationDomain != protocol.DomainRetention ||
		input.Event.OperationSelector != protocol.OpRetentionBlobSweep {
		return nil, fmt.Errorf("not a blob sweep operation")
	}
	record, err := protocol.DecodeBlobSweepRecord(protocol.Operation{
		Domain: input.Event.OperationDomain,
		Op:     input.Event.OperationSelector,
		Value:  input.Event.Raw,
	})
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// SweptDigests returns the union of all swept digests across accepted records,
// mapping each digest to its attribution (the record that swept it and why).
func SweptDigests(records []AcceptedBlobSweepRecord) map[string]SweptAttribution {
	out := make(map[string]SweptAttribution, len(records)*8)
	for _, r := range records {
		for _, s := range r.Record.SweptBlobs {
			if _, exists := out[s.Digest]; exists {
				continue
			}
			out[s.Digest] = SweptAttribution{
				Signal:   s.Signal,
				RecordID: r.EventID,
				SweptAt:  r.Record.SweptAt,
			}
		}
	}
	return out
}
