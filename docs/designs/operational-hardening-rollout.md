# Operational hardening rollout

Status: **COMPLETE** (Phase 3 workstream `nostrig-3j4`, closed by `nostrig-cok7`).

This is the workstream's table of contents. Each item has its own design
document with the reasoning; this page states what was built, what it
guarantees, what it deliberately does not, and where the deferrals went.

| Item | Bead | Design document |
| --- | --- | --- |
| Backup and restore | `nostrig-qwd8` | [backup-restore-archive-v1.md](backup-restore-archive-v1.md) |
| Multi-relay resilience | `nostrig-yvad` | [multi-relay-resilience.md](multi-relay-resilience.md) |
| Metrics and abuse budgets | `nostrig-9s6k` | [metrics-and-abuse-budgets.md](metrics-and-abuse-budgets.md) |
| Indexer resilience | `nostrig-s34o` | [indexer-resilience.md](indexer-resilience.md) |
| Acceptance and closure | `nostrig-cok7` | this document + [`test/acceptance/opshardening`](../../test/acceptance/opshardening) |

## The criterion

> **Hosted service loss does not prevent reconstruction from team-selected
> relays and backups.**

**PROVEN end to end** by
`TestJourney1ReconstructionAfterTotalHostedServiceLoss`. The loss is total and
the test makes it total: coordinator handles discarded, both relays stopped,
both index directories deleted from the filesystem and asserted gone. What
survives is one archive file.

Reconstruction then runs from that archive **with no network at all** — the
archive carries the signed repository policy its own history was authorized
under — and the assertion is not that it ran but that the rebuilt projections
are **byte-identical** to the ones the destroyed coordinator served, at the same
evidence frontier, having re-verified every signature on the way in. A revived
relay is then brought back and the projection must not move: archive and relays
**converge** rather than compete. Finally a deep verification of the
reconstruction finds no drift against the corpus it replayed.

The unit-level proof lives in
`internal/backup.TestReconstructionFromArchiveProducesByteIdenticalProjections`;
the workstream-level proof is the journey above, which additionally destroys the
relays and runs the whole thing through the real publisher, real sockets, and
real policy resolution.

## What each mechanism guarantees

### Backups are archives of canonical history

`manifest-backup-archive.v1` holds retained signed events plus per-relay
coverage evidence, and **no projections** — those are disposable and re-derived,
so shipping them would ship a second unverifiable source of truth. It also holds
no authorization decisions: those are local judgments, re-derived at restore, so
a decision that was wrong stays correctable.

The authoritative source is the **verified local index**, not relays: a relay
cannot report what it pruned and holds no record of which *other* relay served
an event. Integrity is a SHA-256 chunk chain seeded from the header's own bytes,
so a single flipped bit refuses at restore with the chunk it broke at, and a
truncated archive refuses for want of a trailer.

**A compaction survives a backup** (`nostrig-2xpy`, completing `nostrig-jifg` and
`nostrig-v4zf`). A repository the owner pruned under a signed `retention/compact`
record archives and restores to byte-identical projections, and a relay that never
heard about the compaction cannot move them by re-serving the deleted events. The
header declares that a compaction occurred and names the records that authorized
it. This is the one place the "no projections, no local judgments" rule above has
an exception: a compaction destroys the exact replay basis of the checkpoints it
prunes under — derived state right up until the events it names are deleted, and
derivable by nobody afterwards — so the archive carries that one basis, bounded to
the checkpoints affected, admitted only where a signed record authorizes the
absence, and verified by the materializer against the signed checkpoint it is
paired to. `docs/designs/backup-restore-archive-v1.md` §3b states it in full and
§9 states what it does not solve.

The archive carries the repository's signed policy revisions because the index
does not retain them — without that, a restored index could not authorize the
history it had just replayed.

### The relay pool is honest about what it knows

Per-relay state is `connected | degraded | failed`, each with a reason from a
closed vocabulary. There is no boolean, because the failures that matter are not
each other's opposite: a relay that answered part of a query is not unreachable,
and a relay nobody has tried is not working. Failure evidence decays; a success
*dampens* rather than erases it, because the previous delete-on-success breaker
reported a flapping relay as pristine.

**At-least-one-relay-ACKed is PUBLISHED**, and that is reported separately from
whether the configured durability quorum was met, with the acknowledging and
pending relays both named. A workspace that has seen one acknowledgement says so
instead of implying pool-wide reach.

**Failover is a policy name, never an authority claim.** Skipping relay A and
reading relay B changes which sockets a process opens. It does not change what
was signed, which events exist, how they are authorized, or what any projection
says. A withheld scan produces the *same* coverage row and open gap a refused
connection produces, so a breaker cannot manufacture completeness.

### Metrics never become authority; budgets are authority

Metrics are one-way: everything reports into `internal/metrics` and nothing reads
a value back to make a decision. Every label dimension is bounded — closed
vocabularies for values this codebase defines, caps for operator-controlled ones
— because a Prometheus series lives until the process dies, so an unbounded label
is a remote memory-exhaustion primitive dressed as observability. Collapsing is
never silent.

Abuse budgets are the opposite kind of thing and are **signed**: a
per-repository ceiling the owner sets and every coordinator honours. The
deciding test is that raising a ceiling above the built-in behaviour *grants*
capacity, and a grant is what signed state exists to make verifiable. Frozen
maxima mean a leaked owner key cannot publish an unbounded budget. Absent means
unlimited: inventing a ceiling for a repository that never asked for one would
refuse work on nobody's signature.

Ceiling signed, **spend local** — "how often may this be rebuilt" is a shared
fact two coordinators must agree on; "how many rebuilds has this machine run" is
a local fact they are expected to disagree about.

### The indexer survives crashes, corruption, and its neighbours

Activation is one transaction that finalizes and compare-and-swaps, so there are
exactly three cases after a crash and no fourth: committed, not committed, or
already serving. Proven with a real process death — a child `os.Exit`s between
staging construction and activation, running no defers.

`manifest index verify --deep` re-folds the corpus with the *same* fold the
rebuild uses and names drift by family, key, expected and actual. It states its
own scope: a clean report says which families it compared and which it
re-derived without comparing record by record.

Multi-tenant isolation is contained per repository. Physical isolation is **not**
claimed: repositories share one SQLite file, so a corrupt file or full disk
affects every tenant on that index, and the honest remedy is one index per
tenant.

## Defects found and fixed during this workstream

Every one of these was found by writing the tests, not by reading the code:

| Defect | Where | Consequence if unfixed |
| --- | --- | --- |
| `RepositoryPolicy` decodes strictly, so adding an abuse-budget field would make a repository **unauthorizable** for any older binary | item 3 design | publishing a rate limit could take a repository offline for un-upgraded coordinators |
| `Task` — the hot single-record read — did not verify derived digests, while the snapshot read did | `indexstore/sqlite/read.go` | a corrupt row was refused during rebuild comparison and **served as authoritative** to callers |
| A corrupt projection row made `RebuildRepository` fail | `indexer/rebuild.go` | corruption blocked the one operation that repairs it; the disposable-projection contract was void exactly when needed |
| Orphan projection rows were invisible to deep verify | `indexer/verify_deep.go` | a row the corpus does not produce could never be looked up, so the branch reporting it could never fire |
| `SuccessDamping`'s zero value reinstated delete-on-success | `nostr/relayhealth.go` | a flapping relay read as pristine — the exact bug the field exists to prevent |
| A degraded relay reported `reason: proven` | `nostr/relayhealth.go` | an operator was told a relay was fine while attempts were being withheld |
| The `"none"` metric sentinel was not in its own vocabulary | `metrics/operational.go` | every ordinary allow collapsed to `other` and falsely reported a cardinality bound engaging |
| Breaker state was memory-only | `nostr/relayhealth_store.go` | a crash-looping process refilled its allowance each start and hammered an outage |
| Budget spend was a read-modify-write outside the file lock | `abusebudget/store.go` | two processes could each spend the same token |
| `fakerelay.Close` did not sever hijacked WebSockets | `testsupport/fakerelay` | tests that "killed" a relay were still being answered by it |

## Deferrals

Each is named, has a reason that is not "we ran out of time", and is filed.

| Deferral | Bead | Why it is deferred |
| --- | --- | --- |
| Streaming rebuild | `nostrig-gcxv` | `loadRebuildCorpus` still materializes the replay set. Two concrete blockers: `rebuildInputDigest` sorts its tokens, and `buildGeneration` groups by task key in memory. The resource ceiling is what bounds memory today, and it is enforced pre-flight with a stated refusal. |
| Multi-region replication | `nostrig-ntu1` — **decided: Fork-Per-Region** | **Not an infrastructure question, and now answered.** "Who wins when two regions diverge" is a signed coordination-authority question. The answer is [Fork-Per-Region](multi-region-fork-model.md): a second region is a separate deployment with its own coordination epoch, signer, and policy root — no epoch spans two forks. Active-active replication under one authority (whether by a signed merge rule that does not exist or by elective epoch handover) is declined; forks may share relays and observe each other but neither authors under the other's epoch. |
| Hosted backup service | not filed — **product decision, not engineering** | Nothing in this workstream needs one: `backup create` writes a local file and `restore` reads one, so the criterion is met without any hosted component. A managed offsite copy is a product offering with its own trust question (who can read a repository's whole history?), and it must not be built as though it were plumbing. |
| Deep-verify record-level coverage for singleton documents | not filed — stated limit | `DeepVerifyUncoveredFamilies` names the owner-signed singletons (sla policy, routing rules, customer directory, abuse budget, templates, workflow configuration, notification state, identity) that a shadow generation re-derives but which are not compared record by record. A rule test fails if that list drifts from reality. |
| Physical multi-tenant isolation | not filed — deployment choice | Repositories share one index file. Logical isolation is proven; physical isolation is an operator decision (one index per tenant) that code cannot assert. |
| Exact (rather than sampled) relay-state durations | not filed — stated limit | Durations are sampled on the monitor tick. Instrumenting transitions would push telemetry into the path that decides whether to attempt a relay, which is the wrong side of the authority boundary. |

## The acceptance walk

[`test/acceptance/opshardening`](../../test/acceptance/opshardening), gated by
`make acceptance-ops-hardening` and included in `make check`. Hermetic:
in-process relays, no Docker, no network.

| Journey | Proves |
| --- | --- |
| 1 | reconstruction after total hosted-service loss, byte-identical at the same frontier; tampered archive refused |
| 2 | a killed relay leaves the write on another relay **or** byte-identically queued; partial-pool reads declare their gaps; a relay refusal is distinguishable from an outage |
| 3 | a signed budget refuses with the exact ceiling and a retry-after, leaves no half-state, and replenishes; an absent budget is unlimited |
| 4 | injected drift is named by deep verification, then recovered byte-identically by rebuild — and byte-identical to a fresh build of the same corpus |
| 5 | one tenant's fold panic plus corrupted rows leaves another serving byte-identically, accepting writes, and verifying clean; the broken tenant then recovers from its own retained events |

The walk's package comment states what is real (every signature, every socket,
the archive format, the chunk chain, the budget entity, the corruption) and what
is not (no coordinator HTTP process; permissive ingest authorization except
where authority is the subject), along with what each simplification costs.
