# Investigation: nostrig feature parity vs Linear and Beads

## Summary
Compare nostrig's current implementation against Linear and Beads (bd) feature sets; identify gaps preventing nostrig from being a complete drop-in replacement for both.

## Symptoms / Task
- nostrig is a Nostr-based task/issue tracker (Go, kinds 30617/30900, NIP-34 reconciliation, beads protobuf import).
- Question: what features do Linear and Beads offer that nostrig lacks?

## Background / Prior Research

### Beads (bd 1.0.3) feature inventory (from upstream README/docs + local help)
- **Issue model**: types (task/bug/feature/chore/epic/decision/spike/story/milestone, custom), priorities P0–P4, statuses open/in_progress/blocked/deferred/closed/pinned/hooked with status categories; rich fields (acceptance criteria, design, notes, estimates, due/defer dates, external refs, skills, spec IDs, labels, arbitrary JSON metadata); hash-based collision-free IDs; atomic `--claim`; history/audit with actor attribution; query/search/count/diff; duplicate detection (incl. semantic).
- **Dependencies**: typed dep graph (blocks, tracks, related, parent-child, discovered-from, until, caused-by, validates, supersedes); cycle detection; cross-project deps (`external:project:capability` + `bd ship`); `bd ready` with `--explain`, rich filters, fan-out gates (`--waits-for`, all/any-child).
- **Hierarchy**: epics with hierarchical IDs (bd-a3f8.1.1), epic status/close-eligible, swarm epics → parallel-work molecules.
- **Labels/comments**: label groups/propagation, AND/OR filters; actor-attributed comments; append-only `bd note`.
- **Memory**: `bd remember`/`memories`/`recall`/`forget`, injected via `bd prime`, exported in JSONL.
- **Formulas/molecules**: YAML formulas → `bd cook` protos → `bd mol pour` molecules / ephemeral wisps; bond/distill composition; async gates (human, timer, GitHub run/PR, cross-project); work/swarm/patrol categories.
- **Compaction/cleanup**: semantic compaction (tiered), Dolt commit squash/flatten, gc/prune/purge/restore.
- **Hygiene**: stale, orphans (git-commit-referenced), lint/validate templates, doctor (deep, --agent JSON diagnostics), stats, preflight.
- **Lifecycle**: defer/undefer, supersede (auto-close), reopen/delete, pinned, ephemeral/TTL.
- **Human-in-loop**: `bd human` list/respond/dismiss/stats.
- **Interchange**: JSONL export/import (issues, deps, labels, comments, memories); Dolt is source of truth.
- **Sync**: Dolt SQL DB with cell-level merges, embedded or server mode, `bd dolt push/pull` via refs/dolt/data, branching/diff/history, backups, git hooks, worktrees, P2P federation.
- **Multi-agent**: collision-free IDs, atomic claim, shared ready queue, concurrent writers, swarm execution, merge slots, actor attribution, read-only mode, audit JSONL, setup/onboard/prime.

### Linear feature inventory (from official docs)
- **Issues**: team-prefixed IDs, workflow states in fixed categories (Triage/Backlog/Unstarted/Started/Completed/Canceled/Duplicate), priorities (No/Low/Med/High/Urgent), label groups, estimate scales, single assignee + agent delegation, relations (blocks/related/duplicate), sub-issues with inheritance/auto-close, templates (incl. form/intake), recurring issues.
- **Cycles**: auto-created 1–8wk timeboxes, rollover, cooldown, auto-assignment, scope/velocity graphs.
- **Projects/initiatives/roadmaps**: projects with statuses+health updates, milestones, project graphs, project dependencies, initiatives with rollups, zoomable timelines.
- **Triage/service**: triage inbox (accept/decline/merge/snooze/route), rotating triage owners (PagerDuty etc.), ordered triage rules, AI Triage Intelligence, SLAs with breach states/notifications, auto-close/auto-archive stale, 30-day deletion recovery.
- **Dev workflow automations**: git branch naming, PR/MR linking via magic words, code-driven status transitions (draft/review/merge/CI), GitHub issue sync, in-Linear PR review (Diffs), parent/sub-issue automation, Slack project channels.
- **Integrations**: GitHub/GitLab/Slack/Intercom/Zendesk/Front/Sentry/Figma/Zapier/Jira Sync etc.
- **API**: GraphQL API (same as clients), OAuth + API keys, TS SDK, pagination/filtering, rate limits, webhooks, realtime mutation propagation.
- **Search/views**: workspace search incl. archives, nested AND/OR filters, AI natural-language filters, saved/shared custom views, view subscriptions, display controls.
- **Notifications**: unified Inbox, snooze/reminders, multi-channel (desktop/mobile/Slack/email), subscriptions, SLA/urgent alerts.
- **Org/permissions**: workspaces, teams/sub-teams, roles (owner/admin/member/guest), private teams, scoped sharing, SCIM/SSO enterprise controls.
- **Customer requests/Asks**: customer directory, request capture from support tools, Slack/email/web intake forms, synced threads.
- **Insights**: real-time analytics, measures/dimensions, cycle/project graphs, initiative health rollups.
- **Import/export**: Jira/GitHub/Asana/Shortcut importers, CLI/CSV importer, reversible imports, workspace export.
- **Sync model**: realtime sync across clients, offline local mutation queue (failsafe, last-write-wins), on-demand archive loading.

## Investigator Findings (oracle audit over full codebase selection, 35 files)

Note: Context 7 MCP was unavailable (unauthenticated); external inventories came from web-search explore agents instead.

### What nostrig implements today (verified)
- **Task model** (`internal/taskmodel/model.go`, `proto/beads.proto`, `internal/nostr/task_state_v2.go`): rich v2 schema — ID/title/description/status/priority/assignee/owner/creator/type/labels/repo/project/epic/queue, lifecycle timestamps, close/status/blocker reasons, acceptance criteria, typed dependencies, comments (schema only), checkpoints, branches/commits/PRs, evidence/artifacts, review, quality gate, execution attempts, agent sessions, string metadata. Strict fail-closed normalization and content/tag agreement validation.
- **Statuses**: open, in_progress, blocked, closed, deferred. Priorities P0–P4 (+P9 parking lot). Claim requires open→in_progress; only `task/close` closes (enforcing attempt/review/quality policy).
- **Dependencies**: persisted types limited to blocks, blocked-by, parent-child, discovered-from. `task ready` = client-side check (open, unassigned, all blockers closed). No cycle detection (verified: no cycle logic in model.go).
- **CLI**: stable agent surface `task get/list/ready/watch/create/assign/claim/update/block/close`, `queue list/claim-next` with JSON envelopes, revision preconditions, dry-run, ACKs, stable exit codes. Legacy root commands: fetch/publish/sync/migrate/import taskflow/create/claim/assign/update/close/delete/queue enqueue|dequeue/serve/nip34 reconcile/outbox.
- **Daemon RPC registry** (verified serve.go:87): exactly `task/create|claim|assign|update|close|delete|quality-status`, `queue/enqueue|dequeue|list`. No comment, epic/project, or metadata mutation RPCs.
- **Storage/sync**: kind-30900 replaceable events + kind-5 tombstones; `.beads/issues.jsonl` is a read-only projection; `sync --push` deprecated with hard error (verified sync.go:56); latest-visible-event wins across canonical authors (no semantic merge).
- **Security/authz**: NIP-59 gift-wrapped commands, NIP-46/Signet signing, static-file ACL with roles (admin/operator/maintainer/dispatcher/worker/reviewer/read-only), field-level restrictions, fail-closed auditing.
- **Concurrency**: optimistic base_event_id CAS, in-process serialization, bounded queue leases. Process-local only — multiple arbiters on the same coordinate can race; no cell-level merge.
- **Reconciliation**: NIP-34 status (signature-verified, trusted-maintainer-scoped) + single explicitly linked Gitea issue (title/description from Gitea, open/closed from nostrig); no label/comment/milestone sync, no issue creation, CLI-invoked not webhook-driven.
- **Durability/ops**: durable command journal with replay, relay outbox with ACK quorum/backoff/circuit breaker/DLQ, health/metrics endpoints.
- **Agent features (strong point)**: complete-result queries, atomic claim, execution attempts, checkpoints, blocker recording, handoff, review/quality-gated closure, ambiguous-mutation recovery, OpenClaw skill, Gastown projection.

## Gap Analysis

### vs Beads (closer, but still substantial)
**Critical**
- B1: **Partially closed.** A `bd` compatibility shell (`cmd/bd`) now serves the
  inventoried command surface over the same application services as `manifest`;
  see `docs/designs/bd-compatibility-contract.md`. Commands with no landed
  backend remain explicit exit-9 stubs. Comprehensive external golden
  certification (`nostrig-bbt`) and legal approval to distribute the `bd` name
  both remain open, so this is not a closed parity claim.
- B2: No Dolt-equivalent merge model — no cell-level merges, branches, SQL query, history/diff, push/pull, server mode, federation, backups.
- B3: Rich query/search/history/audit UX was absent at the time of this snapshot (full-text search, issue history timeline, diff, duplicate detection, stats/doctor).
  - **2026-08-30 update**: native Manifest indexed show/history/diff/search/count and deterministic duplicate reverse/detection reads now exist with versioned envelopes and completeness evidence. The `bd` compatibility shell, semantic/embedding detection, and stats/doctor remain gaps.
- B4: Dependency engine gaps — no cycle detection, no tracks/related/until/caused-by/validates/supersedes, no ready --explain, no fan-out gates, no cross-project deps/`bd ship`.
**High**
- B5: No hierarchical IDs, epic rollups/close-eligible, swarm epics.
- B6: No formulas/molecules/wisps/gates equivalent.
- B7: No persistent memory (`remember/recall/prime`).
- B8: Comments schema-only; no append-only notes; no label groups/propagation.
- B9: Lifecycle gaps — no defer/undefer dates, supersede, reopen, pin/hook, recoverable delete, TTL/ephemeral.
**Medium**
- B10: No hygiene tooling (stale, orphans, lint, compaction, preflight, doctor).
- B11: No `bd human` queue.
- B12: Incomplete interchange (deps/labels/comments/memories as records; reversible imports).
- B13: Field gaps — estimates, due/defer dates, design, skills, spec IDs, arbitrary JSON metadata, custom types not operationally exposed.

### vs Linear (very large — whole product surfaces missing)
- L1: No workspace/team/org model, membership, guests, private teams, SSO/SCIM.
- L2: No projects-with-health, initiatives, milestones, roadmaps/timelines, cycles.
- L3: No UI/view layer (boards, saved views, search, filters).
- L4: No general API/OAuth/SDK/webhooks/integration ecosystem (ContextVM RPC is narrow).
- L5: No notifications/inbox.
- L6: No triage, SLAs, customer requests/intake.
- L7: No dev-workflow automation (branch naming, PR magic words, CI-driven transitions, GitHub sync).
- L8: No configurable workflows, templates, recurring issues, estimates, due dates, sub-issue automation.
- L9: No analytics/insights.
- L10: No broad importers, workspace export, offline client sync.

## Recommendations (priority order)
**For Beads drop-in credibility**
1. `bd`-compatible CLI shim (show/search/list/count/history/diff at minimum) over the relay backend.
2. Comments + append-only notes RPCs (schema already exists — expose it).
3. Full dependency vocabulary + cycle detection + `ready --explain`.
4. Lifecycle ops: defer/undefer, supersede, reopen, recoverable delete.
5. Persistent memory (`remember`/`prime`) — could be its own replaceable event kind.
6. Hygiene: stale/orphans/lint/stats/doctor; complete JSONL interchange (deps/labels/comments/memories records).
7. Document/solve multi-arbiter concurrency (last-event-wins vs cell merge).

**For Linear** — a full drop-in is a product-scale effort; pragmatic subset:
1. Project/epic management RPCs + rollups (schema partially exists).
2. Estimates/due dates as first-class operational fields.
3. Webhook/event-stream API beyond `task watch`.
4. Triage/inbox semantics on top of queues.
UI, org model, integrations, analytics remain out of scope for a CLI/relay tool.

## Preventive Measures
- Track parity items as beads issues; keep `docs/task-state-schema.md` in lockstep with serve.go's RPC registry, since schema-vs-exposure drift is the main source of overstated capability claims.

## Implementation status note (2026-08-31)

The Hygiene gap identified above is closed by `nostrig-4r5`. Manifest now ships
native read-only `stale`, `lint`, `orphans`, `doctor`, `stats`, and `preflight`
commands with frozen `nostrig.*.v1` envelopes, stable severity/reason/
remediation vocabularies, and stable exit codes (0 pass/warn, 7 incomplete
evidence, 8 authoritative hygiene failure, 1 internal error). See
`docs/designs/hygiene-contract.md`.

Two related items remain open by design: the `bd` CLI compatibility shim
(`nostrig-4ye`), because Manifest-native output is deliberately not
byte-compatible with `bd`; and relay-history GC/semantic compaction, which is
N/A to a read-only report surface and stays an indexer/storage concern.
