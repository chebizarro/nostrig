# Dependency Engine Contract

Status: Phase 1 Work item 1 contract for `nostrig-khp`.

This document fixes the package and read boundaries consumed by later cycle,
readiness, and CLI work. It extends Phase 0 only through backend-neutral read
contracts. The frozen protocol, materializer, coordination, and dual-write
contracts are not modified.

## Ownership

`internal/dependency` owns the Phase 1 relation, target, gate, dependency-policy,
graph snapshot, and snapshot-token vocabulary. Later work in this package owns
cycle and readiness algorithms.

`internal/indexstore` owns the transactional repository projection read and the
shared conservative coverage aggregation rule. `internal/indexstore/sqlite`
implements that read against the existing generation-scoped projection tables.
`internal/indexer` delegates repository coverage aggregation to `indexstore`.

No graph policy or readiness behavior belongs in `internal/materializer`. No SQL
belongs in `internal/dependency`. This work adds no migration: schema version 2
already has task projections, stable dependency rows, forward/reverse indexes,
coverage, gaps, and active generations.

## Dependency policy v1

Dependency rules use a local application policy rather than extending the
strict Phase 0 `protocol.RepositoryPolicy`.

The schema identifier is `manifest.dependency-policy.v1`. A document contains:

- one canonical kind-30617 repository coordinate;
- a sorted, unique list of relation rules;
- a sorted, unique list of ready status categories;
- canceled-target, review, quality, and claim-resolution switches.

Each relation rule declares whether the relation is acyclic, whether it affects
readiness, how a missing target is treated (`blocking` or `advisory`), and its
sorted, unique allowed gate modes. Decoding is strict: unknown JSON fields,
unknown relation/gate/status values, duplicates, and unsorted sets reject.

The policy revision is not a document field. It is the lowercase SHA-256 digest
of canonical policy JSON. A configured `PolicyProvider` supplies repository
policy. Missing relation rules never default to advisory or cycle-safe.

`CompatibilityPolicyV1` exists only to describe the legacy relay/V2 readiness
behavior. It covers the four legacy local relation types and must not authorize
expanded mutation.

## Closed vocabulary

Relations are:

`blocked-by`, `blocks`, `caused-by`, `discovered-from`, `parent-child`,
`related`, `supersedes`, `tracks`, `until`, and `validates`.

Gate modes are:

`none`, `all-child`, `any-child`, `human`, `timer`, `ci`, `forge`, and
`cross-project`. An omitted protocol `gate_mode` normalizes to `none`.

Targets normalize as follows:

- a bare task ID or `task:<id>` is a local task and canonicalizes to the bare ID;
- `external:<project>:<capability>` is an external capability;
- a canonical Nostr addressable coordinate is an opaque external coordinate;
- all other colon-bearing or non-canonical values reject.

## Indexstore repository read

`ReadTx.RepositoryProjectionSnapshot(ctx, repository, generationID)` reads one
explicit generation inside the caller's existing `Store.View` transaction. It
returns tasks ordered by task ID and dependency records ordered by source task
and stable edge ID.

The SQLite implementation verifies:

- task record repository, task, and generation identities;
- canonical task digests, pending count, and projection revision;
- dependency row columns, `record_json`, and `edge_json` agreement;
- complete equality between dependency child rows and the union embedded in
  task records;
- no duplicate embedded stable edge keys.

Any mismatch returns `indexstore.ErrIntegrityViolation`; malformed stored JSON
is never skipped. The forward and reverse SQLite indexes address the same
verified `task_dependencies` rows, so no independent reverse projection can
drift.

## Graph snapshot

`NewIndexStoreSource(store, optionalPolicyProvider).Load(ctx, repository)` reads,
in one `Store.View` snapshot:

1. the active generation and active generation record;
2. the repository projection snapshot;
3. per-relay coverage records;
4. open coverage gaps.

It then strictly decodes each protocol checkpoint and stable dependency edge,
verifies checkpoint/task/repository/version/frontier/digest agreement,
normalizes relation/target/gate values, and binds an optional validated policy
revision. With a policy provider, every observed relation and gate mode must be
declared by that policy. Without one, the result is suitable only for unbound
graph inspection; mutation/readiness callers must separately fail closed.

Returned task, edge, and gap slices are caller-owned and canonically sorted.
Missing active generation yields a stale snapshot with
`projection_unavailable`; it is never represented as an empty complete graph.

Repository completeness is the conservative combination of:

- relay network and semantic coverage;
- open authorization, parent, subscription, truncation, filter, and seed gaps;
- every task's materializer completeness;
- missing checkpoint seed provenance.

Precedence from least to most conservative is `complete`, `stale`,
`pending_parents`, and `bounded_incomplete`. Equal-severity reasons use
lexicographic selection so input order cannot change the result.

## Snapshot token

`SnapshotToken` is SHA-256 over canonical semantic JSON containing repository,
active generation, aggregate completeness and reason, policy revision, task
projection revisions/frontier digests/completeness, normalized surviving edges,
and semantic gap evidence.

Observation timestamps and task row revisions are excluded. Therefore ordinary
coverage observation refreshes and idempotent row rewrites do not invalidate a
token, while generation, task state, frontier, edge, policy, completeness, or
gap changes do.

Later mutation validation must bind its proposed edge delta to this token and a
policy revision before any durable dual-write bundle is saved. Later readiness
evaluation must expose the token and completeness evidence; it must never call
an incomplete snapshot proven complete.
