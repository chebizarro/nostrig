# Notification worker daemon (nostrig-qgoh)

**Status.** Design only. Nothing in this memo is implemented; no bead state was
touched while writing it.

## Context and scope

`internal/notificationworker` is a complete derivation engine with no host. The
`Worker`, the `SigningSubmitter`, the NIP-59 wrapper, the fact repository, the
timer lanes and the delivery adapters all exist and are exercised end to end in
`internal/notificationworker/acceptance_test.go` — but the only production entry
point, `manifest notify run`, refuses every non-dry-run:

> `cmd/manifest/notify_cli.go:163` — "publishing notification deliveries
> requires a configured worker signer and relay publisher; run with --dry-run to
> inspect the cursor"

f4rk's premise correction is confirmed by reading: the wiring in
`acceptance_test.go:270-296` is the *only* place a `Worker` is constructed with a
submitter. There is no first-party read-side host. Sealed notification
preferences (2pgy) are live on the write side
(`cmd/manifest/notification_preferences_cli.go:124-134`) and
`IndexFactRepository.CoordinatorSecret` (`facts.go:98`) is the seam that opens
them — nothing populates it anywhere outside `sealed_preferences_test.go`.

This memo designs the daemon that fills that gap, and reports three premise
reversals that change the shape of the bead's own scope items.

Cross-references: `docs/designs/notification-preference-subscription-privacy.md`
(sealing model), `docs/designs/notifications-inbox-rollout.md` (item 4 is the
engine this daemon hosts), `docs/designs/epoch-key-custody.md` (the custody
precedent the coordinator secret should follow, not the env-var one).

---

## Surprises (read this first)

### S1. The "coordinator" is the coordination *epoch authority*, not a dedicated notification key

kqy3's `--coordinator` verification resolves the pin like this:

```go
// internal/cliapp/notification_subscriptions.go:197
pinned, err := policy.Coordination.EpochAuthority()
if coordinator != pinned { ...mismatch... }
```

and `EpochAuthority()` (`internal/protocol/repository_policy.go:65`) returns the
single entry of `Coordination.Authorities` — the same key that authorizes role
grant snapshots, security grants, security revocations and team key rotations
(`internal/coordination/team_policy.go:75-96`). Owners therefore seal their
mutes, task subscriptions and project follows *to the repository's coordination
root key*.

The consequence for this bead is severe: `coordinator_secret_ref` as literally
specified would place the coordination epoch authority's private key in the
environment of a long-running notification daemon. A compromise of the least
privileged host in the system would yield the key that can grant itself admin,
revoke anyone, and rotate team keys. **The daemon must not hold that key.**

Three ways out, in preference order:

- **(A) Separate the notification coordinator from the epoch authority
  (recommended).** Add an explicit, optional `notification_coordinator` pubkey to
  the repository policy's notification section and change
  `ValidateNotificationPrefsCoordinator` to prefer it, falling back to
  `EpochAuthority()` only for policies that predate the field. Owners then seal to
  a key whose only capability is reading preference interests. This is a protocol
  change and needs its own bead; it is the only option that makes the daemon's
  secret a *low-value* secret.
- **(B) Never give the daemon the raw key: unseal through a remote signer.** The
  write side already has this shape — `SealNotificationInterestsWithEncrypter`
  (`internal/nostr/notification_preferences_seal.go:58`) takes a
  `NotificationInterestEncrypter` interface, so a NIP-46 bunker can seal without
  exposing a secret. The read side has no counterpart: `OpenNotificationInterests`
  (`:113`) takes a concrete `gonostr.SecretKey`, and `facts.go:98` holds a
  `*gonostr.SecretKey`. Adding `OpenNotificationInterestsWithDecrypter` and
  widening the `CoordinatorSecret` seam to an interface lets the daemon hold a
  bunker session instead of bytes.
- **(C) Ship as specified, refuse in production.** Accept a raw
  `env:MANIFEST_COORDINATOR_SECRET` only when `MANIFEST_ENV != production`, and
  refuse to boot with a raw coordinator secret in production, exactly as
  `cliapp.ResolveSigner` refuses a raw `--private-key`
  (`internal/cliapp/signer.go:48-50`). This is the honest interim: sealed-prefs
  workers are dev/staging-only until (A) or (B) lands.

Recommendation: implement (C) as the boot policy now, file (B) as the
capability that makes production sealed reads possible, and file (A) as the
protocol correction that makes it safe rather than merely possible.

### S1b. Remote coordinator decrypter wire protocol (production read path) — SUPERSEDED

**Superseded by NIP-46 (nostrig-2zvj).** The `http(s)://` `POST /decrypt`
protocol described below was removed because it had **no client
authentication**: anyone who could reach the URL could decrypt every sealed
preference (correction memo S5). The replacement is the `bunker://` NIP-46
transport (`BunkerCoordinatorDecrypter`, nostrig-bsyh / correction memo §2.1):
every request is signed by a stable client key, the bunker enforces per-client
method policy, and boot requires the bunker's `get_public_key` to equal the
policy-pinned coordinator. A capability value resolving to `http(s)://` is now a
fail-closed configuration error. The historical wire contract is retained below
for archaeology only.

Option (B) was partially landed as `RemoteCoordinatorDecrypter`
(`internal/nostr/notification_preferences_decrypter.go`). When
`notification_coordinator_capability_ref` is an absolute `https://` (or `http://`
for local development) URL rather than `env:MANIFEST_*`, the daemon dispatches to
the remote implementation instead of refusing in production. The remote service
is operator-owned and holds the coordinator's secret; the worker holds only the
transport URL and the policy-pinned coordinator pubkey.

**Binding.** The daemon resolves the policy-pinned coordinator pubkey via
`cliapp.PinnedNotificationPrefsCoordinator` (reads the exact policy revision
named by `notification_policy_pin` and returns its `Coordination.EpochAuthority()`),
then constructs `RemoteCoordinatorDecrypter{TransportURL, PolicyBoundCoordinatorPubkey}`.
`CoordinatorPubkey()` returns the pinned pubkey, which the existing boot check
verifies against the policy pin — the split-key check: the worker holds no secret
and cannot be convinced to open ciphertext addressed to any key but the pinned one.

**Request.** `POST <transportURL>/decrypt` with a JSON body:

```json
{
  "ciphertext": "<NIP-44 ciphertext>",
  "sender_pubkey": "<64-lowercase-hex owner sending pubkey>"
}
```

`Content-Type: application/json`. The request honours the caller's context, so a
cancelled pass cancels the HTTP request. The client timeout is 15 seconds.

**Success.** `200 OK` with:

```json
{ "plaintext": "<unpadded plaintext interest document>" }
```

Empty plaintext is an error. The transport is responsible for deriving the
owner/coordinator NIP-44 conversation key from `sender_pubkey` and its held
secret and for returning the decrypted, unpadded plaintext.

**Failure.** Any non-`200` status is refused. If the body carries a JSON
`{"error": "..."}` envelope, the message is included verbatim (normalized).
Network failure and context timeouts are returned as wrapped errors matching
the local decrypter's error shape, so callers cannot distinguish a remote
refusal from a local key error.

### S2. `coordinator_secret_ref: env:MANIFEST_*` contradicts the 3n7j precedent it cites

The bead models the new field on `signer_ref`. But `signer_ref` is a reference to
a *signer endpoint* — in production it must be a bunker URL, and 3n7j's rule is
that raw key material is forbidden when `MANIFEST_ENV=production`
(`internal/cliapp/signer.go:43-50`, `internal/workspace/config.go:28`). A
`coordinator_secret_ref` naming an env var whose value is 64 hex characters is
not the same kind of thing as `signer_ref`; it is the thing `signer_ref` exists to
avoid. The `env:MANIFEST_*` *reference indirection* is worth keeping (it keeps
secrets out of the workspace file and out of `ps`), but it is a hygiene measure,
not the security property the bead attributes to it.

### S3. Restart-safe cursor state already exists and is not a file

Item 5 asks for `cursor_state_path`. There is nothing to add: the cursor lives in
the SQLite index as `NotificationWorkerCursor`, is read and written under CAS
(`worker.go:139-197`, `IndexSourceFeed.SaveCursor` at `worker.go:363`), carries two
watermarks (`InspectedSequence` for arrivals, `Evaluated` for semantic position,
plus a `Dirty` rewind point), is keyed by `(repository, generation,
worker_identity)`, and is persisted by migration `0016_notification_worker.sql`.
Restart safety is already a property of the engine: the cursor advances only
through work the pass settled (`worker.go:180-188`), and a generation swap resets
it safely because re-derived notifications carry the same idempotency key. **The
daemon must not introduce a second cursor.** A separate state file would be a
second answer to a settled question and would drift from the index it describes.

### S4. There is no production `ReadAuthority` or `RootResolver`

`facts.go` ships exactly one non-test `ReadAuthority` —
`OwnPrincipalReadAuthority` (`facts.go:640`), which answers only for the calling
principal and is explicitly the relay-direct client's authority — and exactly one
`RootResolver`, `SelfRootResolver` (`facts.go:109`), which treats every signing
key as its own root. Everything grant-backed in the acceptance tests
(`everyoneReadsAuthority`, `removedMemberAuthority`) is a fake. Item 1's
"policy/grant-backed ReadAuthority" is therefore **new code**, not composition:
it must project team grants and security revocations out of the index and answer
both `AtSource` and `Current` visibility with a revision. Sizing the bead as
"wire up what exists" would under-estimate it by the largest single piece.

### S5. Item 6's "return path" belongs to the recipient, not the worker

The worker publishes gift wraps; it never receives them. The `Receiver`
(`submit.go:117`) is the *recipient workspace's* half — in the acceptance test it
is constructed with the recipient's key (`acceptance_test.go:316-326`). A
subscription loop inside the worker daemon for its own deliveries would decrypt
nothing (the wraps are addressed to recipients) and index nothing it does not
already know. See "Ack path" below for what item 6 should actually be.

---

## What exists, and what the daemon must add

| Piece | State | File |
| --- | --- | --- |
| Pass lifecycle, two-watermark cursor, pending derivations | done | `worker.go:108` |
| Timer lane (`RunDueTimers`) | done | `timer_scheduler.go:54` |
| Sign / wrap / publish one candidate | done | `submit.go:59` |
| Fact building, sealed-prefs open seam | done, seam unpopulated | `facts.go:88-98`, `:525` |
| Adapter contract, registry, bounded retry, drain | done | `adapter.go:174` |
| Webhook / Slack egress | done | `webhook.go`, `slack.go` |
| `WrapPublisher` implementation over relays | **missing** | — |
| Grant-backed `ReadAuthority` / `RootResolver` | **missing** (S4) | — |
| Coordinator secret resolution + fail-closed boot | **missing** | — |
| Policy pin fetch + self-pin verification | **missing** (kqy3 has the CLI half) | — |
| Adapter-job drain loop (needs `ListNotificationAdapterJobs`) | **missing host** | `indexstore/store.go:228` |
| Daemon host process | **missing** | — |

The daemon is therefore ~30% wiring and ~70% two new components: the read
authority and the durable relay publisher.

### The publisher

`WrapPublisher.PublishGiftWrap(ctx, *gonostr.Event) error` (`submit.go:23`) has no
implementation outside `capturingPublisher` in tests. `internal/nostr/outbox.go`
is the durable spool, but it is bundle- and mutation-shaped
(`SignedPublicationBundle`, `PublicationStage`, quorum receipts). A gift wrap is a
single independent event with no bundle siblings and no staged ordering, so the
adapter is:

```
outboxWrapPublisher{Store *nostr.OutboxStore, Relays []string}
  PublishGiftWrap = enqueue a single-slot bundle, return once durable
```

The contract that matters is that `PublishGiftWrap` returns after the wrap is
*durable*, not after a relay has acked it. `SubmitNotificationDelivery` treats a
publisher error as a pass failure and the cursor stops
(`worker.go:167-176`); if publication were synchronous-to-relay, one slow relay
would stall derivation for everyone. Retry to relays is the outbox's job and is
deliberately unbounded — `adapter.go:154` states the asymmetry: adapter attempts
are bounded, canonical publication is not.

Gift wraps in the spool at rest are acceptable: the wrap is NIP-59 encrypted and
carries a single `p` tag and nothing else (asserted at
`acceptance_test.go:306-311`). The spool leaks *that a recipient was notified*
and when, to anyone who can read the daemon's state directory — worth a line in
the operator docs, not a blocker.

---

## Configuration schema

Extend `workspace.Config` (`internal/workspace/config.go:36`) and
`workspace.Resolved` following the existing precedence rule — flag, then
environment, then workspace file, then default (`resolve.go:136-157`) — with
strict `env:MANIFEST_*` validation reusing `signerReferencePattern`
(`config.go:28`).

```jsonc
{
  "schema": "manifest.workspace.v1",
  // existing
  "repository_addr": "30617:<owner>:repo",
  "relays": ["wss://relay.example"],
  "signer_ref": "env:MANIFEST_SIGNER_BUNKER_URL",
  "index_path": ".manifest/index.db",

  // new, notification worker only
  "notification_worker": {
    "worker_identity": "fleet-notify-1",
    "worker_signer_ref": "env:MANIFEST_NOTIFICATION_WORKER_SIGNER",
    "grant_event_id": "<64-hex>",
    "policy": "30618:<owner>:policy/<repo>/current",
    "policy_event_id": "<64-hex>",
    "coordinator_secret_ref": "env:MANIFEST_COORDINATOR_SECRET",
    "publish_relays": ["wss://relay.example"],
    "interval": "15s",
    "timer_interval": "60s",
    "adapter_interval": "30s",
    "max_events": 512,
    "shutdown_timeout": "30s"
  }
}
```

Decisions behind that shape:

- **`worker_signer_ref` is a separate field, not a reuse of `signer_ref`.** The
  workspace signer is a person; the worker signer is the accountable identity a
  grant binds and that every delivery prints (`submit.go:62-66`,
  `notifications-inbox-rollout.md` item 2 note on the `notification-worker`
  role). Reusing one reference would mean a worker signs as its operator, which
  the grant model explicitly refuses. It resolves through the same
  `cliapp.ResolveSigner` path, so production still means a bunker.
- **`publish_relays` is separate from `workspace.Relays`, defaulting to it.** A
  deployment that publishes deliveries to a private inbox relay while reading
  repository state from public relays is ordinary; collapsing them would make it
  unexpressible. Default-to-`relays` keeps the common case silent.
- **Policy pinning is explicit and immutable for the process lifetime.** Both
  `policy` and `policy_event_id` are required — `runNotifyPass` already enforces
  this for the one-shot command (`notify_cli.go:126-128`), and the daemon holds
  the same pin for every pass so a policy that changes mid-run cannot make two
  passes mean different things. Re-pinning is a restart (see Rotation).
- **No `cursor_state_path`.** See S3.
- **Interval separation.** The three lanes (event sources, due timers, adapter
  jobs) have unrelated natural periods and unrelated failure modes; one interval
  would couple a slow webhook to derivation latency.

### Boot-time secret resolution, fail-closed

Every step below is a refusal, not a warning. A notification worker that starts
degraded is worse than one that does not start: it reports success while
silently notifying nobody, which is precisely the failure `worker.go:128-134`
already refuses for a missing generation.

1. Resolve `worker_signer_ref` → signer. Absent, or raw key material under
   `MANIFEST_ENV=production` → refuse (`signer.go:43-50` semantics).
2. Resolve `coordinator_secret_ref` **once**, at boot, before any pass. Refuse
   on: reference not matching `env:MANIFEST_[A-Z0-9_]+`; env var unset or empty;
   value not 64 lowercase hex; value not a valid secret key. Under
   `MANIFEST_ENV=production`, refuse a raw secret outright (S1 option C).
3. Derive the coordinator pubkey from the secret and **verify it is the pin**:
   fetch the policy event named by `policy_event_id` from the index and run the
   same check kqy3 landed —
   `cliapp.ValidateNotificationPrefsCoordinator(ctx, store, repo, policy,
   policyEventID, derivedPubkey)`. A daemon holding a key that is not the pinned
   coordinator would open nothing and report every sealed preference as absent,
   which reads as "this owner has no subscriptions" — a silent, total loss of
   notifications. Refuse.
4. Verify the worker's own grant: the signer's pubkey must hold the
   `notification-worker` role under `grant_event_id` for this repository. The
   role inherits from nothing and the owner is not a fallback
   (`notifications-inbox-rollout.md` item 2). Refuse otherwise.
5. Zero the resolved secret's env var after reading it, and never log it, its
   pubkey prefix aside.

If `coordinator_secret_ref` is **absent**, the daemon starts with
`CoordinatorSecret == nil` and runs in plaintext-preferences mode. That is a
legitimate configuration (owners who never sealed), and `facts.go:525` already
treats a nil secret as "sealed interests are unreadable" rather than an error.
It must be loud at boot — one line naming the degradation — because the same
state arises from a typo'd reference name, and the two are indistinguishable at
runtime.

---

## Daemon lifecycle

```
manifest notify daemon
  ├─ resolve workspace (WITH discovery; see D1)
  ├─ resolve worker signer            → refuse on absence/raw-in-prod
  ├─ resolve coordinator secret       → refuse on invalid; warn on absent
  ├─ open index store (SQLite)
  ├─ verify coordinator == policy pin → refuse on mismatch
  ├─ verify worker grant              → refuse on absence
  ├─ open outbox store, construct wrap publisher
  ├─ construct ReadAuthority (grant-backed), RootResolver
  ├─ construct IndexFactRepository{Store, Roots, Authority, CoordinatorSecret}
  ├─ construct SigningSubmitter{Signer, Wrapper, Publisher, Policy,
  │                             WorkerIdentity, GrantEventID}
  ├─ construct Worker{Feed, Facts, Submitter, Timers, TimerFacts}
  └─ run three lanes until context cancellation
```

**Lanes.** Three independent tickers over one shared context:

- *Source lane* (`interval`): `Worker.Run` with `Now: time.Now().UTC()` and
  `MaxEvents`. A pass that returns `Pending > 0` has stopped at unsettled work by
  design; the next tick retries it. Backlog draining is handled by re-ticking
  immediately when `SourcesScanned == MaxEvents`, so a large backlog is not
  paced at one batch per interval.
- *Timer lane* (`timer_interval`): `Worker.RunDueTimers`.
- *Adapter lane* (`adapter_interval`): `ListNotificationAdapterJobs` for due
  pending jobs, then `DrainAdapterJobs` (`adapter.go:174`). This lane can fail
  freely; by the time a job exists the gift wrap is already durable.

**Errors do not kill the daemon.** Today `newNotifyDaemonCmd` returns on the
first pass error (`notify_cli.go:88-90`), which turns a transient relay or
lock-contention failure into an outage that a supervisor restarts into a fresh
boot sequence. The daemon should classify: configuration and authority errors are
fatal (they cannot resolve without an operator), and I/O and publication errors
are retried with capped exponential backoff, surfaced as a health counter. A
consecutive-failure threshold that exits is fine; a first-failure exit is not.

**Shutdown.** Cancel the root context on SIGINT/SIGTERM; stop admitting new
sources; allow the in-flight pass up to `shutdown_timeout` to finish. No
checkpoint step is needed: the pass either completed its CAS cursor write or it
did not, and a pass that died mid-flight re-derives from the last settled
position with the same idempotency keys. This is the one place the existing code
comment is exactly right (`notify_cli.go:92-97`) — the design just has to not
break it. Note that `shutdown_timeout` is currently declared and never used
(D2).

---

## Ack path (item 7)

The bead frames this as "when does the writer learn their notification was
ROUTED". Reading the model, the framing needs adjusting: there is no writer-side
notification object. A writer publishes a task operation; the *worker* decides,
from pure rules, that the operation implies notifications for other people. The
writer has no legitimate interest in learning who was notified — that set is
derived from recipients' sealed preferences and their read authority, and
disclosing it back to the writer would leak exactly what the sealing model
(cejx/2pgy) exists to hide. Option (b), a signed ack to the writer's inbox, is
therefore not a neutral choice of mechanism; it is a privacy regression.

**Chosen: no ack to the writer. Two existing signals cover the real questions.**

- *"Was I notified?"* — the recipient's question, answered by the gift wrap
  itself. The recipient's workspace subscribes with a `#p` filter for kind 1059
  and feeds wraps to `notificationworker.Receiver`
  (`submit.go:117-155`), which unwraps and ingests. That is item 6's real
  content: **a recipient-side subscription loop, in the recipient's daemon, not
  the worker's.** It is stateless, at-least-once, and coalescing
  (`acceptance_test.go:404-428` proves repeats produce one inbox entry).
- *"Is the fleet healthy?"* — the operator's question, answered by the worker's
  own reporting: `RunResult` (`worker.go:70-88`) already carries
  `SourcesScanned / Candidates / Submitted / Duplicates / Omissions / Pending`,
  and pending rows carry the evaluator's own reasons
  (`worker.go:246-258`, `SortedPendingReasons`). The daemon exposes these as
  structured log lines under `manifest.notify-run-result.v1` and, optionally, as
  a local status file in the shape `internal/localdaemon/status.go` already
  uses. No new event kind.

If a future need for a delivery receipt appears, it belongs as an event from the
worker to the *recipient's* inbox relay, addressed to the recipient — never to
the writer.

---

## Coordinator secret rotation (item 8)

Rotation must handle a hard constraint: preferences are sealed to a pubkey and
stored as replaceable events owned by each owner. Nobody but the owner can
re-seal, because nobody but the owner holds the plaintext and the signing key for
their preference event. So rotation is inherently a *coordinated migration*, not
an operation the coordinator can perform alone.

**Chosen: (c) — an authority-signed rotation declaration with a grace period in
which the worker holds both keys, and owners re-seal at their own pace.**

1. The epoch authority publishes a new repository policy revision naming the new
   notification coordinator pubkey, and — this is the part that makes the grace
   period expressible — a `previous_notification_coordinator` field with an
   `expires_at`.
2. The daemon's config gains `coordinator_secret_refs` as an ordered list (the
   singular field remains as sugar for one). At boot each is resolved and each
   derived pubkey is checked against *either* the pinned or the
   previous-pinned coordinator. A key matching neither is a refusal.
3. `IndexFactRepository` widens `CoordinatorSecret *gonostr.SecretKey` to an
   ordered set. `OpenNotificationInterests` already fails closed when the
   sealed `Recipient` does not equal the coordinator being tried
   (`notification_preferences_seal.go:118-121`), so "try each in order, take the
   first that opens" is safe and needs no new refusal logic. Note that the
   binding also pins `PolicyEventID` — so a preference sealed under the old
   policy revision will *not* open against the new pin regardless of key. This is
   the sharp edge: **rotating the policy event invalidates every sealed
   preference's binding, not just its key.** Either the binding must be relaxed
   to a policy *coordinate* plus an allowed-revision set, or every rotation is
   necessarily a full owner re-seal. This needs to be decided before rotation is
   implementable; it is the single largest open question in this memo.
4. During the grace window the daemon reports, per pass, how many preference
   documents still open only under the old key — that count reaching zero is the
   operator's signal that the window can close.
5. At `expires_at` the old key is dropped from config; preferences still sealed
   to it become unreadable, and their owners' interests are treated as absent.
   That must be loud, per-owner, and reported before the deadline, not after.

Option (a) — mandatory synchronous re-seal — is rejected as an operational
non-starter for any team with offline members. Option (b) — an indefinite
two-key window with no declaration — is rejected because it makes the pinned
coordinator ambiguous, and `EpochAuthority()` exists precisely to refuse
ambiguity (`repository_policy.go:65-80`).

---

## Testing strategy

The composition is already covered; what is untested is the *host*. Three layers:

1. **Boot table test.** Each fail-closed branch from the boot sequence, asserted
   as a refusal with a stable reason: missing signer ref, raw key in production,
   malformed `coordinator_secret_ref`, unset env var, non-hex value, coordinator
   not the policy pin, worker lacking the `notification-worker` grant, absent
   policy pin. Boot must fail *before* the index is written to in every case.
2. **Daemon integration test** (extends `acceptance_test.go`'s fixture): start the
   daemon against a temp index and an in-memory relay stub; ingest a task
   assignment; assert within one interval that a kind-1059 wrap carrying only the
   recipient `p` tag reaches the relay; run a recipient-side `Receiver` and assert
   exactly one unread inbox entry; ingest a second source; assert the cursor
   advanced; kill and restart the daemon mid-backlog and assert no gap and no
   duplicate inbox entry (the same coalescing claim as
   `acceptance_test.go:404-428`, but across a process boundary).
3. **Sealed-preferences integration.** Seal a preference document to the
   coordinator pubkey via the live write path, boot the daemon with the matching
   secret, and assert the derived notification set reflects the sealed
   subscriptions; then boot without the secret and assert those subscriptions are
   treated as absent rather than as an error. `sealed_preferences_test.go` covers
   the unit; this covers the wiring that unit was written to anticipate.

A rotation test is deferred until the policy-binding question in step 3 of
Rotation is settled.

---

## Adjacent defects (surfaced, not fixed)

- **D1. `skipDiscovery=true` in the notify path.** `runNotifyPass` calls
  `resolveWorkspaceFlags(cmd, opts.workspace, true)` at `notify_cli.go:110`,
  disabling workspace discovery. `init` sets it conditionally
  (`init_cli.go:48-56`) and every other command leaves it false. For a daemon
  that must resolve workspace-backed secret references and relays, this is wrong:
  it forces every value onto flags. f4rk flagged it; it should be `false`.
- **D2. `--shutdown-timeout` is dead.** Declared and bound at
  `notify_cli.go:105` and never read. Either honour it or remove it; a flag that
  silently does nothing is worse than an absent one.
- **D3. First-error exit in the daemon loop.** `notify_cli.go:88-90` returns on
  any pass error, including transient ones. See "Errors do not kill the daemon".
- **D4. Per-pass workspace resolution and store open.** The daemon calls
  `runNotifyPass` each tick, which re-resolves the workspace and re-opens the
  SQLite store every interval (`notify_cli.go:107-140`). The daemon should
  resolve and open once.
- **D5. No cancellation check inside a pass.** The loop only observes
  `ctx.Done()` between passes; a long backlog pass ignores shutdown until it
  completes. Bounded by `MaxEvents`, so not unbounded, but it should be checked.
- **D6. No `WrapPublisher` implementation exists in the tree.** Named here so it
  is not mistaken for wiring.
- **D7. No production `ReadAuthority` / `RootResolver`.** See S4. This is a
  missing component, not a missing binding, and should be its own bead.
- **D8. No `OpenNotificationInterestsWithDecrypter`.** The write side supports
  remote signers; the read side requires raw key bytes
  (`notification_preferences_seal.go:58` vs `:113`). This asymmetry is what
  forces S1 option (C).

## Recommended bead decomposition

1. Grant-backed `ReadAuthority` + `RootResolver` (D7) — largest piece, blocks all.
2. `WrapPublisher` over `OutboxStore` (D6).
3. Config schema + fail-closed boot (items 3, 4) including the coordinator-pin
   self-check against kqy3's validator.
4. Daemon host: three lanes, backoff, shutdown (items 1, 2, 5) + D1–D5.
5. Recipient-side delivery subscription loop (item 6, re-scoped per S5).
6. Read-side remote-decrypter capability (D8), unblocking production sealed reads.
7. Protocol: distinct notification coordinator key (S1 option A).
8. Rotation, once the policy-binding question is settled (item 8).
