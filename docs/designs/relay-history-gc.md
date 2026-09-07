# Relay-history GC and index compaction

`nostrig-jifg`. Surfaced by the `nostrig-u7yf` audit: the retained-event log
grows without bound and nothing owned a policy for pruning it.

**Status: partial. The retention policy, the safety engine, and the deletion
mechanism are built and proven. The signed compaction record and the archive
extension are designed here and NOT built** — see §7, which says exactly what is
missing and why stopping there was the right boundary.

## 1. Why the obvious design is wrong

The brief's own formulation is that GC removes events "whose contribution to
every current projection is superseded by a later retained event". Applied
literally that is unsafe, and the reason is the shape of this system's history.

Operations are causally chained: an operation names its parents, and the
materializer quarantines an operation whose parents it has not seen. Delete a
superseded field-set and the operation that superseded it becomes an orphan
waiting on a parent that no longer exists. The projection does not merely lose a
value — the whole task stops folding.

So "superseded" is not sufficient. Something must carry the deleted events'
contribution forward in a form the fold can start from.

## 2. Checkpoints are the thing that makes deletion safe

This system already has that something. A task checkpoint is a signed snapshot
of a task's folded state, and `materializer.RestoreTask` seeds a fold from one.
A checkpoint with an **exact replay basis** additionally records, in
`ReplayBasis.Nodes`, precisely which events it folded.

That gives the rule:

> An event is a compaction candidate only if a retained, selected, exact-basis
> checkpoint already incorporates it.

An event under such a checkpoint can be deleted because a fold seeded from the
checkpoint reaches the same state without it. An event not under one cannot be
deleted at any age, and `CompactionPlan.SkippedUncheckpointed` counts those so
an operator can tell "nothing is old enough" from "nothing has been
checkpointed" — two very different situations with the same empty plan.

Checkpoints themselves are never prunable. The store refuses to delete an event
present in `checkpoint_candidates` or `memory_snapshot_candidates`, because
removing the basis would leave a task whose remaining events fold from nothing.

## 3. The safety criterion is the criterion, not a rule about it

A rule like §2 is an argument that deletion is safe. Arguments about
data-destroying operations are worth exactly as much as their weakest unexamined
case — a cross-family reference, an intake decision pinning a revision, an
entity family nobody thought about.

So the rule only *proposes*. What decides is:

> Fold the corpus **without** the candidates into a throwaway shadow generation,
> and compare the repository projection snapshot, byte for byte, against the one
> being served. Delete only if they are identical.

This is the `qwd8` reconstruction property asked directly of exactly the events
at risk. It reuses the shadow-generation machinery `verify --deep` already uses,
and it reuses the *same* fold — the exclusion is a filter on the same streaming
scan the real rebuild reads (`nostrig-gcxv`), not a parallel "what if" path. A
separate simulation path could only ever prove that two code paths agree.

Order is the whole design: **plan → prove → delete**. Nothing is removed before
the projection is proved unchanged without it, so a compaction that would have
destroyed load-bearing history refuses while that history still exists. There is
no path that deletes first and checks after, because there is no way back from
one.

`TestCompactionRefusesToDeleteALoadBearingEvent` proves it by mutation: a plan
is hand-built naming events that *are* load-bearing, and the verification
refuses while the events remain retained.
`TestCompactionRemovesCheckpointedHistoryAndPreservesProjections` is the
positive case, without which every refusal would be vacuously true.

## 4. Retention policy is signed state

`manifest.retention-policy.v1`, entity type `retention-policy`, one replaceable
`current` lineage per repository, **owner-signed with no grant path**.

```json
{ "schema": "manifest.retention-policy.v1",
  "repository": "...", "policy": "...", "policy_event_id": "...",
  "windows": [ { "family": "task-operation", "retain_days": 90 } ] }
```

Three decisions worth stating:

- **Absent means keep forever**, and a family absent from the table is kept
  forever. Nothing inherits a default. Inventing a window for a repository that
  never asked for one would start deleting signed history on nobody's
  signature. A compaction against a repository with no policy **refuses loudly**
  rather than reporting "0 events" — an operator told nothing was removed would
  reasonably conclude their history is already minimal.
- **Owner-only, no delegation.** This is narrower than sla-policy and matches
  abuse-budget, for a stronger version of the same reason: a delegated
  administrator who could publish a retention policy could authorize deleting
  the evidence of their own actions. `TestRetentionPolicyIsOwnerOnly`.
- **A floor of 30 days and a closed family vocabulary.** A leaked owner key must
  not be able to publish a window that erases everything on the next compaction;
  the worst it can do is authorize deleting history older than the floor. The
  family vocabulary is closed to `task-operation` and `comment-operation`
  because those are the families a checkpoint can supersede — a window naming a
  family no enforcer can safely prune would read as policy while granting
  nothing.

## 5. What deletion costs, stated

Deleting an event necessarily deletes the durable evidence keyed to it:
`authorization_evidence`, `event_relay_observations`, `event_quarantine`,
`event_generation_dispositions`. All of these are declared `ON DELETE RESTRICT`
against `valid_events` precisely so no ordinary write can remove them, and
compaction names them explicitly rather than relaxing the constraint — a
RESTRICT some other writer could trip over by accident would stop being a
guarantee.

**After a compaction the index can no longer say which relay served a pruned
event, or what this workspace decided about it.** That loss is real. It is why a
compaction must itself be a signed, retained record (§7), and it is stated here
rather than discovered later.

Two further consequences:

- **A full-history rebuild of a compacted task is no longer possible.** Only the
  checkpoint-seeded modes are, which is why the verification folds under
  `RebuildAuto`.
- **The archive's two-pass consistency argument is weakened.**
  `backup-restore-archive-v1.md` §3 justifies its two passes partly with
  "retained events are never deleted". That is no longer unconditionally true.
  It still holds for any archive not racing a compaction, and compaction takes
  the repository gate; making the relationship explicit is part of §7.

## 6. What is built

| Piece | Where |
| --- | --- |
| Signed retention policy: schema, validation, owner-only authority, store, fold, rebuild | `protocol/retention_policy.go`, `coordination/retention_policy.go`, `indexstore/{,sqlcore/}retention_policy.go`, `indexer/retention_policy.go`, migration 0027 (both backends) |
| Candidate planning from policy + checkpoint coverage | `indexer/compaction.go` `planCompaction` |
| Simulate-and-compare safety engine | `indexer/compaction.go` `verifyCompaction` |
| Plan → prove → delete, under the repository round | `indexer/compaction.go` `CompactRepository` |
| Deletion of events and their evidence, cross-repository refusal, seed refusal | `indexstore/sqlcore/compaction.go` |
| Store contract, run on both backends | `storetest/compaction.go` |

## 7. What is NOT built, and what it would take

Two acceptance criteria are unmet. Neither is stubbed, faked, or half-landed;
the code that exists is coherent and green without them.

### The signed compaction record

**Designed:** a compaction record is an append-only **operation**, not a
replaceable entity — the same shape and for the same reason as `DomainTriage`
(see its comment in `protocol/kinds.go`): it is an audit fact that accumulates,
and a replaceable coordinate would retain only the latest one, making the
history of compactions unrecoverable.

```
domain:  retention        (new OperationDomain, kind 1900, repository-scoped)
payload: manifest.compaction-record.v1
  { policy_event_id, basis_checkpoints[], pruned_events[],
    projection_digest, compacted_at }
```

Signed by the **repository owner**, matching the policy that authorizes it.
`projection_digest` is what makes a restore checkable rather than trusting: a
reader replaying the record asserts it reached the same projection.

**Why not built here:** it needs a new operation domain, a payload schema and
validator, an indexer fold, a signing path, and CLI wiring. `CompactionResult`
already carries every field the record needs, so the remaining work is the event
plumbing rather than any new decision.

### The archive extension and restore replay

**Designed:** a compaction record is an ordinary signed event, so it travels in
the archive's existing `history` section with no format change. What the archive
contract does need is:

1. the header to declare that a compaction has occurred, so a restore's
   completeness is qualified rather than silently narrower than the source's;
2. restore to refuse re-admitting a pruned event a relay later serves —
   quarantined as `pruned_by_compaction` — so a reader that saw more history
   than the compacted source still folds to the same projection. That is the
   "reproduces the pruning deterministically" requirement, and without it a
   restore plus a chatty relay would diverge from its source.

**Why not built here:** it changes the archive contract and the restore path,
both load-bearing for `qwd8`, and doing that without the compaction record to
carry the pruning is not possible.

## 8. Acceptance

| Criterion | State |
| --- | --- |
| Retention policy signed | **met** — `TestRetentionPolicyIsOwnerOnly`, `TestRetentionPolicyRefusesUnsafeWindows` |
| Compaction produces a smaller index | **met** — `TestCompactionRemovesCheckpointedHistoryAndPreservesProjections` |
| ...and a compaction record | **not met** — §7 |
| Restore from archive with the compaction record is byte-identical | **not met** — §7 |
| GC refuses to delete an event still needed, proven by mutation | **met** — `TestCompactionRefusesToDeleteALoadBearingEvent` |

The reconstruction property itself is additionally held in-place: the positive
compaction test asserts the repository projection is byte-identical before and
after events are deleted.
