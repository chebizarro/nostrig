# Notification and inbox rollout

Status: **complete.** All four work items landed; `nostrig-8pq` is done.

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
- *Rules are closed per evaluator revision.* V1 retains its original six event rules byte-for-byte. V2 adds only `intake-sla-response-breached` and `intake-sla-resolution-breached`, both sourced by a versioned intake SLA timer and about the full intake coordinate.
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

## Item 4 — worker, delivery, adapters (landed)

| Piece | Where |
|---|---|
| NIP-59 wrap and receive boundary | `internal/nostr/notification_delivery.go` |
| Worker source feed on the applied path | `internal/indexer/notification_source.go` |
| Worker operational tables | `internal/indexstore/sqlite/migrations/0016_notification_worker.sql` |
| Fact builder, read authority, exact source-cut folds | `internal/notificationworker/facts.go` |
| Replay algorithm and two-watermark cursor | `internal/notificationworker/worker.go` |
| Sign, wrap, publish, receive | `internal/notificationworker/submit.go` |
| Adapter contract, reference adapter, secure webhook egress, and Slack rendering | `internal/notificationworker/{adapter,webhook,slack}.go` |
| Registered `notification/deliver` | `internal/taskfabric/notification_delivery_mutation.go` |
| Local derivation and merge | `internal/indexer/notification_resolve.go` |
| `manifest notify run\|daemon`, `manifest inbox derive` | `cmd/manifest/notify_cli.go` |
| End-to-end acceptance | `internal/notificationworker/acceptance_test.go` |

**Settled decisions worth knowing before reading the code.**

- *The rumor is unsigned.* NIP-59 puts the sender's signature on the seal, which unwrapping verifies. A signed rumor would be publishable on its own, which is exactly what this domain must not produce, so the wrapper refuses to seal a rumor whose author is not the configured signer and the ingest path checks the ID rather than a signature that cannot exist.
- *The cursor has two watermarks.* Arrival order finds work; semantic order derives it. A source with a high arrival sequence and a low semantic tuple is evidence that arrived late, and it lowers a dirty watermark so the interval it lands in is derived again. A forward-only cursor would skip it silently for ever.
- *The cursor never advances past work it did not settle.* Incomplete evidence becomes a pending row carrying the evaluator's own reason codes, and the run stops there. Skipping would turn a retryable gap into a notification nobody will ever send.
- *Adapters are told that something happened, never what.* The payload is an idempotency key, a rule name, and eight-character prefixes. A title in a push payload would be private repository content living in somebody else's logs.
- *Adapter failure cannot reach canonical delivery.* A job is staged only after the wrap is durable, retried on a bounded budget from one second to fifteen minutes, and dead-lettered independently. Nostr publication's retry is unbounded because the delivery is the promise; an adapter's is bounded because it is a courtesy.
- *The notification-worker role inherits from nothing.* It maps onto its own service role, exactly one descriptor lists it, and the repository owner is not a fallback. Admin, operator, and the ordinary worker role are broader authorities in every other sense and none of them is a notification worker.

**Contract correction made here.** Item 1 put `visibility_revision` inside the digested rule pins. That made it part of the idempotency key — and it is the one input two honest derivers can legitimately differ on, because a relay-direct client decides its own readability from the events it holds while a worker decides everyone's from projected grants. Two correct derivations of one notification would therefore have produced two keys and two inbox entries, which is precisely the failure the key exists to prevent. It now travels in the derivation evidence, where a difference is visible without being an identity. §4.8 records this.

## Stated derivation boundary

The worker derives all six frozen rules. Every applied task operation and comment append is a source because either can move a subscribed view; applied project-health appends and security grant/revoke operations supply the other two source families. `TestNotificationSourceFamiliesAreDeclaredOnce` holds the indexer's four declared families and the worker's fact builders together.

The worker does not implement a second task, grant, intent, or saved-view semantics. It reconstructs the strict-before and inclusive-after states at the source event's `(created_at,event_id)` cut with the task materializer and team-policy reducer, folds retained view-intent revisions at that same cut, resolves the exact saved-view revision the subscription pinned, and hands both standard fact snapshots to `savedview.EvaluateMembershipDelta`. Project-health facts likewise resolve the exact retained project revision named by the append. A late-arriving older event lowers the worker's dirty watermark, so retry deliberately re-evaluates old cuts from the enlarged retained history rather than freezing an arrival-order accident.

An active subscription whose pinned view or either cut cannot be reconstructed blocks the source and leaves it pending. Treating missing evidence as an empty delta would permanently lose a notification while claiming the source was settled.

**SLA-breach notifications now use a separate V2 timer lane.** `manifest.notification-timer-source.v1` gives response and resolution deadlines deterministic `timer_id` values for scheduler storage while keeping `source_event_id` equal to the real retained intake-request event. The timer digest is never placed in an event-ID field. The worker reconciles n75's current admitted intake projections into a worker-owned SQLite sidecar, schedules the strict first second after each deadline, leases due rows, and freezes the complete candidate set before publication. Unsettled SLA evidence remains blocked and retryable. Event-source cursor semantics and every V1 rule revision/key remain unchanged.

### Webhook adapter security surface (`nostrig-i0z`)

A webhook route's signed `target_ref` remains an opaque local lookup key. Operator-owned `WebhookAdapterConfig` maps it to an endpoint and secret, and every endpoint's exact HTTPS origin must also appear in the explicit allowlist. There are no wildcard origins, dynamic URLs, implicit environment proxies, HTTP endpoints, userinfo, fragments, local/reserved hostnames, or weak HMAC secrets. Endpoint paths and queries are permitted for provider compatibility but are treated as secret operational configuration and never appear in adapter errors.

Each attempt resolves DNS again and rejects the whole result if it is empty or contains any private, loopback, link-local, carrier-grade NAT, documentation, benchmarking, multicast, reserved, or otherwise non-public address. The per-attempt transport dials only the already-approved IPs while preserving the configured hostname for HTTP Host and TLS SNI/certificate verification. It uses TLS 1.2 or later, disables proxies, keep-alive reuse, and decompression, bounds headers and time, and refuses every redirect without contacting its `Location`.

The external body is still only the redacted `AdapterMessage`; `target_ref`, endpoint, repository coordinate, full recipient/source keys, and secret are absent. Requests carry `X-Manifest-Webhook-Idempotency-Key`, `X-Manifest-Webhook-Timestamp`, and `X-Manifest-Webhook-Signature`. The signature is lowercase HMAC-SHA256 rendered as `v1=<hex>` over the exact bytes `manifest-notification-webhook-v1\n<unix-seconds>\n<body>`. Receivers should check it with constant-time comparison, enforce their chosen timestamp-skew window, and deduplicate by idempotency key because delivery remains at least once.

Any 2xx response succeeds. HTTP 408, 425, 429, 5xx, DNS failure, timeout, and ordinary connection failure reuse the existing bounded retry/backoff stream. Redirects, TLS verification failures, non-retryable 3xx/4xx, malformed configuration, and policy-rejected addresses dead-letter immediately. Response bodies and unsafe network/TLS detail never reach errors or the DLQ.

Slack incoming-webhook delivery (`nostrig-pkr`) reuses this transport unchanged. Signed `slack` routes still contain only an opaque `target_ref`; the incoming-webhook URL remains in the local target mapping. Slack's Block Kit-style body renders exactly the same `AdapterMessage` facts and adds no title or source content. OAuth, bots, and socket delivery remain deferred.

## Operating a worker

```
manifest notify run \
  --repo-addr <repository> --index-db <path> \
  --worker-identity <identity> \
  --policy <policy-coordinate> --policy-event-id <revision>
```

- The worker identity must equal the identity the signed `notification-worker` grant binds. It is required rather than defaulted: it is the accountability record printed on every delivery, and a default would produce deliveries nobody authorized under a name nobody chose.
- `--dry-run` reports where the cursor would resume from and whether that is a rewind, without deriving or publishing. Run it first against a backlog.
- `manifest notify daemon` repeats the same bounded pass on an interval. Cancellation stops admitting new sources; the pass in flight is already durable and the cursor only advanced through settled work, so a restart resumes exactly where it stopped.
- A generation swap resets the cursor with it. The worker re-derives, and every re-derived notification carries the same idempotency key, so it coalesces into the item already there rather than arriving twice.

## Deriving your own inbox

```
manifest inbox derive --repo-addr <repository> --index-db <path> \
  --policy <coordinate> --policy-event-id <revision> [--record]
```

This runs the same pure evaluator the worker runs, over the signed facts the workspace already holds, with no worker and no service. `--record` stores what it found; a worker's later delivery for the same source, rule, and channel merges into that row rather than becoming a second entry.

## Privacy, rollback, and limits

- **Rollback:** migrations 0015 and 0016 have no down migration. An older binary must restore a pre-0015 backup or rebuild a fresh index. Wire events stay safe: an older query plan asks for neither the new entity topics nor gift wraps.
- **Private teams:** preference documents are public to everyone who can read the entity. Task and project subscriptions for a private team therefore cannot be admitted until encrypted entity state exists. This limits private-team preferences rather than leaking them.
- **Removed members:** removal stops the next delivery and cannot unsay one already made. Both instants are checked — readable when the source was signed, and readable now.
- **Duplicates:** wraps repeat, workers retry, generations reset. All of it coalesces by idempotency key, and none of it is an error.

## Deferred to separate beads

- **SLA-breach notifications** — landed by `nostrig-2ms` as evaluator V2 plus a durable worker-owned timer sidecar; the timer identity never substitutes for the retained intake event ID.
- Notification and inbox web UI.
- Production email and push adapters. Slack incoming-webhook delivery landed in `nostrig-pkr` over the secure webhook adapter from `nostrig-i0z`; OAuth/bot flows and public application packaging remain separate integration work.
- Triage routing (`nostrig-n75`).
- Digest batching and daily/weekly schedule execution. The vocabulary is frozen and validated; nothing executes it, and a batched route reports a stable `schedule-not-supported` omission rather than delivering immediately.
- Team-epoch encryption of notification content, which waits on a general encrypted-content contract.
- Canonical mention parsing, and AI-generated rules.
