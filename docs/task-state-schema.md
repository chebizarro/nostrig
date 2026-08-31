# Canonical task-state schema

Manifest stores authoritative task state as parameterized replaceable kind `30900`
events with `d=task:<beads-id>`.

## Versions

- `cascadia.task-state.v1` is read-only compatibility input.
- `cascadia.task-state.v2` is the current write format. Its JSON content also
  contains `"schema_version":"cascadia.task-state.v2"`.
- Unknown versions fail closed.

The event `schema` tag, content schema version, task ID, status, priority,
assignee, labels, epic coordinate, repository coordinate, NIP-34 root, and
typed dependency coordinates are validated for agreement.

## V3 operation and compatibility projection

Dual-write represents each accepted mutation as an ordered sequence of signed
kind-1900 operations and folds it into a canonical V3 checkpoint. The checkpoint
contains the frozen protocol/materializer versions, repository/task coordinate,
material compatibility revision, causal frontier, conflicts, and complete V3 task
state. The exact local checkpoint is always paired with its replay basis; a
checkpoint without that basis is not an exact continuation source.

Kind `30900` remains the V2 compatibility event for old clients. It is built only
from `ProjectV3ToV2` of the prepared checkpoint and is published after checkpoint
quorum but before the ACK. The ACK's `event_id` and `revision` identify this exact
signed compatibility event, while `v3_revision`, operation ID(s), and `frontier`
provide additive proof for V3-aware clients. Canonical V2 fields in the ACK,
parsed kind-30900 event, and V3 projection must be equal after every successful
mutation.

### Dependency graph and V2 omission

V3 checkpoints retain stable dependency edge IDs and the closed relations `blocks`, `blocked-by`, `tracks`, `related`, `parent-child`, `discovered-from`, `until`, `caused-by`, `validates`, and `supersedes`. Targets are local task IDs, explicit `external:<project>:<capability>` values, or valid addressable coordinates. Gate mode and canonical object metadata remain protocol-native edge state.

The V2 projection remains intentionally lossy. Only `blocks`, `blocked-by`, `parent-child`, and `discovered-from` with local targets are representable. Expanded relations and every external target are omitted, including an external `blocks` edge. Consequently adding or removing only V3-exclusive edges does not change the kind-30900 material document or `V2CompatibilityRevision`; old clients continue parsing the same fields and counts.

Authoritative expanded-edge mutation uses stable IDs through `add_edges`/`remove_edge_ids` and is validated against the generation-consistent graph before any journal bundle or publication is created. See the frozen [V3 dependency engine contract](./designs/v3-dependency-engine-contract.md).

### Hierarchy authority and aliases

`TaskStateV3.ParentID` is the structural parent authority. Historical/imported
`Epic` is promoted only when `ParentID` is empty and is thereafter mirrored from
it; conflicting non-empty values fail validation. `ProjectV3ToV2` derives the
legacy V2 `epic` field from `ParentID`.

Hierarchy consumers synthesize one deterministic report-direction
`parent -> child` edge per scalar relationship. New mutations cannot directly
assert this edge. Matching imported assertions are accepted and verified;
mismatching, non-local, duplicate, or multiply-parented assertions fail closed.
Parent assignment requires a same-repository live epic and passes bounded depth
and cycle validation before mutation preparation.

`Aliases` remains the observed-remove lookup set. The reserved
`metadata/manifest.display_alias` scalar certifies at most one final display
alias and must name a current alias member. Imported/provisional aliases are not
final merely because they parse. Canonical task IDs remain immutable and always
win identifier resolution. See the frozen [hierarchy and swarm contract](./designs/hierarchy-swarm-contract.md).

### Rich fields and lifecycle mutation

Single-task create/update accepts typed rich deltas for estimate points, due and
expiry timestamps, design, skills, and specification IDs. Set replacement is
compiled as observed-dot removals plus deterministic additions; clearing is
explicit and limited to estimate, due, expiry, and design. Fractional estimates,
non-RFC3339 boundaries, duplicates, and conflicting set/clear or replace/add
requests fail before publication.

Lifecycle RPCs compile to the frozen `lifecycle/transition`, `field/set`, and
`delete/soft|restore|purge-marker` operation families. Non-closing duplicate
marking sets `duplicate_of`; duplicate-merge is the protected terminal
transition. Recoverable delete never emits a legacy hard deletion. V2 projection
maps deferred to `STATUS_DEFERRED`, maps terminal lifecycle states to closed
where representable, omits V3-only rich fields, and defensively redacts purged
content. Successful mutation ACKs add the persisted checkpoint's full `task_v3`
while retaining the existing V2 `task`, `event_id`, and `revision` fields.

Readiness excludes future deferrals (the exact deadline is ready), pinned,
hooked, and purged tasks. Purged is terminal/non-retryable and suppresses the
ordinary deleted reason. Relay-only legacy readiness remains unchanged.

### Duplicate links and lexical detection

A duplicate mark is a non-terminal `field/set duplicate_of`; duplicate merge is
the existing protected `lifecycle/transition` to `duplicate/canceled`. No new
protocol operation or reducer rule is introduced for detection. Native mutation
preflight rejects absent or cross-repository targets, self-links,
deleted/purged targets, and targets whose own `duplicate_of` is non-empty.
Same-target retries are idempotent and retargeting conflicts. Sequential chains
and cycles are therefore rejected; independently concurrent cross-source cycles
cannot be excluded atomically by the per-source base revision and remain direct
edges that readers never recursively traverse.

Migration 0006 flattens `duplicate_of` into the generation-scoped query
projection. Reverse listing returns direct marks and merges. Repository-wide
`lexical-duplicate-v1` detection uses canonical search documents, exact-title or
symmetric weighted-Dice ppm scoring, stable task-ID tie breaks, and hard corpus
and pair bounds. Purged tasks are always omitted. Coverage and materializer
evidence qualify every result; the CLI fails closed unless incomplete reads are
explicitly allowed.

### Claim operation stream

Claims use the closed kind-1900 operation family `claim/request`, `claim/grant`,
and `claim/release`. A request carries the proposed worker. A coordinated grant
is signed by an authority in the operation's exact pinned policy revision and
carries worker, deterministic lease ID, expiration, request event ID, and the
pre-request frontier. Release identifies the worker/lease and records either an
explicit release or expiration before any replacement grant.

`task/claim`, `queue/claim-next`, and the `queue/dequeue` alias all produce this
same task operation stream. Claim-next additionally publishes a queue projection
whose lease tuple exactly matches the grant. The operation, checkpoint,
kind-30900 projection, queue projection, and ACK are one recoverable ordered
bundle. A confirmed projection sets the V2 assignee/lifecycle only from the
applied grant.

Eventual mode emits requests but no grant, queue lease, or safe V2 assignee.
Requests converge by `(created_at,event_id)` and remain explicitly unsafe.
Unresolved policy emits nothing. See the frozen
[V3 coordination contract](./designs/v3-coordination-contract.md).

See [the dual-write runtime contract](./designs/dual-write-runtime-contract.md)
for crash recovery, operator repair, rollout, rollback, and V3-authoritative
cutover rules.

## v1 migration rules

Decoding a valid v1 event deterministically promotes it into the complete
in-memory model:

1. Existing scalar fields and timestamps are preserved.
2. Every legacy `depends_on` ID becomes a typed `blocks` dependency.
3. `metadata["nip34.repo_addr"]` becomes the top-level repository and remains
   mirrored in metadata for old query and NIP-34 paths.
4. Missing workflow history is left absent; timestamps are never invented.
5. New writes always use v2.
6. Once a canonical author/task coordinate has valid v2 state, later v1 state
   is ignored so an old writer cannot erase v2-only fields. A later canonical
   tombstone still deletes the task.

`MigrateTaskStateV1` exposes the same idempotent transformation for callers and
tests.

## Beads JSONL mapping

The local projection uses the Beads v1.0.3 field names and numeric priority
values (`0`–`4`, plus fleet convention `9`). It covers creator (`created_by`),
owner, issue type, lifecycle timestamps, reasons and blocker text, typed
dependencies, comments and counts, acceptance criteria, notes, labels,
project/epic/queue/repository, review and quality state, checkpoints, source
control references, execution attempts, and agent sessions.

The reader also accepts historical Nostrig aliases retained for pre-rename compatibility (`created`, `updated`,
`dependsOn`, and string `P<n>` priorities), but the renderer emits only the
current snake_case Beads shape.

## NIP-34/Gitea synchronization metadata

The original NIP-34 root identity is the canonical tuple `nostr.id`,
`nostr.kind`, `nostr.pubkey`, and `nip34.repo_addr`. A Gitea issue link is
an all-or-none `gitea.base_url`, `gitea.owner`, `gitea.repo`,
`gitea.issue_number`, and derived `gitea.issue_url` tuple. New task events
index the latter with a marked `r`/`gitea-issue` tag; the parser rejects
content/tag disagreement.

`sync.<side>.source_revision` and `sync.<side>.last_sync_revision` record
the last reconciled Manifest, NIP-34, and Gitea semantic revisions.
`sync.origin` and `sync.origin_revision` record the last material import.
All `sync.*` keys are excluded from material task revision calculation to
prevent checkpoint-only update loops. See
[the reconciliation contract](./nip34-reconciliation.md).

## Artifact references

Patch bodies, transcripts, logs, and other large payloads are never embedded.
They require a lowercase SHA-256 and an HTTP(S) Blossom URL whose final path
component is that hash. Lightweight evidence may instead use a `reference`
such as a Nostr event ID, commit ID, or external record identifier.

## Hygiene consumption (read-only)

Native Hygiene reports read this schema and create no canonical task state. They
consume it as follows:

- **Activity** is `max(UpdatedAt, latest allowed-and-applied kind-1900
  operation)`, falling back to `CreatedAt` only when both are absent, and
  reported as `unknown` when none exists. `UpdatedAt` and `CreatedAt` come from
  the checkpoint; the operation timestamp comes from the signed outer event, so
  neither alone covers imported, checkpoint-only, and post-update histories.
  Unix zero is a valid timestamp, is normally stale, and is never conflated with
  an absent one; the reported `activity_source` always states which fact was
  used.
- **Exclusions** use the existing lifecycle mechanisms unchanged: `DeletedAt`,
  `ArchivedAt`, and the `purged` status remove a task from every hygiene report,
  and the `completed`/`canceled` status categories remove it from staleness and
  orphan candidacy. Hygiene adds no tombstone, soft-delete, restore, or purge
  mechanism of its own.
- **Descriptions** are linted against issue-type templates; `Description`,
  `IssueType`, `Status`, `StatusCategory`, `Priority`, `Assignee`, and `Aliases`
  are read but never written.

See `docs/designs/hygiene-contract.md` for the frozen rules.
