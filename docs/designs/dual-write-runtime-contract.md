# Dual-write runtime and cutover contract

Status: Phase 0 runtime contract for `nostrig-yol`.

## Invariant

A successful mutation ACK is the commit proof for one immutable signed bundle:

1. every V3 operation reached the configured ledger-relay quorum in logical order;
2. the exact stored operations were applied to the exact prior local replay basis;
3. the resulting domain projection and replay basis byte-match the prepared plan and were CAS-persisted;
4. the signed projection event reached quorum;
5. every required compatibility projection reached quorum;
6. every configured auxiliary event reached quorum.

Task projections remain a kind-30911 checkpoint followed by a kind-30900 V2
compatibility event. Memory projections are a kind-30910 `memory-snapshot` entity
that depends directly on the operation stage; they have no kind-30900 compatibility
event. A bundle may contain a task checkpoint or a memory entity, never both.

The stage graph admits two projection-free shapes deliberately. Append-only domain
facts, such as project-health and team-security operations, may be an operation-only
bundle because there is no replaceable projection whose publication must follow
them. Caller-signed collaboration entities, such as projects, workflow
configurations, saved views, and grant snapshots, may be a standalone entity
bundle and therefore have no operation dependency. An auxiliary-only bundle
remains valid for opaque deliveries. These exceptions do not weaken dependent
ordering: when operations and a projection share a bundle, the checkpoint or
entity still depends on operation quorum; compatibility still depends on its
checkpoint; and auxiliary events still depend on the entity or compatibility
stage they follow. Checkpoints without operations, compatibility without a
checkpoint, multiple projection slots, and operations mixed with otherwise
unanchored auxiliary slots remain invalid.

Only then is the ACK signed and persisted. Its legacy result is byte-derived from
the durable bundle receipt and retains the existing `event_id`, `revision`, task,
status, assignee, and evidence fields. It adds `operation_id`, `operation_ids`,
`v3_revision`, `compatibility_revision`, and `frontier`. Parsing the acknowledged
kind-30900 event and projecting the acknowledged checkpoint must produce the same
canonical V2 document. Old and V3-aware clients therefore observe equivalent V2
fields after every ACK.

A prepared mutation is stamped at the resolution the protocol carries. Both
destinations of a dual-write hold whole seconds -- the replaceable event's
`created_at` and the V3 scalar registry -- so a legacy document stamped with
sub-second precision could not equal its own projection, and strict shadow
equivalence would refuse every mutation for a difference no field disagreement
explains. Preparation therefore truncates its clock to the second before the
legacy callback runs.

A shadow mismatch names the V2 fields that disagree, and never their values.

Two agreements are the compatibility side of the additive ceremony fields in the
[materializer contract](v3-materializer-contract.md):

- **`started_at`.** Every lifecycle transition into a started category stamps it
  in V3. The compatibility path stamps it on the same transitions -- a status or
  status-reason change, whatever moved it, including an execution attempt that
  blocks or resumes a task -- rather than only on the first, because the two have
  to agree exactly and the V3 effect is unconditional.
- **Artifact order.** Evidence and patch collections are sets. V3 emits them in a
  canonical order of its own, so the shared V2 normalizer orders them
  deterministically too; otherwise two projections of one task differ by the
  sequence their writers happened to append in, which is not a disagreement
  about the task.

## What a coordinator reads as task state

The interchange reader restates a canonical-state annotation on every document
it returns: `nostr.id`, `nostr.pubkey`, and `nostr.kind` describe the event the
document was read from, and `nostrig.source=canonical-task-state` says so. The
annotation overwrites whatever the content carried under those names, including
a NIP-34 root reference.

The annotation is not task state, and V3 does not carry it. `nostr.id` is the
identity of the very event whose content would have to carry it, so no
projection of task state can reproduce it; a coordinator that read it as task
state carried it into V3, republished it as a stale self-reference, destroyed
any NIP-34 root reference the task actually held, and then refused every later
comment -- a comment compiles no scalars, so a V2 field V3 cannot reproduce is a
permanent shadow mismatch. The coordinator therefore reads the document the
canonical event carries: a task linked to a NIP-34 issue keeps that link, and a
task with no link carries no reconciliation metadata at all.

Comments are likewise not task scalars. They are their own operation stream, and
the compatibility projection carries a count and no bodies. A task mutation
compiles no comment operation, so both the count and the bodies a document
arrived with -- an interchange export states each comment twice, once embedded
in its task and once as its own record -- are restated from the V3 comment
stream before the shadow comparison.

## Durable order and recovery

The command journal has exactly nine phases:

```text
received
bundle_prepared
operations_quorum
materialized
checkpoint_quorum
compatibility_quorum
auxiliary_quorum
response_pending
complete
```

The full signed bundle is journaled before the outbox is touched. The outbox
persists an immutable slot manifest and unlocks only one stage at a time;
background draining may retry the enabled stage but cannot unlock its successor.
A restart resumes from the journal phase and the retained slot receipts. Already
quorate slots retain their signed event IDs and are not republished as new events.

Materialization always restores the exact local projection/replay-basis pair and
reapplies the stored operation events with their stored authorization decisions
where the domain uses them. If a crash occurs after state storage but before the
`materialized` journal phase, the next run recognizes the exact expected projection
and does not apply or store it again. The journal's `checkpoint_quorum` phase is the
generic projection-quorum boundary: it means checkpoint quorum for tasks and entity
quorum for memories. Any byte, digest, frontier, conflict, or basis disagreement
records a stable `reconciliation_required` error at `operations_quorum`; projection,
compatibility, auxiliary publication, and ACK are forbidden.

## Recovering commands after a restart

A restart resumes commands from two places, and neither of them is a clock.

Commands already in the journal are resumed from their recorded phase. Commands
that arrived while the service was down are recovered from relay history: stored
gift wraps are re-fetched and replayed, and the journal decides which of them
have already been executed, by the identity of the transport event and of the
command inside it.

The scan is deliberately wider than the resume point. A gift wrap's `created_at`
is randomized into the past by NIP-59, so it is neither an ordering nor a
statement of what has been handled: a command published after the newest wrap a
coordinator saw is routinely stamped hours before it. A resume that filtered on
that value excluded roughly half of all pending commands, and each of those
callers waited out its timeout on a command that was never run. Every `since`
applied to a gift-wrap filter is therefore backed off by the randomization bound,
in both directions of the transport, and the cursor bounds only how much history
is re-scanned.

Two consequences follow and are enforced rather than assumed. The replay
retention window must be at least that bound, because the journal has to
remember everything the scan can re-fetch; a shorter configured retention is
raised to it. And the order recovered commands are replayed in is deterministic
but is not claimed to be the order they were published: the protocol offers no
such order for wrapped commands, and none is needed, because every mutation is
admitted or refused against its own base revision.

Exactly once is about execution, not about answering. A command the journal
already holds is answered again from its recorded response, which is what makes
re-scanning a wider window safe.

The response event is signed and saved before publication. A retry publishes the
same signed response ID and bytes. After `complete`, the retained outbox bundle is
released and `bundle_released` is recorded. A crash between those writes leaves
the completed command in startup recovery until cleanup succeeds. Release and the
cleanup marker are idempotent.

## Additive linked-task groups (Phase 1)

A command may now contain an ordered group of immutable task bundles. The
journal stores every child bundle, fingerprint, progress record, receipt, active
child index, group-completion marker, and per-child cleanup marker before the
first publication. The original singular bundle fields remain compatibility
mirrors of the active child; existing singleton records migrate without changing
their phase.

`task/supersede` is the first grouped mutation. Child 0 publishes and
materializes the replacement task's stable `supersedes` edge to the old task.
Only after all of child 0's stages reach quorum may child 1 set
`old.superseded_by`, transition it to superseded/canceled, and publish the V2
closed projection. A reconciliation stop in either child forbids the response;
there is no compensating removal of an already-quorate edge. Completion and
outbox cleanup are tracked for every child. The existing ACK fields describe the
old task, while additive `linked_tasks` proofs describe both tasks. The
replacement's V2 document and revision do not change because `supersedes` is
V3-only.

## Operator inspection and repair

All state files must be inspected from the same stopped instance or under the
single-active instance guard:

```bash
STATE=/var/lib/manifest-fleet
manifest outbox status \
  --path "$STATE/outbox.json" \
  --journal-path "$STATE/commands.json"
manifest outbox bundles --path "$STATE/outbox.json"
manifest outbox list --path "$STATE/outbox.json"
manifest outbox dlq --path "$STATE/outbox.json"
manifest outbox journal --journal-path "$STATE/commands.json"
```

`list` and `dlq` include each entry's bundle, enabled stage, slot order, and
quorum progress. `bundles` shows retained slot receipts even after fully delivered
entries have left the queue. `journal` defaults to recoverable/incomplete commands;
`--include-complete` includes historical completed records.

Retry either one event or every event in a bundle without changing signed IDs:

```bash
manifest outbox retry --path "$STATE/outbox.json" <event-id>
manifest outbox retry --path "$STATE/outbox.json" <bundle-id>
manifest outbox retry --path "$STATE/outbox.json" # all dead letters
```

Do not manually edit the journal, outbox, or materializer state. A
`reconciliation_required` record needs an audited materializer refresh or rollback
to a known-consistent cold backup; retrying later stages cannot repair it. Manual
`outbox release` is reserved for a verified `complete` journal record whose
required stages all show quorum.

## Rollout stages

The runtime authority is a serve-time mode (`--mode`, or the deprecated
`--dual-write` alias, which maps to `dual-write` and prints a removal notice).
There are four ordered stages -- `legacy`, `shadow`, `dual-write`,
`v3-authoritative` -- and a deployment moves **one** stage per restart, in either
direction. That single-step rule is the rollback matrix: the legal transitions
are exactly `legacy<->shadow<->dual-write<->v3-authoritative`. The three durable
state files (`outbox.json`, `commands.json`, `materializer-state.json`) are the
fields persisted through a mode change; they are preserved verbatim across every
adjacent transition, which is why no adjacent step loses data. `--from-mode`
records the last-served mode and startup fails closed on a non-adjacent jump
(for example `legacy` straight to `v3-authoritative`), forcing the operator
through each observation window in turn.

### 0. Legacy (V2-only)

The default, and the state a deployment starts from before any cutover. No V3
bundle is prepared or published; every mutation follows the pre-dual-write V2
path exactly, and the durable outbox/journal/materializer files are not required.
This is a real stage, not the absence of one: it is the target shadow rolls back
to.

Rollback: none -- it is the base state.

### 1. Shadow mode

Keep V2 authoritative and enable strict preparation/equivalence observation in a
non-publishing canary. For every mutation class compare the callback-produced V2
document, `ProjectV3ToV2` output, and parsed signed compatibility event. Promotion
requires zero mismatches, deterministic re-preparation IDs, current backups, and
a clean operator status.

Rollback: disable the canary (return to `legacy`). V2 state and clients are
unchanged because no V3 bundle was published and no authoritative state was
mutated -- shadow prepares each bundle and asserts equivalence, then stops before
publication and materialization.

### 2. Dual-write

Enable `--dual-write` with durable outbox, command journal, materializer-state
path, frozen protocol/materializer versions, a pinned policy reference for every
served repository, sorted migration capabilities, and strict V2 shadow checking.
V2 remains the client compatibility authority, but every successful ACK now
proves the complete V3/V2 bundle.

Rollback before any operation quorum: stop the service, restore the three durable
files from one consistent backup, disable dual-write, and resume V2.

Rollback after an operation has reached quorum: **never erase or contradict the
published V3 operation**. Stop writers, let or manually recover the same immutable
bundle through V2 publication, then disable new dual-write preparation only after
all journals are `complete` and bundles released. If completion is impossible,
freeze writes and reconcile; do not acknowledge the mutation from V2 alone.

### 3. V3-authoritative

Promote only after the full dual-write observation window has no shadow mismatch,
reconciliation stop, unexplained DLQ entry, unreleased completed bundle, or V2
projection discrepancy. V3 checkpoints/materializer state become the read and
write authority; kind-30900 remains a compatibility projection published before
ACK for old clients.

A mutation whose task exists in V2 but has no V3 checkpoint is refused fail-closed
with a typed `V3AuthorityFallbackError` rather than prepared against its V2 base:
the mode never reads or rewrites V2 authoritative state on the write path.
Read-only task queries are, for now, deliberately exempt and still read the V2
ledger, because no V3-checkpoint-backed query index exists yet. That exemption is
the read half of the cutover, tracked as nostrig-ygif, and is one reason
old-client support and the V2 read path stay wired until its retirement criteria
are met.

Rollback is a controlled cutback to the last verified V3 checkpoint and exact
replay basis, followed by replay of all accepted operations and regeneration of
the V2 projection. A V2-only rollback is forbidden because it would discard
quorate V3 history. Keep old-client support enabled until its published retirement
criteria are separately met.

## Cutover checklist

1. Stop the active writer and take one cold, checksummed backup containing
   `outbox.json`, `commands.json`, and `materializer-state.json`.
2. Verify `manifest outbox status` reports no recoverable commands, DLQ entries,
   retained bundles, or workflow errors.
3. Verify every served repository has a pinned policy coordinate/event ID and the
   configured protocol/materializer versions match the stored checkpoints.
4. Run a reversible canary for create, multi-field update, claim, assign, close,
   delete, queue enqueue, and queue dequeue; refetch with an old client and compare
   every V2 field to the ACK task and compatibility event.
5. Observe restart recovery once at each deployment environment before promotion.
6. Record the image digest, state backup digest, last V2 revision, V3 checkpoint,
   frontier, policy event ID, operator, and time in the deployment log.
