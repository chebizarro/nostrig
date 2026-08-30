# Manifest Memory Runtime Contract

Status: Phase 1 Item 1 protocol and reducer contract. Storage, indexing, publication/RPC, CLI, and Beads interchange are specified by later items and are not implemented by this document.

## 1. Canonical truth and repository anchor

A memory is a non-task collaboration domain. Immutable kind-1900 `memory/append` operations are canonical truth. A kind-30910 `memory-snapshot` entity is a replaceable projection and never erases, authorizes, or outranks complete operation history.

Every operation retains the required `repository`, `policy`, and `policy_event_id`. The kind-30617 repository coordinate is the policy, relay-query, generation, and tenancy anchor. The typed memory `scope` is independent semantic ownership metadata. A memory snapshot entity always uses the repository coordinate as generic entity `scope`, as its only `a` tag, and inside its `d` value.

The configured repository projection authority signs snapshots. Operation actors do not become snapshot authorities merely by writing a memory. Snapshot-author authorization is enforced by ingestion/publication work, not by the signature-agnostic protocol decoder.

## 2. Identity

### 2.1 Key

An explicit key is trimmed, lowercased ASCII, 1 to 256 bytes, and matches:

```text
[a-z0-9][a-z0-9._/-]*
```

The canonical spelling is carried on the wire. Detecting a second submitted spelling that normalizes to an existing key is a stateful storage/service check.

When a caller omits a key, the deterministic key is:

```text
"auto-" + lowercase hex SHA-256(canonical JSON(
  repository, scope, scope_ref, owner,
  title, body, sorted tags, sorted source_task_ids, sorted source_event_ids
))
```

The full digest is retained. Exact retries select the same key; changed content produces another key. A caller must provide an explicit key when it intends future content changes to update the same memory.

### 2.2 Memory ID

Every action carries the same stable memory ID:

```text
"mem-" + lowercase hex SHA-256(canonical JSON(
  repository, scope, scope_ref, owner, canonical key
))
```

The full digest is retained and recomputed during validation.

### 2.3 Semantic scopes

| Scope | `scope_ref` | Owner rule |
|---|---|---|
| `personal` | forbidden | outer operation signer |
| `agent` | required canonical agent identifier using the key grammar | outer operation signer |
| `team` | required canonical kind-30910 coordinate whose `d` namespace is `team` | team policy |
| `repository` | required and exactly equal to the enclosing repository coordinate | repository policy |

`owner` is always a non-zero lowercase 32-byte public key. Personal and agent payload owners must equal the outer event public key. Actor identity and operation time are never accepted from payload fields; they are exclusively the outer `pubkey` and `created_at`.

## 3. Typed `memory/append`

The operation envelope remains `manifest.operation.v1`, `domain=memory`, and `op=memory/append`. Its `value` is `manifest.memory-append.v1`.

Common required fields are `schema`, `action`, `memory_id`, `key`, `scope`, and `owner`; `scope_ref` follows the scope table. Task-only envelope selectors (`task_id`, `base_checkpoint`, field/set selectors, and dependency selectors) are forbidden.

### 3.1 `remember`

A remember is a full-state append record. At least one of `title` or `body` must contain non-whitespace UTF-8. Optional collections are `tags`, `source_task_ids`, and lowercase `source_event_ids`; each is sorted, unique, contains no empty value, and is bounded by the protocol collection limit. `expires_at`, when present, is positive Unix seconds.

`sensitivity` is required. Phase 1 accepts plaintext `public` and `internal`. The reserved values `private`, `secret`, and `encrypted-required` are recognized but rejected fail-closed until Phase 2 encryption exists.

### 3.2 `forget`

A forget retains only canonical identity fields. It forbids title, body, tags, source references, expiration, and sensitivity, even when a forbidden field is explicitly empty. The immutable operation remains auditable; the reduced current state is a content-free tombstone.

## 4. Deterministic reduction

Reduction is isolated in `internal/memory`; memories never enter `materializer.TaskMaterializer` or task checkpoints.

For one `(repository, memory_id)` stream:

1. Structurally validate the outer event and typed value, require a correct NIP-01 event ID, and reject repository or memory-ID mismatches. Signature and policy authorization occur before this reducer in the ingestion/runtime layers.
2. Exact duplicate event records are idempotent. Reusing an event ID with different canonical actor/time/parents/payload is an integrity rejection.
3. An operation with an unknown direct parent remains pending and cannot change the current snapshot. Parent arrival releases ready descendants in ascending `(created_at,event_id)` order; final state does not depend on arrival order.
4. Ready nodes memoize transitive ancestry. The frontier is every ready node that is not an ancestor of another ready node, sorted by event ID.
5. Among forget nodes, causal descendants eliminate ancestor forgets. Concurrent maximal forgets resolve by greater `(created_at,event_id)`; this is the winning forget.
6. A remember may recreate state only if it causally descends from the winning forget. Eligible frontier remembers resolve by greater `(created_at,event_id)`. A stale or concurrent remember never implicitly resurrects a tombstone, including when another branch later performs a valid recreation.
7. With no forget history, concurrent frontier remembers resolve by greater `(created_at,event_id)`.
8. `created_at` is the minimum `(created_at,event_id)` among ready remembers, using the timestamp component in the snapshot. If a stream contains only a forget, it uses the winner time. `updated_at` and current content come from the winner. Event timestamps are not rewritten to enforce wall-clock monotonicity.

Expiration is not reducer input. A memory is query-invisible when `expires_at <= evaluation_time`; expiration does not create a tombstone or rewrite history. Forget is the only authored deletion.

## 5. Snapshot schema and digests

A memory snapshot uses generic content `manifest.collaboration-entity.v1`, `type=memory-snapshot`, generic `scope=<repository>`, and `id=<memory_id>`. Its parameterized key is:

```text
d=memory:<percent-encoded repository coordinate>:<memory-id>
```

Its typed `data` schema is `manifest.memory-snapshot.v1` and contains repository/policy coordinates, stable identity, current content or tombstone, source metadata, outer-event-derived created/updated times, winner event ID, frontier, digests, and completeness.

`frontier_digest` is the standard protocol SHA-256 of each sorted lowercase frontier event ID followed by LF. `state_digest` is SHA-256 of the JSON encoding of every typed snapshot field with only `state_digest` cleared; `frontier_digest` must already be populated. Both are checked on decode.

A complete reducer emits `completeness=complete` and `missing_seed_provenance=false`. Restoring with an exact `ReplayBasis` requires the sorted operation records and basis digest to reproduce byte-identical snapshot JSON. A snapshot without a locally proven exact basis is downgraded to `bounded_incomplete` with `missing_seed_provenance=true`; it cannot accept later operations until exact causal history becomes available.

Operations are canonical truth. Complete operation history outranks any snapshot; an exact reconstructed basis outranks snapshot-only state.

## 6. Authorization and privacy boundary

The later policy layer must fail closed with this matrix:

- personal and agent writes require the owning operation signer;
- repository writes require signed repository-policy authorization plus local `admin`, `operator`, or `maintainer` role; repository-coordinate author ownership is policy-level, and local admin never overrides a signed denial;
- team reads/writes require an explicit current team-policy decision; unresolved policy is denial;
- personal/agent reads are owner-only;
- repository `public` reads allow repository-authorized roles including read-only;
- repository `internal` reads require repository owner or local admin/operator/maintainer; and
- all reads, recall, prime, snapshots, and export reject unsupported sensitivity rather than exposing it.

No body content should enter authorization audit logs.

## 7. Deferred work

Phase 2 owns encryption/team keys, private/secret memory, and delegated signing. Later work owns embeddings and semantic retrieval, the `cmd/bd` shim, automatic OpenClaw injection, storage/indexer integration, durable operation-to-snapshot publication, native CLI, and Beads JSONL interchange. Embedding/version metadata is derived index state and is never canonical memory truth.
