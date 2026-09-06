package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/abusebudget"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// workspaceRelayHealth returns the process-wide per-relay state machine backed
// by the workspace's durable health document.
//
// It is a singleton because the document is the shared opinion: a scan and a
// publish in the same process that each held their own machine would write over
// each other's view of the same relay, and the last writer would win by accident
// rather than by evidence. The file lock protects across processes; this
// protects within one.
var (
	relayHealthOnce sync.Once
	relayHealth     *nip34.PoolHealth
	relayHealthErr  error
)

// workspaceAbuseGuard builds a budget guard over the workspace's durable bucket
// document and the caller's index handle.
//
// The BUCKET STORE is a process-wide singleton because it owns the file lock
// that makes spending atomic. The GUARD is not, and deliberately so: it reads
// the signed ceiling through an index handle whose lifetime belongs to one
// command, and a cached guard would go on consulting a store that command has
// already closed. Spending stays correct across guards because every check is a
// locked read-modify-write of the shared document, not of in-memory state.
var (
	abuseBucketsOnce sync.Once
	abuseBuckets     *abusebudget.BucketStore
	abuseBucketsErr  error
)

func workspaceAbuseBuckets() (*abusebudget.BucketStore, error) {
	abuseBucketsOnce.Do(func() {
		path := abusebudget.BucketPathFor(defaultOutboxPath())
		if path == "" {
			return
		}
		abuseBuckets, abuseBucketsErr = abusebudget.OpenBucketStore(path)
	})
	return abuseBuckets, abuseBucketsErr
}

func workspaceAbuseGuard(store indexstore.Store) (*abusebudget.Guard, error) {
	buckets, err := workspaceAbuseBuckets()
	if err != nil || buckets == nil {
		return nil, err
	}
	return abusebudget.NewGuard(abusebudget.Options{
		Source: abusebudget.IndexBudgetSource{Store: store}, Store: buckets,
	})
}

// checkAbuseBudget refuses a high-cost operation that exceeds the repository's
// signed ceiling.
//
// The two failure modes are deliberately opposite, and the distinction is
// whether this process is enforcing at all:
//
//   - The guard cannot be CONSTRUCTED (no writable state directory, no bucket
//     document). This process is not enforcing budgets, which is the same
//     posture as a repository that published none. It proceeds, and says so on
//     stderr rather than silently: an operator should learn that their ceilings
//     are not being applied here.
//   - The guard is constructed and the SPEND cannot be recorded. This process IS
//     enforcing and has just failed to account for an operation. Proceeding
//     would make the ceiling unenforceable by breaking one file, so it refuses.
func checkAbuseBudget(cmd *cobra.Command, ctx context.Context, store indexstore.Store, repository string, operation protocol.AbuseBudgetOperation) error {
	guard, err := workspaceAbuseGuard(store)
	if err != nil || guard == nil {
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(),
				"warning: abuse budgets are not enforced here: %v\n", err)
		}
		return nil
	}
	if _, err := guard.Check(ctx, repository, operation); err != nil {
		if errors.Is(err, abusebudget.ErrBudgetExceeded) {
			return exitError(exitRejected, err)
		}
		return err
	}
	return nil
}

func workspaceRelayHealth() (*nip34.PoolHealth, error) {
	relayHealthOnce.Do(func() {
		path := nip34.RelayHealthPathFor(defaultOutboxPath())
		if path == "" {
			return
		}
		store, err := nip34.OpenRelayHealthStore(path)
		if err != nil {
			relayHealthErr = err
			return
		}
		relayHealth, relayHealthErr = nip34.NewPoolHealth(nip34.HealthOptions{Store: store})
	})
	return relayHealth, relayHealthErr
}
