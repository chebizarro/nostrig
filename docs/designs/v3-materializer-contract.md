# V3 materializer contract

Status: frozen Phase 0 pure-materializer contract (`nostrig-4zz`).

## Scope

`internal/materializer` is a deterministic, per-task, in-memory causal fold. It
owns operation validation after signature verification, pending-parent
quarantine, causal ancestry/frontier maintenance, typed reducers, conflicts,
canonical TaskCheckpointV3 bodies, exact replay bases, and the pure V3-to-V2
compatibility projection.

It does not own relay I/O, persistence, subscriptions, policy lookup,
coordination, signing, publication, or kind-30900/30911 delivery.

## Public API

- `NewTask(TaskCoordinate, Config) (*TaskMaterializer, error)` creates an empty
  fold for one repository/task coordinate.
- `(*TaskMaterializer).Apply(*nostr.Event, AuthorizationDecision) ApplyResult`
  validates and folds one already signature-verified kind-1900 event.
- `Snapshot() (protocol.TaskCheckpointV3, error)` returns a canonical,
  protocol-validated checkpoint body; it does not sign an event.
- `Conflicts() []Conflict`, `AppendEntries(StreamKind) []AppendEntry`,
  `Pending() []PendingOperation`, `Frontier() []string`, and `StateInfo()` expose
  deterministic state views.
- `ExportReplayBasis() (ReplayBasis, error)` exports the versioned exact-replay
  companion for trusted local persistence.
- `RestoreTask(Config, checkpointEvent, replayBasis, AuthorizationDecision)`
  performs exact restore when the basis is present and bounded restore otherwise.
- `ProjectV3ToV2(protocol.TaskStateV3)` and `V2CompatibilityRevision` provide the
  pure legacy compatibility seam.

Every returned slice, map, event context, and `json.RawMessage` is defensively
copied. A `TaskMaterializer` is not goroutine-safe; its owner serializes calls.

## Upstream trust requirements

Before `Apply`, callers verify the NIP-01 event ID and signature and resolve an
immutable authorization result. Before `RestoreTask`, callers perform the same
verification for the checkpoint. The materializer consumes, but does not
resolve, `AuthorizationDecision`.

Every operation requires `mutation`. Additional capabilities are enforced for:

- `claim/grant`: `coordination`
- protected lifecycle transitions: `protected-transition`
- review approve/reject: `review`
- gate responses: `gate`
- purge markers: `coordination` and `purge`

Unresolved or malformed authorization fails closed.

## Causal and merge rules

Operations form a DAG over explicit parents and operation-specific causal
references. Missing references quarantine the whole operation without partial
mutation. Ready descendants release in ascending `(created_at,event_id)` order.
A rejected parent deterministically rejects its descendants as `parent_rejected`.
The frontier is the sorted set of maximal applied event IDs.

Scalar registers retain incomparable maximal candidates. A causal descendant
supersedes its ancestors. Concurrent candidates choose the greatest
`(created_at,event_id)` tuple, and every unequal losing maximal value remains in
`Conflicts()` and checkpoint `FieldConflict` output.

Sets are observed-remove sets keyed by field, stable element ID, and add-event
dot. Removal masks only named, causally observed dots. Dependencies are keyed by
stable `edge_id`; causal removal masks known versions of that edge. Append
streams use a deterministic causal linear extension with the same tuple as the
concurrent ready-order tie-breaker.

The reducer vocabulary is closed. Scalar and set field names come from the
explicit registry. Dedicated operation families decode the exported typed
payload structures with unknown JSON members rejected.

## Canonical output

Snapshot output is independent of delivery order and Go map iteration.
Frontiers, collections, dependency edges, conflict records, and projection
collections are canonicalized. JSON values are normalized before storage.
`CompatibilityRevision` is the material revision of the semantic V2 projection,
not an event ID.

A valid snapshot passes `protocol.ValidateTaskCheckpointEvent` using the exact
kind-30911 tag/content contract. The package never signs or publishes it.

## Restore modes

An exact restore requires a matching `ReplayBasisVersion`, basis digest,
coordinate, frontier/digest, compatibility revision, and checkpoint body. It
reconstructs applied operation ancestry and all scalar, OR-set, dependency,
append, pending, rejected, and conflict provenance. Exact restore followed by
later operations must equal full-history replay byte-for-byte.

Without a basis, checkpoint state remains readable and the checkpoint frontier
becomes seed anchors. `StateInfo` reports `bounded_incomplete`. Every later
operation must cover the entire seed frontier. Operations needing compacted
OR-set or dependency provenance reject with retryable
`missing_seed_provenance`; the materializer never pretends state-only bootstrap
is an exact CRDT continuation.

## Additive rich-task lifecycle extension (Phase 1)

The closed scalar registry carries `created_by` and `updated_at` alongside
`created_at`. Neither is derivable from operation provenance: a dual-write
operation is signed by the coordinator, not by the caller the V2 document names
as creator, and a V2 `updated_at` deliberately does not advance for mutations
(dependency edges) that the legacy model does not treat as task changes. Because
the V2 compatibility document is projected from V3 alone, a field V3 does not
carry is a field every V2 reader loses.

The closed scalar registry additionally includes `estimate_points`, `due_at`,
`defer_until`, `archived_at`, `deleted_at`, `recover_until`, `expires_at`,
`design`, `duplicate_of`, `superseded_by`, `pinned`, `hooked`, `status`, and
`status_category`; `skills` and `spec_ids` are observed-remove sets. Typed
lifecycle operations cover defer/undefer, reopen, archive/unarchive, duplicate,
duplicate-merge, supersede, and recoverable delete/restore/purge-marker families.
Their legality, idempotence, terminal/reopen clearing behavior, and conflicting
duplicate/supersede targets are reducer semantics and do not depend on delivery
order. Same-target duplicate retries remain no-ops and source retargeting remains
a `duplicate_target_conflict`.

Duplicate candidate detection adds no materializer or protocol operation. Before
mutation preparation, the application validates that each direct duplicate edge
has distinct source and target tasks in the same repository, that the target
exists and is not deleted or purged, and that the target has no `duplicate_of`
edge of its own. This rejects sequential chains and cycles. Independent
cross-source mutations cannot atomically exclude a concurrent `A -> B` / `B -> A`
pair under per-source revision CAS, so materialized duplicate reads expose direct
edges and do not recursively traverse them.

V2 projection retains its old shape: deferred maps to V2 deferred, terminal
duplicate/supersede/purge states map to closed where representable, and all other
rich-only fields are omitted.

## Additive hierarchy field contract (Phase 1)

Hierarchy introduces no new CRDT or operation family. `parent_id` uses the
existing scalar register and `aliases` the existing observed-remove string set.
Historical checkpoint/import state promotes `Epic` only when `ParentID` is empty,
then mirrors `Epic = ParentID`; conflicting non-empty representations are
invalid. V2 compatibility derives `epic` from the authoritative parent.

`metadata/manifest.display_alias` is a reserved scalar marker. Its mutation
requires coordination authority and its value must be present in the materialized
`Aliases` set. Ordinary alias additions remain allowed but are not authoritative
final assignments. Parent existence/type/cycle checks and alias reservation are
cross-task application/index concerns performed before preparation; the pure
per-task reducer ordering remains unchanged. See
[hierarchy-swarm-contract.md](./hierarchy-swarm-contract.md).

## Integration hooks

- `nostrig-jot` owns per-task serialization and persistence of checkpoints,
  replay bases, pending inputs, and rejected audit state.
- `nostrig-yol` signs/publishes checkpoint and V2 compatibility events and
  journals partial dual-write outcomes. Its frozen runtime order, exact-state
  recovery rules, ACK proof, and cutover/rollback contract are documented in
  [dual-write-runtime-contract.md](./dual-write-runtime-contract.md).
- `nostrig-3pq` resolves repository policy and coordination authority into
  immutable `AuthorizationDecision` values.

These workstreams consume this API; none may change reducer ordering or merge
semantics outside the materializer.

## Acceptance

The fixed exhaustive corpus, seeded randomized DAG suite, partition-order tests,
duplicate/loss tests, fuzz seeds, and exact-bootstrap tests assert byte-equal
checkpoint and rich-conflict JSON. Projection tests assert that
`ProjectV3ToV2` output is accepted by the existing kind-30900
`nostr.BuildTaskStateEvent` path.
