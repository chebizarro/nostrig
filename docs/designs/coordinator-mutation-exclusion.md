# Coordinator mutation exclusion: what serializes a task mutation

`nostrig-fc7r`. Surfaced by `nostrig-mdop`, which observed that the
comment-mutation compare-and-set is guarded by `relayMutationLock`
(`internal/taskfabric/relay.go:69`), a process-local `sync.Mutex`, and asked
whether a horizontally-scaled coordinator therefore has no serialization on the
check.

This document is the answer, and it corrects the premise the question was built
on before answering it.

## The premise was wrong in the direction that matters

`relayMutationLock` is **not** the defense. It is a latency optimization that
keeps one process from doing obviously wasted work — two goroutines fetching the
same task state, both planning a mutation, one of them then throwing its plan
away. If it were deleted tomorrow, no mutation would become unsafe; some would
become slower and would fail later than they fail now.

The defense is a compare-and-swap at the durable write site, and there are two
of them, one per resource family. Both are **cross-process**, because both are
enforced by something outside the Go heap: a kernel lock on an inode, or a SQL
transaction.

This distinction is the whole answer. "Atomic within one coordinator only" is
true of the mutex and false of the system.

## What actually serializes each resource

| Resource | Exclusion at the durable write site | Cross-process? | Cross-host? |
| --- | --- | --- | --- |
| Task checkpoint | `JSONMaterializerStateRepository.Store` compares the stored `CheckpointID` against the caller's base under `flock(LOCK_EX)` (`internal/taskfabric/materializer_state.go:208`, lock at `:243`), called from `MutationExecutor.materializeTask` (`internal/taskfabric/dualwrite.go:2292`) | **Yes** — flock is held on the state file's inode | Only if the hosts share a filesystem |
| Memory | `ReplaceMemoryProjection(ctx, record, expectedRevision)`, an optimistic row-revision CAS inside an `indexstore` write transaction returning `ErrProjectionConflict` (`internal/taskfabric/memory_mutation.go:109`) | **Yes** | **Yes** — this is backend-neutral, so it is a real CAS on PostgreSQL |
| Command lifecycle | `CommandJournal` holds `flock(LOCK_EX)` on `commands.json` for every phase transition (`internal/taskfabric/journal.go`), proven across processes by `TestCommandJournalIntakeReservationFlockAcrossProcesses` | **Yes** | Only if the hosts share a filesystem |
| Gate responses, team-policy kinds | None locally, by design: `MutationExecutor` skips materialization for them (`internal/taskfabric/dualwrite.go:1892`) because there is no authoritative local fold to edit; the indexer reduces them from the relay | n/a | n/a |
| V2-authoritative `MutateTask` | None. It publishes to the relay under the mutex and nothing else (`internal/taskfabric/relay.go:212`) | **No** | **No** |

So the memory path already *is* the thing `nostrig-fc7r` proposed building: a
store-level CAS that is honest across processes and across hosts. It is the
established idiom in this codebase, not a new one.

## Decision

**Single-coordinator-per-repository is the deployment story, it is enforced, and
the residual gap is cross-host — which is `nostrig-ntu1`'s decision, not this
one.** `nostrig-fc7r` needs no new lock.

The constraint is enforced in four layers, which are worth naming separately
because they have genuinely different strengths and only one of them is a matter
of operator discipline:

1. **Signed policy, fail-closed.** A coordinated repository must name exactly one
   entry in `coordination.authorities`, and it must be the service signer.
   `RepositoryCoordinationPolicy.EpochAuthority`
   (`internal/protocol/repository_policy.go:65`) refuses zero authorities, two or
   more, and the reserved-but-unimplemented `threshold` and `election` epoch
   policies, all with `ErrCoordinationEpochUnsafe`. Startup fails closed.
   *This constrains the signing identity, not the process count.*
2. **Host-local process exclusion.** `manifest serve` takes an `flock` on
   `--instance-lock` before dialing the relay (`cmd/manifest/main.go:773`), so a
   second process sharing the state directory refuses to start. This is **opt-in**:
   `acquireInstanceLock("")` returns a no-op (`cmd/manifest/instance_lock.go:15`),
   so the production guarantee lives in the shipped launchers, all four of which
   pass the flag.
3. **Durable compare-and-swap.** The table above. This is what makes a
   *concurrency* bug impossible rather than merely unlikely, and it is the layer
   `nostrig-mdop` did not see.
4. **Operator discipline, cross-host.** Two hosts with the same Signet key and
   separate filesystems defeat layers 2 and 3 and satisfy layer 1. `docs/deployment.md:254`
   already states the rule — "enforce **one enabled host per Signet identity**",
   fence the old host before failover — and already says automatic leader
   election is deferred.

Layer 4 is the entire remaining gap, and it is a distributed-lease problem, which
is exactly the authority model `nostrig-ntu1` exists to decide. Building a
distributed lock under `nostrig-fc7r` would be building the mechanism before the
policy that says who may hold it — and `nostrig-ntu1` is explicit that nothing
should ship under that banner before the authority decision.

## Why task state does not get a PostgreSQL CAS

`nostrig-fc7r` proposed moving the task CAS into the store now that
`nostrig-2e0h` has landed PostgreSQL. That would be *dishonest protection*, for
two independent reasons.

**The index store is not on the mutation write path.** It is a read-side
projection. `docs/designs/hosted-postgres-index-store.md` is explicit that the
hosted split is one write coordinator that folds relay events and read replicas
that serve the projection, and `cmd/manifest-indexer` bears this out: it has no
signer and no publisher, only a relay subscription and a store. `nostrig-2e0h`
therefore did **not** introduce a second mutation writer. It introduced read
scale. A CAS placed there would guard a projection while the events that decide
the projection went out unguarded.

**The task fold's durable state is not projection data.** What
`materializer-state.json` holds is the exact checkpoint/replay-basis pair that
lets the frozen materializer continue without bounded-incomplete semantics. It
is host-local dual-write state, backed up and restored as one generation
alongside `outbox.json` and `commands.json` (`docs/deployment.md`, state
inventory). Memory's projection genuinely lives in the index and correctly CASes
there; the task fold's basis does not, and relocating it to make the CAS look
more impressive would move state across a backup boundary for no correctness
gain.

## What actually happens if layer 4 is violated

Worth writing down, because the failure is not the one the bead assumed and it is
not uniformly benign.

Two coordinators sharing a key on separate filesystems both pass `checkTaskBase`
against the same base and both commit locally, because neither can see the
other's state file. Then:

- **Operation events both survive.** Comments are appends. Both reach the relay,
  and a replay from the relay converges deterministically. Nothing is lost.
- **Checkpoint and compatibility projections do not.** `CAS_CP_STATE` is kind
  30900, an *addressable latest-wins* record. Both coordinators publish one for
  the same coordinate, and the relay keeps whichever arrived later. The folds
  diverge from each other and one of them diverges from the relay.
- **Concurrent identical edits are the good case** — two admins making the same
  change converge on the same state and nobody notices.
- **Concurrent conflicting edits are a real lost update.** Two different status
  transitions from the same base both publish; the latest-wins projection picks
  one, and the loser's intent disappears without a `ConflictError` ever having
  been raised. This is silent, which is what makes it worth the operational rule
  rather than a footnote.

Recovery in every case is a rebuild from the relay's operation stream, which the
disposable-projection contract already guarantees. The damage is bounded and
repairable; it is not corruption.

## What is pinned by tests

The point of `nostrig-fc7r` was to stop *assuming* the exclusion and start
proving it, since prior remediation items in this repository have repeatedly
found "we thought this was single-X" premises to be wrong on measurement.

- `TestMaterializerStateCASExcludesSecondCoordinatorProcess`
  (`internal/taskfabric/materializer_state_process_test.go`) releases two real OS
  processes at a barrier, each holding a different checkpoint for one task and
  each citing the same base. Exactly one may store; the other must receive a
  typed `MaterializerStateConflictError`, and the durable file must hold the
  winner's bytes. Disabling the CAS makes it report two winners.
- `TestMaterializerStateCASNamesTheWinningCheckpoint` pins that the loser is told
  *which* checkpoint won, so it can rebase rather than retry blindly.
- `TestShippedServeLaunchersTakeTheInstanceLock`
  (`cmd/manifest/single_active_launcher_rule_test.go`) discovers every Dockerfile,
  Compose file, and systemd unit by shape and fails on any that starts `serve`
  without `--instance-lock`. Because layer 2 is opt-in, an edit to a launcher is
  the realistic way the constraint breaks silently; this is the guard against it.
- `TestEmptyInstanceLockPathIsANoOpGuard` states the opt-in fact as an assertion
  rather than leaving it as a comment.

Pre-existing coverage carries the rest: `EpochAuthority`'s fail-closed refusals
(`internal/protocol/repository_policy_test.go`,
`internal/coordination/authorizer_test.go`), `TestInstanceLockExcludesSecondHolder`,
and `TestCommandJournalIntakeReservationFlockAcrossProcesses`.

## The class, and the sites this does not cover

The class is **read-check-then-write compare-and-set on a coordinator-held
revision, where the check and the write are separate operations**. Fixing only
the comment path would have been a narrow fix to a wide shape, so the shape is
enumerated here.

`checkTaskBase` (`internal/taskfabric/atomic.go:218`) is the check, and it has
twelve direct call sites: `serve.go:585,658,778,841,888,935`, `relay.go:306,525`,
and `linked_mutation.go:98,101,136,151`. Two further sites reach it indirectly by
handing it an `ExpectedBaseEventID` (`molecule_lifecycle.go:191,232`).
`relayMutationLock` wraps thirteen regions across
`relay.go`, `linked_mutation.go`, `molecule_mutation.go`, and
`molecule_lifecycle.go`, keyed by author plus task, queue, coordination, or
molecule-run identity.

Every one of those whose write lands through `MutationExecutor.materializeTask`
is covered by the durable CAS above — the check may be stale, but the write that
would act on a stale check is refused. What is **not** covered, and is not
covered by this decision:

1. **The V2-authoritative `MutateTask` path** (`relay.go:212`). It publishes
   straight to the relay with no durable CAS. This is intentional and bounded:
   `docs/deployment.md` promotes deployments shadow → dual-write →
   V3-authoritative, and only the last has a fold to protect. A V2-authoritative
   deployment relies on layers 1, 2 and 4 alone.
2. **Gate responses and team-policy resource kinds** (`dualwrite.go:1892`). These
   are deliberately not materialized locally; their canonical projection is the
   indexer's fold of relay events. Their concurrency story is the fold's
   determinism, not a CAS, and it is a different question from this one.
3. **Queue and coordination records** (`relay.go:812,869,876,1138`). These are
   serialized by the mutex and, for claims, by the flocked `CommandJournal`. The
   three-worker canary in `docs/deployment.md` is the operational proof that
   exactly one grant is issued. A durable CAS on queue records specifically has
   **not** been demonstrated cross-process the way the task checkpoint now has.
   That is the one honest loose end of this decision: the claim path is believed
   safe on the strength of the journal flock and the canary, not on a
   measurement of the kind this document insisted on everywhere else. It wants
   its own bead and its own two-process test, and until it has one it should be
   read as assumed rather than proven.
