# Manifest V3 Indexer and Storage Contract

Status: frozen Phase 0 boundary.

## Scope

`internal/indexer` verifies and orchestrates durable V3 ingestion. `internal/indexstore` defines backend-neutral persistence, and `internal/indexstore/sqlite` is the Phase 0 pure-Go implementation. `internal/protocol` and `internal/materializer` are frozen dependencies: the indexer validates through the former and derives every causal projection through the latter.

This contract owns no event signing, relay publication, checkpoint/V2 dual-write, coordination-policy implementation, or daemon reconnect loop. Phase 1 adds only the disposable history/query/search projections and read services frozen below; it does not move canonical truth out of accepted events.

## Public seams

- `indexstore.Store` supplies snapshot reads and serialized write transactions. Durable corpus and evidence are never generation-local; task projections and dispositions are.
- `indexer.Authorizer` returns explicit allowed, denied, or unresolved decisions. Errors and inconsistent results become unresolved; no allow is manufactured.
- `indexer.RelaySource` supplies one-relay bounded backfills and live subscriptions. The standard adapter calls the existing Nostr client once per relay to preserve provenance.
- `indexer.New`, `Ingest`, `RetryAuthorization`, `Task`, `Comments`, `Pending`, and `Coverage` are the verified corpus/projection API. Phase 1 additionally exposes active-generation show/query/count/search helpers; all resolve explicit generations inside store snapshots.
- `BackfillStream` and `RecoverAndSubscribe` are bounded caller-controlled relay operations. The package owns no infinite service loop.
- `RebuildRepository` creates, verifies, and atomically activates one projection generation.

## Raw identity and verification

A valid event is globally keyed only after its NIP-01 ID and signature verify and its protocol shape validates. Its stored raw digest describes exactly the bytes supplied to `Ingest`.

Unverified input is keyed only by `SHA-256(raw)`; a claimed event ID is non-unique audit metadata. Relay observations are stored separately from global event identity. The standard decoded-event adapter uses `canonical_nostr_json`; it never claims access to the original relay frame. A future raw transport can use `exact_relay_wire` without changing this contract.

The ingestion order is fixed:

1. Enforce raw bounds and hash supplied bytes.
2. Verify event ID and signature.
3. Validate and decode the closed protocol kind/schema.
4. Resolve authorization fail-closed.
5. Apply allowed operations through the frozen materializer.
6. Atomically persist evidence, disposition, and the complete replacement projection.

Kind 20900 presence is verified and validated but remains ephemeral and is not added to the corpus.

## Authorization evidence

Every structurally valid durable input retains authorization attempts. An unresolved result is retryable quarantine and opens an `authorization_unresolved` gap. A later resolved attempt does not erase earlier evidence. Allowed and denied effective decisions are immutable rebuild inputs; policy changes do not silently reinterpret history.

Policy/grant/capability lookup is implemented by the separate coordination-authority workstream behind `Authorizer`.

## Checkpoint precedence

Every verified checkpoint remains auditable. Eligible candidates are selected deterministically:

1. Exact local checkpoint plus validated replay basis.
2. Authorized checkpoint without local basis.
3. Within equal quality, maximum outer-event `(created_at,event_id)`.

A complete operation-history projection outranks all checkpoint seeds. An exact local seed outranks a newer remote checkpoint-only candidate. A remote checkpoint without exact replay basis is always `bounded_incomplete` with `missing_seed_provenance`; later operations pass only through `materializer.Apply` and cannot silently upgrade that boundary.

Denied, unresolved, and version-incompatible checkpoints remain retained with explicit reasons but are ineligible for selection.

## Generations and crash-safe rebuild

`RebuildRepository` supports `full_history`, `exact_checkpoint_basis`, `checkpoint_only`, and `auto`.

1. Capture the effective input corpus, watermark, selected seeds, version identifiers, and deterministic input-set digest.
2. Create a staging generation without changing the active generation.
3. Build every staging projection using only `materializer.NewTask`, `Apply`, and `RestoreTask`; persist whole projection replacements.
4. Before activation, acquire the repository generation gate and recapture inputs. If the digest changed, reset and deterministically rebuild staging from the final corpus.
5. Compare active and staging snapshot, conflict, frontier, replay-basis, dependency, pending, current-comment, comment-revision, projection-revision, completeness, and provenance digests while ignoring generation IDs, row revisions, timestamps, and observation counts.
6. If an identical recorded input-set digest produces different projections, fail with `indexstore.ErrIntegrityViolation`.
7. Finalize staging evidence and CAS-activate it in one store write transaction using the previously observed active generation.

A crash or cancellation before activation leaves the old generation active and partial staging state inspectable. A crash after activation leaves the new generation active; the former generation remains available until explicit future garbage collection. Raw inputs, rejected audits, authorization evidence, cursors, coverage, and gaps are never reset or deleted by a rebuild.

## Cursor and coverage qualifications

Cursor identity is `(normalized relay, repository, stream, filter digest)`. Resumption is inclusive at second resolution. `boundary_ids` audits IDs observed at the boundary but never excludes a newly revealed same-second event. Cursor advancement follows durable event ingestion, so a crash before cursor persistence causes harmless overlap.

Coverage keeps network and semantic facts separately. Repository aggregation precedence is:

1. `bounded_incomplete` for relay truncation, unresolved authorization, subscription overflow, or missing seed provenance.
2. `pending_parents` for unresolved causal parents when no stronger gap exists.
3. `stale` for disconnected, unscanned, or lost relay streams when no stronger gap exists.
4. `complete` only when every recorded required relay/filter stream completed its bounded scan and active task semantics are complete.

Complete is evidence-qualified. It is not a claim that a relay will never later reveal or omit historical events.

## Additive rich-task projection extension (Phase 1)

Task projections persist the materializer's rich lifecycle fields and normalized
`skills`/`spec_ids` collections without changing raw-event identity, generation,
or rebuild rules. Snapshot reads expose these fields to dependency readiness.
Readiness excludes future-deferred tasks and the policy-held pinned/hooked states;
legacy V2 reads continue to use the frozen compatibility projection. Schema
migration remains additive and rebuild comparison includes the new task fields.

## Additive comment projection extension (Phase 1)

Current comment/note views and every accepted immutable revision are disposable,
generation-scoped children of a task projection. `ReplaceTaskProjection` is the
only mutation seam and atomically replaces task, dependency, conflict, pending,
current-comment, and revision rows. Pending or rejected comment operations create
no partial rows; causal release projects the complete fold in the same transaction.

Task records bind canonical ordered current and revision collections with separate
digests included in the projection revision. SQLite stores flattened mode, thread,
actor, time, deletion, moderation, and ordinal fields alongside canonical record
JSON. `ListComments` reads an explicit generation with optional exact mode and
deleted filtering and always returns complete ordered histories for selected
records. `indexer.Comments` resolves exactly one active generation in a read
snapshot, validates task and child digests, and returns generation, completeness,
and missing-seed qualifications. A checkpoint-only seed may expose known
post-checkpoint rows but never presents them as a complete history.

Schema migration is additive: existing generation selection and task projections
are retained, empty comment digests and projection revisions are backfilled in the
migration transaction, and durable corpus/evidence is untouched. Rebuild uses the
same materializer fold and compares both comment digests before activation.

## Additive history, query, search, and diff extension (Phase 1)

Accepted kind-1900 operation records plus their effective authorization and
generation dispositions are the sole history corpus. Timeline and revision
services re-run strict decoding and deterministic materializer replay; they add
no canonical history events or durable revision snapshots. Actor/time attribution
always uses the signed outer event. Event, frontier, active, and current
projection selectors either resolve exactly or return an explicit revision or
provenance error. Conflict-losing values remain typed audit evidence even when
the winning state does not change.

Task query state is disposable and generation-scoped. `ReplaceTaskProjection`
atomically refreshes flattened predicates, label rows, deterministic lexical
documents, and optional FTS rows with the task projection. The query digest is
derived from the canonical checkpoint and current non-deleted comment/note
content and participates in rebuild comparison, but does not alter semantic
projection revision identity. Migration 0005 is additive and backfills derived
rows without changing row or projection revisions.

Labels express AND (`All`) and OR (`Any`) groups; all other typed predicates are
conjoined. Ranges are inclusive. List pagination is ordered by the requested
stable field plus task ID, and count compiles the identical predicate set.
Lexical tokenization, hashing, weights, scoring, snippets, result ordering, and
cursors are defined in Go. FTS5 is probed at runtime and accelerates candidate
selection only; deterministic fallback is mandatory and result-identical.
Read-only open rejects old/new/inconsistent feature schemas rather than silently
falling back to another contract.

Active show/query/search reads carry repository, generation, coverage records,
open gaps, worst selected-task completeness, missing-seed state, pending count,
and `Authoritative`. Missing coverage is stale; missing provenance is bounded
incomplete; incomplete results are rejected by CLI default. Generation activation
remains the only atomic visibility switch for task, query, label, search, and
optional FTS rows.

### Additive duplicate projection and reads

Migration 0006 adds non-null flattened `duplicate_of` plus the
`(repository,generation_id,duplicate_of,task_id)` reverse index. Backfill
re-canonicalizes query documents and refreshes query digests without changing
row revisions, projection revisions, checkpoint bytes, or the recorded FTS5
feature decision. `ReplaceTaskProjection` updates the flattened link, canonical
search document, labels, and optional FTS row atomically. Reset/cascade and
active-generation activation continue to define visibility; rebuild comparison
already binds the resulting query digest.

`ListDuplicates` and `ScanDuplicateCandidates` are explicit-generation,
backend-neutral reads with versioned cursors. Reverse rows order by source task
ID. Candidate pages join canonical task and search-document state and order by
task ID. Cursor generation or normalized-filter mismatches fail with
`ErrInvalidQueryCursor`; flattened/document/record disagreement is an integrity
error. FTS5 is never used to define duplicate candidate completeness.

The indexer resolves one active generation in one transaction. Reverse results
classify direct `mark` versus terminal `merge` and qualify evidence over the
target plus returned sources. Repository detection scans pages of 500, omits
purged tasks, generates overlapping unordered pairs through a literal-term
inverted index, and applies `lexical-duplicate-v1` final scoring in Go. More than
10,000 candidate tasks or 250,000 unique overlapping pairs returns
`ErrDuplicateScanLimit` with no partial result. Pair result cursors bind scoring
version, threshold, inclusion flags, generation, and the last score/ID tuple.
Evidence covers the complete scanned corpus, not only the returned page.

Local-versus-relay diff never writes through the active store. It captures the
local active task, coverage, and frozen effective authorization in one snapshot,
then backfills bounded operation/checkpoint streams into a separate in-memory
SQLite index and performs a full-history rebuild. Unknown relay event IDs resolve
unresolved. `Authoritative` requires complete local and relay coverage, exact
materializer state, no pending work or missing seed, and no unknown
authorization. Cancellation or failure closes and discards the transient store.

The stable CLI envelopes are additive `nostrig.task-show.v1`,
`nostrig.task-history.v1`, `nostrig.task-diff.v1`,
`nostrig.task-search.v1`, `nostrig.task-count.v1`,
`nostrig.task-duplicates.v1`, and `nostrig.task-find-duplicates.v1`. Indexed list retains
`nostrig.task-list.v1` and uses the existing V3-to-V2 compatibility renderer.
The relay-backed V2 get/list/ready/watch paths, mutation RPCs, publication, and
journals are unchanged.

## Additive memory/entity projection extension (Phase 1)

Memory operations are verified kind-1900 `memory/append` inputs on the operations
stream. Authorized kind-30910 `memory-snapshot` entities use the separate
`entities` stream. Other collaboration entities remain fail-closed. The optional
`MemoryAuthorizer` extension is unresolved when absent; it does not weaken or
change the frozen task `Authorizer` seam.

Memory projections are disposable and generation-scoped. `ReplaceMemoryProjection`
is the sole mutation seam and atomically replaces canonical state, tag, frontier,
and pending-parent rows under row-revision CAS. Snapshot candidates remain durable.
Exact locally reproduced bases outrank snapshot-only candidates, and a bounded
snapshot never replaces complete operation-derived state. Derived embedding
metadata is local-only and excluded from canonical state and rebuild digests.

`Memory`, `ListMemories`, and the caller-aware memory query service resolve one
active generation per read snapshot. Store filters use lexical normalized-text
matching and AND tag semantics; authorization, deletion, expiry, sensitivity, and
completeness qualification are applied uniformly by the query service.

Repository rebuilds fold task and memory inputs into the same staging generation.
Comparison evidence uses `nostrig.rebuild-comparison.v2` and includes deterministic
memory state, tombstone, frontier, replay-basis, pending, projection, completeness,
and provenance values while excluding row revisions and derived metadata. Any
memory build or parity failure prevents generation activation.

## Additive hierarchy and alias projection extension (Phase 1)

Migration 0007 adds generation-scoped alias membership, one partially unique
final-display alias per projection, flattened parent/display query fields,
durable cross-generation display reservations, and per-parent ordinal counters.
Projection replacement refreshes task, alias, query, and search state in one
transaction. Reset cascades disposable alias rows but preserves reservations and
counters. Migration derives counters from valid published child aliases and
fails atomically on malformed or duplicate final markers; ambiguous generic
imported aliases remain representable.

Identifier resolution in one active-generation snapshot prefers canonical task
ID, then exact final alias, then a unique generic alias. `ReadTx.Hierarchy`
traverses scalar `parent_id` breadth-first by `(depth,task_id)`, with depth 16,
10,000-node, and page bounds. Cursors bind version, generation, normalized query,
depth, and task ID. `HierarchyProof` covers the root and full selected reachable
scope, binds semantic/projection/evidence coordinates, and is combined with
repository coverage rather than replacing it.

The dependency snapshot adapter verifies matching explicit parent-child
assertions, rejects contradictions, and emits exactly one stable synthesized
`parent -> child` edge per scalar `ParentID`. Swarm validation consumes the same
immutable `GraphSnapshot`; no second hierarchy graph or canonical revision is
introduced. See [hierarchy-swarm-contract.md](./hierarchy-swarm-contract.md).

## Additive read-only activity aggregation (Phase 1 hygiene)

`ReadTx.ListTaskActivity(ctx, repository, generationID, limit)` is a
backend-neutral, read-only aggregate that returns one `TaskActivityRecord` per
task projection in exactly one generation, ordered by task ID. It exists because
per-task history replay cannot express repository-wide activity without
generation drift or a query explosion.

- The record carries only `TaskKey`, `ProjectionRevision`, and an optional
  `LatestAppliedOperationAt`. The backend never folds in checkpoint timestamps
  and never decides staleness; those are application semantics.
- `LatestAppliedOperationAt` is the maximum kind-1900 `created_at` whose
  selected effective authorization attempt resolved to `allowed` and whose
  disposition in the requested generation is `applied`. No-effect and
  conflict-losing operations count when the materializer accepted them. Denied,
  unresolved, quarantined-only, rejected, and pending-parent events do not.
- A task with no allowed-and-applied kind-1900 operation in the requested
  generation returns a nil timestamp rather than a synthetic value. Tasks seeded
  only from a checkpoint, and imports that produced no accepted operation, are
  the normal cases; an import that did produce accepted operations reports them.
- Row identity and projection revision are verified against canonical
  `record_json`; disagreement is `ErrIntegrityViolation`.
- The scan is bounded: exceeding `limit` returns `ErrHygieneScanLimit` with no
  partial result. Hygiene must never present a truncated scan as clean.

This extension adds **no** migration, table, index, or column: every fact is
computed from existing `task_projections`, `valid_events`,
`authorization_evidence`, and `event_generation_dispositions` rows. Hygiene
reports capture tasks, activity, coverage, and gaps inside one `Store.View` and
prove the combination with the `index_proof_token` digest defined in
`docs/designs/hygiene-contract.md`.

## Stable exclusions and future hooks

- Publication and checkpoint/V2 dual-write consume projections but do not alter ingestion or rebuild semantics.
- Coordination policy supplies `Authorizer`; historical evidence remains immutable.
- Future storage backends implement `indexstore.Store` and must pass the reusable conformance suite.
- Future raw relay transports implement `RelaySource` and may improve wire fidelity.
- Service packaging, retries, metrics, retention, and reconnect loops remain outside the package.
