# Projects, initiatives, and milestones rollout (frozen)

This is the operational half of `nostrig-ecy`. The normative contract is
[`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md)
§5.2; this document covers activation, migration, readiness, rollback, and what
was deliberately left out.

## What landed

| Surface | State |
|---|---|
| `manifest.project.v1` entities (project, initiative, milestone) | Frozen |
| `manifest.project-health-append.v1` operations | Frozen |
| Task-side `project_ids` membership convention | Frozen |
| Migration 12 (`project_revisions`, `project_projections`, `project_health_updates`, `project_health_projections`) | Landed, additive |
| `manifest project` / `initiative` / `roadmap` CLI | Landed |
| Registry methods `project/*`, `initiative/*`, `roadmap/list` | Landed |
| bd shim exposure | **None.** Beads has no project vocabulary; see [`bd-compatibility-contract.md`](bd-compatibility-contract.md) |

## Activation

Projects need no feature flag. They activate when three things are true:

1. **The index is at schema 12.** `manifest sync` and `manifest daemon` migrate
   on open; `bd setup --json` reports `index_schema_version`.
2. **A rebuild has run.** Migration 12 creates empty disposable tables and
   performs no backfill, so a workspace that migrated without rebuilding has the
   schema but no project rows. `manifest sync` rebuilds as part of its refresh.
3. **The authorizer can read projects.** `localindex.NewIndexedPolicyAuthorizer`
   attaches the project reader a successor revision and a health pin are judged
   against. Without it, non-owner project events stay unresolved forever rather
   than being admitted.

A workspace missing any of the three does not misreport: reads answer
`unresolved`/`incomplete` and exit 7, which is the same fail-closed posture every
other evidence-qualified read uses.

## Readiness checks

```bash
manifest sync --json | jq '{schema: .index_schema_version, coverage: .coverage.state, incomplete}'
manifest project list --json | jq '.projects | length'
manifest roadmap list --json | jq '.proof'
```

`roadmap list` reporting `"authoritative": false` is the single most useful
signal: it is true only when project revisions, health folds, task membership,
the graph, and relay coverage are all settled. Anything less is a real gap, not
a display artefact.

## Rollback

**Migration 12 has no down migration, and does not need one.** All four tables
are disposable projections of retained signed events; nothing in them is
authority. Rollback is operational:

1. Stop writers (`manifest daemon`, any `manifest sync` loop).
2. Restore a schema-11 backup of the index, or delete the index entirely.
3. Run the previous binary.
4. Rebuild from retained events and relays.

Project and health events remain on relays throughout. An older binary does not
project them — it has no typed decoder — so they are retained as unresolved
evidence and re-projected when a newer binary returns. No task, checkpoint, or
V2 data is rewritten in either direction.

## Known behaviour worth stating

- **Tightened validation.** Before this work, generic `project`/`initiative`
  entities and `project-health/append` values passed the untyped "some value is
  required" fallback. They had no typed projection, so nothing is reinterpreted;
  a rebuild records previously-accepted malformed events as rejected evidence.
- **Root collisions.** Two authors can claim one logical identity
  `(repository, entity-type, id)`. Resolution is deterministic — lowest
  coordinate wins — and the losing root and its lineage are retained and marked
  `project_identity_conflict`. Memberships naming the losing coordinate qualify
  rollups as incomplete; they are never silently remapped to the winner.
- **List and roadmap require repository-wide project authority.** Filtering a
  listing after disclosure would still have disclosed which projects exist, so a
  project-scoped grant cannot list.
- **Archiving is terminal.** An archived project accepts no revision, no health
  update, and no membership change. Its history stays readable.
- **The health stream is durable state, not delivery.** It notifies nobody;
  notification delivery is `nostrig-8pq`.

## Deferred

Filed separately, not part of this workstream: cycles (`nostrig-zx0`), saved
views (`nostrig-r2y`), notification/inbox delivery (`nostrig-8pq`), web and
timeline UI, and any bd-facing project surface (there is none by design).

## Phase 2 coverage

What this workstream does and does not satisfy, stated exactly:

| Criterion | Status |
|---|---|
| Projects, initiatives, and milestones are configured entirely through signed state | **Satisfied.** One closed `manifest.project.v1` payload, caller-signed, published byte-for-byte, with compare-and-swap over the projected current revision and immutable identity across successors. |
| Health updates are durable, ordered, and convergent | **Satisfied.** An append-only kind-1900 stream with a causal fold: descendants dominate ancestors, concurrent heads tie-break by `(created_at, event_id)`, missing parents stay pending and qualify the projection. Permutation-independent and rebuild-equivalent. |
| Dependencies and hierarchy | **Satisfied for the project graph.** Parent and dependency edges are separate, cycle-checked separately, bounded at depth 16 / 10,000 nodes, and `blocked_by` is derived rather than stored. Project edges are deliberately not inserted into task dependency readiness. |
| Rollups | **Satisfied.** Computed under the project's own signed policy, deduplicated by canonical id, with deleted/archived/canceled work excluded from the actionable denominator. Task and subproject progress are reported separately and never blended. |
| Roadmap data | **Satisfied.** Deterministic `(scope, rank, coordinate)` order with no allocator and no reservation; rank collisions are legal and tie-break by coordinate. |
| Authority is signed, and local policy can only narrow it | **Satisfied.** Owner/lead narrowing runs against the grant chain's resolved root principal after a signed allow; the local overlay has no path that adds a project scope. Proven cell by cell in `internal/coordination/project_test.go`. |
| Reads never claim more than their evidence | **Satisfied.** A graph, rollup, or roadmap is authoritative only when project revisions, health folds, task membership, and relay coverage are all settled; anything less exits 7. |
| Project state reaches a fresh workspace | **Satisfied.** Projects are repository-anchored, so they ride the entity round a fresh workspace can run knowing only its repository; health updates ride the repository operation stream. |
| bd compatibility | **Not applicable.** Beads 1.0.3 has no project vocabulary, so there is nothing to be compatible with and no shim was added. |
| Notification of health changes | **Not this workstream.** The health stream is durable state; delivery is `nostrig-8pq`. |
