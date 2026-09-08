# Relay-history GC and index compaction

`nostrig-jifg`. Surfaced by the `nostrig-u7yf` audit: the retained-event log
grows without bound and nothing owned a policy for pruning it.

**Status: complete.** The retention policy, the safety engine, the deletion
mechanism, the signed compaction record, and the archive/restore path that
reproduces a pruning are all built and proven. `nostrig-jifg` landed the first
three; `nostrig-v4zf` landed the record and split planning from deletion (§7);
`nostrig-2xpy` landed the archive extension (§7b), which found that the
reconstruction hole was not the one §7b had predicted.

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
| Signed compaction record: schema, validation, owner-only authority, fold, exclusion, apply | `protocol/compaction_record.go`, `coordination/retention_policy.go`, `indexer/compaction_record.go`, `indexer/compaction.go` |
| Registry surface: `retention-policy/set`, `retention-policy/get`, `retention/compact` | `taskfabric/retention_mutation.go`, `taskfabric/methods.go` |
| CLI: `manifest retention policy-set\|policy-show\|compact --plan\|--sign\|--apply` | `cmd/manifest/retention_cli.go` |
| Signed retention policy: schema, validation, owner-only authority, store, fold, rebuild | `protocol/retention_policy.go`, `coordination/retention_policy.go`, `indexstore/{,sqlcore/}retention_policy.go`, `indexer/retention_policy.go`, migration 0027 (both backends) |
| Candidate planning from policy + checkpoint coverage | `indexer/compaction.go` `planCompaction` |
| Simulate-and-compare safety engine | `indexer/compaction.go` `verifyCompaction` |
| Plan → prove → delete, under the repository round | `indexer/compaction.go` `CompactRepository` |
| Deletion of events and their evidence, cross-repository refusal, seed refusal | `indexstore/sqlcore/compaction.go` |
| Store contract, run on both backends | `storetest/compaction.go` |

## 7. The signed compaction record

Built by `nostrig-v4zf`. A compaction record is an append-only **operation**, not
a replaceable entity, in a new `retention` operation domain under the **existing**
kind 1900. No new event kind was introduced: a compaction record is an operation
in every respect that matters — signed, repository-scoped, append-only, folded
from the retained corpus — so a new kind would add a wire surface without adding
a distinction.

```
domain:  retention        (OperationDomain, kind 1900, repository-scoped)
payload: manifest.compaction-record.v1
  { schema, repository, retention_policy_event_id, basis_checkpoints[],
    pruned_events[], projection_digest, compacted_at }
```

Operation rather than entity is **forced**, not preferred. jifg's argument was
auditability: a compaction is a fact that accumulates, and a replaceable
coordinate retains only its latest revision, so "what was deleted, when, by whom"
would be unrecoverable. The archive makes it a correctness requirement. An
archive built from a repository compacted three times would carry only the third
record, and a restore replaying it would reproduce only the third pruning — every
event the first two removed would be re-admissible, and a restored reader that
later met a relay still serving them would fold a corpus its source could not.

`retention_policy_event_id` is deliberately not called `policy_event_id`. The
operation envelope already carries that name meaning the *repository policy*
revision the operation was authorized under. Two fields with one name at
different nesting levels, meaning different documents, is how a reader comes to
check the wrong one.

Signed by the **repository owner**, with no grant path, on exactly the terms the
retention policy is and for one reason more. The policy says which history MAY
eventually be deleted; the record says which history WAS, and every reader
excludes an accepted record's events from its folds. A delegated administrator
who could publish one could make events vanish from every projection without
holding a key that can delete a byte — the same harm as deletion, with none of
its evidence. `TestCompactionRecordIsOwnerOnly`.

### The three layers

Folding a record deletes nothing, exactly as folding a policy deletes nothing.
The record is authority; the proof is a separate question that only a local
corpus can answer. Three distinct things happen:

| Layer | What it does | Where |
| --- | --- | --- |
| **Authority** | Folds one owner-signed record and records that a deletion was authorized. Deletes nothing. | `indexer/compaction_record.go` `processCompactionRecord` |
| **Determinism** | Every fold excludes the union of every accepted record's pruned set, so a reader still holding the bytes reaches the same projections as one that does not. | `indexer/rebuild.go` `loadRebuildCorpusExcluding` |
| **Reclamation** | Re-proves the byte-identity criterion against *this* corpus, then removes bytes. | `indexer/compaction.go` `ApplyCompactionRecords` |

The determinism layer is the one that makes a compaction reproducible rather than
merely recorded, and it reuses jifg's exclusion seam unchanged. Without it,
"restore from an archive and then sync from a chatty relay" would diverge from
the source it restored — which is precisely the reconstruction property the
archive contract sells.

### The execution seam

`CompactRepository` no longer deletes. jifg's version planned, proved, and
deleted in one call, which made every node that could run a compaction its own
deletion authority: two operators compacting one repository would each remove
history on their own say-so, and no third reader could learn what either had
done.

**The order is unchanged, and it is still the whole design: plan → prove →
delete.** The proof runs in `CompactRepository`, before any record can be signed,
and it runs *again* in `ApplyCompactionRecords` before a byte is removed. A
record is the authority to delete; it can never be the proof that deleting is
safe here, because a record signed against one corpus says nothing about a reader
whose corpus contains a task the compacting node had never seen. A reader that
honoured the signature alone would delete history that is load-bearing for it.
`TestASignedRecordCannotAuthorizeDeletingALoadBearingEvent` proves this by
mutation: an accepted, owner-signed, correctly-folded record naming a
load-bearing event is refused, and the event still exists when it is.

The CLI surface is `manifest retention compact --plan|--sign|--apply`, three
steps because they are three acts by different authorities.

### A registration gap this work closed

`coordination.RetentionPolicySetMethod` named `retention-policy/set` from the day
the retention policy landed, and **nothing registered it**. Every sibling
owner-signed policy — `abuse-budget/set`, `sla/policy-set`, `routing/rules-set`,
`conversation/origins-set` — is in the registry; this one was not. The entity
could be folded and could never be published, so there was no coordinator path to
a retention policy at all, and a compaction refuses without one: jifg's whole
feature was reachable only from tests that hand-built events. `retention-policy/
set`, `retention-policy/get`, and `retention/compact` are now registered, and
`TestEveryRetentionMethodCoordinationNamesIsRegistered` pins them so the gap
cannot silently reopen.

### Bounds

One record carries at most 512 pruned events and 128 basis checkpoints, because
an operation event is capped at `MaxOperationBytes`. A plan larger than that is
truncated to its **oldest** candidates by `(created_at, event_id)` and reports
`Truncated` rather than refusing: refusing would make compaction stop working at
exactly the corpus size that needs it, and splitting one proof across several
records would have each record name a set no single verification covered.

## 7b. The archive extension

Built by `nostrig-2xpy`. The contract is
`docs/designs/backup-restore-archive-v1.md` §3b and §9; this section records what
the prediction here got right and what it missed, because the miss is the
interesting part.

**Right:** a compaction record is an ordinary signed event, and it travels in the
archive's existing `history` section with no format change at all. Nothing had to
be added to carry it, and the chunk chain covers it like any other archived byte
— `internal/backup.TestATamperedCompactionRecordBreaksTheChunkChain` flips one bit
inside the record's own signed bytes and the chain names the frame it broke.

**Right, and built:** the header declares that a compaction occurred. It carries
the record event ids, the pruned-event total, and the seed-basis count, so an
operator can tell a compacted archive from an uncompacted one without decoding
every kind-1900 body in it.

**Wrong, in a way worth stating:** item 2 above predicted the failure mode would
be *re-admission* — a relay re-serving a pruned event to a restored reader, which
would then fold a corpus its source could not. That is real, and it needs nothing
new: `loadRebuildCorpusExcluding` already subtracts every accepted record's pruned
set from every fold, so a restored workspace that takes the deleted events back
into its corpus still reaches the source's projections.
`TestJourney1ReconstructionOfACompactedRepository` proves it by doing exactly
that, with a deliberately chatty relay.

The failure that actually broke reconstruction was upstream of re-admission and
nobody had named it: **a compaction destroys the exact replay basis of the
checkpoints it prunes under**. The basis is derived state — every reader recomputes
it at ingest — right up until the events it names are deleted, at which point the
compacting index is the last holder of something no reader of the resulting corpus
can ever derive again. A signed-events-only archive of a compacted repository
therefore restored a strictly weaker workspace than its source: `checkpoint_only`
seeds, `missing_seed_provenance`, and projections that were **not** byte-identical.

Nothing in this document's own safety argument would have caught it, and it is
worth being precise about why. `verifyCompaction` folds the corpus without the
candidate events *while the index still holds the basis row*, so the question it
answers is "is this deletion safe for THIS index", not "is it safe for a reader
who only ever had the corpus it leaves behind". Both are reasonable questions.
Only the first one was ever being asked, and the archive contract needs the second.

The fix is a bounded `seed_basis` archive section carrying that one basis, admitted
at restore only where an owner-signed record authorizes the absence and verified
against the signed checkpoint it is paired to. §3b of the archive contract states
it in full.

## 8. Acceptance

| Criterion | State |
| --- | --- |
| Retention policy signed | **met** — `TestRetentionPolicyIsOwnerOnly`, `TestRetentionPolicyRefusesUnsafeWindows` |
| Compaction produces a smaller index | **met** — `TestCompactionRemovesCheckpointedHistoryAndPreservesProjections` |
| ...and a compaction record | **met** — `TestCompactionDeletesOnlyWhatASignedRecordAuthorizes`, `TestCompactionRecordIsOwnerOnly` |
| Restore from archive with the compaction record is byte-identical | **not met** — §7b |
| GC refuses to delete an event still needed, proven by mutation | **met** — `TestCompactionRefusesToDeleteALoadBearingEvent` (local plan), `TestASignedRecordCannotAuthorizeDeletingALoadBearingEvent` (signed record) |

The reconstruction property itself is additionally held in-place: the positive
compaction test asserts the repository projection is byte-identical before and
after events are deleted.
