# Notification and inbox rollout

Status: **items 1–3 of 4 landed.** Protocol, pure derivation, discovery, authorization, projections, and the owner-facing registry and CLI are in the tree; the worker is not started.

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

## Item 2 — discovery, authorization, projection, migration 0015 (landed)

| Piece | Where |
|---|---|
| Preference, inbox, delivery, and item records with canonicalizers and digests | `internal/indexstore/notification.go` |
| Read/write transaction surface | `internal/indexstore/store.go` |
| Migration 0015 and the SQLite implementation | `internal/indexstore/sqlite/{migrations/0015_notifications.sql,notification.go}` |
| Backend-neutral conformance | `internal/indexstore/storetest/notification.go` |
| Owner-keyed folds, delivery coalescing, private ingest door | `internal/indexer/notification.go` |
| Effective preferences and inbox assembly | `internal/indexer/notification_resolve.go` |
| Discovery: notification-state round and the gift-wrap query | `internal/indexer/filter.go` |
| Fail-closed authorizer seams | `internal/indexer/{interfaces,authorization}.go` |
| Owner-only and worker-grant decisions | `internal/coordination/notification.go` |
| Rebuild from retained inputs | `internal/indexer/rebuild.go` |

**Settled decisions worth knowing before reading the code.**

- *A delivery has exactly one door, and it is not the public one.* `Ingest` refuses a plaintext `notification/deliver` outright with `notification_delivery_not_private`; only `IngestPrivateNotificationDelivery` — called after the recipient unseals a wrap — may admit one. A published delivery is not an early notification, it is a recipient, a rule, and a repository handed to every relay that stores it.
- *The recipient's gift-wrap query names nothing but the recipient.* Kind 1059 and one `p` tag. A repository tag would say which project they work on; a topic or operation tag would say notifications are what they are fetching. It gets its own relay-stream identity because every other query in the system is repository-scoped and this one cannot be.
- *Notification state is a separate discovery round.* A `FilterSet`'s digest is its cursor and coverage identity, so adding topics to the landed repository-anchored set would discard the resumption evidence of everything already fetched through it and strand its coverage row as a permanently open incompleteness. Both digests are asserted stable across team discovery.
- *The item is keyed by the idempotency key and nothing else.* Two workers delivering one notification, or one wrap arriving twice, produce one entry with sorted provenance rather than two entries. A delivery that reuses a key for a *different* notification is quarantined as `notification_idempotency_conflict`; it never overwrites what the recipient was already told, because somebody who saw the first one has no way to learn it changed.
- *Nothing about inbox state is merged.* Two devices that acted without seeing each other produce two revisions; exactly one is what a relay would keep, and the loser is retained and marked so the losing device can see it lost and retry. A revision may only move the field its action names, so a phone that had not seen a laptop's read mark is refused rather than quietly rolling it back.
- *The wrap ID is a local note, not an identity.* A gift wrap is not durable evidence this index replays from, so it is kept on the delivery revision for in-generation provenance and deliberately excluded from every digest. Otherwise a rebuild would report a difference that says nothing about what the recipient was told.
- *The worker grant inherits from nothing.* `notification-worker` is required explicitly: admin, operator, dispatcher, and the ordinary worker role are all broader authorities in some other sense and none of them is a notification worker. The repository owner is not a fallback either. The identity check is also stricter than the shared resolver's, which treats an unconstrained chain as compatible with any asserted identity — right for a request that merely mentions a worker, wrong for the accountability record printed on every delivery. Empty never matches.
- *An inbox requires an explicit evaluation instant.* Snooze expiry is a function of it, so defaulting it to "now" would answer the same inbox two ways in one second and leave no evidence of which was returned.

**Contract correction made here.** Item 1 required a successor to preserve fields its action does not name *and* required `read_at` to equal the outer `created_at`. Those are jointly unsatisfiable: a snooze must carry the earlier read mark. The instant rule now binds only the field the action sets; preserved timestamps are held to the weaker rule that they cannot be in the future. §5.5 of the protocol contract records this.

**Deliberately not in item 2.** No worker source feed, replay cursor, pending-derivation retry, or adapter outbox: those are the worker's runtime and land with it, rather than as schema nothing writes. No NIP-59 wrapper or receiver — the receiver is stateless, so it belongs with the worker that uses it; `IngestPrivateNotificationDelivery` takes an already-unsealed rumor and is tested at that boundary. No client-derived item merge: it coalesces into the same row by the same key, but recording one needs a derivation path to record from.

## Item 3 — registry and CLI (landed)

| Piece | Where |
|---|---|
| Resources, mutations, handlers, method descriptors | `internal/taskfabric/methods.go` |
| Signed-entity repository and method-scope authorization | `internal/taskfabric/authz.go` |
| Owner-signed CAS preparers and state repositories | `internal/taskfabric/notification_state_mutation.go` |
| Preference and inbox read handlers | `internal/taskfabric/notification_query.go` |
| Handler dependencies, dispatch, durable branch, wiring | `internal/taskfabric/{serve,dualwrite,relay}.go` |
| `manifest inbox list/read/snooze/dismiss` | `cmd/manifest/inbox_cli.go` |
| `manifest notify-prefs get/set/validate` | `cmd/manifest/notification_preferences_cli.go` |
| bd boundary | `cmd/bd/{contract,notification_exposure}_test.go` |

**Settled decisions worth knowing before reading the code.**

- *CAS is on the predecessor pointer, not the signer.* One principal writes from several devices, each with its own delegated key. Requiring the successor's signer to equal the current revision's author — which is what the view-intent preparer does — would make multi-device use impossible. Authorization has already proved the signer resolves to the owner's root; what CAS adds is that the caller was looking at the revision they claim to replace.
- *The entity is whole state, so a successor restates what it is not changing.* A snooze that omitted the read mark would clear it, and the service refuses rather than preserving it, because preserving it would mean publishing bytes nobody signed. The CLI carries `--keep-read-at` and `--keep-snoozed-until` for exactly this, and a preserved instant is the one that was actually signed, not this revision's.
- *Absent preferences render as the virtual default.* Reporting "not found" would read as "no notifications", which is the opposite of what the default means. The rendered default carries its digest, so "derived under the default" stays checkable.
- *An inbox is one person's own.* Another owner is refused before any record is read — even the row count would disclose something — and that holds for reading an exact revision by ID too.
- *A read refuses rather than reporting an empty inbox* when nothing is indexed, and refuses a qualified answer unless the caller accepted one. A short inbox and a complete one look identical to a reader.
- *Cursors are exclusive and validated.* The wire form is the frozen five-component tuple; a malformed one is refused rather than ignored, because silently starting from the beginning would re-deliver a prefix of somebody's inbox.
- *Text rows carry identifiers and instants only.* A notification's subject lives in the signed delivery and a route's target is an opaque adapter reference; neither belongs in a shell history.

**Contract correction made here.** Item 2's owner-keyed folds applied the root-author identity rule to *every* revision, so a successor signed by a second delegated device was marked an identity conflict — which contradicts this item's acceptance criterion. The rule now applies to roots only, where it belongs: two roots are two principals claiming one address, but a successor is judged by the revision it names.

**Deliberately not in item 3.** `notification/deliver` is not registered. The registry rule is that a name without a handler is forbidden, and a real delivery preparer needs the signer, the NIP-59 wrapper, and the worker that submits it — all of which land together in item 4. `inbox/advance` *is* registered with a handler, because a grant has to be able to scope it and the index authorizes against exactly that name, but it has no CLI command: a person marks notifications read, they do not move a cursor by hand.

**Schema note.** The plan named three CLI result schemas. Two are CLI mutation envelopes — `manifest.notification-preferences-command-result.v1` and `manifest.inbox-command-result.v1`. The third is a read, and reads pass the service envelope through exactly as `view list` does, so it is named for the method that produces it: `manifest.inbox-list.v1`, alongside `manifest.notify-prefs-get.v1`.

## Item 4 — worker, delivery, adapters (not started)

One-shot `manifest notify run` and supervised `manifest notify daemon`; source replay and r2y delta consumption; exact grant checks for the serve identity; NIP-44 plus kind-1059 wrapping; journal/outbox at-least-once retry; the receive and dedupe path; fail-closed adapter interfaces with a reference stdout adapter only; crash/restart and end-to-end dual-derivation parity.

## Deferred to separate beads

Notification and inbox web UI; production Slack, email, and push adapters; triage routing (`nostrig-n75`); digest batching and schedule execution; AI-generated rules; team-epoch encryption of notification content, which waits on a general encrypted-content contract; and any mention grammar.
