# Agent-facing CLI contract

The stable agent workflow is rooted at `manifest task` and `manifest queue`:

```text
manifest task get|show|history|diff|search|duplicates|find-duplicates|list|ready|children|create|assign|claim|release|update|block|close|watch
manifest task defer|undefer|reopen|archive|unarchive|pin|unpin|hook|unhook
manifest task duplicate|duplicate-merge|delete|restore|purge|supersede
manifest intake validate|submit|withdraw|list|show|suggest-duplicates
manifest task comment add|edit|delete|list
manifest task note add|list
manifest epic status|close-eligible
manifest swarm validate
manifest queue list|claim-next
```

Every command exposes `--json`. Query commands default to a 30-second bound;
watch defaults to five minutes; mutations default to a 30-second publish and
correlated-response bound. Pagination has explicit page/event safety limits and
returns an error instead of a partial success.

## Stable JSON schemas

The versioned `nostrig.*.v1` envelope identifiers are retained as external compatibility contracts; only the CLI application name changes.

- `nostrig.task.v1`: one task, its canonical `event_id`/`revision`, and evidence IDs.
- `nostrig.task-list.v1`: sorted proven-complete task list and count. Indexed pages add an optional opaque `next_cursor`; the relay-backed shape is unchanged.
- `nostrig.task-count.v1`: one exact indexed count using the same predicates as indexed list.
- `nostrig.task-show.v1`: rich V3 task state, V2-compatible display record, dependencies, conflicts, current comment/note projections with complete histories, frontier, projection revision, history summary, and read evidence.
- `nostrig.task-history.v1`: deterministic accepted-operation audit entries, revision evidence, coverage-qualified read evidence, and an optional opaque cursor.
- `nostrig.task-diff.v1`: left/right revision state and evidence, ordered typed field diffs, coverage-qualified read evidence, and optional isolated relay evidence.
- `nostrig.task-search.v1`: normalized query terms, evidence, stable score/task ordering, matched fields, snippets, V2-compatible task records, and an optional cursor.
- `nostrig.task-duplicates.v1`: one target, its direct mark/merge sources, evidence, and an optional generation-bound cursor.
- `nostrig.task-find-duplicates.v1`: scoring version, exact ppm threshold, evidence, deterministic unordered task pairs, and an optional generation/query-bound cursor.
- `nostrig.intake-suggest-duplicates.v1`: scoring version, exact ppm threshold and limit, the intake coordinate and the request revision the hint was derived from, evidence, ranked task candidates, and the two advisory strings that say what the surface is and how one is accepted.
- `nostrig.task-ready.v1`: the unchanged ready-task list envelope. Without an index it retains the legacy relay/V2 definition; with an index it contains engine-proven ready tasks projected for display.
- `nostrig.task-ready-explain.v1`: generation, snapshot token, policy revision, evaluation time, completeness, projected ready records, structured exclusions, and coverage gaps. All collections are present as arrays.
- `nostrig.task-children.v1`: one canonical hierarchy root, an ordered direct-child or breadth-first descendant page, generation-bound cursor, hierarchy digest, and coverage-qualified evidence.
- `nostrig.epic-status.v1`: one canonical epic and its deterministic whole-tree status/progress rollup, blockers, hierarchy digest, and coverage-qualified evidence.
- `nostrig.epic-close-eligible.v1`: a task-ID-ordered page of live root epics, per-epic closed-set eligibility reasons and exact hierarchy proof, optional close mutation outcomes, and combined page evidence.
- `nostrig.swarm-validation.v1`: one proof-bound, deterministic epic hierarchy/blocks validation report with nodes, internal and boundary edges, SCC cycles, dispatch waves, and per-node readiness.
- `nostrig.task-watch.v1`: JSONL snapshot, then `upsert`/`delete` records.
  The task payload is the complete v2 model, including assignee, queue, blockers,
  typed dependencies, PSTF feature/NIP-34 references, review, and quality-gate state.
- `nostrig.comments.v1`: one task's generation-qualified comment or note projections, including deterministic current views and complete revision histories.
- `nostrig.mutation.v1`: operation, dry-run/acknowledged/ambiguous state,
  correlation plus inner/outer/response event IDs, submitted and acknowledged
  evidence IDs, and the correlated server result.

Mutation commands wait for the correlated ContextVM response by default. Use
`--no-wait` only when the caller will not make a decision from the resulting
state. Successful responses include the canonical event ID/revision supplied by
the task-fabric service. Block/update/close responses also return durable
evidence IDs. During dual-write, the existing result fields are unchanged and
additional proof fields identify the committed V3 bundle:

- `operation_id` and ordered `operation_ids` are the quorate kind-1900 events;
- `v3_revision` is the quorate checkpoint event ID;
- `compatibility_revision` is the V2 material revision encoded by that checkpoint;
- `frontier` is the checkpoint's sorted causal frontier;
- `task_v3` is the complete persisted V3 task state from that checkpoint.
- linked mutations additionally return `linked_tasks`, keyed by task ID, with each child's ordered operation IDs, V3 revision, compatibility revision, frontier, and V3 task state.

An ACK is not emitted until the operation, exact local materialization,
checkpoint, kind-30900 compatibility projection, and all auxiliary stages have
completed. Old clients may ignore the additive proof fields and continue using
`event_id`, `revision`, and `task`; those V2 fields are canonically equivalent to
the acknowledged compatibility event.

## Indexed show, history, diff, list, count, search, and duplicates

`task show`, `task history`, `task diff`, `task search`, `task duplicates`, and
`task find-duplicates` require `--index-db`/`MANIFEST_INDEX_DB` and
`--repo-addr`/`MANIFEST_REPO_ADDR`.
They open SQLite read-only, bind each service result to the active projection
generation, and reject incomplete coverage, pending parents, or missing seed
provenance by default. `--allow-incomplete` permits explicitly qualified output;
it never changes `authoritative` or `exact` evidence.

`task show ID` joins the rich V3 task with canonical dependency/conflict rows and
current comment/note projections. Deleted projections are hidden unless
`--include-deleted-comments` is set, and any displayed deleted body is
`[deleted]`. JSON uses `nostrig.task-show.v1`; text starts with a `task` line and
then deterministic `dependency`, `comment`/`note`, and `conflict` lines.

`task history ID` accepts `--limit`, `--cursor`, and `--include-payload`. Audit
actor and time always come from the signed outer event. Text timestamps are UTC
RFC3339 and columns are `created_at event_id actor operation disposition effect
changed_paths`. Conflict winner/loser IDs are always visible; canonical values
are always retained in JSON and are printed in text only with
`--include-payload`.

`task diff ID` has two exclusive modes. Revision mode requires both
`--from-rev` and `--to-rev`; selectors are `active`, `event:HEX` (or bare
64-hex), `frontier:HEX,HEX`, and `projection:HEX`. Relay flags are invalid in
revision mode. `--local-vs-relay` forbids revision selectors, captures one upper
bound at command start, scans operations and checkpoints from Unix zero through
that bound, and builds a separate in-memory index with frozen local
authorization evidence. Previously unseen relay events are unresolved and exit
7 unless `--allow-incomplete` is explicit. The active database is never used as
a relay comparison write target. Text diff prefixes are `-`, `+`, `~`, and `!`
for conflict audit paths.

`task search QUERY` and indexed `task list` share exact status/category,
assignee, priority, type, queue, parent, label-AND (`--label`), label-OR
(`--label-any`), inclusive created/updated/due range, and deletion predicates.
Range values accept RFC3339 or Unix seconds. Search ordering is fixed to score
descending then task ID ascending. Indexed list additionally supports `--sort`,
`--desc`, `--limit`, and `--cursor`. `task list --count` rejects sort/pagination
flags, verifies enumeration/count parity, emits `nostrig.task-count.v1` for JSON,
and prints one decimal integer in text.

Without `--index-db`, `task list` retains the existing relay/V2 implementation,
flags, text, and `nostrig.task-list.v1` envelope. Index-only flags are rejected
rather than silently weakening or changing that compatibility path. Indexed
V2 display records reuse `ProjectV3ToV2` and `taskmodel.FromProto`; their
`revision` is the V3 projection revision and is not a legacy mutation base event.

Lexical FTS5 is acceleration only. The selected SQLite feature mode is recorded
in the index, while shared deterministic tokenization, scoring, snippets,
ordering, and cursors keep FTS5 and fallback results identical.

### Duplicate reads

`manifest task duplicates ID` lists direct reverse `duplicate_of` links from one
active generation. It accepts `--include-deleted`, `--limit`, and `--cursor` plus
the shared indexed-read flags. Results distinguish non-terminal `mark` from
terminal `merge`; purged targets are unavailable and purged sources are omitted.
Text columns are `mode source_task_id target_task_id status projection_revision
title`.

`manifest task find-duplicates` scans canonical search documents rather than
using FTS5 for completeness. `--threshold` defaults to exact decimal `0.75`, must
be in `(0,1]`, and permits at most six fractional digits; conversion to ppm never
uses floating point. `--include-linked` includes direct links and
`--include-deleted` includes soft-deleted tasks, but purged tasks are always
omitted. Scoring is `lexical-duplicate-v1`; exact normalized titles score
`1000000`, lexical pairs use symmetric weighted Dice, and ordering is score
descending then canonical left/right task IDs. Text columns are `score_ppm
classification left_task_id right_task_id left_title right_title`.

`manifest intake suggest-duplicates <intake-coordinate>` is the triage-time
hint: it reads the same index, adapts one intake request into the same canonical
search document (title and body; design, notes, and comments are empty because
an intake request has none), and scores it against every retained task with the
same `lexical-duplicate-v1` comparison. `--threshold` defaults to exact decimal
`0.75` -- stricter than the task-to-task default, because the intake side is
structurally a lighter document and a false positive at triage invites merging
away somebody's request. `--limit` defaults to `5` and is capped at `25`, and
`--include-deleted` widens the candidate corpus. The repository is read from the
coordinate when `--repo-addr` is not given. Text columns are `score_ppm
classification shared_terms task_id status title`.

The result decides nothing. It is not `protocol.IntakeReasonDuplicate`: that
reason belongs to a signed `triage/merge` a person authors after reading the
list, which is what `accept_with` names. Rejecting a suggestion writes nothing,
because a hint nobody acted on is not a fact about the repository.

Both reads accept `--limit` and opaque `--cursor`, bind cursors to generation and
query identity, and fail rather than return partial output above 10,000 scanned
tasks or 250,000 overlapping pairs. Evidence covers the reverse target and
returned sources, or the complete find corpus. Non-authoritative results exit 7
unless `--allow-incomplete` is explicit.

## Indexed hierarchy and epic rollups

`manifest task children ID` requires the shared indexed-read configuration and
uses the active generation's canonical hierarchy projection. The default reads
direct children; `--recursive` traverses descendants breadth-first and permits
`--max-depth`. `--include-deleted`, `--limit`, and the opaque generation/query-
bound `--cursor` qualify the result. Text columns are `task_id parent_id depth
status title`; JSON uses `nostrig.task-children.v1`. Alias inputs resolve to the
active canonical task inside the same read transaction.

`manifest epic status ID` traverses the complete descendant tree and emits
`nostrig.epic-status.v1`. Its explicit rollup contains direct and total
descendant counts, maximum depth, unstarted/started/completed/canceled status
counts, deleted/archived counts, sorted blocker IDs, and integer parts-per-million
progress. The progress denominator contains actionable descendants and excludes
canceled, deleted, and archived nodes; completed deleted or archived nodes do
not contribute to the numerator.

`manifest epic close-eligible` pages live root epics in task-ID order and emits
`nostrig.epic-close-eligible.v1`. Each result is either eligible or carries
stable, closed-set reason codes covering root type/lifecycle, empty trees, open
or unavailable descendants, hierarchy bounds/cycles, and incomplete evidence.
Deleted or archived descendants block close; live completed and canceled
descendants do not. Normal reads fail closed on incomplete index evidence;
`--allow-incomplete` permits explicitly qualified diagnostic output but never
makes it authoritative or closeable.

With `--close`, the CLI submits every eligible epic in deterministic task-ID
order and records every per-epic `nostrig.mutation.v1` outcome without rollback.
`--close` rejects `--allow-incomplete`; mutation transport, reason, and acceptance
evidence flags are invalid without it. The request carries the exact active
generation, hierarchy digest, and root projection revision. The task-fabric
service re-evaluates those proofs while holding the repository mutation gate,
then routes the operation through the existing `task/close` compiler, review,
acceptance-evidence, and trusted quality-gate policy. A stale generation,
descendant tree, or root projection is a conflict and publishes no mutation.

## Deterministic swarm validation

`manifest swarm validate EPIC` requires `--index-db`, `--repo-addr`, and a strict
`--dependency-policy`. `--at` supplies the sole RFC3339 evaluation time and
`--max-depth` is bounded to 1-16. The command opens SQLite read-only, loads one
policy-bound generation snapshot, and resolves the root by canonical ID or unique
alias. It creates no task, claim, schedule, run, or mutation.

JSON uses `nostrig.swarm-validation.v1`. The report preserves repository,
generation, snapshot token, policy revision, evaluation time, completeness/gaps,
root ID, and hierarchy digest. Arrays contain task-ID-ordered nodes, canonical
internal hierarchy/blocks edges, boundary dependencies, deterministic SCC cycles,
topological waves, and the existing dependency-engine readiness classification
for every node. Text prints `proof`, `gap`, `finding`, `node`, `edge`,
`boundary`, `cycle`, `wave`, and `readiness` rows in that stable category and
item order.

Hierarchy report edges point parent to child; scheduling arcs point child to
parent and blocks target to blocks source. Cycles suppress waves. Otherwise Kahn
layers use task-ID tie breaks and each wave identifies both structural nodes and
the subset currently ready. Completed and policy-satisfying canceled
prerequisites remain visible but no longer hold an outgoing scheduling arc.

A cyclic, disconnected, deleted, archived, missing, over-depth, or contradictory
subgraph emits its complete report and exits through the conflict/validation
class. Incomplete dependency evidence exits 7 before output unless
`--allow-incomplete` is explicit; allowed incomplete output remains
`valid=false`. Formula/molecule cooking and swarm execution are not part of this
command.

See the frozen [hierarchy and swarm validation contract](./designs/hierarchy-swarm-contract.md).

## Formula and molecule commands

Agents may use `formula validate|publish|list` and `molecule cook|pour|show|progress|ready|promote|burn`; human decisions use `molecule gate respond`. Published reads and all run analysis are local-index-only. Never treat formulas as code, never dispatch the root epic, never bypass incomplete proof without an explicit operator choice, and never synthesize success for an unconfigured forge/CI/cross-project gate. Wisp expiry, promotion, and burn remain signed, journaled mutations rather than local projection edits.

## Proven readiness

Create containers with `manifest task create --type epic`; `manifest task update
--type` changes an existing task's type. V2 and indexed ready lists omit epics
and parents with a non-terminal child in the loaded snapshot. Relay-only
queries can only see children they returned. Indexed `manifest task ready`
and `bd ready` explain this exclusion as `structural_container`.

`manifest task ready` retains its relay-backed behavior and four-column text output when no index is configured. That compatibility path emits the existing `nostrig.task-ready.v1` JSON and does not claim to evaluate V3-only relations or gates.

Configure `--index-db`/`MANIFEST_INDEX_DB` and `--dependency-policy`/`MANIFEST_DEPENDENCY_POLICY` to evaluate the active, generation-consistent index snapshot with the strict repository dependency policy. `--at RFC3339` supplies the sole evaluation time; otherwise command start time is captured once. Invalid database, policy, or coverage evidence fails closed and never falls back to relays.

`--explain` requires the index-backed path. JSON uses `nostrig.task-ready-explain.v1`; text prints ready task lines first and then deterministic `excluded` lines for every blocking reason. Explain output includes every evaluated task exactly once as ready or excluded. A legacy-only `--explain` returns exit code 7 because kind-30900 state cannot prove full V3 readiness.

Index-backed display records are produced with `ProjectV3ToV2`. Their `revision` is the index `ProjectionRevision`, not a legacy kind-30900 `base_event_id`; `event_id` is empty unless a checkpoint event identity is actually available. Do not pass this projection revision to legacy mutation commands as `--base-event-id`.

See the frozen [V3 dependency engine contract](./designs/v3-dependency-engine-contract.md).

## Coordinated claims

Claim step tasks, not epics. A new epic claim is rejected with exit 6
(`epic tasks are structural containers and cannot be claimed`); existing
claims and assignments are unchanged.

`manifest task claim` and `manifest queue claim-next` use the same coordinated
claim transaction. `queue/dequeue` remains an RPC compatibility alias, but new
clients emit `queue/claim-next`. A confirmed response includes `confirmed=true`,
`claim_status="confirmed"`, `worker`, `lease_id`, `lease_expires_at`,
`request_event_id`, `grant_event_id`, and `grant_frontier` alongside the V3 proof
fields above. The queue result and task checkpoint derive from the same grant;
there is no separate queue reservation window.

A losing concurrent caller receives exit code 3 and structured conflict data
naming the winning worker, lease, grant event, and expiration. Treat that winner
as authoritative and refetch instead of retrying with a new request identity.
Retrying the identical request after response loss returns the exact cached ACK.
At lease expiration, a later claim explicitly releases the expired lease before
issuing a new one. Use `task release --lease-id ...` for an early release.

Repositories whose signed policy declares `eventual` never return a safe claim.
Their response has `confirmed=false`,
`claim_status="unsafe_until_confirmed"`, and candidate request/worker fields,
but no grant/lease, queue reservation, or confirmed V2 assignee. Missing or
unverifiable policy is an error, not eventual mode. See the frozen
[V3 coordination contract](./designs/v3-coordination-contract.md).

Dry runs emit `nostrig.mutation.v1` with `dry_run: true` and the unsigned intent
event. They do not load signing material, sign, publish, or wait. If publication
succeeds but the response times out, the command emits `ambiguous: true` with
its correlation, inner request, and outer published event IDs. Refetch current
authoritative state; never blindly republish an ambiguous mutation.

## Dispatch and execution attempts

`task assign` and `task claim` create a durable execution attempt in the same
CAS mutation as dispatch. Supply `--execution-attempt-id`,
`--agent-session-id`, and `--branch` when the dispatcher already has those
ContextVM identifiers; otherwise the service derives the attempt ID from the
command event.

Workers update attempts with `task update --execution-attempt-id ...` plus
`--attempt-status`, `--attempt-status-reason`, `--attempt-branch`, repeatable
`--attempt-commit`, `--attempt-pr`, and `--attempt-evidence-id`, and optional
`--agent-session-status`. A terminal attempt also terminates its associated
session. `completed` requests review but never closes the task; only `task close`
can close. Reassignment and close reject active attempts/sessions. A
review-required close must come from the designated reviewer (or an
administrative role), include acceptance evidence, and pass the trusted quality
gates.

Legacy typed dependency mutations use repeatable `--add-typed-dep TYPE:TASK_ID` and `--remove-typed-dep TYPE:TASK_ID` for the four V2 relations. `--add-dep`/`--remove-dep` mutate only `blocks` relations.

Protocol-native V3 edges use repeatable `--add-edge '<JSON-object>'` and `--remove-edge EDGE_ID` on `task create` and `task update`. The object accepts `edge_id` (optional), `target`, `type`, `gate_mode`, and object-valued `metadata`. It supports the closed expanded relation vocabulary and local, `external:<project>:<capability>`, or addressable-coordinate targets. These flags populate additive `add_edges` and `remove_edge_ids` ContextVM parameters while dry-run output remains `nostrig.mutation.v1`.

## Rich fields and lifecycle

`task create` and `task update` accept `--estimate-points`, `--due-at`,
`--expires-at`, `--design`, repeatable skill flags, and repeatable specification
ID flags. Update provides replace/add/remove variants for skills and spec IDs and
explicit `--clear-estimate-points`, `--clear-due-at`, `--clear-expires-at`, and
`--clear-design`; setting and clearing the same field is rejected locally.
Timestamps are RFC3339 and estimates are non-negative integers.

Every lifecycle mutation requires the exact non-empty `--base-event-id`.
Most retain `--task-id`; duplicate commands prefer the bd-compatible positional
source and target spelling `manifest task duplicate ID --of TARGET` (and the same
aliases on `duplicate-merge`). Legacy `--task-id` and `--duplicate-of` remain
visible compatibility aliases. Matching old/new values are accepted and
conflicting values fail locally. `defer` requires `--defer-until`; `undefer`
requires a non-terminal `--status`; recoverable `delete` optionally accepts
`--recover-until`; and irreversible `purge` requires `--reason` plus server-side
mutation, purge, and coordination authority.

Native duplicate preflight requires an existing source and target in the same
repository, rejects self-links and deleted/purged targets, and rejects targeting
a task whose own `duplicate_of` is non-empty. Same-target retries remain
idempotent and source retargeting retains `duplicate_target_conflict`. These
checks precede mutation preparation/signing. Independent concurrent cross-source
edges cannot be atomically cycle-checked under the per-source revision contract;
reads therefore expose direct edges only and never recursively traverse chains.
Protected reopen/archive/unarchive/duplicate-merge and destructive purge remain
role-gated. Old V2 clients retain the existing response fields; deferred state is
projected to V2 `deferred` while V3-only fields remain omitted.

`manifest task supersede OLD --with NEW` requires `--base-event-id` for `OLD`
and `--replacement-base-event-id` for `NEW` (with `--task-id` and
`--replacement-task-id` available as non-positional aliases). Both tasks must be
distinct local tasks in the same repository. One durable command first adds the
stable V3-only `NEW supersedes OLD` edge, then sets `OLD.superseded_by=NEW` and
closes `OLD`. No ACK is returned until both child bundles complete. A retry after
a crash resumes the journaled child and never compensates or removes a quorate
edge.

Both halves of that write land in V3-only state, so the two base event IDs above
cannot refuse a concurrent writer on their own: adding the `supersedes` edge does
not move `NEW`'s compatibility revision at all. `--expected-primary-frontier-digest`
and `--expected-replacement-frontier-digest` are the optional strict-V3 bases,
one per linked task. They are a **pair**: citing one without the other protects
one task and leaves the other silently unprotected, so it is refused before the
command is signed. Send both or neither. A stale digest is refused as
`stale_frontier` naming the task whose frontier moved; when both moved, the
primary is reported.

## Comments and notes

`task comment add|edit|delete` and `task note add` require the exact current kind-30900 `--base-event-id` and use the same durable dual-write acknowledgement path as task mutations. Add/edit require a non-whitespace `--body`; `--format` is `plain` or `markdown`; comment replies use `--parent-id`; and repeatable `--evidence-id` values are lowercase Nostr event IDs. Notes are immutable and cannot be threaded, edited, or deleted.

Any authorized writer role may create comments or notes. A comment edit/delete is accepted only when the operation signer created the comment, unless the caller is an ACL admin or maintainer and the server grants the operation-scoped `comment-moderation` capability. Operators are not moderators. The compatibility event carries only the updated `comment_count`; V3 comment bodies never appear in kind-30900 content.

`task comment list` and `task note list` read only the active SQLite index generation configured by `--index-db`/`MANIFEST_INDEX_DB`; they never fall back to lossy V2 state. JSON uses `nostrig.comments.v1`. Text is deterministic and threaded; deleted bodies render as `[deleted]`. Incomplete or missing-seed projections fail with exit code 7 unless `--allow-incomplete` is explicit; `--include-deleted` retains tombstoned comment projections and their revision histories.

The separate Beads JSONL compatibility export is intentionally less expressive: a live V3 note is emitted once as an ordinary Beads comment, and its note mode is lost. Thread parents, revision/moderation history, evidence, deletion state, and migration provenance are not added as private JSONL fields; use `task comment list --json` or `task note list --json` for those contracts. Deleted V3 comments are excluded from Beads JSONL, while their audit revisions remain queryable.

## Repository hygiene: stale and lint

`manifest stale` and `manifest lint` are top-level read-only hygiene reports.
Both require `--index-db`/`MANIFEST_INDEX_DB` and
`--repo-addr`/`MANIFEST_REPO_ADDR`, open SQLite read-only, and derive their
whole result from one active-generation transaction. They create no events, no
task state, and no storage. The frozen semantics live in
`docs/designs/hygiene-contract.md`.

Shared flags are `--index-db`, `--repo-addr`, `--timeout`, `--allow-incomplete`,
`--at`, and `--json`. `--at` fixes exactly one UTC evaluation instant as RFC3339
or Unix seconds and defaults to now; `lint` rejects `--at` because description
rules are time-independent.

`manifest stale [--days=30]` reports open work with no activity since
`evaluated_at - days * 24h`. Days are exact 24-hour days in the range 1–36,500.
A task is stale when its last activity is at or before the cutoff. Last activity
is the later of the canonical `updated_at` and the latest allowed-and-applied
kind-1900 operation, falling back to `created_at` only when both are absent;
`activity_source` always states which fact was used. Qualifying statuses are
`open`, `active`, `in_progress`, `blocked`, and `deferred` after trimming,
lowercasing, and mapping `-` to `_`. Deleted, archived, purged, completed, and
canceled tasks are always excluded. Reasons are `older_than_cutoff` and
`activity_unknown`; activity after the evaluation instant is not stale and emits
an `activity_in_future` warning. JSON uses `nostrig.stale.v1`; text columns are
`task_id status reason severity last_activity_at activity_source remediation`
followed by `diagnostic` lines.

`manifest lint` checks descriptions against the frozen rule set
`manifest-description-lint-v1` for every non-deleted, non-archived, non-purged
task, including closed tasks. Only ATX `##` headings satisfy a required section,
headings inside fenced code blocks never count, and a required section must
carry non-whitespace content before the next level-1 or level-2 heading. Codes
are `missing_description`, `missing_section`, `empty_section`, and the warning
`unknown_issue_type`. JSON uses `nostrig.lint.v1`; text columns are
`task_id code severity issue_type section remediation message`.

Both reports carry a shared `evidence` block with the generation, coverage
state, open gaps, completeness, and an `index_proof_token` digest over the
observed projections. Unproven evidence yields status `incomplete`, exits 7, and
is not rendered unless `--allow-incomplete` is explicit; an incomplete report can
never report `pass`. An authoritative hygiene failure exits 8.

## Repository hygiene: orphans and doctor

`manifest orphans` cross-references reachable Git history against still-open
work. It adds `--git-repo` (default `.`) and `--max-commits` (default 100000) to
the shared hygiene flags. The scan runs `git log --all` read-only over commits
reachable from current local refs, includes merge commits, deduplicates commit
hashes, and never fetches or writes. It matches canonical task IDs,
`task:<id>`, and current aliases case-sensitively and byte-exactly, with both
sides bounded by a character outside `[A-Za-z0-9._:/-]`, so `task-12` never
matches `task-123`. Canonical identity always beats an alias; an identifier
claimed by more than one task resolves to none and is reported as
`ambiguous_alias_reference`. Candidates are tasks whose normalized status is
`open`, `active`, or `in_progress`. Missing Git, a non-repository root, a
shallow clone, malformed output, ambiguity, or an exhausted commit/output bound
can never produce an empty clean report: those exit 7. JSON uses
`nostrig.orphans.v1`; text columns are
`task_id status kind identifier commits remediation`.

`manifest doctor` audits index and repository health by composing landed
services. It adds `--dependency-policy` (defaults to
`MANIFEST_DEPENDENCY_POLICY`), repeatable `--relay` and `--policy-relay`, and
`--probe-timeout` (default 5s). It reports structured diagnostics with stable
codes, severity, subject, and remediation hints across schema, SQLite and
projection integrity, active generation, coverage and open gaps, pending-parent
buildup, dependency policy and graph shape, the optional coordination-policy
probe, and per-relay connectivity. Unconfigured optional probes emit explicit
`skip` diagnostics rather than silent passes.

Doctor opens the index diagnostically first, so an unmigrated, too-new,
checksum-drifted, or physically damaged database still receives actionable
findings and is never modified or migrated. Current-schema projection and
dependency checks run only when the schema is current. JSON uses
`nostrig.doctor.v1`; text columns are
`code status severity subject remediation detail` followed by a `summary` row.

Unlike the other hygiene reports, Doctor treats unproven coverage as its subject
matter: `coverage_incomplete` is a failing diagnostic and exits 8. Only snapshot
drift between the graph and index snapshots, or an external observation that
could not be completed at all, makes Doctor `incomplete` and exits 7.

## Repository hygiene: stats and preflight

`manifest stats` summarizes the repository and derives the ready count from the
dependency engine, never from a status string. It adds `--dependency-policy`
(defaulting to `MANIFEST_DEPENDENCY_POLICY`) to the shared hygiene flags. All
non-deleted, non-archived, non-purged tasks are counted, including closed work.
Groupings are sorted `{key,count}` arrays, never JSON objects: `by_status`,
`by_status_category`, `by_priority`, `by_issue_type`, and `by_assignee`, with
`<unset>`, `none`, and `unassigned` sentinels for absent values. Recent activity
uses six mutually exclusive buckets, always all emitted: `future`, `within_24h`,
`within_7d`, `within_30d`, `older`, `unknown`; a timestamp exactly on a lower
boundary belongs to the newer bucket. Without a configured policy — or when the
graph, its completeness, or the readiness proof coordinates cannot be verified —
the ready count is absent and the report is `incomplete` rather than inferred.
JSON uses `nostrig.stats.v1`; text columns are `grouping key count` followed by a
`summary` row.

`manifest preflight` runs doctor, lint, orphans, and stale over one shared
observation: one repository transaction, one graph snapshot, one Git scan, and
one set of policy, relay, and integrity probes. It accepts the union of the
component flags: `--days`, `--git-repo`, `--max-commits`, `--dependency-policy`,
`--relay`, `--policy-relay`, and `--probe-timeout`, plus the shared hygiene
flags. Component order is fixed as `doctor`, `lint`, `orphans`, `stale`, and
every component is stamped with the single `--at` instant. Status precedence is
`error > incomplete > fail > warn > pass`; incomplete dominates fail because an
unproven aggregate cannot authoritatively fail. When no snapshot could be
captured, the content components report `not_executed` rather than passing. JSON
uses `nostrig.preflight.v1`; text columns are `component status findings detail`
followed by a `summary` row. Preflight never mutates anything and offers no
automatic fix.

## Evaluation instant

All six hygiene commands accept `--at` as RFC3339 or Unix seconds, defaulting to
now and always normalized to UTC. `stale`, `stats`, and `preflight` use it as
the sole time source for their rules; `orphans` and `doctor` use it as the
external observation instant; `lint` records it as `evaluated_at` provenance
only, because description rules are time-independent. Accepting it uniformly
lets an aggregate run thread one instant through every component.

## Beads interchange

`manifest export [--out <path>|-] [--full]` reads one authoritative active index generation selected by `--repo-addr`/`MANIFEST_REPO_ADDR` and `--index-db`/`MANIFEST_INDEX_DB`. Default output is portable issue-plus-memory JSONL. `--full` additionally emits namespaced dependency, label, comment/note, and indexed immutable batch records. Full event history is deferred.

The JSONL payload goes to stdout unless a file is selected. The deterministic text report always goes to stderr; `--json` changes that report to `nostrig.interchange-export.v1` JSON without wrapping or contaminating stdout. File output is same-directory atomic replacement. Missing, stale, pending, or provenance-incomplete generation evidence fails with exit 7 before payload output.

`manifest import beads <file-or-> [--dry-run] [--deduplicate-by-title]` bounded-streams portable records, performs all signed transient preparation before any apply, and publishes every accepted change through the ordinary caller-signed coordinator path. `--journal <path>` adds the item-1 operational resume journal without changing canonical dedupe.

`manifest import file <path> --format interchange|csv|linear-csv|linear-json|jira-json|asana-json|shortcut-json --mapping <config>`

`manifest import github --repo <owner/repo> --github-token-file <path> --mapping <config> [--state all|open|closed] [--dry-run] [--journal <path>]` and `manifest import gitlab --project <namespace/project> --gitlab-token-file <path> --mapping <config> [--dry-run] [--journal <path>]` fetch one read-only issue snapshot through the existing hardened provider clients, translate it to interchange, and execute the identical batch path. They are snapshot imports, not synchronization services.

`manifest import revert <batch-id> [--dry-run]` derives merge-aware compensation from the current authoritative replay basis. It restores only contributions that remain effective, preserves later edits, and reports each conflict or non-reversible record in the `nostrig.import-revert.v1` envelope. Both import and revert require `--repo-addr`, `--index-db`, `--policy`, and `--policy-event-id`, reject `--no-wait`, and route every write through signed ContextVM mutation methods. See `designs/beads-interchange-contract.md` for frozen shapes, ordering, bounds, report reasons, and exact compensation rules.

`manifest import status <batch-id>` derives one batch's manifest purely from canonical history — event-ID pins per accepted contribution, actors, sources, and signed reversal linkage — in the `nostrig.import-batch-manifest.v1` envelope. No side database is authoritative; an unknown batch is unavailable (exit 7), never empty.

`manifest import reverse <batch-id> [--dry-run]` is the batch-core reversal: the same signed merge-aware compensation as `revert`, executed in reverse dependency order of the batch's own imported references (children and link-holding bundles before the targets they reference), with every item-wise refusal citing the interfering third-party event IDs in the `nostrig.import-reversal.v1` envelope. `manifest import beads --journal <path>` adds the operational resume journal: an interrupted import re-run applies exactly the missing remainder, byte-identically. See `designs/import-batch-core.md` for the frozen batch-core semantics.

## Exit codes

| Code | Meaning |
|---:|---|
| 0 | Success |
| 1 | General local/transport failure, or an internal hygiene execution error |
| 2 | Usage, invalid selector/filter combination, or invalid opaque cursor |
| 3 | Revision, queue lease, or claim conflict |
| 4 | Task/resource or requested revision not found |
| 5 | Bounded operation timed out |
| 6 | Remote service rejected the command |
| 7 | Query/history/relay evidence is incomplete, authorization is unresolved, search is unavailable, a duplicate or hygiene scan bound is exceeded, or the index schema must be upgraded |
| 8 | An authoritative hygiene check failed (`stale`, `lint`, `orphans`, `doctor`, `stats`, `preflight`) |
| 130 | Watch or command interrupted by SIGINT/cancellation |

## Signing and process-list safety

The agent-facing commands intentionally do not define private-key, NIP-46 client
secret, or bunker URL flags. Configure signing outside argv with:

```text
MANIFEST_SIGNER_BUNKER_URL
MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE
MANIFEST_SIGNER_CLIENT_SECRET_KEY
```

Local development may use `NOSTR_PRIVATE_KEY` outside production. Production
continues to require NIP-46. Repository, relay, author, and recipient defaults are
read from `MANIFEST_REPO_ADDR`, `NOSTR_RELAY(S)`,
`MANIFEST_CANONICAL_AUTHORS`, and `MANIFEST_RECIPIENT`. Proven readiness additionally uses `MANIFEST_INDEX_DB` and `MANIFEST_DEPENDENCY_POLICY`. Matching `NOSTRIG_*`
names remain deprecated fallbacks and produce a one-time stderr warning.

Harbormaster/PSTF consumers use these list/watch schemas together with the
ContextVM `queue/list` and `task/quality-status` results. The linkage and trusted
quality-author contract is documented in `docs/harbormaster-pstf.md`.

The OpenClaw skill enforcing the lifecycle is at
`skills/nostrig-agent/SKILL.md`.

## Beads compatibility shell

A second binary, `bd`, runs inventoried Beads workflows against the same
Manifest services. It has its own argument grammar, its own `manifest.bd.*.v1`
schemas, and its own exit table.

**The native schemas and exits documented above are unchanged by it.** `bd`
never renders native envelopes and `manifest` never renders Beads envelopes;
they share application services, not renderers.

See `docs/designs/bd-compatibility-contract.md` for the frozen disposition
matrix, identifier rules, and configuration precedence.
