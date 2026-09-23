# Manifest as a Linear/Beads Replacement — Comprehensive Plan

> Date: 2026-08-29 · Companion to: docs/investigations/nostrig-vs-linear-beads-2026-08-29.md (parity audit)

## Naming: nostrig → Manifest

As part of this evolution the application is renamed from **nostrig** to **Manifest**, aligning with the current stack and better reflecting its purpose (a signed, materialized manifest of work). Decisions:

- **Scope**: docs and this plan adopt the Manifest name now; the code rename is a dedicated Phase 0 workstream, not an ad-hoc sweep.
- **Go module path**: stays `github.com/chebizarro/nostrig` until the GitHub repository is renamed; module path migration is bundled with that rename.
- **Env compatibility**: `MANIFEST_*` env vars become canonical; `NOSTRIG_*` equivalents (`NOSTRIG_REPO_ADDR`, `NOSTRIG_CANONICAL_AUTHORS`, `NOSTR_RELAY` untouched) remain accepted as deprecated aliases with a startup warning — the cascadia fleet sets them in live deployments.
- **Binary compatibility**: the `manifest` binary ships with a `nostrig` alias (symlink or argv[0] dispatch) so existing scripts, the OpenClaw skill, and gastown integration keep working through a deprecation window.
- **Protocol namespace**: new protocol tags use `manifest:<domain>` / `manifest:<entity-type>`; legacy kind-30900 `cascadia.task-state.v2` schema identifiers are unchanged (compatibility projection).
- Canonical references now use `cmd/manifest/...`, `config/manifest-acl...`, `.manifest/` cache paths, and the `manifest task` CLI. The externally referenced `skills/nostrig-agent` path, the `nostrig` binary alias, matching `NOSTRIG_*` fallbacks, and existing `.nostrig/` state remain compatibility surfaces.

# Summary

Evolve Manifest from a relay-backed task ledger into a decentralized collaboration platform by preserving its existing kind-30900 compatibility surface while introducing signed operation logs, deterministic field-level materialization, a local/hosted indexer, richer collaboration entities, a `bd`-compatible CLI, local-first web clients, and optional hosted delivery services. This requires a staged architectural expansion rather than targeted additions: Beads parity depends on graph, history, lifecycle, memory, and CLI compatibility, while Linear parity additionally requires teams, projects, cycles, views, notifications, triage, APIs, integrations, analytics, and a polished UI. The design keeps relays and signed events authoritative; indexers, APIs, search services, and notification gateways remain replaceable projections.

# Current-state analysis

## Existing responsibilities and data flow

Manifest currently has four principal layers:

1. **Canonical data model**
   - `proto/beads.proto` defines the wire model.
   - `internal/taskmodel/model.go` defines the JSON representation, v1/v2 conversions, normalization, validation, stable/material revisions, and Gitea linkage.
   - The model is considerably richer than the operational command surface: comments, projects, epics, review, quality, execution attempts, sessions, artifacts, and metadata can all be represented.

2. **Nostr encoding and relay access**
   - `internal/nostr/task_state_v2.go` and `publisher.go` encode tasks as parameterized-replaceable kind `30900`, `d=task:<id>`.
   - V2 content and indexed tags are checked for agreement.
   - `internal/nostr/client.go` performs bounded, paginated relay reads and explicitly rejects incomplete traversal.
   - `internal/beads/query.go` scopes reads to trusted authors plus a repository or exact task set.
   - `internal/beads/relay_backend.go` collapses relay history by author/task coordinate and applies kind-5 tombstones.

3. **Authoritative mutation service**
   - Agent CLI mutation:
     `agent_cli.go` → signed/gift-wrapped ContextVM request → `taskfabric.Serve` → command journal → `Handler.dispatch` → ACL → resource lock/CAS → `RelayLedger` → kind-30900 publication → correlated response.
   - `internal/taskfabric/serve.go` is the definitive method implementation. Its RPC surface is limited to task create/claim/assign/update/close/delete/quality-status and queue enqueue/dequeue/list.
   - `internal/taskfabric/atomic.go` supplies whole-task and whole-queue optimistic concurrency.
   - `internal/taskfabric/relay.go` serializes mutations only within the process and publishes whole replacement state.
   - `authz.go` applies static per-caller, per-repository, method, role, and selected field restrictions.
   - `command_processor.go` and `journal.go` provide request deduplication, replay, cached responses, and crash recovery.

4. **Projection and integration**
   - `sync.go` pulls canonical relay state into `.manifest/task-cache.jsonl` and renders `.beads/issues.jsonl`.
   - Local Beads state is diagnostic only; `sync --push` is rejected.
   - `reconcile/reconcile.go` compares canonical tasks, trusted NIP-34 status, and explicitly linked Gitea issues.
   - Gitea owns linked title/description; Manifest owns open/closed state.
   - PSTF quality is externally produced and internally enforced at closure.
   - Gastown and the OpenClaw skill consume the ledger but do not constitute built-in orchestration.

## Current schema, exposure, and operational distinctions

| Capability | Schema | CLI/RPC | End-to-end | Indirect only |
|---|---:|---:|---:|---:|
| Core task CRUD | Yes | Yes | Yes | |
| Typed dependencies | Yes | Yes | Limited vocabulary/readiness | |
| Comments | Yes | No | No | Import/projection only |
| Project/epic references | Yes | No management API | Referential only | NIP-34 repository projection |
| Review | Yes | Partial | Closure approval only | |
| Quality gates | Yes | Query/enforcement | Yes, for trusted external results | PSTF executes checks |
| Attempts/checkpoints/evidence | Yes | Yes | Yes | |
| Agent sessions | References | Yes | Reference lifecycle only | ContextVM runs sessions |
| Arbitrary metadata | String map | Dedicated keys only | Partial | Importers preserve it |
| Beads interoperability | Yes | Sync/migrate | Read projection and one-time import | Not `bd` command parity |
| NIP-34/Gitea | Metadata/tags | Reconcile CLI | Narrow three-way reconciliation | No continuous webhook loop |

## Existing code to reuse

The future design should extend, rather than replace:

- `taskmodel.Normalize`, conversion, artifact validation, material revision, and strict decoding.
- `CanonicalTaskQuery`, paginated relay traversal, and explicit incomplete-query errors.
- `TaskStateProjection` as the compatibility materializer for v1/v2 events.
- ContextVM request/response correlation, NIP-59 wrapping, NIP-46 signing, durable journals, and relay outbox.
- `Ledger` mutation seams and structured `ConflictError`.
- ACL field checks and audit sink, while changing the policy source.
- PSTF quality ingestion and close gates.
- Explicit Gitea links, ETags, revision checks, and reconciliation authority rules.
- Cache/rendering abstractions for local projections.
- Stable agent JSON envelopes and exit codes.

## Blocking constraints

1. **Whole-task replacement is not sufficient for distributed writers.** Different-field changes conflict, while multiple independent arbiters can still race and resolve by event ordering.
2. **Kind 30900 cannot be changed incompatibly in place.** An old reader fails closed on an unknown schema and a newer replaceable event would hide the last v2 state at the same coordinate.
3. **Relay queries are not a product search index.** They provide tag filtering, second-resolution cursors, and EOSE—not full text, joins, aggregation, saved views, or analytics.
4. **Static ACL files are service configuration, not decentralized organization state.**
5. **Schema richness is ahead of operational exposure.** Adding further fields without shared mutation, query, and UI paths would deepen the existing mismatch.
6. **Application-level signature verification is not visibly performed by `CanonicalTaskQuery.ValidateEvent`.** Unlike repository announcements, NIP-34 statuses, quality events, and commands, canonical task reads rely on relay behavior plus structural validation. The new ingestion boundary must verify every event explicitly.
7. **Deletion cannot guarantee erasure from public relays.** Tombstones can alter visibility but cannot retract independently retained data.
8. **Private content cannot support ordinary server-side search without either sharing decryption keys or leaking a search index.**

## Change strategy

This is a **broad, staged architectural evolution**, not a targeted refactor. The implementation should use a strangler approach:

- Keep kind `30900` v2 and existing CLI contracts working.
- Introduce the new protocol and materializer beside them.
- Dual-publish compatibility snapshots during migration.
- Move reads to the new materializer before declaring new operations authoritative.
- Build every client—native CLI, `bd` shim, API, and UI—over the same domain/query services.

A big-bang schema replacement would strand existing readers and make rollback unsafe.

# Design

## 1. Product thesis

### Vision

A decentralized “Linear + Beads” should be:

- **Nostr-native:** canonical changes are signed events replicated across user-selected relays.
- **Sovereign:** a solo developer can run a local indexer and signer without a vendor account.
- **Federated:** teams can use hosted relays/indexers without making those services canonical.
- **Local-first:** clients retain a usable materialized database, queue offline-safe mutations, and reconnect to any authorized relay set.
- **Agent-first:** claims, attempts, checkpoints, evidence, review, quality, memory, and machine-stable interfaces are first-class rather than integrations added afterward.
- **Auditable:** every accepted change has a signer, policy revision, causal ancestry, and immutable operation event.
- **Interoperable:** NIP-34 objects, Beads workflows, Git forges, APIs, and hosted UI clients are projections or adapters over one event model.

### Structural advantages

Manifest can offer properties centralized trackers do not naturally provide:

- Repository and task portability independent of a SaaS workspace.
- Cryptographic actor attribution and tamper-evident history.
- Multiple relay and indexer providers with self-hosted fallback.
- Direct agent participation through scoped delegated keys.
- Public open-source task state that is natively subscribable.
- Offline operation creation and eventual federation without exporting from a vendor database.
- Replaceable search/API/UI providers because they do not own canonical state.

### What must be compensated for

Centralized products get the following almost for free:

- Serializable transactions.
- Globally ordered counters and human-readable IDs.
- Complete full-text indexes.
- Reliable notification delivery.
- Low-latency realtime fan-out.
- Private tenant isolation.
- Abuse controls.
- Referential integrity and graph-wide validation.

Manifest must compensate with explicit coordination authorities for scarce/atomic operations, deterministic materialization, completeness metadata, optional indexer services, encrypted team key distribution, and clear degraded-mode behavior.

## 2. Target personas

### Solo developer with an agent fleet

Needs:

- `bd`-compatible commands and JSON output.
- Local SQLite operation without a mandatory hosted service.
- Shared ready queues, collision-resistant IDs, atomic claims, dependency explanations, history, memory, formulas, and hygiene.
- Git/worktree awareness and reliable offline reads.
- A local daemon that can synchronize to relays when connectivity returns.

Default deployment:

```text
bd/manifest CLI → local manifestd + SQLite/FTS → selected relays
                                  ↘ NIP-46 signer
```

### Team or organization replacing Linear

Needs:

- Teams, members, roles, private projects, workflow configuration, cycles, roadmaps, saved views, notifications, triage, SLAs, analytics, and integrations.
- A polished web client and predictable realtime updates.
- SSO/SCIM bridges where enterprise identity is required.
- Hosted availability without surrendering exportability or canonical ownership.

Default deployment:

```text
web/PWA → relays directly (Nostr-first; no API dependency) · CLI/integrations → API/indexer cluster → relay quorum
     ↕ IndexedDB      ↘ notification/integration workers
     ↘ NIP-46 or delegated device key
```

### Open-source project in the NIP-34 ecosystem

Needs:

- Public issue, PR, patch, comment, project, and roadmap discovery.
- Maintainer-scoped trust and spam-resistant public contribution workflows.
- NIP-34 reconciliation without forcing a single forge.
- Public read access with restricted mutations and triage queues.

Default deployment:

```text
direct relay readers + public indexers
contributors sign proposals/comments
maintainers accept, assign, merge, or reject through repository policy
```

## 3. Replacement definition

“Replacement” means functional workflow replacement, not protocol cloning:

- **Beads:** scripts using the inventoried `bd` 1.0.3 issue, graph, history, memory, formula, lifecycle, hygiene, and interchange workflows can move to the Manifest-backed `bd` binary with documented equivalent results.
- **Linear:** teams can execute the inventoried issue, project, cycle, view, triage, notification, analytics, API, integration, and permission workflows without retaining Linear.
- Exact Dolt internals, Linear’s private GraphQL schema, and pixel-identical UI behavior are not compatibility targets.

## 4. Protocol and event model

### Protocol publication

Create a versioned **Nostr Task Collaboration Protocol** design and submit it as a NIP before freezing public kind numbers. The scheme is deliberately consolidated to **four new kinds**; discrimination happens via indexed tags and namespaced `d` values, per Nostr convention. Numbers were collision-checked against the NIP registry and Cascadia conventions (Cascadia reserves 30900–30909, so entity/checkpoint kinds moved to 30910/30911); see docs/protocol/manifest-task-collaboration-protocol.md for the authoritative spec.

> Note: immutable operations must NOT use the `10000–19999` range — NIP-01 classifies it as replaceable. The operation kind lives in the regular-event range.

| Kind | Storage class | Purpose | Discriminators |
|---:|---|---|---|
| `1900` | Regular/immutable | All durable operations: task, comment/note, memory, gate response, security grant/revocation, project health, notification delivery | `["t","manifest:<domain>"]`, `["o","<operation>"]`, repository/target `a` tags, optional `p` |
| `30910` | Param. replaceable | Collaboration entities: policy, project, initiative, cycle, saved view, org/team, role-grant snapshot, template, intake, formula, molecule run, memory snapshot, notification preferences, inbox state | Namespaced `d` (e.g. `project:<repo-scope>:<id>`, `policy:<repo-scope>:current`, `grant:<team-id>:<principal>`), mirrored by exact `["t","manifest:<entity-type>"]`, plus scope `a` tags |
| `30911` | Param. replaceable | `TaskCheckpointV3` — current materialized task frontier | `d=task:<repo-scope>:<task-id>`, `["t","manifest:task-checkpoint"]`, repository `a`, schema/status/query tags |
| `20900` | Ephemeral | Presence and sync hints only; never canonical | `["t","manifest:presence"]`, `["o","viewing\|typing\|frontier"]`, scope `a`, optional recipient `p` |

Operation domains on kind `1900`: `task`, `comment`, `memory`, `gate`, `security`, `project-health`, `notification`. The content carries the authoritative `domain`/`op`; the indexed `t`/`o` tags must agree with it (single-letter tags because NIP-01 generic tag filters are single-letter only — multi-character tags like `["domain",...]` are not portably queryable).

Design rules for the consolidated scheme:

- **`d` values embed their scope** (replaceability keys only on kind+author+`d`); prefix matching on `d` is not portable, so every entity also carries an exact `t=manifest:<entity-type>` tag for enumeration.
- **Authorization is signature/policy-based, not kind-based** — sharing a kind never makes relay acceptance an authorization decision; security grants are protected by signer-chain validation.
- **Notifications need no dedicated kind**: an inner `1900` `t=manifest:notification`/`o=deliver` event wrapped in existing kind `1059`; the relay only sees the gift wrap and filters by `p` regardless of inner kind.
- **The one justified dedicated kind is `30911`** (checkpoints): task snapshots are the dominant hot query, need distinct compaction/retention, and must not share the `30900` coordinate (a v3 replacement there would hide the last v2 event from old clients, which fail closed).
- **Query-efficiency mitigations**: query `kind + #t + #o + #a`; require generic single-letter tag indexing in the supported relay capability profile; bootstrap from `30911` checkpoints instead of replaying full operation history; treat relays as transport and enforce retention/ACL in clients/indexers. Split a kind later only on demonstrated relay-performance, retention, or interop evidence — not speculative categorization.

Continue using:

- Kind `30617` for repository identity and maintainer discovery.
- Kind `30900`, schema v2, as the legacy task-state compatibility projection.
- Kind `30000` for legacy epic and queue collections.
- Kind `25910`/NIP-59 for command and response delivery.
- Kind `5` tombstones where the underlying protocol supports visibility deletion.

### Repository advertisement

Extend kind-30617 announcements with optional tags identifying:

- Task protocol version.
- Active `RepositoryPolicy` coordinate.
- Recommended read/write relays.
- Public indexer and API endpoints.
- Coordination authority pubkey(s).
- Supported encrypted-team and delegated-key profiles.

Older NIP-34 readers ignore these tags.

### Task operation shape

`TaskOperation` is the canonical post-v3 mutation unit. It includes:

- Repository and task coordinates.
- Operation schema and unique event ID.
- Referenced `RepositoryPolicy` revision.
- Causal parent operation IDs or checkpoint frontier.
- Typed operation name rather than unrestricted JSON Patch.
- Field or edge being changed.
- Typed value and collection element identifier.
- Optional base checkpoint and security grant references.
- Import batch/source metadata.
- Actor is always derived from the event signer, never trusted from content.

Supported operation families:

- `field/set`, `field/clear`
- `set/add`, `set/remove`
- `dependency/add`, `dependency/remove`
- `checkpoint/append`
- `lifecycle/transition`
- `claim/request`, `claim/grant`, `claim/release`
- `review/request`, `review/approve`, `review/reject`
- `evidence/attach`
- `execution/start`, `execution/update`, `execution/end`
- `delete/soft`, `delete/restore`, `delete/purge-marker`

Unrecognized operation types fail closed.

### TaskCheckpointV3

`TaskCheckpointV3` is a parameterized-replaceable materialized checkpoint with:

- Full task materialization.
- Sorted causal frontier event IDs.
- Frontier digest.
- Materializer/protocol version.
- Referenced policy revision.
- Unresolved conflict records.
- Compatibility revision from the associated kind-30900 projection.

In addition to current v2 fields, v3 introduces:

- `team_id`
- `workflow_state_id`
- derived `status_category`
- `estimate_points` as optional `int32`
- `due_at`, `defer_until`, `archived_at`, `deleted_at`, `recover_until`, `expires_at`
- `design`
- `skills[]`
- `spec_ids[]`
- `parent_id`
- `project_ids[]`
- `cycle_id`
- `label_ids[]` while retaining compatibility label strings
- `duplicate_of`
- `superseded_by`
- `pinned`, `hooked`
- `template_id`
- recurrence rule and next occurrence
- customer/intake request references
- display aliases such as `TEAM-123`
- causal frontier and field-conflict records

Comments are not embedded indefinitely in checkpoints. V2 embedded comments remain readable, while v3 joins `CommentOperation` state during query/export.

### Validation

The shared protocol validator must:

- Verify every event ID and signature before parsing.
- Validate repository, task, team, and policy coordinates.
- Enforce per-kind size and collection-count limits.
- Require content/tag agreement for indexed fields.
- Validate policy and security-grant references.
- Reject timestamps outside configurable skew for security-sensitive operations.
- Reject invalid lifecycle transitions and illegal dependency types.
- Quarantine missing-parent operations until dependencies arrive.
- Reject unknown schemas while retaining the raw event for future reprocessing.

## 5. Deterministic materialization and concurrency

### New component: `internal/materializer`

Introduce one shared Go materializer used by the daemon, indexer, CLI, API, and tests.

Conceptual interface:

```text
Apply(event, currentFrontier) → state changes | pending-parent | rejected
Snapshot(taskCoordinate) → TaskCheckpointV3
Conflicts(taskCoordinate) → field/operation conflicts
```

It owns no network or UI behavior.

### Merge rules

1. **Different fields merge independently.**
2. **Scalar fields use causal last-writer semantics.**
   - A causal descendant replaces its ancestor.
   - Concurrent writes use a deterministic event-time/event-ID winner.
   - The losing value remains in a visible conflict/audit record and can be restored.
3. **Sets use observed-remove semantics.**
   - Labels, skills, spec IDs, evidence, project membership, commits, and PRs use unique add dots.
   - A remove names the observed add dots; it cannot delete unseen concurrent additions.
4. **Dependencies are edge records.**
   - Each edge has a stable `edge_id`, source, target/capability, type, gate mode, creator, and metadata.
   - Removal addresses an edge ID, not merely a target.
5. **Comments, notes, health updates, and checkpoints are append-oriented operation streams.**
6. **Critical state is coordination-controlled.**
   - Claim grants, display-number allocation, destructive purge markers, membership changes, and protected workflow transitions require an operation signed or co-signed by the policy-declared coordination authority.
   - Review and quality operations require roles declared by policy.

### Claim semantics

A partition-tolerant peer network cannot guarantee that two disconnected workers never begin the same task. Manifest must expose this limit rather than imply otherwise.

- Team/fleet repositories declare a coordination authority or threshold authority in `RepositoryPolicy`.
- `claim/request` can be authored offline, but editing begins only after a `claim/grant`.
- The grant includes task, worker, lease ID, expiration, request event, and frontier.
- Coordinators serialize grants and can use the current ContextVM arbiter or a future relay CAS extension.
- Public peer repositories without a coordinator use deterministic eventual winner semantics and display the claim as unsafe until confirmed.
- Queue reservation and task claim become one coordinator transaction at the service layer and one linked grant bundle at the event layer.

### Out-of-order and dropped events

- Duplicate event IDs are idempotent.
- Missing parents place an operation in a pending table; it does not partially mutate state.
- Relay/indexer completeness status distinguishes `complete`, `stale`, `pending_parents`, and `bounded_incomplete`.
- Alternate relays are queried for missing parents.
- Authorized checkpoints allow bootstrap without retaining all historical operations locally.
- Indexers can rebuild deterministically from a checkpoint plus later operations.
- A permanently missing operation leaves an explicit incomplete frontier rather than silently selecting state.

### Publication lifecycle

For coordinated mutations:

1. Validate and authorize the signed request.
2. Persist the operation and response intent in the command journal.
3. Publish the operation to the required relay quorum.
4. Apply it in the materializer.
5. Publish `TaskCheckpointV3`.
6. Publish the kind-30900 v2 compatibility projection.
7. ACK with operation ID, v3 revision, compatibility revision, and frontier.

Cancellation before publication leaves no state. Cancellation after any relay accepts an event remains ambiguous; the existing correlation/outbox recovery behavior is retained.

## 6. Dependency and readiness engine

Create `internal/dependency`.

Supported relations:

- `blocks`
- `blocked-by`
- `tracks`
- `related`
- `parent-child`
- `discovered-from`
- `until`
- `caused-by`
- `validates`
- `supersedes`
- external capability coordinates

Policies identify which edge types must be acyclic and which affect readiness.

Readiness algorithm:

1. Materialize the selected graph at one proven-complete frontier.
2. Resolve local task and external capability targets.
3. Evaluate workflow state, assignee/claim status, defer date, and required gates.
4. Evaluate blocker edges.
5. Evaluate `all-child`, `any-child`, human, timer, CI, forge, and cross-project gates.
6. Return ready tasks plus a structured explanation for every excluded task.

Cycle detection runs incrementally when adding acyclic edges and again during hygiene checks. Missing external targets block readiness unless policy marks them advisory.

## 7. Comments, notes, memory, formulas, and lifecycle

### Comments and notes

New commands:

```text
manifest task comment add|edit|delete|list
manifest task note add|list
bd comment add|list
bd note
```

- Comments support threading, edit history, reactions, soft deletion, actor signatures, and attachments.
- Notes are immutable, append-only comment operations with `mode=note`.
- Imported embedded comments retain asserted original author/time but clearly identify the migration signer and source event.

The frozen Beads JSONL shape is a deliberately lossy compatibility projection. `RenderExport` remains the embedded-v2-only path; application composition that has an active index generation uses `RenderExportWithComments` to join legacy embedded comments with live V3 projections. Joined export fails closed when the projection is absent, incomplete, or lacks seed provenance unless the caller explicitly allows incomplete output. Deleted comments are omitted. Notes are emitted once as ordinary Beads comments, so their `mode=note` distinction is not represented in JSONL; threading, edit/moderation history, evidence, deletion provenance, and migration signer/source remain available only through the rich V3 query.

Collision and order are deterministic: comments deduplicate by normalized task/comment ID with native V3 over imported V3 over legacy embedded precedence, then sort by effective creation time (missing first), exported ID, and canonical V3 ID. Native comments export their create-event ID, creator signer, outer creation time, and current body. Imported comments export their source ID and asserted author/time when present, falling back to the migration signer and outer event time.

Legacy cutover is gated by provenance. Each embedded V2 comment becomes an internal V3 create with import source `cascadia.task-state.v2`, stable batch/source IDs, and asserted identity/time. A body-free compatibility replacement is allowed only after every embedded comment is proven accepted as such an import or the legacy export remains separately readable. Kind-30900/V2 events carry only `comment_count`; V3 comment or note bodies never enter compatibility events or checkpoints.

### Memory

New commands:

```text
manifest memory remember|list|recall|forget|prime
bd remember|memories|recall|forget|prime
```

A memory owns:

- ID, scope (`personal`, `agent`, `team`, `repository`), title/body.
- Tags, source task/event references, creation/update times.
- Expiration and sensitivity.
- Embedding/version metadata as a derived index property, not canonical truth.

`prime` returns deterministic, policy-filtered memories under exactly one explicit byte or non-whitespace-token budget. Ranking and atomic packing are independent of SQLite row order; no memory is truncated. Native reads use the active generation and fail closed on unsupported sensitivity, while list alone can explicitly qualify incomplete state.

Beads interchange keeps the exact `_type:"memory", key, value` record. Rich fields are intentionally lossy; title/body flattening, scope-key collision suffixes, deletion/expiry omission, deterministic import provenance, and the signed journaled import path are frozen in [`memory-runtime-contract.md`](memory-runtime-contract.md). Phase 1 supports only plaintext `public` and `internal`; encrypted/private memory remains deferred to Phase 2.

### Formulas and molecules

New commands:

```text
manifest formula validate|publish|list
manifest molecule cook|pour|show|progress|ready|promote|burn
manifest molecule gate respond
```

- Formulas are declarative data, never arbitrary executable code.
- A run materializes tasks, dependencies, queues, and gates with a deterministic run ID.
- Human responses are caller-signed and proof-indexed; timers use an explicit evaluation timestamp.
- Forge, CI, and cross-project adapters remain fail-closed extension interfaces.
- Wisps carry one TTL across the run and all tasks, with signed promotion or bounded bulk burn.
- Substitution is the closed non-recursive `${name}` language; CEL and arbitrary expressions are deferred.

### Lifecycle

Add dedicated operations and commands for:

- Defer/undefer with dates.
- Reopen.
- Duplicate and duplicate merge.
- Supersede with linked automatic close.
- Pin/hook.
- Archive/unarchive.
- Recoverable delete/restore.
- Purge marker after a recovery period.
- Recurrence and expiration.

A purge marker hides content in compliant clients but cannot promise erasure from third-party relays.

## 8. Indexer, query, and search layer

### New components

- `internal/indexer`: signature-verified ingestion and deterministic materialization.
- `internal/indexstore`: storage interface.
- `internal/indexstore/sqlite`: local/single-user implementation.
- `internal/indexstore/postgres`: hosted/team implementation.
- `internal/search`: query AST, FTS, ranking, and result completeness.
- `cmd/manifest-indexer`: standalone service mode.

Core tables include:

- Raw accepted/rejected events.
- Relay cursors and completeness records.
- Task checkpoints and operation frontiers.
- Field conflicts.
- Dependencies and reverse edges.
- Comments, activity, memories.
- Teams, grants, projects, cycles, views.
- Notifications and inbox state.
- Search documents.
- Import batches and reconciliation revisions.

### Search strategy

- SQLite FTS is the default local engine.
- PostgreSQL FTS is the initial hosted engine.
- OpenSearch is an optional scale adapter, not an initial dependency.
- Query results include index revision, relay coverage, freshness, and pending-parent counts.
- The saved-view filter AST supports nested AND/OR/NOT, field predicates, date ranges, full text, graph predicates, and sort/group definitions.
- Indexer subscriptions provide resumable cursors; loss of a subscription triggers bounded backfill before the index is marked current.

### Private search

Default private search is client-side after decryption. Optional server-side approaches are explicit opt-ins:

- Sharing a team epoch key with a trusted indexer: full capability, lowest privacy.
- Blind exact-term indexes: limited predicates and frequency leakage.
- Trusted execution environments: operational complexity and hardware trust.
- No claim should be made that encrypted full-text search has ordinary plaintext semantics without leakage.

## 9. Organization, team, identity, and permission model

### Identity

- Nostr pubkeys remain principal identities.
- NIP-46 is preferred for root and maintainer signing.
- Devices and agents use short-lived delegated signing keys certified by `RoleGrantSnapshot` and audited by `SecurityGrantOperation`.
- Cold organization/maintainer keys authorize policy and key rotation.
- NIP-98 authenticates HTTP API requests.
- API tokens are derived service credentials with a referenced on-Nostr grant; they never replace the canonical principal.

### Organization and team state

`OrganizationTeam` contains:

- Stable ID and display name.
- Parent organization/team coordinate.
- Visibility.
- Repository/project scopes.
- Identity-provider mappings as noncanonical bridge metadata.
- Current group-key epoch reference for private teams.

`RoleGrantSnapshot` uses `d=team:<team-id>:principal:<pubkey>` and contains:

- Active/revoked state.
- Roles.
- Repository, project, and method scopes.
- Worker/reviewer identity.
- Delegated key and expiration.
- Grant operation frontier.

Roles extend the current set with organization owner/admin, team lead/member/guest, triager, integration bot, and notification worker.

Local daemon policy may **narrow** on-Nostr permissions but must never broaden them.

### Private data

- Private inner events use NIP-44 encryption.
- Delivery uses NIP-59 gift wraps with minimal outer metadata.
- Each team has an epoch key delivered separately to authorized member/device keys.
- Membership changes rotate the epoch for future events.
- Removal cannot revoke copies of historical plaintext already obtained.
- Public tags must not expose task title, labels, project, or assignee for private work.
- Attachments use encrypted Blossom objects; keys are conveyed inside authorized encrypted events.

## 10. Projects, cycles, views, triage, and notifications

### Projects and initiatives

`Project` supports variants `project`, `initiative`, and `milestone`, with:

- Team, owner, lead, status, health, priority.
- Start/target/completed dates.
- Parent and dependency coordinates.
- Task and subproject rollup policy.
- Roadmap ordering.
- Project update stream.

Native commands:

```text
manifest project create|get|list|update|archive|add-task|remove-task
manifest project health add|list
manifest initiative create|list|update
manifest roadmap list
```

### Cycles

`Cycle` supports:

- One- to eight-week date ranges.
- Team and sequence number.
- Cooldown.
- Rollover policy.
- Auto-assignment rules.
- Capacity and scope targets.

Commands:

```text
manifest cycle create|list|update|close|rollover
manifest cycle add-task|remove-task
```

Landed as `manifest cycle create|update|get|list|scope|close|rollover|add-task|remove-task`.
`get` and `scope` are additions: a schedule that can only be listed cannot be
inspected, and a capacity target nobody can measure against is a number in a
payload.

### Saved views

`SavedView` stores a versioned declarative filter AST, not code. Commands:

```text
manifest view create|get|list|update|delete|run|subscribe
```

The UI and CLI use the same AST and query engine.

Frozen as `manifest.saved-view.v1` with three immutable scopes — personal, team,
and repository — plus a separate owner-authored `manifest.view-user-intent.v1`
carrying favorite and subscription intent, because a favorite stored inside a
shared view would make marking your own favorite a rewrite of everybody else's
view. The AST, its bounds, and its three-valued evaluation semantics are
normative in
[`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md)
§5.4; the reference evaluator is `internal/savedview`, a pure package that
imports no index, store, service, or SQL, and its golden vectors are the corpus
a browser port is proven against. SQL and FTS may only produce candidates.

### Triage and intake

`IntakeRequest` supports:

- Source, requester/customer reference, submitted form.
- Triage state: new, accepted, declined, merged, snoozed, routed.
- SLA policy and breach timestamps.
- Linked canonical task.
- Spam/reputation decision.

Queues remain ordered work containers but are not overloaded to represent the full triage lifecycle.

### Notifications

Notifications are derived from authoritative source events:

1. Indexer processes a task/comment/project/security event.
2. Subscription and preference rules select recipients.
3. Notification worker emits an idempotent `NotificationDelivery`.
4. Optional push/email/Slack adapters deliver it.
5. `InboxState` records read, snooze, dismissal, and last-seen cursors.

The idempotency key is based on recipient, source event, rule revision, and channel. Delivery is at least once; clients deduplicate. No exactly-once guarantee is claimed.

## 11. API and integration layer

> **Nostr-first directive (operator, 2026-09-02):** this API layer serves THIRD-PARTY INTEGRATIONS ONLY. The web client (§12) is a first-class Nostr peer and must never depend on it — every capability the web app needs must be expressible in signed Nostr events, not API endpoints.

### GraphQL and subscriptions

Add `internal/api/graphql` and `cmd/manifest-api`.

Queries expose materialized index data with:

- Cursor pagination.
- Completeness and index revision.
- Saved-view filter AST.
- History and conflict records.
- Search and graph traversal.

Mutations use one of two flows:

1. `prepareMutation` returns the operation to be signed; the client submits the signed event.
2. An authorized NIP-46/delegated signer permits the service to sign within a scoped grant.

The API must not publish unsigned server-authored user mutations.

Subscriptions use WebSocket or SSE with resumable index cursors. Reconnect always performs gap recovery before reporting current state.

> **Landed (`nostrig-4e9`).** SSE only; WebSocket is deliberately not offered, because this stream is one-directional, resumable by an identifier the protocol already carries, and survives an ordinary HTTP proxy. Recovery always precedes current: a `current` record first would give a client a moment in which its stale data looked confirmed. The service keeps no ordered log of generation transitions and never claims to replay them — a client whose cursor is stale refetches its queries at the reported generation. Contract and integrator guide: [`collaboration-api-v1.md`](collaboration-api-v1.md).

### Webhooks

Webhook subscriptions are stored as integration configuration, not canonical task state.

- Events include source event ID, task revision, operation type, and delivery attempt.
- Deliveries use HMAC signatures, retry/backoff, DLQ, and replay commands.
- Consumers must deduplicate by delivery/source ID.

> **Secure notification-webhook slice landed (`nostrig-i0z`).** The notification worker now has an operator-configured webhook adapter that resolves opaque target references only through an exact HTTPS-origin allowlist, rejects non-public or mixed DNS answers, pins the approved address through connection establishment, refuses redirects and proxies, and HMAC-signs the existing redacted adapter body. It reuses the notification adapter outbox's bounded retry/backoff/dead-letter lifecycle. This does not yet provide a production worker host, endpoint administration UI, or secret-manager/config-file wiring. Outbound **replay** landed separately as a first-class operator command (`manifest notify webhook-replay list|replay`, `nostrig-m58j`): it lists the delivery lane's dead letters and re-attempts them through the ordinary outbound path, re-sending each notification's original idempotency key so a receiver that already accepted a delivery recorded as failed drops the repeat, and never resetting the monotonic attempt counter the outbox relies on as its crash-safety guard.

### Integration adapters

> **Boundary decision (`nostrig-m58j`, 2026-09-22): adapter-SDK-only, and permanent.** The integrations platform is complete (see the *Integrations platform — complete* deliverable below and the [integrations rollout](integrations-platform-rollout.md)), and the boundary it drew is now standing policy rather than a way-station. Manifest ships and maintains a **small set of high-value reference adapters** plus a **versioned [adapter SDK](integration-adapter-sdk.md) with a conformance harness**; every other integration is built and operated by a third party against that SDK. This is §"What not to build" item 10 ("every integration as core code") applied rather than waived — a reconciliation adapter per vendor, living in this repository and reconciled against a live external API per install, is precisely the maintenance surface that directive declines. The earlier flat list of vendors in this section promised the opposite; that list is retired and replaced by the two lists below.

The reference adapters that shipped, maintained as worked examples of the contract rather than as the integration surface:

- Gitea, GitHub, and GitLab issue/PR **observation sources** — revision-safe and read-only.
- Gitea/GitHub/GitLab **loop-safe forge writers**, echo-suppressed.
- **Slack delivery**, over the hardened notification webhook transport.
- **Jira import** — one-way, through the reversible signed-batch import path (see *Imports/exports — complete* and [`imports-exports-rollout.md`](imports-exports-rollout.md)).
- A **polling-accelerator webhook receiver** — an inbound hint that a poll is due, never an authority.
- **Outbound webhook delivery** with HMAC signatures, bounded retry/backoff, a dead-letter queue, and **replay** (`manifest notify webhook-replay list|replay`, `nostrig-m58j`). Replay is the one integration surface that ships as a first-class operator command rather than as an SDK adapter, because it recovers the built-in delivery lane's own dead letters; see the Webhooks note above.

**Explicitly outside the built-in commitment**, to be built by third parties on the SDK rather than scheduled here:

- **Sentry** ingestion.
- **Zendesk/Intercom/Front-style customer intake.** The customer/SLA workstream landed the *entities* such an adapter would target, but code that speaks one support desk's API is a third-party concern, not core code.
- **Two-way Jira synchronization.** One-way Jira import ships as above; bidirectional sync — field authority, echo suppression, and conflict reconciliation against a live external system per install — is exactly the per-vendor surface this boundary exists to refuse.

Third parties integrating any of these build against the versioned [adapter SDK](integration-adapter-sdk.md): it declares field authority and echo-suppression policy and reuses the revision/ETag reconciliation patterns from `internal/reconcile`, and its conformance harness certifies an adapter against the contract without that adapter living in this tree.

## 12. UI and local-first sync

### Web client

> **Nostr-first directive (operator, 2026-09-02):** the web app interacts ONLY via Nostr events and must function entirely without the backend/CLI/API: direct relay reads with client-side materialization (WASM build of the Go materializer, or a TS fold certified byte-equivalent against the golden vectors), mutations as caller-signed NIP-59-wrapped ContextVM commands published to relays, NIP-07/NIP-46 signing. The indexer/API mode below is struck for the web client; it remains available to integration tooling.

Create a TypeScript PWA under `web/` with:

- IndexedDB event and materialized-state cache.
- Web Worker materializer or shared WASM-compatible validation core.
- Inbox, task detail, list, board, timeline, cycle, roadmap, triage, search, settings, and conflict views.
- Direct-relay mode ONLY (per the Nostr-first directive; indexer/API mode removed from the web client's scope).
- NIP-46 login plus delegated device keys.
- Offline read support and offline-safe operation drafting.

### Offline mutation rules

- Commutative field/set operations, comments, notes, and memory writes can be queued offline.
- Claim grants, display-number allocation, destructive operations, and protected transitions require online coordination.
- Queued operations retain their causal parent and show `pending`, `published`, `materialized`, `conflicted`, or `rejected`.
- Rejected operations remain locally inspectable and can be rebased.
- UI state never treats an ephemeral presence hint as confirmation.

### Display IDs

Canonical task IDs remain collision-resistant and repository-scoped. Linear-style `TEAM-123` aliases are allocated by a team coordinator:

- Offline creation receives a provisional hash alias.
- The canonical task ID never changes.
- The display alias is assigned after reconnection.
- Imports preserve old Linear/Beads IDs as aliases.

## 13. Unified command and method registry

The supported method list is currently repeated across `authz.go`, `serve.go`, `relay.go`, role checks, and CLI code. Replace these parallel lists with one internal method descriptor registry containing:

- Method name.
- Parameter schema.
- Required resource and revision type.
- Allowed roles.
- Field authorization metadata.
- Handler binding.
- Stable CLI operation name.

Both native CLI and `bd` compatibility commands must invoke the same application services. They must not maintain separate mutation semantics.

# Phased roadmap

## Sizing legend

- **S:** up to two engineer-weeks.
- **M:** roughly three to six engineer-weeks.
- **L:** roughly two to four engineer-months.
- **XL:** multi-workstream effort of four to nine months.

Sizes assume engineers familiar with Go, Nostr, and the existing code. They are relative planning units, not delivery commitments.

## Phase 0 — Protocol and convergence foundation

This phase is a prerequisite for credible parity and must precede broad new product features.

| Workstream | Size | Deliverables | Dependencies | Acceptance criteria |
|---|---:|---|---|---|
| Protocol/NIP | L | Event schemas, kind allocation, policy, encryption, causal rules | None | Published design; kind collision review; golden event vectors |
| Signature-safe ingestion | M | Explicit verification on canonical reads and index ingestion | None | Invalid signatures never enter projections; existing valid fixtures pass |
| V3 operation/materializer | XL | Task operations, checkpoints, CRDT merge, conflict records | Protocol | Permuting the same valid event set produces byte-equivalent materialization |
| Indexer/storage | XL | SQLite/Postgres stores, relay cursors, rebuild, completeness | Materializer | Rebuild from relays/checkpoint converges; gaps remain explicit |
| Dual-write migration | L | V3 operation/checkpoint plus v2 kind-30900 projection | Materializer, outbox | Old and new clients observe equivalent v2 fields after every ACK |
| Unified method registry | M | One method/role/parameter registry | Existing handler | No duplicated supported-method lists remain |
| Manifest rename | M | `manifest` binary + `nostrig` alias, `MANIFEST_*` env with `NOSTRIG_*` fallback + deprecation warning, docs/deploy-unit/skill updates; module path deferred to repo rename | None | Fleet runs unmodified with legacy env/binary names; new names documented and preferred |
| Coordination authority | XL | Atomic claim grants and queue+claim bundle | Policy, materializer | Three-agent race yields exactly one confirmed claim |

The Phase 0 runtime semantics are now frozen in four composable contracts:
[V3 materializer](./v3-materializer-contract.md),
[V3 indexer/storage](./v3-indexer-storage-contract.md),
[dual-write runtime](./dual-write-runtime-contract.md), and
[V3 coordination](./v3-coordination-contract.md). The coordination acceptance
covers direct, queue, and mixed three-worker races; request/grant restart
boundaries; expired re-grant; current-policy transitions with pinned historical
replay; and deterministic unsafe eventual mode. General policy roles,
threshold/elected coordination, and cross-host exclusion remain later work.

## Phase 1 — Beads parity

### Workstreams

| Workstream | Size | Key deliverables | Dependencies | Status |
|---|---:|---|---|---|
| `bd` compatibility binary | XL | `cmd/bd`; command parsing, output, exit codes, config discovery | Shared query/mutation services |
| Rich issue fields/lifecycle | L | Estimate, design, skills, spec IDs, due/defer, reopen, supersede, archive, restore, TTL | V3 materializer |
| Dependency engine | XL | Full vocabulary, cycles, external capabilities, gate modes, `ready --explain` | Indexer/materializer |
| Comments and notes | L | Threaded comments, append-only notes, edit/delete audit, JSONL projection | Comment operations |
| History/query/diff | L | Search, count, issue timeline, field diff, actor audit | Indexer |
| Duplicate detection | L | Deterministic exact/lexical detection, reverse links, and validated native mark/merge; semantic embeddings deferred | Search/indexer |
| Memory | L | Remember/recall/forget/prime, scoped plaintext memory, Beads interchange | Policy/indexer; private encryption deferred |
| Formulas/molecules/wisps | XL | Declarative formulas, runs, gates, cook/pour/bond/distill | Dependency/gate engine |
| Hierarchy/swarm | L | Delivered: hierarchical display IDs, rollups, guarded close eligibility, deterministic validation, and swarm run execution (a `swarm` formula pours through the same durable signed path a `work` formula does); declined: patrol scheduling; deferred: automatic dispatch | Dependency, molecules |
| Hygiene | L | Delivered: read-only stale/orphan/lint/doctor/stats/preflight reports; relay-history GC/compaction N/A to this row | Indexer/history |
| Interchange | L | Issues, dependencies, labels, comments, memories, history, import batches | All domain models |
| Local daemon | L | Delivered for read-side index maintenance only: strict workspace discovery/init, linked-worktree sharing, verified SQLite/FTS sync, offline evidence, and foreground relay subscriptions with health/status. Mutation arbitration remains in `manifest serve`; [offline mutation queueing](#offline-mutation-rules) is deferred to a separate follow-up bead. | Indexer |
| Compatibility acceptance | L | Golden corpus against inventoried Beads 1.0.3 behavior | All Phase 1 work |

The Phase 1 Interchange workstream is delivered. `manifest export [--out] [--full]` is read-only and active-generation-qualified; default output remains Beads-portable issue plus memory JSONL, while full output adds namespaced dependency, label, comment, and immutable batch records. `manifest import beads` provides bounded streaming, deterministic title deduplication, and signed per-operation provenance; `manifest import list-batches` reconstructs immutable batch evidence; and `manifest import revert` derives merge-aware signed compensation that preserves unrelated later edits. All writes use normal ContextVM policy, concurrency, journal, outbox, and materializer machinery. Full history remains an explicit versioned extension point rather than an invented event-log format. The frozen taxonomy, ordering, bounds, reports, compensation rules, and deferrals are in `beads-interchange-contract.md`.

The History/query/diff workstream is implemented as an additive local-index
read surface: accepted operations remain canonical; deterministic replay owns
timelines/revisions; generation-scoped typed predicates, count, and lexical
search own disposable derived state; and relay comparison uses a separate
in-memory verified index with frozen authorization. Native `manifest task
show|history|diff|search` plus indexed `task list --count` use versioned
`nostrig.*.v1` envelopes. Native `manifest task duplicates|find-duplicates`
adds direct reverse-link reads and deterministic `lexical-duplicate-v1` scoring
with complete-corpus evidence; semantic embeddings remain deferred. Duplicate
mark/merge reuse the existing RPC operations and add pre-publication direct-edge
validation. The legacy relay/V2 task commands and all publication, journal,
protobuf, and ContextVM contracts remain unchanged. See
`v3-indexer-storage-contract.md` and `../agent-cli.md` for the frozen details.

Hierarchy/swarm groundwork is delivered through authoritative coordinator-
allocated aliases, scalar `ParentID`, migration-0007 hierarchy projections,
proof-qualified children/rollup/close services, and read-only deterministic
`manifest swarm validate`. The validator composes hierarchy and `blocks` edges,
SCC cycles, topological dispatch waves, boundary dependencies, and existing
readiness classifications without creating a run or mutation.

Two different things are called "swarm" here, and conflating them is what kept
this row misreported. `manifest swarm validate` is the read-only *subgraph*
validator described above. `swarm` is also one of the three formula categories
(`work`, `swarm`, `patrol`), and *that* is what "swarm run execution" names:
formula/molecule work and swarm pours now persist deterministic runs and real
task groups through the ordinary durable signed path, so swarm run execution is
delivered, not outstanding. The two are separate subsystems; the validator
staying read-only says nothing about whether swarm formulas execute.

Of the remaining two, patrol scheduling is **declined, not pending**: pouring a
`patrol` formula is a typed refusal (`patrol_scheduling_unsupported`) that the
formula runtime contract freezes as an explicit deferral and a test asserts.
Automatic dispatch — acting on the validator's waves without a human asking —
is the one genuinely open item, and it carries a standing constraint: it must
travel the ordinary signed create/claim path under the caller's own authority,
as recurrence did. Recurrence registered no `recurrence/run` method and minted
no `recurrence-worker` role, because a dispatcher role would gate nothing that
the caller's own create authority does not already gate; a rule test enforces
that absence. Automatic dispatch inherits the same discipline, which rules out
a dispatcher principal rather than leaving the choice open.
See `hierarchy-swarm-contract.md`.

### Required `bd` surface

At minimum:

```text
bd create|show|list|search|count|update|claim|close|reopen
bd delete|restore|purge|defer|undefer|supersede|pin|hook
bd ready --explain
bd dep add|remove|tree|cycles
bd comment add|list
bd note
bd history|diff|duplicates|find-duplicates
bd remember|memories|recall|forget|prime
bd cook
bd mol pour|show|bond|distill
bd stale|orphans|lint|doctor|stats|preflight
bd export|import|setup|onboard
```

`bd dolt` compatibility commands may provide relay/index diagnostics, but must not pretend that Nostr is a Dolt database.

### Phase 1 acceptance criteria

- The frozen Beads inventory has no unsupported critical workflow.
- Golden CLI tests cover text, JSON, exit code, config, and error behavior.
- JSONL round-trips issues, dependencies, labels, comments, memories, and import batches without material loss.
- Dependency insertion prevents policy-defined cycles.
- `ready --explain` accounts for every excluded task.
- Randomized concurrent writes to different fields converge without losing either change.
- Conflicting same-field writes remain auditable and deterministically resolved.
- Two coordinators cannot be configured for one coordination epoch without an explicit threshold/election policy.
- Local mode functions with the network disconnected for reads and safe queued operations.
- Existing `manifest task` (including the `nostrig` binary alias) and v2 projection contracts remain supported.

## Phase 2 — Team collaboration

| Workstream | Size | Key deliverables | Dependencies |
|---|---:|---|---|
| Organization/team policy | XL | Team hierarchy, grants, delegated keys, group-key epoch plumbing | Phase 0 policy/encryption | ✅ complete |
| Configurable workflows | L | State/category definitions, priorities, label groups, transition policy | Team policy | ✅ complete — signed configuration entity, projection/resolution, coordinator enforcement gated by `workflow_mode`, `manifest workflow` CLI incl. `check-transition`; rollout in `docs/designs/configurable-workflows-rollout.md` |
| Projects/initiatives/milestones | XL | Health updates, dependencies, rollups, roadmap data | Indexer, team policy | ✅ complete — `manifest.project.v1` project/initiative/milestone entities and `manifest.project-health-append.v1` health operations frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §5.2; migration 12 projections with live/rebuild equivalence, causal health fold, task-side `project_ids` membership, bounded project graph with rollups and deterministic roadmap order, owner/lead authority narrowed against signed grants, `manifest project`/`initiative`/`roadmap` CLI. Rollout in [`projects-initiatives-rollout.md`](projects-initiatives-rollout.md). No bd surface by design. |
| Cycles | L | Timeboxes, rollover, capacity, cooldown, velocity source data | Projects/workflows | ✅ complete — caller-signed `manifest.cycle.v1` entities frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §5.3; migration 13 with a two-stage projection (per-identity lineage then per-scope sequence chain); scalar `cycle_id` membership through the ordinary signed task path; close with service-verified velocity source facts; rollover as one durable resumable mutation group; auto-assignment on entering `started`; native `manifest cycle create|update|get|list|scope|close|rollover|add-task|remove-task`. Rollout in [`cycles-rollout.md`](cycles-rollout.md). Velocity charts and analytics remain Phase 3. |
| Saved views/search | XL | Filter AST, sharing, subscriptions, display configuration | Search/indexer | ✅ complete — `manifest.saved-view.v1` and `manifest.view-user-intent.v1` frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §5.4, with the pure-Go reference evaluator and cross-language golden vectors in `internal/savedview`; migration 14 projections for both families, per-identity folds with terminal tombstones, discovery at every scope's own anchor (personal and repository views in the repository round, team views in the discovered-team round), and an AST→`TaskQuery` compiler in `internal/viewquery` whose capability reporting is held to a generated agreement corpus against the reference evaluator; authorization for both seams (personal views by authorship, shared views through team-scoped administrative grants, intents owner-only), caller-signed CAS publication for `view/create|share|update|delete` and the intent family, visibility-filtered `view/get|list`, and native `manifest view validate|create|update|delete|get|list|run` — where `run` answers through the compiled path or, with `--reference`, through the same pure evaluation a relay-direct client performs, proven equal down to the evidence digest; and owner-signed `manifest view favorite|subscribe` plus frozen `manifest.view-membership-delta.v1` entering/leaving evidence, recomputable byte-identically between two named generations. Rollout in [`saved-views-rollout.md`](saved-views-rollout.md). This workstream produces membership evidence and delivers nothing: notification delivery, inbox state, and Slack delivery are `nostrig-8pq`. No bd surface by design. |
| Notification/inbox service | XL | Derived inbox, read/snooze, push/email adapters, preferences | Team policy, indexer | ✅ complete — `manifest.notification-delivery.v1`, `manifest.notification-preferences.v1`, and `manifest.inbox-state.v1` frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §4.8 and §5.5, with the pure rule engine and cross-language golden vectors in `internal/notification`. A notification is derived, never authored: six closed rules over authoritative source events, an idempotency key of recipient + source event + rule revision + channel, and completeness that fails closed and totally — unlike a saved-view run there is no qualified answer, because the output is an interruption somebody acts on. Migration 15 projects owner-keyed preferences, sharded inbox state, and coalesced items; migration 16 adds the worker's source feed, two-watermark replay cursor, pending derivations, and adapter outbox. Deliveries exist only inside NIP-59 gift wraps addressed by one `p` tag: the public ingest door refuses a plaintext one outright, and the recipient's query names no repository, topic, or rule. Authorization is owner-only for preferences and inbox state (a delegated device acts as its root) and requires the `notification-worker` grant, bound to the exact worker identity, for delivery — a role that inherits from nothing. Native `manifest inbox list|read|snooze|dismiss|derive`, `manifest notify-prefs get|set|validate`, and `manifest notify run|daemon`. The Nostr-first property is proven rather than asserted: `TestNotificationEndToEnd` has a worker derive, wrap, and publish a notification, the recipient open it through the private door, and then the recipient derive the same notification locally from the same signed facts with no worker involved — producing the same idempotency key, so the two coalesce into one inbox entry. Rollout, operations, and the stated derivation boundary in [`notifications-inbox-rollout.md`](notifications-inbox-rollout.md). No bd surface by design. |
| Triage and intake | XL | Accept/decline/merge/snooze/route, forms, basic SLA | Queues, templates, notifications | ✅ complete — `manifest.intake-request.v1`, `manifest.intake-configuration.v1`, and `manifest.intake-decision.v1` frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §4.9 and §5.6, with the pure triage fold and its purity test in `internal/intake`. **Intake is the one entity family a non-writer may author**, and that is its purpose: a customer or outside contributor with no grant publishes a signed request directly to relays, bounded by owner-signed repository intake settings (`disabled`/`allowlist`/`anyone`/`proof-of-work`, absent ⇒ disabled). Submission fails closed and a submission that fails the admission rule is **quarantined, never dropped** — admission is derived from the policy in force rather than authored, so closing intake re-quarantines existing requests and reopening re-admits them. Three outcomes stay distinct: invalid (structurally refused), unresolved (retryable, no disposition at all), quarantined (valid and not admitted). The proposal/accepted distinction is structural — the request schema has no field for a triage state, a disposition, or a linked task — and the identity is the SHA-256 of the request's own content, so a correction cannot displace the revision a triager decided. Triage transitions are kind-1900 `triage/*` operations rather than successor revisions, because a triager cannot write at the requester's replaceable coordinate at all and because a decision is an audit fact a replaceable entity would discard. Migration 17 projects request/configuration revisions, decisions, and a causal per-intake fold in which state and disposition converge as independent dimensions; the discovery round names **no authors**, which is what makes the family reachable for outsiders. Quarantine visibility is a service read rule applied above the index against an authenticated key — triagers and repository owners see everything, a submitter always sees their own, and nobody sees anybody else's — and it is documented as a read rule rather than confidentiality, because the events are public. Accepting converts through the **ordinary signed task-creation path** as one durable two-child group ordered task-first/acceptance-last, with `intake_request_refs` linking the task back and the decision naming the task. Native `manifest intake submit|validate|list|show` and `manifest triage accept|decline|merge|snooze|route`. The story is proven rather than asserted: `TestIntakeStoryEndToEnd` has an outsider's key submit a genuine signed request, one request quarantine and stay listable, visibility hold through the signed triager grant as well as the owner shortcut, all five decisions land plus the frozen moderation override, and the whole narrative rebuild to identical projections and retained revisions. Rollout, settled decisions, and stated limitations in [`triage-intake-rollout.md`](triage-intake-rollout.md). No bd surface by design. |
| Templates/recurrence | L | Issue/project forms, recurring task generation | Workflows | ✅ complete — `manifest.template.v1` frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §5.7 as one closed discriminated schema with `issue`, `project`, and `intake-form` variants, dual repository/team scope exactly like workflow configuration, and `d=template:<encoded-scope>:<template-id>`. A template is a **prefill, never a second creation path**: an issue template resolves to the parameters ordinary `task/create` then travels through, and a project template feeds the unchanged caller-signed project entity builder. Workflow values are authoritative **at instantiation, not at publication** — a template may outlive or precede a workflow revision, so the state, priority, labels, and label-group cardinality are checked against the exact revision in force, and qualified evidence fails closed rather than reading as "no constraint". Exact provenance rides in the task's existing `template_id` as one atomic `template-v1:<b64url(coordinate)>:<event-id>` token, so no V3 field, materializer rule, or migration had to change to prove a revision; legacy opaque values (the formula subsystem's `formula@revision/step`) stay readable, and a value that *claims* the versioned form must parse. Recurrence is a bounded calendar subset (daily/weekly/monthly, interval, IANA zone, weekday set, exactly one of `end_date`/`count`, `catch-up`/`latest-only`) with the two civil-time cases every library leaves undefined decided explicitly: a nonexistent local time shifts forward by the zone's exact gap, an ambiguous one takes the earlier UTC instant. Occurrence identity is derived — a length-prefixed domain-separated digest over (evaluator revision, exact template coordinate and event ID, instant, series index), with `recurrence-<key>` as the task ID — so this is **at-least-once that converges, and it claims nothing more**; whether an occurrence exists is decided by authoritative task state, never a worker cursor, and suppression keys on `(coordinate, instant)` so editing a template does not re-create work. Intake's deferred boundary is closed: conformance is three-valued (`complete`/`invalid`/`incomplete`) against **the pinned revision only**, with no current-revision fallback anywhere, and defaults appear solely in the derived effective-answer view. Semantics live in the pure `internal/tasktemplate` package (protocol-only imports, no clock, purity test) with a language-neutral golden-vector corpus under `internal/tasktemplate/testdata/v1`, so a relay-direct browser client computes the same answers a coordinator does. Signed-state plumbing landed next: dual-scope discovery through **separate** repository and per-team filter sets (folding a topic into a landed round would reset its cursor and strand its coverage row), strict indexer decode/dispatch, an arrival-order-independent retained-revision fold with permutation and rebuild equivalence, a backend-neutral store contract, and migration 0018 — two generation-scoped disposable tables plus one derived intake column, append-only with no backfill and no down-migration (an older binary refuses a newer schema outright, so rollback is a restore or a rebuild). Authorization mirrors workflow configuration exactly: owner-or-scoped-administrative, `template/publish`, local ACL may narrow but never supply. The two integrations are the point of the item. Intake's deferred boundary is **closed**: a submitted form is validated against the definition it pinned via the item-1 three-valued conformance, an unresolved pin yields `incomplete` and never a borrowed verdict — proven by handing the validator a *different revision of the same coordinate* and requiring it to still refuse — and the template's later arrival releases exactly the requests indexed against it. Conformance is derived evidence, not a disposition: `invalid` leaves admission and quarantine untouched, because a badly filled form must not be able to make an outsider's submission disappear. And workflow vocabulary is validated **at instantiation, not at publish**, with the rationale recorded in §5.7: the two entities have independent lifetimes, so "does this template name a state that exists" has an answer per instant, not per signature; freezing it at publication would reject templates that are merely early and keep honouring ones the team has since retired, neither recoverable because signed bytes never change. The surface is `manifest template create\|update\|get\|list` over three registered methods — `template/publish` serves both create and update, because they differ only in whether an expected revision is required and two names would be two grant scopes for one ability. `manifest task create --template --template-event-id` resolves through the pure evaluator and then travels the **unchanged** `task/create` path, so nothing below the resolution step can tell a template-backed create from a hand-written one; `title` becomes conditionally required and provenance is written by the coordinator from the revision it actually resolved, never accepted as a parameter. **Recurrence has no method and no role**, and that is the registry discipline (nostrig-xuf) applied rather than waived: every occurrence is an ordinary create under the caller's ordinary create authority, so `recurrence/run` would name no distinct handler and a `recurrence-worker` grant would gate nothing. `manifest recurrence run --at` plans from signed state at an explicit instant and submits ordinary creates; only the instant and the series index travel, and the coordinator recomputes the occurrence key, derives the task identity and the wall-clock label from it, and proves the instant is a member of the template's own series — recomputing the key alone would not do, since every instant has a self-consistent key, so a caller may replay an occurrence but never invent one. Suppression reads authoritative task state rather than a cursor, and prior instances are fed to the evaluator rather than filtered from its output so `latest-only` collapses the right window. `TestTemplateStoryEndToEnd` walks the whole narrative: workflow published, template published, template-backed create with defaults and overrides, the same template refused once the state it names is retired (the instantiation-time property, proven by the same bytes succeeding and then failing), an intake form judged against the exact revision it pinned, three due occurrences each creating exactly one task with a replay colliding rather than duplicating, and the whole thing rebuilding to identical conformance outcomes, occurrence keys, and task IDs. No bd surface by design, held by a rule test. |
| Collaboration API | L | GraphQL queries, prepared mutations, subscriptions, NIP-98 | Indexer/materializer | ✅ complete — schema-first GraphQL facade in `internal/api/graphql` and the `manifest-api` binary, **for third-party integrations only**: the web client (§12) remains a Nostr peer and nothing in it depends on this process. Contract and integrator guide in [`collaboration-api-v1.md`](collaboration-api-v1.md); the published contract is the embedded `schema.graphql` plus the registry-generated `mutationCatalog` (asserted against a checked-in golden, like the bd catalog) and `readCatalog`, gated by `make api-contract`. It is a **facade, never a second semantic model**: every field delegates through one `taskfabric.ProjectedReadService` gateway to the landed indexer/history/viewquery/project/cycle/saved-view/intake services, and the coordinator and the API attach the same readers through the shared `AttachIndexedReadServices` composition, so a read cannot behave differently depending on which process served it. Five canonical non-mutating registry methods (`task/get|list|search|history|graph`) were added so a task read names its own capability instead of borrowing an unrelated mutation scope; `internal/indexer` gained a deterministic bounded dependency traversal with generation- and query-bound cursors. **Visibility holds over HTTP exactly as over dispatch** — personal saved views, intake quarantine, and every landed narrowing rule — and the acceptance rule proves it by executing every v1 field against two SQLite corpora differing only by records the caller may not see and requiring **byte-identical responses**: no visible row, count, order, or cursor may move. A latent defect was fixed in the process: the saved-view listing pushed the caller's page size into SQL, so invisible rows consumed the page and the shortfall was a count of somebody else's personal views. Every result carries one `IndexEvidenceV1`; a result spanning two generations is discarded as `STALE_INDEX_SNAPSHOT`. Authentication is strict NIP-98 (exact method, URL rebuilt only from the configured origin so no proxy header can choose what a signature is checked against, one lowercase payload digest for body-bearing requests, no duplicate security tags, 60s/10s freshness ceilings a deployment may only narrow, bounded replay cache that **fails closed at capacity**) or an optional derived credential that is **never a principal**: it names a root and an exact on-Nostr `GrantReference`, both re-resolved on every field of every request, with no issuance endpoint. Authorization runs per root field through the new shared `taskfabric.Handler.AuthorizeMethod` seam — the same resource, role, scope, and overlay rules ContextVM dispatch uses — and refuses legacy static-ACL mode outright, because a local file is exactly what an HTTP identity must not outrun an on-Nostr revocation with. **The API cannot author a mutation**, proven structurally as well as behaviourally: `prepareMutation` returns the exact unsigned kind-25910 rumor the shared CLI transport would have built, `submitSignedMutation` forwards the caller's own signed bytes unchanged after re-authorizing against the parameters inside the command, `executeDelegatedMutation` signs only through a NIP-46 broker whose key the grant chain certifies for the authenticated principal, and a source-level rule test refuses any signing call, private-key type, or signing publisher in the package. One root mutation field per operation, enforced by a pre-execution counting pass so a two-mutation document is refused **before the first is applied**. `Subscription.indexGeneration` is served over SSE with HMAC-authenticated cursors binding repository + generation + input-set digest; a stale, tampered, or foreign cursor produces **recovery before any current record** — the stream never claims to have replayed the transitions it has no ordered log of, so a client refetches at the reported generation. `TestIntegrationQueryPrepareSubmitThenObserveTheGenerationAdvance` walks the whole story over the real HTTP transport: NIP-98 query, prepared command, client-signed submission forwarded unaltered, then `recovery-required` → `current` on the advance and a refetch carrying the integration's own change. Deployment examples in `config/manifest-api.example.yaml` and `deploy/systemd/manifest-api.service`; the replay barrier is process-local and single-instance by design. WebSocket, webhooks (`nostrig-i0z`), OAuth/token issuance, and integration adapters remain out of scope. No bd surface by design. |
| Local-first web foundation | XL | Auth, IndexedDB, task/list/board/project/cycle/inbox views | API, shared schemas | ✅ complete — a TypeScript PWA under `web/` that is a **relay-only Nostr peer**: it reaches relays and nothing else, proven by a source-level rule banning HTTP clients, API paths, and loopback origins in application source, and by an end-to-end run with every non-application origin blocked. The semantic substrate is certified rather than asserted: a Go-generated materializer vector corpus (`internal/materializer/testdata/v1`, 12 vectors covering checkpoints and exact replay, 120 arrival permutations, missing-parent cascades, duplicate/ID-collision, authorization outcomes, scalar LWW, observed-remove sets, stable dependency edges, comments/streams, lifecycle and coordination gates, checkpoint-only completeness, and the V2 projection) joins the existing saved-view, notification, and task-template corpora, and the web build reproduces Go's exact bytes — event fingerprints, replay-basis digests, frontier digests, the `TaskStateV3` codec, and all four corpora's canonical input digests — through a Go-equivalent JSON encoder that reproduces `encoding/json`'s field order, `omitempty`, and HTML escaping. Reading is **checkpoint-first**: a signed kind-30911 checkpoint *is* materialized state, so the client decodes it rather than folding kind-1900 operations, and says so — every task reports `bounded_incomplete`, the same verdict the Go materializer returns for a checkpoint-only restore. Ingestion verifies the signature, validates the structure, persists the raw event, and only then projects, in that order and never another; the NIP-01 id preimage is a **separate** encoder from the Go struct one, because the former does not HTML-escape and using the wrong one computes ids no relay agrees with. Discovery reproduces the staged entity anchor chain byte-for-byte, with the Go filter digests frozen in the web tests: a digest is a cursor and coverage identity, so each discovered scope keeps its own filter set rather than resetting the rounds already proven. Freshness is evidence, not an online badge — per relay per filter identity, with an inclusive `(created_at, event_id)` high-water mark, EOSE, errors, and open gaps by stable reason code — and `complete` names its own bounds, because a relay fleet is not the network. Every view renders its verdict beside its count, qualifies the count itself, and distinguishes *nothing found* from *nothing proven*. Canonical task IDs are always present; an alias is shown as certified only when the `manifest.display_alias` marker names it **and** the aliases set contains it, and is otherwise labelled provisional. Mutations are caller-signed and nothing else: the kind-25910 ContextVM intent is built exactly as the CLI transport builds it, the seal is signed by the caller's own NIP-07 signer (which never enters the Worker), the gift wrap uses a fresh ephemeral key, the waiter is prepared before publication, and the response query looks back past the NIP-59 randomization window — the `nostrig-n5h` fix, without which a definitive answer reads as an ambiguous timeout. CAS base revisions come from the local checkpoint, and a task with no observed checkpoint is refused rather than built against a guess. The offline queue mirrors `nostrig-dj3`: eligibility is certified against an exported registry contract (`internal/taskfabric/testdata/v1/mutation-contract.json`), queueable work is held as **exact signed bytes** with its causal base, coordinated and destructive operations are refused offline deterministically and by name, a flush republishes the identical bytes, a stale base surfaces as `conflicted` and is never silently retried, an acknowledgement is not materialization, and an ambiguous publication is reported rather than resubmitted. `make web-test web-build` and a required CI `web` job gate all of it; `make web-e2e-live` runs the browser against a real relay with real signatures and skips loudly without one. Certification detail, the checkpoint-first decision and its upgrade path, and the deferred evaluator ports (`nostrig-7ul`/`3u1`/`nu8`/`k6d`) in [`web-semantic-certification.md`](web-semantic-certification.md). |
| Team acceptance suite | L | Multi-user privacy, role, notification, and offline scenarios | All Phase 2 work | ✅ complete — the phase gate. `test/acceptance/team/` walks all nine criteria end to end through real signed events, the real indexer, the real preparers, the real resolvers, and the real `AuthorizeMethod` dispatch seam over a real SQLite index, plus a live tier against three disposable relays (`make acceptance-team-live`). The hermetic tier runs inside `make check` on every push, because a phase gate that only ran on demand would not be a gate. It caught two defects no landed test could see, both from the same blindness — a verifier and the thing it verified sharing one workspace in the test and never in production: the cycle member scan asked the SQLite store for a limit it refuses, so `cycle close`/`rollover` always failed against a real index; and close verification was pinned to a workspace-local generation identifier, so every caller-signed close was refused by every real coordinator. Both fixed with regression tests. Evidence ledger: [`../acceptance/phase2-team-collaboration.md`](../acceptance/phase2-team-collaboration.md). |

### Phase 2 acceptance criteria

All nine criteria are walked end to end by `nostrig-jfn` and reported, with
statuses and citations, in
[`../acceptance/phase2-team-collaboration.md`](../acceptance/phase2-team-collaboration.md).
Six pass; three are PARTIAL by design, each held by an executable assertion that
fails on the day the deferral is lifted. Statuses below are that ledger's.

- A team can configure workflows, roles, projects, cycles, label groups, templates, and saved views entirely through signed state. **PASS** (`nostrig-jfn`): every family published as a signed event through its production builder and read back through its own production resolver, then re-derived by a rebuild and by an independent reader holding only the events — `TestTeamConfiguresItselfEntirelyThroughSignedState`. Label groups ship inside workflow configuration and are proved there. This closed a real gap: no landed test carried a workflow, project, or cycle from signed ingestion through to its dedicated resolver.
- Removed members cannot decrypt future private events. **PARTIAL by design** (`nostrig-jfn`): proved for the group-key epoch — the next epoch's recipient set is derived from projected signed state, a revoked member is absent from it, cannot open the next envelope, and gains nothing by replaying the one it held (`TestRemovedMemberIsExcludedFromTheNextEpoch`). Task, memory, attachment, notification, and search content is still not encrypted, so the sentence today means the epoch key itself. Inherited by Phase 3 as the content-encryption consumers.
- A local deny policy cannot expand on-Nostr authorization. **PASS** (`nostrig-jfn`): adversarial at the acceptance tier against authority derived by the production resolver from real indexed grants, through the exported `AuthorizeMethod` seam — every restriction bites, every broadening is ineffective, a stranger cannot be admitted locally, and a permissive local file cannot outrun an on-Nostr revocation (`TestLocalOverlayCannotExpandOnNostrAuthorization`).

#### Coverage from the organization/team policy workstream

This workstream is complete. What it does and does not satisfy, stated exactly:

| Criterion | Status |
|---|---|
| A team can configure **roles** entirely through signed state | **Satisfied.** Owner-signed organizations and teams, coordination-authority grants, bounded delegation, revocation, expiry, and hierarchy all rebuild deterministically from signed events. |
| A team can configure workflows, projects, cycles, label groups, templates, saved views through signed state | **Satisfied.** Proved end to end by `nostrig-jfn`'s acceptance walk, which publishes every family as a signed event and reads each back through its own production resolver (`TestTeamConfiguresItselfEntirelyThroughSignedState`). The workstreams that landed the families: Workflows landed in `nostrig-a93`; projects, initiatives, and milestones landed in `nostrig-ecy` (caller-signed `manifest.project.v1` entities, an append-only health stream, task-side membership, rollups, and roadmap order, all narrowed by signed grants). Cycles landed in `nostrig-zx0` (signed timebox entities, an event-expressible sequence chain, scalar task membership, signed velocity source facts, and resumable rollover). Saved views landed in `nostrig-r2y`; templates and recurrence landed in `nostrig-bhx` (caller-signed `manifest.template.v1` issue, project, and intake-form variants, dual repository/team scope, exact revision-pinned provenance, and deterministic recurrence). Label groups ship inside workflow configuration rather than as their own family. |
| **Removed members cannot decrypt future private events** | **Partially satisfied, and only for the group-key epoch.** Proven: a member removed from a private team is excluded from the next epoch's recipient set, cannot decrypt the next epoch key, and gains nothing by replaying an envelope it already held (`cmd/team-epoch-prototype`, `docs/investigations/team-epoch-three-client-prototype.md`). Elevated to the acceptance tier by `nostrig-jfn` (`TestRemovedMemberIsExcludedFromTheNextEpoch`), where the recipient set is derived from the projected snapshot rather than supplied, the removed member's own signer is made to attempt the next envelope and fail, and the exclusion is shown to survive a rebuild. **Not proven, because it is not yet true:** task, memory, attachment, notification, and search content are **not encrypted**. Epoch-key groundwork is plumbing; each consumer workstream must adopt the epoch key before "future private events" means more than the key itself. Revocation is forward-only by design: a removed member keeps whatever it already decrypted. |
| A local deny policy cannot expand on-Nostr authorization | **Satisfied**, and re-proved at the acceptance tier against authority derived from real indexed grants rather than a stubbed decision (`nostrig-jfn`, `TestLocalOverlayCannotExpandOnNostrAuthorization`), including the case the criterion exists for: a permissive local file cannot outrun an on-Nostr revocation. In signed-grants mode the overlay is a ceiling on roles, repositories, methods, fields, and worker/reviewer identities, keyed by resolved root principal; every attempted broadening is proven ineffective adversarially, and incomplete evidence resolves to unresolved rather than to the legacy allowlist. |
| Private task titles and labels do not appear in public relay tags | **Not this workstream**, and now settled honestly at the phase gate: `nostrig-jfn` proves the literal claim holds on the native path (no title, label, or task id in any tag) while content stays plaintext, so it is not confidentiality. Still depends on the task-content encryption consumer. See [`../acceptance/phase2-team-collaboration.md`](../acceptance/phase2-team-collaboration.md) §1.8. |

Deferred to separate beads: encrypted task/memory/attachment/notification/search consumption, SCIM/SSO bridges, NIP-98/API tokens, web UI, configurable workflows/projects/cycles, and broad private-content migration.

#### Coverage from the triage and intake workstream

This workstream is complete. What it does and does not satisfy, stated exactly:

| Criterion | Status |
|---|---|
| Triage can accept, decline, merge, snooze, route, and convert intake into a canonical task | **Satisfied**, and re-proved at the phase gate as five distinct, individually observable outcomes folded from ordinary signed events with no service in the loop (`nostrig-jfn`, `TestEveryTriageDecisionFoldsToItsOwnObservableOutcome`). All five decisions are frozen `triage/*` operations with their own registry method scopes; acceptance converts through the ordinary `task/create` path as a two-child durable group. |
| A team can configure **templates** through signed state | **Satisfied by `nostrig-bhx`.** An intake form pins an exact template revision and refuses an unpinned one; validating field values against a template's definitions is `nostrig-bhx`, whose pure validator (`internal/tasktemplate.ValidateIntakeForm`) closes that boundary with three-valued `complete`/`invalid`/`incomplete` conformance against the pinned revision only. Neither contract ever falls back to the current template revision, and a resolver handed a different revision of the same coordinate returns `incomplete` rather than borrowing its verdict. |
| Removed members cannot decrypt future private events | **Not this workstream.** Intake requests and triage decisions are public signed events by design: the family exists so somebody outside the team can be heard. Quarantine visibility is a service read rule, explicitly not confidentiality. |
| Private task titles and labels do not appear in public relay tags | **Not this workstream**, and worth stating plainly: an intake request's title and form values are public content on every relay that stores it. A submitter is told this by the surface they use; no part of this workstream implies otherwise. |
| Notification of a triager when a request arrives, or of an SLA breach | **Not landed.** `nostrig-c33` completed the event-backed project-health, grant, and saved-view source-cut fact builders but deliberately did not counterfeit an SLA timer as one of them. A breach is derived from the *absence* of a source event plus elapsed time; v1's source pin requires a real authoritative event, and the worker has no durable deadline scheduler. This needs a versioned timer-source identity and due-time feed before dual derivation can coalesce honestly. |
| Queues represent the triage lifecycle | **Deliberately not.** Queues stay ordered containers of tasks. Routing records a destination in signed state, and the acceptance that produces a task places it there through `task/create`'s own queue parameter. |
- Board/list/cycle/project clients recover subscription gaps before claiming freshness. **PASS** (`nostrig-jfn`): against a real websocket relay, a dropped subscription makes `localindex.Refresh` refuse by default, the cycle and project reads a board is built from return unresolved rather than an authoritative-looking answer, and the same relay reconnecting closes the gap — after which they qualify (`TestClientsRecoverSubscriptionGapsBeforeClaimingFreshness`). Two behaviours are pinned because they are easy to assume backwards: an incomplete refresh still activates a generation, which is why completeness travels with the read rather than with the generation's existence; and a gap is recorded per relay, so recovery must come from the relay that dropped you.
- Notification retries do not create duplicate inbox entries. **Satisfied** (`nostrig-8pq`): repeated wraps, repeated worker runs, distinct workers delivering one notification, and a client-derived item all coalesce by idempotency key into one entry, before and after re-derivation.
- Triage can accept, decline, merge, snooze, route, and convert intake into a canonical task. **Satisfied** (`nostrig-n75`): all five decisions are signed `triage/*` operations folded causally per intake, and acceptance converts through the ordinary signed task-creation path so the created task is indistinguishable from any other — proven end to end in `TestIntakeStoryEndToEnd`, including an outside contributor's non-writer submission, a quarantined one that stays listable to triagers, and rebuild equivalence over the whole story. `nostrig-jfn` adds the check that story cannot make about itself: the five decisions stay five distinct, individually observable outcomes when they arrive as ordinary signed events with no service in the loop (`TestEveryTriageDecisionFoldsToItsOwnObservableOutcome`).
- Cycle rollover and project rollups are deterministic and reproducible from indexed state. **PASS** (`nostrig-jfn`): determinism and reproducibility proved apart, since they fail apart — twice over one index, again after it re-derives its own history, and again by independent readers replaying the events in orders no relay promised. The production shape is proved too: two separately-rebuilt workspaces derive the same close, and a coordinator accepts one prepared elsewhere through the real `CycleClosePreparer` while still refusing inflated figures (`TestRolloverAndRollupsAreDeterministicAndReproducible`, `TestACoordinatorAcceptsACloseDerivedInAnotherWorkspace`). This criterion caught the facts-digest defect.
- Private task titles and labels do not appear in public relay tags. **PARTIAL by design** (`nostrig-jfn`, partly lifted by `nostrig-4tlr`): literally true on the native V3 path — a title, a label, and a task identifier enter no tag, and the tag set is structural only. Memory content is now real confidentiality: it is sealed under the team epoch key, and a removed member cannot read the next epoch's memory content. Task, attachment and search content is still plaintext, so for those families the tag sentence is not confidentiality; and on the `bd` compatibility path labels are public `t` tags by design. Notification delivery and epoch-key distribution really are sealed, and that is proved rather than asserted (`TestPrivateTagsHoldAndOnlyMemoryContentIsEncrypted`). The remaining plaintext assertion fails if task content encryption ever lands, which is when this line must be upgraded again.
- A team can export its complete canonical and projected state without access to the hosted UI provider. **PARTIAL by design** (`nostrig-jfn`): canonical state passes strongly — there is no provider to lose, and a workspace holding only a repository coordinate and a relay address recovers the whole configured team, proved hermetically and live. The projected interchange export runs locally, is deterministic, and fails closed on unproven coverage, but carries the Beads-shaped families only; `--full` admits declared extensions and no CLI supplies one. The test asserts those families are absent, so it fails if the export is ever taught to carry them (`TestTeamExportsItsStateWithNoHostedProvider`).

### Phase 2 status

**Phase 2 is complete.** Eleven workstreams landed: organization/team policy
(`nostrig-2xg`), configurable workflows (`nostrig-a93`), projects/initiatives/
milestones (`nostrig-ecy`), cycles (`nostrig-zx0`), saved views and search
(`nostrig-r2y`), notification/inbox (`nostrig-8pq`), triage and intake
(`nostrig-n75`), templates and recurrence (`nostrig-bhx`), the collaboration API
(`nostrig-4e9`), the local-first web foundation (`nostrig-820`), and the team
acceptance suite (`nostrig-jfn`) that gates them.

The gate found two defects in the same class — a verifier and the thing it
verified sharing one workspace in the test and never in production — and both
were on shipped paths: the cycle member scan asked the SQLite store for a query
limit it refuses, and close verification was pinned to a workspace-local
generation identifier so no real coordinator could accept a caller-signed close.
Both are fixed with regression tests, and the second is recorded as a
conformance fix in [`cycles-rollout.md`](cycles-rollout.md) rather than a
contract change, because the normative digest definition never included the
generation.

Phase 3 inherits the two deferrals that limit a criterion — content-encryption
consumers and projected-export completeness — together with `nostrig-c33` and
the remaining open P3 beads. The four TypeScript evaluator ports and the complete
web product are closed; see [`complete-web-product-rollout.md`](complete-web-product-rollout.md). The full list, with statuses and
citations, is in
[`../acceptance/phase2-team-collaboration.md`](../acceptance/phase2-team-collaboration.md).

## Phase 3 — Linear-class product

| Workstream | Size | Key deliverables | Dependencies |
|---|---:|---|---|
| **Complete web product — complete** | XL | Accessible relay-direct shell, task workspace/conflicts, workflow + saved-view boards, certified roadmap and triage, signed administration, local settings, offline evidence, complete-product acceptance ([rollout](complete-web-product-rollout.md), [web certification](web-semantic-certification.md)) | Phase 2 web + signed relay projections |
| **Realtime collaboration — complete** | L | Certified ephemeral presence ([`nostrig-q9r`](realtime-collaboration-rollout.md#ephemeral-task-presence)), digest-continuous relay recovery ([`nostrig-2st`](realtime-collaboration-rollout.md#digest-continuous-recovery)), honest pending-intent overlays ([`nostrig-9hr`](realtime-collaboration-rollout.md#optimistic-intent-decision--partial-by-design)), and relay-only two-context acceptance ([`nostrig-95q`](realtime-collaboration-rollout.md#acceptance-and-closure)) | Web/indexer |
| **Development automation — complete** | XL | Forge-neutral exact-artifact runtime, deterministic branch suggestions, revision-safe Gitea/NIP-34 observations, merge-gated magic words, complete-evidence CI transitions, and conservative parent-note suggestions ([rollout](development-automation-rollout.md), [NIP-34 boundary](../nip34-reconciliation.md)) | Forge adapters |
| **Integrations platform — complete** | XL | Versioned [adapter SDK](integration-adapter-sdk.md), Gitea/GitHub/GitLab/NIP-34 observation sources, Gitea/GitHub/GitLab loop-safe writers, polling-only webhook acceleration, and hardened Slack delivery; closure evidence in the [integrations rollout](integrations-platform-rollout.md) | API/security |
| **Customer requests/SLA — complete** | XL | Signed customer directory (`manifest.customer.v1`, migration 19), allowlisted external conversation references with an observed-remove fold (`manifest.conversation-origins.v1` + `conversation` operations, migration 20), per-tier SLA policies with worker-derived breach/approaching alerts on the versioned timer source (`manifest.sla-policy.v1`, `manifest.notification-timer-source.v2`, `manifest.notification-rules.v3`, migration 21), first-match-wins routing applied by the development-automation principal (`manifest.routing-rule.v1`, migration 22), service-verified customer/SLA reports from canonical history (`manifest.customer-report.v1`, CLI-only derivation), and the certified web surface (directory, triage badges/clocks/anchors, admin config panels, honest reports boundary). Closure and boundaries in [customer-requests-rollout.md](customer-requests-rollout.md) | Intake/notifications |
| **Analytics/insights — complete** | XL | Closed measure/dimension series from retained canonical history (`manifest.analytics-series.v1`), velocity trends from SIGNED close snapshots with rollover pins and re-derived start scopes (`manifest.analytics-velocity-trend.v1`), open-cycle burnup at signed boundaries (`manifest.analytics-burnup.v1`), project/initiative trends over the roadmap rollup core with discrete signed health history (`manifest.analytics-project-trend.v1`), dashboards as signed state — stored questions, derived answers — with the full registry family and one-frontier render (`manifest.dashboard.v1`, migration 23), and the certified web surface (`/dashboards`, series/entity vector corpora, wipe-resync rebuild acceptance). No forecasting in v1; closed vocabularies; every derivation cites its evidence frontier and declares incomplete coverage. Closure and deferred follow-ups in [analytics-rollout.md](analytics-rollout.md) | Historical index |
| **Imports/exports — complete** | XL | Reversible signed batches, canonical interchange/CSV, Linear, Jira, GitHub, GitLab, Asana, Shortcut, projected export | Protocol aliases/import batches — [`imports-exports-rollout.md`](imports-exports-rollout.md) |
| **Enterprise identity bridge — complete** | XL | Salted-PII identity bindings, allowlisted OIDC code+PKCE bridge, lazy SCIM-to-signed-grant provisioning, guest visibility, and private-team administration; native SAML deferred as `nostrig-tsq1` | Organization policy — [`enterprise-identity-rollout.md`](enterprise-identity-rollout.md) |
| **API ecosystem — complete** | L | App registrations as signed state with per-app tombstones and an allowlisted-origin rule (`manifest.app-registration.v1`, migration 25); a closed, partitioned v1 scope-profile vocabulary whose registry ceiling is derived from it; OAuth-style delegated installation as an ordinary signed grant carrying an app block (`manifest.security-grant.v3`) consented to by a signed kind-27235 challenge, with revocation cascading from the app tombstone and rotation as revoke-plus-install; the v1 GraphQL surface frozen as a public contract (immutable floor + acknowledged bytes fixture) and published machine-readably at [`docs/api/v1/`](../api/v1/) via `manifest-api export-schema`; per-installation rate limiting as operational configuration; and the reference Go SDK at [`sdk/go/manifest`](../../sdk/go/manifest/README.md), generated from the published contract and cross-checked byte-for-byte against the coordinator. Closure, decisions, and deferrals in [api-ecosystem-rollout.md](api-ecosystem-rollout.md) | API/security grants |
| **Operational hardening — complete** | XL | Canonical-history backup archives (`manifest-backup-archive.v1`) whose restore re-derives byte-identical projections through the ordinary verification path, carrying the signed policy that authorizes their own replay so reconstruction needs no network; a per-relay state machine with a closed `connected/degraded/failed` vocabulary, time-decayed reasons, durable jittered circuit breakers, and publish reach reported honestly (`Published` — at-least-one-ACK — separately from the configured quorum, with acknowledging and pending relays both named); bounded-cardinality Prometheus telemetry that is never authority, alongside per-repository abuse budgets that are signed precisely because raising a ceiling grants capacity (`manifest.abuse-budget.v1`, migration 26, owner-only); and an indexer crash-recovery contract proven by a real mid-fold process kill, `manifest index verify --deep` for drift, contained per-repository fold failures, and pre-flight rebuild ceilings that leave no half-index. Multi-region is by fork, not replication (`nostrig-ntu1`, [Fork-Per-Region](multi-region-fork-model.md)): "who wins when two regions diverge" is a signed coordination-authority question, and the answer is that a second region is a separate deployment with its own epoch and signer, so active-active replication under one authority is declined; streaming rebuild deferred as `nostrig-gcxv`. Workstream table of contents, defect log, and deferrals in [operational-hardening-rollout.md](operational-hardening-rollout.md) | All services |
| **Replacement acceptance — complete** | XL | Frozen inventory of every replaced category (36, rule-locked to live evidence), a compressed week one team could have had (95 signed events converging to one projection digest), an audit of all eight acceptance criteria, and a cross-language convergence audit of the thirteen certified Go↔TypeScript corpora. Ledger: [`../acceptance/phase3-replacement-acceptance.md`](../acceptance/phase3-replacement-acceptance.md) | All Phase 3 work |

### Phase 3 acceptance criteria

- A team can operate daily without Linear for issues, projects, cycles, views, triage, notifications, integrations, analytics, and administration. **PASS** (`nostrig-x7v`) — proven end to end by [`test/acceptance/replacement/dailyjourney`](../../test/acceptance/replacement/dailyjourney): one team, one repository, one compressed week run in order against one corpus — administration, three surfaces filing work, an outsider's request routed and breached, work moved and closed by a merge and by green CI, the cycle closed with velocity facts the coordinator re-derives, and an import reversed — converging to one projection digest from a rebuild and from a reader holding only the signed events.
- Web and CLI clients converge after offline changes and display unresolved conflicts. **PARTIAL** (`nostrig-y1wj`) — each surface is proven on its own side against one shared certified artifact (`internal/taskfabric/testdata/v1/mutation-contract.json`), and convergence is proven at the materializer over partitions and every arrival permutation; no single scenario runs a browser and a Go process together. Tracked by `nostrig-b32c`.
- Imports preserve original identifiers and can be reversed through signed inverse operations. **PASS** (`nostrig-1pd`) — [`imports-exports-rollout.md`](imports-exports-rollout.md).
- API applications cannot exceed their referenced grant scopes. **PASS** (`nostrig-8h5`) — proven end to end by [`test/acceptance/apiecosystem`](../../test/acceptance/apiecosystem): an installed app is admitted for exactly the 7 methods `task:read ∪ comment:write` enumerates and refused for all 136 others, with the coordinator's exact scope-exceeding wording; declaring a profile is not consent to it; rotation retires the old grant without widening; app revocation renders existing installations inert; and the answers survive restart and rebuild. Enforcement is doubled at install time (a principal may delegate only authority it holds) and at request time (every authorization re-reads the app projection, which is what makes revocation cascade). See [api-ecosystem-rollout.md §5.1](api-ecosystem-rollout.md).
- Git integration avoids update loops through revision and origin tracking. **PASS** (`nostrig-9hb`/`nostrig-gt7`) — origin markers a source suppresses plus revision-keyed observation, per provider, closed end to end in [`test/acceptance/developmentautomation`](../../test/acceptance/developmentautomation).
- Analytics can be rebuilt from canonical history and declares incomplete relay coverage. **PASS** (`nostrig-5t7`) — a fresh index built from the same signed events in permuted arrival orders derives byte-identical series, velocity, burnup and project trends, and every derivation declares a coverage gap as `bounded_incomplete` with the gap named.
- Hosted service loss does not prevent reconstruction from team-selected relays and backups. **PASS** (`nostrig-3j4`) — proven end to end by [`test/acceptance/opshardening`](../../test/acceptance/opshardening): a coordinator and two relays serve a signed corpus, then the loss is made total (coordinator handles discarded, both relays stopped, both index directories deleted and asserted gone), and the workspace is reconstructed from one backup archive **with no network at all** — the archive carries the signed repository policy its own history was authorized under. The rebuilt projections are byte-identical to the ones the destroyed coordinator served, at the same evidence frontier, with every signature re-verified on the way in; a revived relay then converges rather than moving the projection, and a deep verification of the reconstruction finds no drift. A tampered archive byte is refused with the chunk-chain break stated. The same walk proves relay failover keeps every write (materialized elsewhere or byte-identically queued), signed abuse budgets refuse with the exact ceiling and no half-state, injected corruption is named and recovered byte-identically, and one tenant's catastrophe leaves another serving byte-identically. See [operational-hardening-rollout.md](operational-hardening-rollout.md).
- Accessibility, keyboard navigation, and responsive PWA behavior meet the documented product baseline. **PARTIAL** (`nostrig-y1wj`) — the behaviour is proven broadly (23 product routes axe-clean at 1280px and 360px, a keyboard-only journey that skips, restores focus and announces without reload, reduced motion, an installable manifest and service worker); the *documented baseline* it is measured against does not exist. Tracked by `nostrig-7a3f`.

### Phase 3 status

**Phase 3 is complete.** Eleven workstreams landed the phase and a twelfth gates
it: complete web product (`nostrig-e54`), realtime collaboration
(`nostrig-cuo`), development automation (`nostrig-9hb`), integrations platform
(`nostrig-gt7`), customer requests/SLA (`nostrig-4k5`), analytics/insights
(`nostrig-5t7`), imports/exports (`nostrig-1pd`), enterprise identity
(`nostrig-cu2`), API ecosystem (`nostrig-8h5`), operational hardening
(`nostrig-3j4`), and the replacement acceptance suite (`nostrig-x7v`) that
gates them all.

All eight acceptance criteria are audited with cited executable evidence: six
PASS, two PARTIAL, none unproven. Evidence ledger:
[`../acceptance/phase3-replacement-acceptance.md`](../acceptance/phase3-replacement-acceptance.md),
with three sub-ledgers — the
[replacement inventory](../acceptance/phase3-replacement-inventory.md) (36
categories), the [criteria audit](../acceptance/phase3-criteria-audit.md), and
the [cross-language convergence audit](../acceptance/phase3-cross-language-convergence.md)
(13 certified corpora). One gate runs the lot: `make acceptance-replacement`,
inside `make check`.

The gate earned its place. It found three defects on shipped paths, two of them
in the class the Phase 2 gate established — two authorities that had to agree
and nobody had made them: the signed `triager` role authorized no triage method
at all, so only a repository owner could complete a triage; and five resolver
seams on the read-side authorizer were attached only by unit tests, so a
workflow-pinned operation could never be folded on a real deployment. Both are
fixed with regression tests. So is the third, patched after the phase closed and
recorded below.

> ### ✅ PATCHED after Phase 3: `nostrig-sx5v` (P1)
>
> **A fresh reader could not sync a repository older than five minutes.** Ingest
> re-authorized grant-resolved families with `CommandAt = event.CreatedAt` and
> then applied an unconditional 300-second skew bound against the wall clock, so
> a new workspace syncing from relays refused every triage decision, non-owner
> cycle, shared saved view, notification delivery, template, project,
> conversation link and delegated-key operation older than the window. A
> repository's history could not be reproduced by a reader that was not already
> running.
>
> Rebuild was unaffected — it replays stored decisions — which is why no existing
> suite caught it. It was filed rather than patched in the phase because the fix
> is a design decision rather than a typo: the skew bound is load-bearing for
> live dispatch and could not simply be dropped.
>
> **The fix separates the two questions instead of weakening either.**
> `teampolicy.PermissionRequest` now carries a closed `AuthorityCheckKind` with
> no valid zero value:
>
> - `AuthorityCheckIngestHistorical` — folding a signed event that already
>   happened. Every temporal predicate is evaluated at the event's own signed
>   instant and the wall clock is not consulted at all: not for skew, not for
>   "has this grant lapsed since". Freshness is bounded by the retained corpus
>   itself — the signature fixes the instant, and the policy revision and grant
>   chain the event resolves against are the retained ones, whose own
>   issued/expiry instants are compared to that instant. This also makes the fold
>   deterministic: the same signed history folds identically whatever day a
>   reader syncs it, which is what byte-identical projections rest on.
> - `AuthorityCheckDispatchLive` — a fresh request to act or read. The skew
>   window and the still-live-at-the-clock requirement are **unchanged**. A
>   command dated in the far future or replayed from the past is still refused
>   `clock_skew`.
>
> A request naming neither is `unresolved` with `authority_check_unspecified`, so
> no call site can inherit a hidden default. The assignment of every shipped call
> site — 20 ingest, 9 dispatch — is written down and enforced by
> `TestEveryPermissionRequestNamesItsAuthorityCheck` in `internal/teampolicy`; a
> new site that is not in the audit fails the build. The daily journey's
> independent reader dropped its subscriber-clock workaround and now replays the
> week-dated corpus under the real wall clock, and a third reader replays it on a
> clock ten years further on; all three derive one digest. That is the
> end-to-end regression test, and it fails with `authorization_denied` if the
> ingest exemption is reverted.
>
> **One residual, named rather than discovered.** `CommandAt` is the signer's own
> `created_at`, chosen freely, so an ingest check no longer refuses an event
> dated in the far future — which for a replaceable entity means a coordinate
> that cannot be superseded. This cannot be fixed in the resolver: refusing a
> future-dated event needs the wall clock, and a fold that reads the wall clock
> is the defect. It was never a bound this check held properly either, since the
> owner-signed and writer-policy families never reached it. A future-dating bound
> belongs at the indexer's **event-admission** layer, which decides whether to
> *retain* an event and may legitimately use a clock, applied uniformly to every
> family — the same division the write path already states in
> `TriageMutationPreparer.PrepareTriageDecision`: *"the only place a clock
> comparison is meaningful; the index must keep accepting historical events
> forever."* Worth a bead; it is not a regression from this change.

### Consolidated deferrals

Every deliberately deferred item, open defect and owed document from Phase 3, in
one table. The four kinds are named rather than blended: **scope** was decided
not to build, **inheritance** came from an earlier phase, **document** is owed
prose, and **defect** is something broken. A reader deciding what to do next
should be able to tell them apart without reading eleven rollout documents.

| Kind | Item | Reason it was deferred | Bead | Proposed disposition |
|---|---|---|---|---|
| ~~**defect**~~ **PATCHED** | ~~Fresh reader cannot sync a repository older than the skew window~~ | Found by the daily journey; fixed after the phase closed by splitting ingest-time from dispatch-time authorization — see the box above. `AuthorityCheckIngestHistorical` judges a signed event at its own instant; `AuthorityCheckDispatchLive` keeps the skew bound unchanged | `nostrig-sx5v` **(P1)** | **Done.** No longer a Phase 4 prerequisite |
| defect | GraphQL Query fields missing for `notification:read` and `project:read` profiles | Discovered in `nostrig-itjl`; the profiles install but cannot be fully exercised over GraphQL | `nostrig-rvzz` | Add the missing read fields, or narrow the published profiles to what the schema answers |
| defect | `allowedRole` omits `RoleNotificationWorker` | Pre-existing, discovered in `nostrig-l4mh` | `nostrig-yj2a` | Fold into the next authorization pass; same file as the `RoleTriager` fix |
| defect | Flaky `TestGrantRotateKeyDryRunNeverPrintsKeyMaterial` | Pre-existing nsec-substring collision in ciphertext | `nostrig-mb1p` | Make the assertion structural rather than substring-based |
| inheritance | Content encryption for task, memory, attachment and search bodies | Phase 2 shipped the epoch key as plumbing; no consumer workstream adopted it | `nostrig-4tlr` | Pick one consumer (task content) and upgrade the Phase 2 plaintext assertion in the same change |
| scope | Hosted PostgreSQL index store and standalone indexer service | Built. `internal/indexstore/postgres` and `cmd/manifest-indexer` exist; one shared SQL corpus in `internal/indexstore/sqlcore` serves both backends. See `docs/designs/hosted-postgres-index-store.md` | `nostrig-2e0h` | Closed. Conformance passes on Postgres and both backends fold one canonical stream to byte-identical projections. Postgres FTS built in `nostrig-n4f5`: a `tsvector`/GIN candidate accelerator. Neither backend ranks -- relevance is `internal/search.Score` in Go -- so acceleration changes speed and no answer, and all four backend/mode combinations are proven byte-identical |
| scope | Relay-history GC and index compaction | Built. Signed owner-only `manifest.retention-policy.v1`, checkpoint-anchored planning, and a plan→prove→delete safety engine (`nostrig-jifg`); the signed append-only `retention/compact` record that authorizes deletion and the fold exclusion that makes it reproducible (`nostrig-v4zf`); and the archive/restore path that reproduces a pruning (`nostrig-2xpy`). See `docs/designs/relay-history-gc.md` and `docs/designs/backup-restore-archive-v1.md` §3b | `nostrig-jifg` `nostrig-v4zf` `nostrig-2xpy` | Closed. A compacted repository archives and restores to byte-identical projections, and a relay re-serving the pruned events does not move them. Residual limits, stated rather than closed: a compaction landing between the backup's two passes refuses the archive rather than surviving it, and two operators compacting one repository converge on projections but not on which bytes each still holds — `docs/designs/backup-restore-archive-v1.md` §9 |
| scope | Semantic duplicate detection | Deferred by the Phase 1 duplicate-detection row; only exact and lexical landed | `nostrig-cs2r` | Implement with embeddings as a derived index property, or assert the absence so the inventory row stops resting on a bead alone |
| scope | Automatic dispatch | Narrowed from "swarm run execution, patrol scheduling, automatic dispatch" once the terms were checked against the runtime: swarm run execution is delivered (a `swarm` formula pours through the same durable signed path as `work`), and patrol scheduling is a declined boundary the formula runtime refuses by type and a test asserts. Automatic dispatch — acting on the validator's waves unasked — is the remainder | `nostrig-xjlj` | Dispatch must travel the ordinary signed create/claim path under the caller's own authority, as recurrence did: no dispatcher method, no dispatcher role, and specifically not an automation principal, since the caller's own create/claim authority already gates every state change it would make |
| ~~scope~~ **DECIDED** | ~~Sentry, support-desk intake and two-way Jira sync adapters~~ | Named in §11 and unbuilt; §"What not to build" also declines integrations-as-core-code | `nostrig-m58j` | **Closed. Adapter-SDK-only boundary declared permanent** in §11: Sentry, support-desk intake, and two-way Jira sync are moved out of the built-in commitment and pointed at the versioned adapter SDK; the shipped reference adapters (forge observation/writers, Slack delivery, one-way Jira import, polling-accelerator receiver) stay. Outbound webhook **replay** shipped as the one carve-out (`manifest notify webhook-replay`) |
| ~~scope~~ **DECIDED** | ~~Multi-region coordinator replication~~ | Decided: [Fork-Per-Region](multi-region-fork-model.md). "Who wins when two regions diverge" is a signed coordination-authority question; a second region is a separate deployment with its own epoch and signer, so active-active replication under one authority (signed merge rule or elective epoch handover) is declined | `nostrig-ntu1` | Not built by design; forks share relays for observation only, never authority |
| scope | Streaming indexer rebuild | Rebuild is bounded by pre-flight ceilings that refuse rather than leave a half-index | `nostrig-gcxv` | Only worth doing when a corpus outgrows the ceiling |
| scope | SAML assertion bridge | OIDC code+PKCE shipped; SAML is a separate protocol surface | `nostrig-tsq1` | Only on demonstrated enterprise demand |
| scope | TypeScript SDK for non-browser Node integrations | The Go SDK is the reference; the browser is a peer, not an SDK consumer | `nostrig-firt` | Generate from the same published contract the Go SDK is generated from |
| scope | Browser redirect UX for delegated app installations | Installation is a signed grant; the redirect is presentation | `nostrig-qdnq` | Fold into a web installation-flow item |
| scope | Burnup and project-trend TypeScript derivation ports | The browser derives series and dashboards; these two remain Go-only | `nostrig-3uc` | Port against the existing certified-corpus pattern |
| scope | Browser customer-tier attribution for analytics | Named follow-up from `nostrig-05u` | `nostrig-50k` | Port with the burnup/project-trend work |
| scope | TypeScript materializer lifecycle subset (reopen/delete family) | The web materializer folds the plain subset; protected lifecycle actions are an item-2 boundary | `nostrig-93l` | Port when a browser surface needs the reopen/delete family |
| document | Accessibility product baseline | The behaviour is proven; the baseline it is measured against was never written | `nostrig-7a3f` | Write what the product promises — WCAG level, route and viewport coverage, and a rule that a new route joins the axe sweep |
| document | Cross-language offline convergence acceptance | Each surface is proven alone; the conjunction needs a browser and a Go process in one scenario | `nostrig-b32c` | A Playwright run driving the browser against a relay a Go process also queues into |
| document | Hermetic identity lifecycle acceptance journey | Named follow-up from `nostrig-5zf9` | `nostrig-gnpu` | Extend the identity daemon suite with the full bind→provision→deprovision walk |
| external | GRASP access and `ngit` upgrade on operators | Human/infrastructure item, not agent-actionable | `nostrig-5ms` | Operator |

Both inventory categories that were **GAP** rather than deferred scope have since
been built: the hosted index backend (`nostrig-2e0h`, with `nostrig-n4f5`) and
relay-history GC/compaction (`nostrig-jifg`, completed by `nostrig-v4zf` and
`nostrig-2xpy`). Neither was claimed as delivered before it was, and neither is
claimed as unconditional now: the compaction row above names the two residual
limits it still carries.


# Hard problems and chosen approaches

## Distributed merge semantics

**Chosen approach:** immutable task operations, causal parents, field-level deterministic materialization, observed-remove sets, visible conflicts, and coordination authorities for noncommutative operations.

Tradeoffs:

- More complex than kind-30900 last-write-wins.
- Requires history/checkpoint retention.
- Preserves different-field concurrency and signed audit.
- Cannot provide safe offline atomic claims during a partition.

A fully general rich-text CRDT should be deferred. Whole-field causal merge with retained conflict versions is sufficient initially.

## Full-text search over relays

**Chosen approach:** replaceable indexers backed by SQLite/PostgreSQL, with relay coverage and freshness surfaced in every result.

Tradeoffs:

- Search availability may depend on an indexer.
- Users can run their own and rebuild it from canonical events.
- Public search is straightforward; encrypted search is not.
- Relay scans remain a fallback for exact/tag queries, not full product search.

## Private team data

**Chosen approach:** NIP-44 inner encryption, NIP-59 delivery, team epoch keys, short-lived delegated device keys, client-side private search by default.

Tradeoffs:

- Revocation is forward-only.
- Group-key distribution and recovery add operational complexity.
- Public discovery and server-side search are limited for private work.
- Trusted hosted indexers may optionally receive team keys, but this weakens sovereignty.

**Scope owned by the organization/team policy workstream:** the typed wire vocabulary and epoch plumbing only — `manifest.organization-team.v1`, `manifest.role-grant-snapshot.v1`, the five typed `manifest.security-*` / `manifest.team-key-*` payloads, visibility and current-epoch references, public rotation commitments, recipient-specific NIP-44 key distribution inside NIP-59 delivery, rotation on private-team membership change, and a three-client prototype proving a removed member cannot decrypt a future epoch key.

**Explicitly not owned by it:** encrypting task, memory, attachment, notification, or search content. Epoch-key groundwork does not make private content encrypted; each consumer workstream adopts the epoch key on its own schedule. SCIM/SSO bridges, NIP-98/API tokens, and the web UI remain separate work.

## Notification delivery

**Chosen approach:** notifications are derived, idempotent, at-least-once events with optional push/email/Slack gateways.

Tradeoffs:

- Relays alone do not guarantee mobile or email delivery.
- Gateways learn routing metadata and possibly content.
- Users can choose a gateway or operate their own.
- Inbox state remains portable even if a delivery provider disappears.

## Spam and denial of service

Apply defenses at several layers:

- Repository and team policy allowlists.
- Explicit proposal versus accepted-task distinction for public contributors.
- Signature and grant verification before materialization.
- Per-author event, size, graph, and query budgets.
- Relay rate limiting and recommended paid/authenticated relays where needed.
- Optional NIP-13 proof-of-work for unsolicited public intake.
- Reputation and moderation lists as replaceable projections.
- Quarantine rather than permanent acceptance of malformed, unauthorized, or parent-missing events.

Proof-of-work must remain optional; it should not become a token or payment requirement for ordinary team use.

# File-by-file impact

No production code changes are part of this planning task. The plan should be saved as:

- `docs/designs/nostrig-linear-beads-replacement-plan.md`

The eventual implementation affects the following files and components.

## Existing files

| File | Planned change | Dependency |
|---|---|---|
| `proto/beads.proto` | Add v3 fields and new collaboration messages without renumbering existing fields | Protocol design |
| `gen/beads/beads.pb.go` | Regenerate with pinned toolchain | Atomic with proto change |
| `internal/taskmodel/model.go` | Add v3 documents, validation, conversion, aliases, conflict/frontier fields | Proto |
| `internal/nostr/kinds.go` | Add provisional/final registered kinds | NIP allocation |
| `internal/nostr/task_state_v2.go` | Preserve v2 compatibility; add conversion from v3 materialization | Materializer |
| `internal/nostr/publisher.go` | Build operations, checkpoints, collaboration entities, ordered bundles | Protocol |
| `internal/nostr/types.go` | Add typed parsers for new events | Protocol |
| `internal/nostr/client.go` | Persist relay cursors/completeness and support missing-parent fetch | Indexer |
| `internal/nostr/maintainers.go` | Resolve policy, coordinator, and organization trust | RepositoryPolicy |
| `internal/beads/query.go` | Explicit signature verification; query v3 checkpoints/operations | Validator/materializer |
| `internal/beads/relay_backend.go` | Read through materializer; retain direct-write prohibition | Materializer |
| `internal/beads/renderer.go` | Complete issues/deps/labels/comments/memory interchange | Phase 1 models |
| `internal/taskfabric/atomic.go` | Extend revisions to frontiers; add coordinated claim bundle | Materializer/coordinator |
| `internal/taskfabric/authz.go` | Consume signed grants/policies plus local deny overlay | Team policy |
| `internal/taskfabric/serve.go` | Delegate to unified application services and method registry | Domain services |
| `internal/taskfabric/relay.go` | Publish operation/checkpoint/v2 bundles and recover partial publication | Protocol/outbox |
| `internal/taskfabric/sync.go` | Sync operation frontiers and index completeness | Indexer |
| `internal/taskfabric/cache.go` | Move cache to versioned indexed state; retain JSONL migration reader | Index store |
| `internal/taskfabric/gastown.go` | Project v3 attempts, gates, and swarm runs | Materializer |
| `internal/taskfabric/quality.go` | Generalize external gate inputs while preserving PSTF trust | Gate engine |
| `internal/taskfabric/command_processor.go` | Carry v3 operation/frontier IDs in replayable results | New mutation path |
| `internal/taskfabric/journal.go` | Store operation/checkpoint/compatibility publication phases | Ordered publication |
| `internal/reconcile/reconcile.go` | Adapter-based field authority, comments/labels/milestones, continuous mode | Integration framework |
| `internal/gitea/client.go` | Extend only for selected supported fields and webhook reconciliation | Reconcile adapter |
| `cmd/manifest/main.go` | Register native project/cycle/view/team/memory/formula/API commands | Domain services |
| `cmd/manifest/agent_cli.go` | Return v3 revision/frontier/conflict state while keeping v1 envelopes compatible | Materializer |
| `cmd/manifest/nip34_cli.go` | Generalized reconciliation and daemon mode | Adapter framework |
| `cmd/manifest/import_taskflow.go` | Emit import-batch operations rather than direct snapshots | V3 operations |
| `cmd/manifest/outbox.go` | Inspect ordered operation/checkpoint delivery state | New outbox phases |
| `config/manifest-acl.example.json` | Document transition from static ACL to signed policy plus local restrictions | Team policy |
| `README.md` | Update architecture and operational modes | Each phase |
| `IDENTIFIERS.md` | Canonical IDs, display aliases, hierarchical aliases | Phase 1 |
| `docs/task-state-schema.md` | V2 compatibility and v3 checkpoint/operation contracts | Protocol |
| `docs/agent-cli.md` | Frontier revisions, conflict handling, coordinated claims | Phase 0 |
| `docs/nip34-reconciliation.md` | Adapter/authority and continuous sync rules | Phase 3 |
| `docs/gastown-integration.md` | Gate, molecule, swarm, and v3 contracts | Phase 1 |
| `skills/nostrig-agent/SKILL.md` | Memory, safe claim grants, review rejection, and offline rules | Phase 1 |

## New packages and applications

| Path | Responsibility |
|---|---|
| `internal/protocol` | Shared schemas, validators, operation definitions, golden vectors |
| `internal/materializer` | Deterministic causal fold, conflicts, checkpoints |
| `internal/dependency` | Graph indexes, cycles, readiness explanations, gates |
| `internal/indexer` | Relay ingestion, validation, gap recovery, projections |
| `internal/indexstore` | Storage interfaces and migrations |
| `internal/indexstore/sqlite` | Local-first storage and FTS |
| `internal/indexstore/postgres` | Hosted/team storage |
| `internal/search` | Query AST, saved-view execution, ranking, completeness |
| `internal/collaboration` | Teams, projects, cycles, templates, triage |
| `internal/memory` | Memory policy, recall, priming |
| `internal/formula` | Formula validation and molecule execution |
| `internal/notifications` | Subscriptions, inbox derivation, delivery adapters |
| `internal/integrations` | Forge/support adapter interfaces and authority rules |
| `internal/api/graphql` | GraphQL queries, prepared mutations, subscriptions |
| `internal/webhooks` | Signed delivery, retry, DLQ |
| `cmd/bd` | Beads-compatible binary |
| `cmd/manifest-indexer` | Standalone indexer service |
| `cmd/manifest-api` | API/subscription service |
| `web/` | TypeScript PWA and IndexedDB client |
| `api/schema.graphql` | Public GraphQL contract |
| `internal/indexstore/sqlite/migrations/` | Local index schema (package-embedded; `go:embed` cannot reach a repo-root path) |
| `internal/indexstore/postgres/migrations/` | Hosted index schema (package-embedded, mirrors the SQLite set version for version) |
| `test/compat/beads/` | Frozen `bd` golden compatibility corpus |
| `test/convergence/` | Permutation, partition, missing-parent, and conflict tests |
| `test/acceptance/team/` | Multi-user/private-team scenarios |
| `test/acceptance/product/` | Linear replacement workflows |

# Risks and migration

## V2 to V3 migration

1. Keep writing kind `30900` with `cascadia.task-state.v2`.
2. Introduce `TaskOperation` and `TaskCheckpointV3` on separate kinds.
3. Run the new materializer in shadow mode and compare its v2 projection with current state.
4. Once equivalent, dual-publish v3 and v2 for every mutation.
5. Set a repository policy revision that declares v3 operations authoritative.
6. Continue v2 projection publication for at least one deprecation window.
7. Reject legacy direct v2 writers after the cutover policy, while still reading their earlier events.

Using a separate checkpoint kind avoids a v3 replaceable event hiding the last parseable v2 event from old clients.

## Existing embedded records

- Dependencies convert to stable edge operations.
- Embedded comments convert to imported comment operations.
- Notes remain the initial scalar note and can be followed by append-only notes.
- Existing epics become compatibility projections over project entities.
- Existing queue collections remain readable while coordinated queue/claim operations are introduced.
- Existing metadata keys are preserved; dedicated fields become authoritative only after migration validation.

## Old code reading new data

Old clients continue reading kind-30900 v2 projections and ignore new kinds. They do not see v3-only fields but retain basic task usability.

## New code reading old data

New clients synthesize a baseline checkpoint from the latest valid v1/v2 task state, then apply later operations.

## Rollback

Before the repository enables v3 authority, rollback is safe by stopping dual writes.

After v3 authority:

- Freeze mutations.
- Materialize the last v2-compatible projection.
- Preserve v3 events and checkpoints.
- Do not silently discard v3-only fields or concurrent history.
- A rollback is therefore operational failback, not a lossless schema downgrade.

## Unknowns to validate

- **Kind allocation:** check the active NIP registry before implementation.
- **Beads behavior:** freeze an executable golden corpus from the supported Beads version, including JSON and error output.
- **Trademark/distribution:** validate whether distributing a binary named `bd` creates naming or packaging constraints.
- **Group encryption:** prototype NIP-44/NIP-59 epoch rotation across three clients before committing to the team protocol.
- **Relay behavior:** test checkpoint and operation retention across the intended relay matrix.
- **Linear scope:** freeze a replacement acceptance inventory per release; functional replacement does not imply wire compatibility with Linear’s private APIs.
- **Private indexing:** conduct a threat-model review before offering hosted decrypted indexes.

# What not to build, or defer indefinitely

1. **A new general-purpose Nostr relay.** Define a relay capability profile and test existing relays; do not own another distributed database implementation unless required capabilities prove unavailable.
2. **A Dolt clone.** Provide `bd` workflow compatibility and a queryable SQLite/PostgreSQL projection, but do not recreate Dolt SQL internals, branches, or storage protocol.
3. **A Git forge or full code-review engine.** Continue integrating NIP-34, Gitea, GitHub, and GitLab; store references and state transitions rather than hosting repositories and diffs.
4. **A proprietary artifact service.** Use content-addressed Blossom-compatible storage and encrypted objects.
5. **A blockchain, token, or mandatory payment system.** Relay fees or proof-of-work may be deployment choices, not product identity.
6. **False private-search guarantees.** Do not market searchable encryption as equivalent to plaintext full-text search.
7. **Guaranteed erasure from public relays.** Support tombstones and compliant-client purge semantics, but state the retention limitation clearly.
8. **Safe offline atomic claims.** Offline requests are acceptable; confirmed exclusive claims require coordination.
9. **Native mobile applications initially.** Build an installable responsive PWA first; native apps are justified only by demonstrated notification or platform gaps.
10. **Every integration as core code.** Build a stable adapter SDK and maintain only high-value reference adapters.
11. **Pixel or private-API compatibility with Linear.** Target user workflows, portable data, and public APIs rather than cloning proprietary implementation details.
12. **General collaborative rich-text CRDTs in early phases.** Whole-field causal merge plus conflict restoration is easier to audit and sufficient for initial parity.

# Implementation order

1. Save and ratify this design, replacement definition, sizing model, and compatibility inventory.
2. Draft the Nostr Task Collaboration Protocol and validate provisional kind allocation.
3. Add explicit application-level signature verification to canonical task reads.
4. Introduce the unified method descriptor registry without changing behavior.
5. Add additive protobuf/taskmodel v3 fields and generated code as one atomic change.
6. Implement parsers, validators, and golden vectors for `TaskOperation` and `TaskCheckpointV3`.
7. Implement the deterministic materializer and convergence property tests.
8. Add SQLite index storage, raw-event quarantine, frontiers, pending parents, and rebuild.
9. Run the materializer in shadow mode against existing v2 fixtures and live acceptance scenarios.
10. Add ordered operation/checkpoint/v2 publication and journal recovery.
11. Move `task get/list/watch` to the materialized read path while retaining their schemas.
12. Implement policy-declared coordination and atomic queue-plus-claim grants.
13. Implement the full dependency engine and `ready --explain`.
14. Add v3 lifecycle fields and operations.
15. Add comment/note operations and full Beads interchange.
16. Build the `cmd/bd` compatibility shell over shared application services. Native Manifest history, diff, search, and duplicate services land independently; their `bd` spellings remain part of this shell.
17. Add the remaining hygiene and local daemon workflows, plus deferred semantic duplicate detection.
18. Deliver memory and hierarchy/swarm validation groundwork; add the remaining formulas, molecules, swarm-run execution, and gate adapters.
19. Complete Phase 1 golden and multi-agent acceptance suites before declaring Beads parity.
20. Add signed organization/team policy, delegated keys, and encrypted-team prototypes.
21. Add projects, initiatives, milestones, cycles, workflows, templates, and saved views.
22. Add notification/inbox and triage/intake services.
23. Add GraphQL, subscriptions, webhooks, and the local-first PWA foundation.
24. Complete private-team, offline recovery, and team collaboration acceptance suites.
25. Build forge, support, and identity-provider adapter frameworks.
26. Add development automation, customer-request workflows, analytics, and reversible importers.
27. Harden hosted indexers, APIs, notification workers, backups, and abuse controls; multi-region is by fork ([Fork-Per-Region](multi-region-fork-model.md)), each region recovering from its own relays and archives.
28. Run the complete frozen Linear replacement acceptance inventory before advertising Linear-class replacement.

## Native Manifest Hygiene: delivered (`nostrig-4r5`)

All six read-only reports are implemented as top-level commands with frozen
`nostrig.*.v1` envelopes: `manifest stale`, `lint`, `orphans`, `doctor`,
`stats`, and `preflight`. The frozen semantics live in
`docs/designs/hygiene-contract.md`.

Scope notes carried forward:

- **Relay-history GC and semantic compaction are N/A to this row.** Hygiene is
  read-only and derives everything from the active projection generation and the
  durable event corpus. It creates no history to collect and must never delete
  durable evidence; GC and compaction remain indexer/storage concerns and stay
  deferred.
- **No hygiene command mutates anything** — no fix, close, purge, archive, or
  event publication. Interactive orphan closing and automatic repair are out of
  scope by design.
- **Output is deliberately not byte-compatible with `bd`.** The Manifest-native
  envelopes are their own versioned contract; the `bd` compatibility shim
  remains tracked by `nostrig-4ye`.
- Tombstone, soft-delete, restore, and purge-marker mechanisms already exist in
  the materializer and task-state schema. Hygiene consumes them read-only and
  adds no lifecycle mechanism.
