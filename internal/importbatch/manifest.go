package importbatch

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// ManifestSchema names the derived one-batch manifest envelope.
const ManifestSchema = "nostrig.import-batch-manifest.v1"

// ManifestItem is one accepted import contribution, pinned by the event ID of
// the validated signed operation the materializer folded.
type ManifestItem struct {
	EventID          string                   `json:"event_id"`
	Domain           protocol.OperationDomain `json:"domain"`
	Operation        protocol.OperationName   `json:"operation"`
	ResourceKind     string                   `json:"resource_kind"`
	ResourceID       string                   `json:"resource_id"`
	SourceID         string                   `json:"source_id"`
	Actor            string                   `json:"actor"`
	AcceptedAt       string                   `json:"accepted_at"`
	Reverted         bool                     `json:"reverted"`
	ReversalEventIDs []string                 `json:"reversal_event_ids,omitempty"`
}

// ManifestCounts summarizes the batch by domain and reversal progress.
type ManifestCounts struct {
	Task     int `json:"task"`
	Comment  int `json:"comment"`
	Memory   int `json:"memory"`
	Reverted int `json:"reverted"`
}

// Manifest is the derived description of one import batch. It is recomputed
// from canonical history on every call: the immutable import-contribution
// index over validated signed operations is the only input, so any two readers
// at the same generation derive the same manifest.
type Manifest struct {
	Schema          string               `json:"schema"`
	Repository      string               `json:"repository"`
	BatchID         string               `json:"batch_id"`
	SourceDigest    string               `json:"source_digest,omitempty"`
	Sources         []string             `json:"sources"`
	Actors          []string             `json:"actors"`
	RevertBatchID   string               `json:"revert_batch_id"`
	Counts          ManifestCounts       `json:"counts"`
	FirstAcceptedAt string               `json:"first_accepted_at"`
	LastAcceptedAt  string               `json:"last_accepted_at"`
	Items           []ManifestItem       `json:"items"`
	Evidence        beads.ExportEvidence `json:"evidence"`
}

// DeriveManifest recomputes the manifest of one batch from canonical history.
//
// The index is evidence only and is never written. A batch with no accepted
// contribution is indistinguishable from a batch that never happened, and is
// reported as unavailable rather than empty so a caller cannot mistake a
// lagging index for a clean slate.
func DeriveManifest(ctx context.Context, store indexstore.Store, repository, batchID string) (Manifest, error) {
	if store == nil {
		return Manifest{}, fmt.Errorf("import batch index store is unavailable")
	}
	repository, batchID = strings.TrimSpace(repository), strings.TrimSpace(batchID)
	if repository == "" || batchID == "" {
		return Manifest{}, fmt.Errorf("repository and batch are required")
	}
	manifest := Manifest{Schema: ManifestSchema, Repository: repository, BatchID: batchID,
		SourceDigest: sourceDigest(batchID), RevertBatchID: taskfabric.RevertBatchID(repository, batchID),
		Sources: []string{}, Actors: []string{}, Items: []ManifestItem{}}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, repository)
		}
		coverage, err := tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		state, reason := indexstore.AggregateCoverage(coverage, gaps)
		manifest.Evidence = beads.ExportEvidence{ActiveGeneration: generation, CoverageState: state, CoverageReason: reason,
			Completeness: state, Authoritative: state == indexstore.CompletenessComplete}

		contributions, err := listContributions(ctx, tx, repository, indexstore.ImportContributionQuery{BatchID: batchID, Limit: 1000})
		if err != nil {
			return err
		}
		if len(contributions) == 0 {
			return fmt.Errorf("%w: import batch %s has no accepted contributions", indexstore.ErrRevisionUnavailable, batchID)
		}
		reversals, err := listContributions(ctx, tx, repository,
			indexstore.ImportContributionQuery{BatchID: manifest.RevertBatchID, Source: materializer.RevertImportSource, Limit: 1000})
		if err != nil {
			return err
		}
		revertedBy := map[string][]string{}
		prefix := batchID + "/"
		for _, reversal := range reversals {
			if strings.HasPrefix(reversal.SourceID, prefix) {
				original := strings.TrimPrefix(reversal.SourceID, prefix)
				revertedBy[original] = append(revertedBy[original], reversal.EventID)
			}
		}

		sources := map[string]struct{}{}
		actors := map[string]struct{}{}
		var first, last int64
		for index, contribution := range contributions {
			if index == 0 || contribution.CreatedAt < first {
				first = contribution.CreatedAt
			}
			if contribution.CreatedAt > last {
				last = contribution.CreatedAt
			}
			sources[contribution.Source] = struct{}{}
			actors[contribution.Actor] = struct{}{}
			kind, resourceID := contributionResource(contribution)
			item := ManifestItem{EventID: contribution.EventID, Domain: contribution.Domain, Operation: contribution.Operation,
				ResourceKind: kind, ResourceID: resourceID, SourceID: contribution.SourceID, Actor: contribution.Actor,
				AcceptedAt: time.Unix(contribution.CreatedAt, 0).UTC().Format(time.RFC3339)}
			if ids := revertedBy[contribution.EventID]; len(ids) != 0 {
				sort.Strings(ids)
				item.Reverted, item.ReversalEventIDs = true, ids
				manifest.Counts.Reverted++
			}
			switch contribution.Domain {
			case protocol.DomainComment:
				manifest.Counts.Comment++
			case protocol.DomainMemory:
				manifest.Counts.Memory++
			default:
				manifest.Counts.Task++
			}
			manifest.Items = append(manifest.Items, item)
		}
		manifest.FirstAcceptedAt = time.Unix(first, 0).UTC().Format(time.RFC3339)
		manifest.LastAcceptedAt = time.Unix(last, 0).UTC().Format(time.RFC3339)
		for source := range sources {
			manifest.Sources = append(manifest.Sources, source)
		}
		for actor := range actors {
			manifest.Actors = append(manifest.Actors, actor)
		}
		sort.Strings(manifest.Sources)
		sort.Strings(manifest.Actors)
		sort.Slice(manifest.Items, func(i, j int) bool {
			left, right := manifest.Items[i], manifest.Items[j]
			if left.ResourceKind != right.ResourceKind {
				return left.ResourceKind < right.ResourceKind
			}
			if left.ResourceID != right.ResourceID {
				return left.ResourceID < right.ResourceID
			}
			return left.EventID < right.EventID
		})
		return nil
	})
	if err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func listContributions(ctx context.Context, tx indexstore.ReadTx, repository string, query indexstore.ImportContributionQuery) ([]indexstore.ImportContributionRecord, error) {
	var out []indexstore.ImportContributionRecord
	for {
		page, err := tx.ListImportContributions(ctx, repository, query)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Contributions...)
		if page.NextEventID == "" {
			return out, nil
		}
		query.AfterCreatedAt, query.AfterEventID = page.NextCreatedAt, page.NextEventID
	}
}

func contributionResource(value indexstore.ImportContributionRecord) (string, string) {
	switch value.Domain {
	case protocol.DomainComment:
		return "comment", value.EventID
	case protocol.DomainMemory:
		return "memory", value.MemoryID
	default:
		return "task", value.TaskID
	}
}

// sourceDigest recovers the interchange stream digest a canonical `imp-`
// batch ID was derived from; other batch shapes have no recoverable digest.
func sourceDigest(batchID string) string {
	value := strings.TrimPrefix(strings.TrimSpace(batchID), "imp-")
	if len(value) != 64 || value == batchID {
		return ""
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return value
}
