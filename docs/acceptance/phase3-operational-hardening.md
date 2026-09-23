# Phase 3 acceptance ledger — Operational hardening

Workstream `nostrig-3j4`, closed by `nostrig-cok7`.
Suite: [`test/acceptance/opshardening`](../../test/acceptance/opshardening) —
`make acceptance-ops-hardening`, included in `make check`.
Design index: [operational-hardening-rollout.md](../designs/operational-hardening-rollout.md).

## Criterion

| Criterion | Result | Evidence |
| --- | --- | --- |
| Hosted service loss does not prevent reconstruction from team-selected relays and backups | **PASS** | `TestJourney1ReconstructionAfterTotalHostedServiceLoss` |

## Journeys

| # | Assertion | Result | Test |
| --- | --- | --- | --- |
| 1 | Total loss (coordinator handles discarded, both relays stopped, both index directories deleted and asserted gone) then reconstruction from one archive with no network: projections byte-identical at the same evidence frontier | **PASS** | `TestJourney1ReconstructionAfterTotalHostedServiceLoss` |
| 1 | A revived relay converges rather than moving the reconstructed projection | **PASS** | same |
| 1 | Deep verification of the reconstruction finds no drift | **PASS** | same |
| 1 | Multi-relay contribution evidence records the second relay's exclusive events | **PASS** | same |
| 1 | A single flipped archive byte is refused with the chunk-chain break stated | **PASS** | `TestJourney1TamperedArchiveIsRefused` |
| 2 | A relay killed mid-publish leaves the write acknowledged by a surviving relay **and** byte-identically retained in the durable outbox | **PASS** | `TestJourney2RelayFailoverKeepsEveryWrite` |
| 2 | The report names acknowledging and pending relays rather than implying pool-wide reach; the quorum error states the write landed | **PASS** | same |
| 2 | The outbox survives a publisher restart with the event still byte-identical | **PASS** | same |
| 2 | Reads under partial pool availability withhold completeness and open an attributed gap for the dead relay | **PASS** | `TestJourney2PartialPoolReadsDeclareTheirGaps` |
| 2 | A relay that answers `OK:false` is recorded distinctly from a relay that is gone | **PASS** | `TestJourney2RelayRefusalIsNotAnOutage` |
| 3 | A signed owner-published budget refuses a high-cost operation with the exact ceiling, the budget revision, and a retry-after | **PASS** | `TestJourney3SignedAbuseBudgetRefusesAHighCostOperation` |
| 3 | The refused operation leaves no half-state (no archive written) | **PASS** | same |
| 3 | The budget replenishes after its stated retry-after | **PASS** | same |
| 3 | A repository with no signed budget is unlimited, not refused | **PASS** | `TestJourney3AbsentBudgetIsNotAZeroCeiling` |
| 4 | Injected drift is detected and named; a clean corpus verifies clean | **PASS** | `TestJourney4CorruptionIsNamedThenRecovered` |
| 4 | Rebuild recovers byte-identically, and byte-identically to a fresh build of the same corpus | **PASS** | same |
| 4 | Retained events are untouched by projection corruption | **PASS** | same |
| 5 | One tenant's fold panic is contained and attributed to that repository | **PASS** | `TestJourney5OneTenantsCatastropheDoesNotTouchAnother` |
| 5 | The other tenant serves byte-identically, keeps its generation, accepts new writes, and verifies clean | **PASS** | same |
| 5 | The broken tenant then recovers by rebuild from its own retained events | **PASS** | same |

## Supporting unit-level proofs

| Property | Test |
| --- | --- |
| Restore reconstructs byte-identical projections after the source index is deleted | `internal/backup.TestReconstructionFromArchiveProducesByteIdenticalProjections` |
| A real mid-fold process kill recovers without drift | `internal/indexer.TestProcessKilledMidFoldRecoversWithoutDrift` |
| A rogue metric label cannot explode series | `internal/metrics.TestRogueLabelCannotExplodeSeries` |
| Concurrent budget guards cannot double-spend one token | `internal/abusebudget.TestConcurrentGuardsCannotDoubleSpendOneToken` |
| The abuse budget is owner-only, with no grant path | `internal/coordination.TestAbuseBudgetIsOwnerOnly` |
| A withheld scan records the same coverage gap an outage would | `internal/indexer.TestWithheldScanRecordsTheSameGapAnOutageWould` |
| A rebuild streams a corpus far above its ceiling in bounded memory | `internal/indexer.TestRebuildStreamsCorpusFarAboveItsCeilingInBoundedMemory` |
| A streaming rebuild's answer does not depend on where pages break | `internal/indexer.TestStreamingRebuildIsIndependentOfPageSize` |
| A corpus above a local ceiling is reported, not refused | `internal/indexer.TestRebuildAboveItsCeilingStreamsAndReportsTheAdvisory` |
| Breaker state survives restart | `internal/nostr.TestBreakerStateSurvivesRestart` |

## What this ledger does not claim

Stated so a reader does not infer more than was tested. Each has a reason and,
where it is work rather than a boundary, a bead.

- **No coordinator HTTP process** is started by this walk. "Kill the
  coordinator" discards in-process handles and reopens from disk, which is what
  a restart does to this subsystem. The coordinator's serving surface is covered
  by `test/acceptance/team`.
- **Physical multi-tenant isolation is not claimed.** Repositories share one
  SQLite file; logical isolation is proven, and a corrupt file or full disk
  affects every tenant on that index. One index per tenant is a deployment
  choice.
- **A streaming rebuild is still bounded by its largest single entity**
  (`nostrig-gcxv` closed the corpus-sized bound). The fold holds one entity's
  history at a time plus the inputs no per-entity fold consumes; it does not
  hold the corpus. A single entity with a pathological history is therefore
  still the bound, and `RebuildResult.PeakEntityInputs` reports it rather than
  leaving it to be inferred.
- **Index compaction is auditable and survives a backup** (`nostrig-jifg`,
  `nostrig-v4zf`, `nostrig-2xpy`). A compaction proves the projection unchanged
  before deleting anything and refuses otherwise; deletion is authorized by an
  owner-signed append-only `retention/compact` record every reader folds; and an
  archive of a compacted repository restores to byte-identical projections, with
  a relay re-serving the pruned events unable to move them
  (`TestJourney1ReconstructionOfACompactedRepository`). Two limits are stated
  rather than closed in `docs/designs/backup-restore-archive-v1.md` §9: a
  compaction landing between the backup's two corpus passes refuses the archive
  rather than surviving it, and two operators compacting one repository converge
  on projections but not on which bytes each still holds.
- **Multi-region replication is not built, by decision** (`nostrig-ntu1`): who
  wins a divergence is a signed coordination-authority question, and the answer is
  [Fork-Per-Region](../designs/multi-region-fork-model.md) — a second region is a
  separate deployment with its own epoch and signer, not a replica. Active-active
  replication under one authority is declined.
- **Deep verification does not compare every family record by record.**
  `DeepVerifyUncoveredFamilies` names the owner-signed singletons it re-derives
  without per-record comparison; a rule test fails if that list drifts.
- **Relay-state durations are sampled**, not exact, to keep telemetry out of the
  path that decides whether to attempt a relay.
