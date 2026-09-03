# Notification and inbox rollout

Status: **item 1 of 4 landed.** Protocol and pure derivation semantics are frozen; discovery/projection, the caller-facing surface, and the worker are not started.

Bead: `nostrig-8pq` (Phase 2, notification/inbox service). This document tracks the rollout across its four sequential work items. It is updated as each item lands; nothing below describes an intention except where a section is explicitly marked as not started.

## Why derivation is the authority

A notification is a conclusion, not a record. Nobody publishes "tell Bob about this" — a rule is applied to an authoritative source event, and the people it concerns fall out of that. Which means the interesting question is not where notifications are stored but *who is allowed to compute them*.

The answer has to be "anybody holding the signed bytes", and not as a nicety. The web client is a relay-only Nostr peer. If the rules lived in a worker, your inbox would be whatever a server decided to tell you, and the Nostr-first claim would be a deployment detail rather than a property of the system. So the contract is: the rule engine in `internal/notification` is pure and is the semantics; a relay-direct client derives its own inbox with no worker involved; the server-side worker exists for recipients who are offline and for push and email adapters, and it runs the same package.

What makes running it twice safe is the idempotency key. Recipient + source event + rule revision + channel is computed identically on both paths, so a notification a client derived for itself and a delivery a worker sent it coalesce into one inbox entry instead of two. A golden corpus in `internal/notification/testdata/v1` is what makes "a TypeScript port means the same thing" checkable rather than asserted.

## Item 1 — protocol and pure derivation semantics (landed)

**Wire contract.** `manifest.notification-delivery.v1`, `manifest.notification-preferences.v1`, and `manifest.inbox-state.v1` are frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §4.8 and §5.5. All three are closed typed payloads decoded strictly, so an untyped or unknown-field payload is a refusal rather than an accepted unknown. The reserved names in `kinds.go` and the reserved `notification-worker` grant role were the only notification artifacts in the tree before this item; both now have semantics.

| Piece | Where |
|---|---|
| Delivery schema, rule/channel/source/subject vocabularies, rule pins, idempotency framing | `internal/protocol/notification.go` |
| Owner-keyed preferences, routes, mutes, schedules, virtual default | `internal/protocol/notification_preferences.go` |
| Sharded inbox buckets, cursors, succession, presentation precedence | `internal/protocol/inbox_state.go` |
| Shared opaque-reference and coordinate validators | `internal/protocol/namespace.go` |
| Typed kind-1900 and kind-30910 dispatch, recipient `p` tag rule | `internal/protocol/validate.go` |
| Typed event builders | `internal/nostr/manifest_v3.go` |
| Pure rule engine, facts, evidence | `internal/notification/{types,canonical,rules,evaluate}.go` |
| Cross-language golden vectors | `internal/notification/testdata/v1/*.json` |

**Settled decisions worth knowing before reading the code.**

- *Mentions are deferred, structurally.* No canonical mention grammar is landed, so nothing inspects comment text — and `CommentFact` has no body field at all, so no rule could inspect one by accident. A body in the facts would only be a temptation to guess at a grammar, and the worker and a browser port would guess differently. A future mention rule is a new rule name under a new evaluator revision.
- *Six rules, closed.* `task-assigned`, `task-comment-created`, `view-task-entered`, `view-task-left`, `project-health-updated`, `grant-changed`. Each is always about one subject type, because a mute cannot silence a subject it cannot name.
- *The rule revision is what keeps the four-field key honest.* One source event can legitimately produce several distinct notifications for one recipient on one channel — two tasks crossing one view boundary, or one channel routed to two opaque targets. `rule_revision` is a digest over every discriminating pin, so those become different keys instead of colliding into one and losing all but the last.
- *View membership is consumed, never recomputed.* The rules read r2y's frozen `manifest.view-membership-delta.v1` evidence and pin its digest. Two implementations of one view question would eventually answer it differently, and the difference would look exactly like a task entering a view.
- *Absent preferences are not disabled preferences.* The virtual default — enabled, one immediate inbox route, nothing subscribed — is a real constructible document whose digest is pinned into the rule revision, so "derived under the default" is checkable rather than a blank field.
- *Incompleteness fails closed and totally.* Unlike a saved-view run there is no `AllowIncomplete`. The output is an interruption somebody acts on, and "we think you may want to know, but we could not check whether you are allowed to see this" is not worth waking anybody for. Unsettled facts produce zero candidates and stable reason codes.
- *Visibility is checked at two instants.* Readable when the source happened, and readable now. The first refuses a notification about something the recipient was never allowed to see; the second refuses one to somebody since removed. Removal stops the next delivery; it cannot unsay one already delivered, and this workstream does not pretend otherwise while task content is plaintext to authorized readers.
- *Deliveries carry no content.* Identifiers and revisions only. Gift wrap protects a delivery in transit, but a relay stores it indefinitely, and a title in a notification is a task title published to every relay that ever saw the wrap. Team-epoch double encryption is deliberately *not* claimed: no general encrypted-content contract exists to layer on.
- *Inbox state is sharded.* One entity per notification plus one cursor per repository. A single mutable blob would make "read on my phone" and "snoozed on my laptop" contend for one replaceable revision, and one of them would be lost rather than merged. A revision may only move the field its action names, so a device that had not seen another device's read mark is refused rather than silently rolling it back.
- *Schedules are frozen but not executed.* `daily` and `weekly` validate fully and produce a stable `schedule-not-supported` omission. Treating them as `immediate` would deliver exactly the interruption their owner asked to have batched.
- *Delivery is at least once.* Nothing here claims exactly once. A recipient will sometimes see one key twice; it must never see two different notifications under one key.

**Rules that hold the design in place.**

- `internal/notification/purity_test.go` fails if the rule engine's import graph reaches an index, a store, a service, SQL, or the network, and separately if the package ever imports a clock, the filesystem, or a source of randomness. An evaluation must stay a pure function of (source event, facts, evaluation instant), or the dedupe key stops meaning anything.
- `internal/notification/vectors_test.go` regenerates the corpus and re-verifies it from disk, then re-runs every stored question with all its set-valued inputs reversed. Two readers who assembled the same facts from two stores must derive the same notifications and the same keys.
- `cmd/bd/notification_exposure_test.go` fails if any inbox, notify, snooze, dismiss, or mute command or flag appears in the bd compatibility shim. Beads has no notification vocabulary; a bd command that appeared to read an inbox would be reading whatever a local database held, under a name that promises otherwise.
- `internal/protocol/notification_test.go` recomputes the documented idempotency framing byte for byte, so a port is held to the exact string rather than to a description of it.

**Deliberately not in item 1.** No discovery filter, projection, store, migration, authorizer, registry method, CLI, worker, or adapter. The reserved `notification-worker` grant role still maps to no service capability, which is correct until item 2 gives it one explicitly.

## Item 2 — discovery, authorization, projection, migration 0015 (not started)

Repository-anchored owner-entity discovery for both 30910 families under a stable filter identity; recipient-`p` discovery for gift wraps; fail-closed authorizer extensions with an explicit `notification-worker` mapping that inherits nothing from worker, dispatcher, operator, or admin; backend-neutral records and transactions; deterministic preference/inbox lineage folds and an immutable delivery dedupe fold; SQLite migration 0015 with rebuild, rollback, and permutation parity.

## Item 3 — registry and CLI (not started)

Owner-signed `notify-prefs get|set` and `inbox list|read|snooze|dismiss` with predecessor CAS and stable versioned JSON/text/errors; relay-direct discovery behaviour; NIP-46 and delegated-device rules; no API-only state and no bd exposure.

## Item 4 — worker, delivery, adapters (not started)

One-shot `manifest notify run` and supervised `manifest notify daemon`; source replay and r2y delta consumption; exact grant checks for the serve identity; NIP-44 plus kind-1059 wrapping; journal/outbox at-least-once retry; the receive and dedupe path; fail-closed adapter interfaces with a reference stdout adapter only; crash/restart and end-to-end dual-derivation parity.

## Deferred to separate beads

Notification and inbox web UI; production Slack, email, and push adapters; triage routing (`nostrig-n75`); digest batching and schedule execution; AI-generated rules; team-epoch encryption of notification content, which waits on a general encrypted-content contract; and any mention grammar.
