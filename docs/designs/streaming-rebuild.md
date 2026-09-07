# Streaming indexer rebuild

`nostrig-gcxv`. Closes the honest limitation §4 of
[indexer-resilience.md](indexer-resilience.md) declared: the fold materialized
the replay set, so `MaxRebuildEvents` / `MaxRebuildBytes` were what bounded
memory, and a repository above them was refused rather than rebuilt.

## The two blockers, and what they turned out to be

`s34o` named them precisely, and both had the same answer.

**1. The input-set digest sorted its tokens.** `rebuildInputDigest` built a
token per event, sorted the whole list, and hashed it. Sorting is what made the
digest independent of arrival order — and holding every token is exactly what
stopped the fold from streaming.

The brief offered external sort on disk, or a digest that composes over
unsorted input. The second is possible — an additive or XOR-combined multiset
hash commutes — but it is a *weaker* construction: XOR cancels duplicate
tokens outright, and additive hashes over a fixed modulus have known lattice
attacks. Trading a plain SHA-256-over-a-total-order for a homomorphic hash, in
the one digest that decides whether a rebuild was deterministic, is not a trade
worth making to avoid a sort.

The first is unnecessary, because **the sort already exists on disk**. The
store has `valid_events(repository, task_id, created_at, event_id)` and
`valid_events(repository, memory_id, created_at, event_id)`. Asking the
database for a grouped total order costs a B-tree walk; writing a temp file to
re-derive an order an index already maintains would be doing the work twice.

So v2 hashes tokens in the total order the store returns them, incrementally.
The scheme name is hashed in first, so a v1 and a v2 digest of the same corpus
can never be mistaken for each other.

**2. `buildGeneration` grouped inputs by task key in memory.** Same answer: the
grouped scan hands each entity's inputs together, in arrival order within the
entity, and the fold releases each entity when its group ends.

No temp files, no k-way merge, no two-pass bucketing. The on-disk index the
schema has carried since migration 0001 *is* the external sort.

## What a rebuild now holds

One plan scan reads every retained event exactly once in task-grouped order and
keeps only what is bounded by entity count. Then the task fold and the memory
fold each stream their own grouped order.

| Held | Bounded by |
| --- | --- |
| One entity's operations | the largest single task or memory's history |
| `entityInputs` | events no per-entity fold consumes — policies, config documents, entity families |
| Task and memory keys, seed candidates | number of entities |
| Rebuild comparisons | number of tasks (this is the evidence a rebuild exists to produce) |
| Events | **nothing** — never held |

`RebuildResult.PeakEntityInputs` and `RetainedEntityInputs` report the first two
rather than leaving them to be inferred. A bound nobody can observe is a
comment; these are checked by
`TestRebuildStreamsCorpusFarAboveItsCeilingInBoundedMemory`, which asserts the
peak **exactly** so the test cannot pass by the fold never having held anything.

### The residual bound, stated

A rebuild is no longer bounded by the corpus. It is still bounded by its
**largest single entity**: one task with a pathological history is held whole,
because folding a task requires its operations together. That is a far smaller
bound than the corpus and it is reported on every result, but it is not zero and
this document does not claim it is.

`entityInputs` is the other residual. The 22 entity-family rebuilders each take
a slice and filter it to their own family, so the inputs no per-entity fold
consumes are still materialized. Those are the owner-signed documents — a policy
is published rarely, a comment often — so this is a small fraction of a real
corpus, but it is a fraction rather than a constant.

## One predicate, not two

The streaming fold needs both the per-entity buckets and their complement. If
the complement were computed by a second, separately written predicate, the two
would drift and a family would silently stop seeing events it needs — a
divergent projection with no error anywhere.

`routeReplayInput` returns one of three buckets and is the only place that
decision is made; `bucketEntity` *is* the complement.
`TestEveryReplayInputRoutesToExactlyOneBucket` holds the partition.

## Ceilings are advisory now

`MaxRebuildEvents` and `MaxRebuildBytes` bounded memory when the fold
materialized the corpus. The fold streams, so they no longer bound anything, and
a ceiling that refuses on grounds that no longer apply would deny an operator the
one operation that repairs a corrupt projection.

They are therefore **reported, not enforced**: a corpus above one produces a
`CeilingAdvisory` on the rebuild result and a log line naming the ceiling, the
limit, the measurement, and that it is streaming. The measurement is still the
paged scan it always was — an advisory that had to load the corpus to report on
its size would cost more than the thing it advises about.

**The signed abuse budget is unchanged and still refuses.** That separation is
the point, and it is the same one `s34o` drew:

| | Local ceilings | Abuse budget (`nostrig-9s6k`) |
| --- | --- | --- |
| Bounds | how **large** one rebuild is | how **often** a rebuild may run |
| Authority | local config, per host | owner-signed, per repository |
| On breach | reports and proceeds | **refuses** |
| Why | two coordinators on different hardware may legitimately differ | a verifier can check signed state |

The expensive remote surface — `DiffActiveWithRelay`, which a third party can
ask a coordinator to perform — spends `index-rebuild` from the signed budget
before any work, and that is untouched.

## Determinism, and what it rests on

The digest and the projection now depend on the order the store returns rows in,
where before they depended only on the set. That order must be identical
everywhere the same history is held, which makes this feature depend directly on
the collation guarantee from `nostrig-2e0h`: every text column in the PostgreSQL
schema is `COLLATE "C"`, so task IDs sort bytewise as SQLite sorts them. A
backend that ordered them by locale would group the same corpus into the same
entities, visit them in a different order, and compute a different digest for
identical history.

`TestStreamingRebuildIsByteIdenticalOnPostgres` holds it, deliberately paging
the two backends differently so they must agree on the fold rather than on how
they happened to be paged.

## The resilience contract is unchanged

Nothing here touches the `3j4.4` guarantees, and they are worth restating
because a streaming fold is exactly the kind of change that could erode them:

- **Activation is still one transaction** that finalizes and CASes against the
  generation the rebuild started from. Three cases, no fourth. The fold writes
  only into staging; streaming changed how staging is *built*, not when it is
  served.
- **Tenant panics are still contained.** `containFold` still wraps
  `RebuildRepository`.
- **`RebuildRepository` still proceeds past unreadable active rows.** An
  `ActiveUnreadable` comparison is skipped rather than failed, because refusing
  would make a corrupt projection permanently unrepairable by the operation whose
  job is repairing it.

## Acceptance

| Criterion | Where |
| --- | --- |
| Memory-bounded rebuild of a corpus larger than the prior ceiling | `TestRebuildStreamsCorpusFarAboveItsCeilingInBoundedMemory` (12.9× the ceiling; peak held asserted exactly) |
| Byte-identical projection to a fresh rebuild | same test, plus `TestStreamingRebuildIsIndependentOfPageSize` across page sizes 1/2/3/512 |
| Proven on the PostgreSQL store too | `TestStreamingRebuildIsByteIdenticalOnPostgres` · `make acceptance-postgres` |
| Abuse budget still enforceable | `internal/history.TestAbuseBudget*`, `test/acceptance/opshardening.TestJourney3SignedAbuseBudgetRefusesAHighCostOperation` |
| The grouped scan is a store contract, not an indexer trick | `storetest` `replay-grouped-order-*`, run against both backends |

## One-time effect of the digest change

A digest computed by v1 and one computed by v2 differ for the same corpus, by
design. The first rebuild after this change therefore sees the active
generation's stored v1 digest disagree with the freshly computed v2 one, and
skips the "identical input set must produce an identical projection" assertion
for that run — it still performs and records every comparison. From the second
rebuild onward the active generation carries a v2 digest and the assertion is
live again. This is the same one-run effect a materializer version bump has, and
it is why the scheme is named inside the hash rather than left implicit.
