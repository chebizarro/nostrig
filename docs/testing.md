# Production test strategy

This document audits the engineering brief's required production coverage. It
separates deterministic component evidence from the manual live acceptance
harness so a skipped ceremony is never reported as a pass.

## Commands

| Command | Coverage |
| --- | --- |
| `make test` | Default unit, component, hostile-corpus, contract, replay, restart, and pagination tests |
| `make race` | Entire Go suite with the race detector |
| `make fuzz-smoke` | Both native Go fuzz targets, one at a time, for a bounded checked-in-corpus smoke run |
| `make acceptance-contract` | Validates the twelve-step three-agent scenario contract |
| `make acceptance-smoke` | Compiles the tagged live harness; live cases skip without explicit environment |
| `make test-full` | Test, vet, race, fuzz smoke, contract, and tagged-harness compile/skip |
| `make acceptance-live` | Operator-triggered disposable-relay and Signet ceremony; required environment must be present |

### Race/checkptr compatibility

The pinned `fiatjaf.com/nostr` optimized serializer is not checkptr-compatible
when the race runtime instruments it. Plain `go test -race ./...` can therefore
crash inside the dependency rather than report a Manifest race. The supported
race command is:

```sh
go test -race -gcflags=all=-d=checkptr=0 ./...
```

This disables checkptr only; race instrumentation remains enabled across the
suite. `make race`, `make check`, and `make test-full` use this form.

### Local daemon and real-filesystem fixtures

The local workspace and daemon tests are deterministic and do not require a live relay. `internal/workspace` constructs real temporary Git repositories and linked worktrees to prove main-worktree marker sharing, nearer linked-worktree overrides, nested/symlink discovery, canonical lock identity, strict configuration, and index-path confinement. These cases use the platform `git` executable and skip only when it is unavailable.

`internal/localdaemon` uses a controlled relay source and real temporary SQLite stores to exercise initial verified rebuild, the three stream subscriptions per relay, cursor-backed reconnect, bounded jitter/backoff, readiness degradation, redaction, stale-heartbeat liveness, and cancellation without worker/subscription leaks. `cmd/manifest` adds real-filesystem CLI fixtures for workspace/default precedence, explicit outside-workspace operation, shared sync/daemon lock contention, complete refresh ordering, and incomplete-refresh compatibility preservation.

Focused commands:

```sh
go test ./internal/workspace ./internal/localindex ./internal/localdaemon ./internal/indexer ./cmd/manifest
go test -race -gcflags=all=-d=checkptr=0 ./internal/workspace ./internal/localindex ./internal/localdaemon ./internal/indexer ./cmd/manifest
```

These fixtures prove local contracts and supervisor behavior, not external relay availability. A real relay reconnect ceremony belongs in the explicitly configured live harness.

## Requirement audit

| Brief requirement | Evidence |
| --- | --- |
| Every authorization matrix cell | `TestAuthorizationRoleMethodMatrixEveryCell` enumerates all 77 role/method cells independently. `TestAuthorizationMatrix` and the remaining authz tests cover field restrictions, repositories, audit failure, reviewer, and quality behavior. |
| Event and ContextVM property/fuzz tests | `FuzzContextVMIntentEventJSON` and `FuzzContextVMResponseEventJSON` are native Go fuzzers. `testdata/fuzz/` contains Go-native seed corpora; `testdata/contextvm/` is the checked-in malformed/hostile regression corpus. |
| Claim race | `TestAtomicClaimHundredWayRaceAndWinnerRetry`. |
| Update race | `TestAtomicUpdateHundredWayRace`. |
| Queue race | `TestQueueReservationHundredWayAcrossHandlers`. |
| Cache race | `TestConcurrentReadOnlyCacheMergeIsDeterministic` proves shared immutable projection inputs are deterministic and race-free. Cache files are single-owner snapshots; concurrent writers are not claimed or exercised. |
| Outbox race | `TestConcurrentOutboxPublishSnapshotAndRecovery` concurrently publishes, snapshots, and recovers the durable spool. |
| Deterministic replay | `TestReplayCreateUpdateDeleteHundredTimesMutatesOnce`, request-ID conflict tests, and `TestHistoricalBackfillCatchesUpExactlyOnce`. |
| Restart at mutation phases | `TestRestartAfterStateBeforeResponseRepairsCachedResponse`, `TestRestartAtEveryCommandPhase`, and `TestReliablePublisherRestartDrainsOnlyMissingRelay`. |
| Two-relay behavior | Existing reliable-publisher quorum, partial-failure, and restart tests use two required relays. |
| Three-relay behavior | `TestThreeRelayPublisherQuorumAndRecoveryMatrix` covers quorum with one failure, sub-quorum with two failures, durability, and recovery without retrying acknowledgements. |
| Partial relay failure | Existing mirror/sub-quorum tests plus the three-relay matrix; the tagged live harness repeats it against disposable WebSocket relays. |
| Signer disconnect/reconnect | `TestLiveSignetDisconnectReconnect` in the `manifest_acceptance` build-tag lane (the legacy `nostrig_acceptance` tag remains accepted) stops Signet, proves outage failure, restarts, reconnects the same client identity, and signs again. It only runs with explicit outage-control permission. |
| Malformed and hostile events | `TestMalformedAndHostileContextVMEventCorpus` runs the checked-in corpus on every ordinary test invocation and proves unsigned hostile responses never authenticate. |
| Pagination above 500 tasks | `TestFetchManyPaginatedReturnsMoreThanFiveHundredEvents` and `TestRelayBackendLoadExportReturnsMoreThanFiveHundredTasks`. |
| Live disposable relay plus Signet | `test/acceptance/compose.yaml`, `live_test.go`, and its README provide the tagged/manual harness. CI compiles it but does not count a skip as a live pass. |
| Three-agent end to end | `contracts/three-agent-v1.json` records all twelve required milestones and `TestThreeAgentAcceptanceContract` validates the scaffold. The live ceremony belongs to bead `nostrig-crm` and is intentionally not run here. |
| Gastown round trips | `TestGastownTypedDependencyMutationRoundTripsCanonicalState`, `TestGastownContextVMDispatchCompletionAndPerTaskCloseGates`, and invalid-update/reassignment coverage. |
| Comment migration and Beads interchange | `TestCommentsMigrationExportAndRebuildAcceptance` covers deterministic embedded-v2 import planning, native threaded comment and note creation, concurrent signer edit plus moderator delete, active-generation indexing, rebuild digest/JSONL parity, asserted migration provenance, deletion audit, lossy note export, and proof that kind-30900/checkpoint content contains counts but no bodies. Renderer unit tests cover native/imported/legacy collision precedence, stable ordering under row permutation, caller immutability, and strict refusal of missing or incomplete projections. |
| Unified Beads interchange | `TestExportPortableAndFullGoldensAreDeterministic` freezes portable/full bytes, exact counts/hash, child duplication, and no invented history. Export tests cover real SQLite generation evidence, aliases, collision precedence, bounds, cancellation, incomplete refusal, and atomic destination preservation. Import tests cover exact-byte bounded streaming, deterministic title deduplication, forward references, prepare-all-before-apply, typed signed mutation routing, immutable provenance, batch summaries, and migration compatibility. Revert coverage includes deterministic repository-scoped identities, exact prior-memory restoration, superseded winner preservation, created-task post-edit refusal, immutable revert counts, and `TestSignedCompensationPreservesUnrelatedPostImportEdit`, which performs signed import planning, an intervening edit, and compensation while retaining that edit. CLI/method tests freeze command registration, roles, transient plan versus durable apply, and `--no-wait` refusal. |
| History/query/diff CLI | `TestIndexedTaskCLIEnvelopesTextAndQueryCountParity` exercises show/list/count/search text and every v1 envelope against a real SQLite projection. `TestIndexedTaskCLIHistoryRevisionDiffAndStableErrors` covers conflict-loser audit, event/active revision diff, invalid selector/cursor combinations, not-found, incomplete evidence, and opt-in qualified output. `TestTaskCLILocalRelayDiffIsQualifiedAndDoesNotMutateIndex` runs the verified relay path through an isolated transient index and proves authoritative parity plus byte-identical local storage. Indexstore conformance and search-mode tests separately prove typed predicate count parity and FTS5/fallback result identity. |
| Hygiene stale/lint | `runHygieneContract` in the reusable indexstore conformance suite proves activity ordering, nil history, effective-attempt selection, allowed/applied filtering, generation isolation, and scan-limit refusal for every backend, while `internal/indexstore/sqlite/hygiene_test.go` corrupts projection revision, flattened identity, canonical JSON, and event kind. `internal/hygiene` unit tests cover every activity/timestamp/status boundary, the frozen lint rule table, fenced and non-ATX headings, proof-token stability, and the rule that incomplete evidence never reports pass. `TestStaleCLIEmitsVersionedEnvelopeTextAndHygieneExit`, `TestLintCLIEmitsVersionedEnvelopeTextAndHygieneExit`, and their sibling tests exercise both v1 envelopes, text ordering, flag validation, exit 8 on authoritative findings, and exit 7 on unproven evidence against a real SQLite projection. |
| Hygiene orphans/doctor | `internal/hygiene` unit tests cover identifier boundary matching, canonical-over-alias precedence, terminal-task identifier reservation, ambiguity, commit deduplication, every incomplete-scan reason, all schema/integrity/coverage/pending/dependency/policy/relay diagnostic codes, doctor status precedence, snapshot drift, and relay probe concurrency/timeout/partial-observation rules. `TestCommandGitScannerScansRealReachableHistory` and `TestCommandGitScannerMarksShallowRepositoriesIncomplete` build throwaway Git repositories with merge commits and adversarial identifier prefixes when git is available. `internal/indexstore/sqlite/diagnostics_test.go` opens current, unmigrated, old, too-new, checksum-drifted, non-contiguous, and physically corrupt fixtures read-only. `TestDoctorCLIDiagnosesOldAndCorruptDatabasesWithoutModifyingThem` byte-compares the database before and after diagnosis. |
| Hygiene stats/preflight | `internal/hygiene` unit tests cover every grouping sentinel, numeric priority ordering, all six activity buckets including exact lower boundaries and future/unknown values, empty groupings serialized as arrays, readiness-derived counts, refusal to infer readiness without an engine, incomplete-graph and mismatched-proof refusal, and empty-population handling. Preflight tests assert exactly one store transaction, one graph load, one Git scan, and one external probe set, a fixed component order, one shared evaluation instant across all four components, incomplete-dominates-fail precedence, and `not_executed` components publishing no report. `TestEvaluateSnapshotMatchesEvaluateWithoutReloadingTheGraph` and `TestCheckHygieneSnapshotMatchesCheckHygieneWithoutReloading` prove the new snapshot-scoped dependency entry points are byte-equivalent to the loading ones against the real engine and validator. `TestAllSixHygieneCommandsAreRegistered` asserts every command exposes the same shared flag surface. |

## Live harness boundary

The default and extended CI suites provide deterministic component evidence.
They do not claim real relay protocol or Signet availability. The live lane uses
three disposable relay containers and builds Signet from the sibling `nostrc`
source checkout. It requires throwaway custody keys and an explicitly provisioned
NIP-46 bunker URI. See `test/acceptance/README.md`.

The live tests cover actual two- and three-relay publication, partial relay
failure, and Signet disconnect/reconnect. The three-agent contract is only
scaffolding in this bead; `nostrig-crm` owns executing and recording that
ceremony.
