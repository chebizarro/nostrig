package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// replayPageSize bounds how many replay inputs a streaming scan holds at once.
//
// It is a page, not a ceiling: a scan reads the whole corpus, one page at a
// time. The number is a throughput/footprint trade with no correctness content.
const replayPageSize = 512

// replayBucket names which fold consumes one replay input.
type replayBucket int

const (
	// bucketEntity is every input that is not scoped to a single task or
	// memory: the owner-signed configuration documents, the entity families,
	// and anything a per-entity fold does not consume.
	bucketEntity replayBucket = iota
	// bucketTask is a task or comment operation, folded per task.
	bucketTask
	// bucketMemory is a memory operation, folded per memory.
	bucketMemory
)

// routeReplayInput decides which fold consumes one input.
//
// It is the single source of truth for that decision. The streaming rebuild
// needs both the per-entity buckets and their complement -- the entity-family
// inputs -- and computing the complement from a second, separately written
// predicate is how a family silently stops seeing events it needs. Here the
// complement is `bucketEntity`, so the two cannot disagree.
func routeReplayInput(input indexstore.ReplayInput) replayBucket {
	if input.Event.Kind != protocol.KindOperation ||
		input.Authorization.Resolution != indexstore.AuthorizationAllowed ||
		input.Authorization.Decision.Outcome != materializer.AuthorizationAllow {
		return bucketEntity
	}
	if input.Event.MemoryID != "" {
		return bucketMemory
	}
	if input.Event.TaskID != "" && (input.Event.OperationDomain == protocol.DomainTask || input.Event.OperationDomain == protocol.DomainComment) {
		return bucketTask
	}
	return bucketEntity
}

// replayPageSizeFor returns the page size this indexer scans with.
func (i *Indexer) replayPageSizeFor() int {
	if i.options.ReplayPageSize > 0 {
		return i.options.ReplayPageSize
	}
	return replayPageSize
}

// streamReplayInputs walks the repository's replay set in the requested order,
// one page at a time, and hands each input to visit.
//
// Nothing accumulates here: the caller decides what to retain. That is the
// whole point -- the corpus is read in bounded memory whatever its size, and
// what a rebuild holds is a function of how many entities it has rather than
// how many events.
func (i *Indexer) streamReplayInputs(ctx context.Context, repository string, order indexstore.ReplayOrder, excluded map[string]struct{}, visit func(indexstore.ReplayInput) error) error {
	pageSize := i.replayPageSizeFor()
	query := indexstore.ReplayQuery{Repository: repository, Order: order, Limit: pageSize}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var page []indexstore.ReplayInput
		if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
			var err error
			page, err = tx.ListReplayInputs(ctx, query)
			return err
		}); err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, input := range page {
			// An excluded event is invisible to the fold, exactly as it would be
			// if it had already been deleted. Simulating a compaction by
			// filtering the same scan the real fold uses is what makes the
			// simulation's answer the answer -- a separate "what if" code path
			// could only ever prove that two code paths agree.
			if _, skip := excluded[input.Event.EventID]; skip {
				continue
			}
			if err := visit(input); err != nil {
				return err
			}
		}
		last := page[len(page)-1].Event
		switch order {
		case indexstore.ReplayOrderTaskGrouped:
			query.AfterGroup = last.TaskID
		case indexstore.ReplayOrderMemoryGrouped:
			query.AfterGroup = last.MemoryID
		}
		query.AfterCreatedAt, query.AfterEventID = last.CreatedAt, last.EventID
		if len(page) < pageSize {
			return nil
		}
	}
}

// streamGroups walks the replay set in a grouped order and delivers each group
// whole, in order, releasing it before the next begins.
//
// The store returns rows already grouped -- both grouped orders are backed by
// an index -- so the grouping costs a B-tree walk rather than a sort this
// process has to hold. What is held at any moment is one group.
func (i *Indexer) streamGroups(
	ctx context.Context,
	repository string,
	order indexstore.ReplayOrder,
	bucket replayBucket,
	excluded map[string]struct{},
	groupOf func(indexstore.ReplayInput) string,
	fold func(group string, inputs []indexstore.ReplayInput) error,
) (int, error) {
	current := ""
	started := false
	peak := 0
	var pending []indexstore.ReplayInput
	flush := func() error {
		if !started || current == "" {
			return nil
		}
		err := fold(current, pending)
		pending = nil
		return err
	}
	err := i.streamReplayInputs(ctx, repository, order, excluded, func(input indexstore.ReplayInput) error {
		group := groupOf(input)
		if !started || group != current {
			if err := flush(); err != nil {
				return err
			}
			current, started = group, true
		}
		if routeReplayInput(input) == bucket {
			pending = append(pending, input)
			if len(pending) > peak {
				peak = len(pending)
			}
		}
		return nil
	})
	if err != nil {
		return peak, err
	}
	return peak, flush()
}

// rebuildDigestScheme identifies how an input-set digest was computed.
//
// It is written into the digest itself. The v1 scheme sorted every token and
// therefore had to hold all of them, which is precisely what stopped a rebuild
// from streaming; v2 hashes tokens in the total order the store returns them.
// Naming the scheme means a digest computed by two different versions of this
// code can never be mistaken for a statement about the same corpus.
const rebuildDigestScheme = "nostrig.rebuild-input-digest.v2"

// rebuildDigest accumulates an input-set digest in constant memory.
//
// v1 collected every token, sorted them, and hashed the result, so the digest
// was order-independent at the cost of holding the whole set. v2 gets the same
// determinism from the store instead: every token is emitted in a total order
// the index defines, so hashing them as they arrive is reproducible without
// holding any of them.
//
// That determinism rests on text ordering being byte ordering, which is why the
// PostgreSQL schema pins COLLATE "C" on every text column. A backend that
// ordered task IDs by locale would produce a different digest for the same
// corpus.
type rebuildDigest struct{ hash hash.Hash }

func newRebuildDigest(config materializer.Config) *rebuildDigest {
	digest := &rebuildDigest{hash: sha256.New()}
	digest.writeToken("scheme=" + rebuildDigestScheme)
	digest.writeToken("protocol=" + config.ProtocolVersion)
	digest.writeToken("materializer=" + config.MaterializerVersion)
	return digest
}

// writeToken appends one length-prefixed token.
//
// The length prefix is what stops two different token sequences from hashing
// alike: without it, adjacent tokens could be re-split at a different boundary
// and hash to the same value.
func (d *rebuildDigest) writeToken(token string) {
	var prefix [8]byte
	binary.BigEndian.PutUint64(prefix[:], uint64(len(token)))
	_, _ = d.hash.Write(prefix[:])
	_, _ = d.hash.Write([]byte(token))
}

func (d *rebuildDigest) writeEvent(input indexstore.ReplayInput) {
	d.writeToken(fmt.Sprintf("event=%s:%s:%s:%s",
		input.Event.EventID, input.Event.RawDigest,
		input.Authorization.Resolution, input.Authorization.DecisionDigest))
}

func (d *rebuildDigest) sum() string { return hex.EncodeToString(d.hash.Sum(nil)) }
