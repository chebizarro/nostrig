# Indexer resilience: crash safety, corruption recovery, multi-tenant isolation

Status: landed (nostrig-s34o, Phase 3 operational hardening workstream nostrig-3j4).

## 1. The crash-recovery contract

The index is SQLite in WAL mode with `foreign_keys` on and `synchronous` at
NORMAL or FULL. What follows is the exact division between what a mid-fold crash
preserves and what it re-derives.

### What survives a crash

These are **durable inputs and evidence**. Losing one loses history that no
rebuild can recover, so every one of them is committed in the same transaction
as the fold that admitted it:

| Survives | Why it must |
| --- | --- |
| `valid_events` (retained signed bytes + encoding + input sequence) | canonical history; a relay may have pruned it |
| `event_relay_observations` | per-relay provenance recorded at verification time; unreconstructable later |
| `authorization_evidence` | the decision and the policy revision it rested on |
| `rejected_inputs` + their observations | audit of what was refused and why |
| `checkpoint_candidates`, `memory_snapshot_candidates` | seed provenance |
| `relay_cursors`, `coverage`, `coverage_gaps` | resumption and completeness evidence |
| `repository_generations` | which generation is active, and which were abandoned |

### What rebuilds

Everything in a projection table. `task_projections`, `memory_projections`, and
every `*_projections` / `*_revisions` table for every entity family are
**disposable by definition**: they are a pure function of the retained events,
the authorization evidence, and the materializer version. A crash may leave them
partial, and the recovery is to re-derive them, not to repair them.

This is not a convention — it is enforced. `ResetGeneration` clears only
disposable projections and is contractually forbidden from touching durable
inputs, and `TestEveryGenerationScopedTableIsReset` fails a build that adds a
generation-scoped table without wiring it in.

### Why a partial fold can never be served

A rebuild writes **only** into a staging generation. Activation is a single
transaction that finalizes the generation record and compare-and-swaps
`active_generations` against the generation the rebuild started from. Therefore:

- A crash **before** activation leaves the previous generation active and the
  partial staging generation inspectable. Nothing partial is ever served.
- A crash **during** activation is a single SQLite transaction: it either
  committed or it did not.
- A crash **after** activation has a complete generation serving.

There is no fourth case, and that is the whole guarantee. The staging generation
is deliberately *retained* rather than swept, because an operator investigating a
crash needs to see what it built.

`TestProcessKilledMidFoldRecoversWithoutDrift` proves it with a real process
death: a child process seeds a corpus, rebuilds once, then `os.Exit(7)`s between
staging construction and activation — running no defers and giving SQLite no
chance to tidy up. The parent reopens the abandoned file and asserts every
retained event survived, a complete generation is serving, a deep verification is
clean, and the projections are byte-identical to a fresh index built from the
same events.

## 2. `manifest index verify --deep`

Deep verification re-folds every retained event into a throwaway *shadow*
generation using the same `buildGeneration` a rebuild uses, compares it against
what is being served, and discards the shadow. It never activates, so a
verification leaves the index exactly as it found it — including when it finds
drift, because deciding what to do about drift is the operator's call.

It uses the real fold on purpose. A verifier with its own reimplementation could
only ever prove that two folds agree, which is not the question; the question is
whether the rows being served are the rows this corpus produces.

Drift is reported as `family / key / expected / actual / detail`, where
**expected** is what the corpus says and **actual** is what the index holds —
that way round because the signed corpus is authority and the projection is
disposable.

Two classes are caught, and both are tested:

- **Unreadable rows** — a row that disagrees with itself. Reported as the most
  severe drift there is rather than raised as an opaque error, because an
  operator running a verification needs to know *which* row.
- **Wrong or missing rows** — self-consistent rows that the corpus does not
  produce. Only recomputation can see these.

Injecting drift required going around the store's own writers: `ReplaceTaskProjection`
recanonicalizes every record it is handed, so a tampered row offered through the
API is silently **repaired** rather than stored. The tests therefore write raw
SQL, which is how real corruption arrives — bit rot, a manual edit, a damaged
restore, a future writer with a bug.

Deep verification exits non-zero on drift and spends the repository's signed
`index-verify-deep` abuse budget before walking anything.

### Stated scope

A clean report names what it compared. `FamiliesCompared` covers everything the
repository projection snapshot carries plus the intake fold;
`DeepVerifyUncoveredFamilies` names the singleton owner-signed documents (sla
policy, routing rules, customer directory, abuse budget, templates, workflow
configuration, notification state, identity) that the shadow generation
re-derives but which are not yet compared record by record. That is a stated
limit rather than a silent one, and a rule test fails if the two lists overlap
or if the snapshot grows a family the scope list does not claim.

## 3. Multi-tenant isolation

A coordinator serves many repositories from one process and one index file. Two
couplings existed; one is fixed here and one is bounded and stated.

### Fixed: a fold panic was a whole-host outage

**This was the leak.** There was no panic recovery anywhere in the indexer, so an
unexpected panic in a fold — a nil map in one entity family's reducer, an index
out of range on a payload that got past validation — unwound past every
repository boundary and killed the process. One repository's bad event was an
outage for every tenant on the host: the strongest coupling a multi-tenant
service can have, and the least visible.

`containFold` now wraps `Ingest`, `RebuildRepository` and `VerifyRepository`,
converting a panic into a `FoldPanicError` attributed to the repository that
caused it. It retains the stack, because containing a panic must make the process
survivable, not make the bug invisible. It never turns a panic into a success:
the caller gets an error and nothing is activated.

What it deliberately does **not** claim: process-wide runtime conditions — OOM
kill, stack exhaustion, fatal runtime errors — are not recoverable in Go and are
not contained. What is contained is the class that is: a bug in fold code reached
by one repository's events.

`TestOneRepositoryFoldPanicLeavesOtherTenantsServing` breaks repository A's fold
and asserts repository B keeps serving byte-identical projections, keeps its
active generation, accepts a new write, and verifies clean.

### Fixed: the hot read path did not check what the snapshot read did

Found while authoring the drift tests. `RepositoryProjectionSnapshot` validated
every derived digest of a task row against a recanonicalization; `Task` — the
single-record read that answers a task show, an API query, and every evidence
qualification — only JSON-decoded it.

A row corrupted by anything that bypassed the writer was therefore **refused when
a rebuild compared generations and served as authoritative when a caller asked
for the task**. The cheaper and far more frequent read was the one that trusted
the row. Both now share `verifyTaskRecordCanonical`, so they cannot drift apart.
The cost is one recanonicalization per served task, which the snapshot read
already paid per task. A digest that is cheap to recompute and never checked is
not an integrity guarantee; it is a comment.

### Bounded and stated: shared physical storage

Repositories share one SQLite file and one connection pool. Logical isolation is
proven — corrupting repository A's rows leaves B's reads, projections, and
verification untouched, because every row is keyed by repository and every
projection read validates the row it returns. Physical isolation is not claimed:
a corrupt *file*, a full disk, or an exhausted connection pool affects every
tenant on that index, and the honest remedy is one index per tenant, which is an
operator deployment choice rather than something this code can assert.

## 4. Resource ceilings

`Options.MaxRebuildEvents` and `Options.MaxRebuildBytes` describe the corpus one
rebuild will fold. They are **local** resource bounds — this host's memory — and
are deliberately not signed: two coordinators on different hardware must be
allowed different answers, and a bound that can only refuse grants nothing for a
verifier to check. The per-repository ceiling on how *often* a rebuild may run is
the abuse budget from nostrig-9s6k, which *is* signed for exactly the opposite
reason.

The ceiling is measured by a **paged scan that never materializes the corpus**,
before the staging generation is created. Since `nostrig-gcxv` it does not
refuse: the measurement is reported as a `CeilingAdvisory` naming the ceiling,
the limit, and the measurement, so an operator can still tell "raise the
ceiling" from "this repository has outgrown this host" — and the rebuild
proceeds regardless, because the fold streams.

Zero means unbounded: an operator who configured no ceiling has not asked for
their rebuilds to start failing.

### Resolved: the fold streams (`nostrig-gcxv`)

This section previously recorded an honest limitation: `loadRebuildCorpus`
materialized the replay set, so the ceiling was what bounded memory rather than
streaming, and the two named blockers were the sorted digest tokens and the
in-memory task grouping.

Both are fixed, and both had the same answer: the sort the fold needed already
existed on disk as a `valid_events` index, so the store serves a grouped total
order and the fold reads it a page at a time. See
[streaming-rebuild.md](streaming-rebuild.md).

The consequence for this section is that the ceilings described above are now
**advisory**. They report and the rebuild proceeds; they no longer refuse,
because they bounded a cost that no longer exists and refusing would deny an
operator the operation that repairs a corrupt projection. The signed abuse
budget from `nostrig-9s6k` still refuses, and remains the ceiling that bounds
how *often* a high-cost operation may run.

What a rebuild still holds is its largest single entity plus the inputs no
per-entity fold consumes, and `RebuildResult.PeakEntityInputs` reports it. That
is a real residual bound, stated rather than rounded down to "streaming".

## 5. Multi-region is by fork (Fork-Per-Region)

Nothing in this workstream ships under a "multi-region replication" banner,
because there is no such thing to build. The decision (nostrig-ntu1, recorded in
full in [multi-region-fork-model.md](multi-region-fork-model.md)) is
**Fork-Per-Region**: a second region is a second deployment, not a replica.

The question a replication design would have had to answer —

> When two regions diverge, who wins?

— is a coordination-authority decision, and in this system authority is signed
policy. The repository policy names a single coordination epoch authority and
fails closed (`ErrCoordinationEpochUnsafe`) unless exactly one signer owns it.
Fork-Per-Region answers the question by never letting divergence arise under one
authority: **each fork owns its own epoch, its own signer, and its own signed
policy root, and no epoch spans two forks.** A second write-accepting region would
otherwise need either a signed rule for merging two authorities (which does not
exist and would be a protocol change, not a deployment one) or an elective epoch
handover (which briefly leaves two claimants to one epoch, exactly what the
fail-closed check refuses). Both are declined; see the decision record.

What is safe today and already true: relays are shared transport, not shared
authority. Two forks may each run a coordinator against the same team-selected
relay set, each with its own local index, and item 1's backup/restore plus item
2's multi-relay discipline mean any of them can be reconstructed from relays and
archives. Forks may *observe* each other's public events over a shared relay, but
neither can *author* under the other's epoch — so there is no cross-region query
or cross-region write, and none should be built on the assumption that two forks'
histories are one queryable corpus.
