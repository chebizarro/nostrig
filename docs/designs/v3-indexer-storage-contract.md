# Manifest V3 Indexer and Storage Contract

Status: frozen Phase 0 boundary.

## Scope

`internal/indexer` verifies and orchestrates durable V3 ingestion. `internal/indexstore` defines backend-neutral persistence, and `internal/indexstore/sqlite` is the Phase 0 pure-Go implementation. `internal/protocol` and `internal/materializer` are frozen dependencies: the indexer validates through the former and derives every causal projection through the latter.

This contract owns no event signing, relay publication, checkpoint/V2 dual-write, coordination-policy implementation, daemon reconnect loop, search ranking, or user-facing query model.

## Public seams

- `indexstore.Store` supplies snapshot reads and serialized write transactions. Durable corpus and evidence are never generation-local; task projections and dispositions are.
- `indexer.Authorizer` returns explicit allowed, denied, or unresolved decisions. Errors and inconsistent results become unresolved; no allow is manufactured.
- `indexer.RelaySource` supplies one-relay bounded backfills and live subscriptions. The standard adapter calls the existing Nostr client once per relay to preserve provenance.
- `indexer.New`, `Ingest`, `RetryAuthorization`, `Task`, `Comments`, `Pending`, and `Coverage` are the verified corpus/projection API.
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

## Stable exclusions and future hooks

- Publication and checkpoint/V2 dual-write consume projections but do not alter ingestion or rebuild semantics.
- Coordination policy supplies `Authorizer`; historical evidence remains immutable.
- Future storage backends implement `indexstore.Store` and must pass the reusable conformance suite.
- Future raw relay transports implement `RelaySource` and may improve wire fidelity.
- Service packaging, retries, metrics, retention, and reconnect loops remain outside the package.
