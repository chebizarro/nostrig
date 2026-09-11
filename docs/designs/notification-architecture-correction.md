# Notification architecture correction (nostrig-kk4q, nostrig-jlo8, nostrig-hpxl)

**Status.** Design only. No code, no commit, no bead state touched. The bead
decomposition at the end is for the orchestrator to file.

**Date.** 2026-09-10

**Inputs.** An architectural review concluded that the notification system
fights Nostr's data model in three ways: seals pin an event ID of an
addressable event, remote decryption uses a bespoke HTTP protocol, and the
worker acts as a centralized router over everyone's preferences. This memo
treats those conclusions as hypotheses, checks each one against the code, and
designs the correction as one change.

Prior memos: `notification-worker-daemon.md` (qgoh, incl. §S1b),
`notification-preference-subscription-privacy.md` (cejx),
`kind-30910-retention-policy.md` (qusu), `epoch-key-custody.md`.

---

## TL;DR

| Correction | Review's hypothesis | Verdict | What changes |
| --- | --- | --- | --- |
| 1. Seal rebinding (jlo8) | "Every policy edit orphans every seal" | **False on the read path; the design direction is still right.** | The read side never compares a seal's `PolicyEventID` to the worker's pin (S1). Only a coordinator **key** change orphans seals. The rollback resistance the review wants to "move to the projection layer" doesn't exist yet for repository policy, because there is no repository-policy projection (S2). Rebind to `(owner, repository, recipient-pubkey)`, build the missing projection with a persisted floor, and fix the broken write-time freshness check (S3). jlo8 closes as premise-invalid. |
| 2. NIP-46 transport (kk4q) | "POST /decrypt reinvents nip44_decrypt" | **Confirmed, and cheaper than assumed.** | The client already exists: `NIP46Signer.Decrypt` has the exact `Decrypter.Decrypt` signature (S5). Signet enforces per-client method policy (S6). The HTTP protocol has no client authentication at all, so today it is a decryption oracle for anyone who can reach the URL. Frostr slots in behind `bunker://` at the protocol level, but only a Frostr-aware bunker (not Signet) can front it, and the ecosystem is alpha/beta. kk4q's distinct key: **defer**, with triggers. |
| 3. Coordinator re-scoping (hpxl) | "Go preference-blind: wrap to every grant holder, clients filter" | **Direction right, mechanism wrong.** | Preference-blind *fan-out* costs (M−1)/s× more wraps plus 2 bunker RPCs per wrap, and leaks team rosters through burst timing. The codebase already has the better in-protocol answer: relay-direct self-derivation (`manifest inbox derive`, S10). Recommended split: **addressed rules** (assignment, grant) → the worker sends 1 preference-blind wrap. **Interest rules** (comment, project health, view transitions) → the recipient derives locally from events it already syncs, with zero wraps. **Egress** → the only coordinator-readable preferences. hpxl's web half is already partly landed (S9). |

---

## Surprises (read first)

Things the code contradicts, in the review or in earlier memos. Several change
the design.

### S1. Seal binding is self-referential; a policy edit orphans nothing

The worker builds the binding **from the document it is opening**, not from its
own policy pin:

```go
// internal/notificationworker/facts.go:593-601
binding := nostrcrypto.NotificationPreferencesBinding{
    Owner: wire.Owner, Repository: wire.Repository, PolicyEventID: wire.PolicyEventID,
}
...
opened, err = nostrcrypto.OpenNotificationInterestsWithDecrypter(ctx, r.Decrypter, wire.Sealed.Recipient, binding, wire)
```

`OpenNotificationInterests*` (`internal/nostr/notification_preferences_seal.go:125-148`)
then checks `canonical.PolicyEventID == binding.PolicyEventID` and
`Sealed.Recipient == coordinator`. Both sides of each comparison come from the
same `wire` value, so the checks are tautological. The only non-trivial checks
are that the inner plaintext repeats `owner`/`repository`/`policy_event_id`
(`:192-196`) and that NIP-44 decryption succeeds under the decrypter's key.
Nothing in `internal/notification` or `internal/indexer` compares a preference
document's `policy_event_id` to the worker's `PolicyPin` either. The evaluator
pins `input.Policy.EventID` into rule revisions (`evaluate.go:190`), not the
document's value.

**Consequence.** A sealed preference written under policy revision X still
opens after the owner publishes revision Y, as long as Y names the same epoch
authority. What actually orphans seals is a change of **coordinator key**. The
premise of jlo8 ("rotating the policy event invalidates every sealed preference
regardless of whether the coordinator key changed") and qgoh §Rotation step 3
are wrong about the code. The *design* intent they describe — binding to an
event ID — is what the canonicalizer requires on the write side
(`ValidateNotificationPreferencesSealed`, `notification_preferences.go:412`),
so the review is right that the binding is the wrong shape. It is just not
causing the damage attributed to it.

### S2. There is no repository-policy projection, so there is no newest-revision-wins floor to lean on

The review says rollback resistance "moves to where it natively lives:
monotonic newest-revision acceptance in the projection layer". For
`EntityPolicy`, that layer does not exist:

- `EntityPolicy` is absent from the indexer's entity dispatch
  (`internal/indexer/authorization.go:492-612`, `verify.go:154-285`). Repository
  policy events are stored only as raw `ValidEvent` rows and looked up by exact
  ID (`cliapp/notification_subscriptions.go:172`, `:238`).
- The only "current policy" resolver is `coordination.PolicyLoader.ResolveCurrent`
  (`internal/coordination/policy_loader.go:88-113`). It fetches from relays, sorts,
  takes the last candidate, and caches for a 30 s TTL. It keeps **no persisted
  floor**. After the TTL expires, a relay set that only returns an older revision
  moves "current" backwards. It fails closed only when a relay *errors*
  (`:208-212`), not when a relay *withholds*.

The newest-wins primitive does exist and is used by 18 other entity owners:
`replaceableEntityWins` (`internal/indexer/team_policy_owner.go:566-571`), used
e.g. by `processRetentionPolicy` (`retention_policy.go:69-73`) and by the
preference fold (`notification.go:205`, `:247`). Correction 1 therefore
**requires a new, small projection**, not a citation of an existing one.

### S3. The write-time "current revision" check compares against the wrong entity

`ValidateNotificationPrefsCoordinator` ends with:

```go
// internal/cliapp/notification_subscriptions.go:215-220
proj, found, err := tx.RetentionPolicy(ctx, repository, generation)
...
if found && proj.EventID != policyEventID {
    return notificationPrefsCoordinatorMismatch("... is not the current projected revision ...")
```

`RetentionPolicy` projects `EntityRetentionPolicy` (`indexer/retention_policy.go:28-90`),
a different entity from the repository policy. Two consequences:

- In any repository that has published a retention policy, every
  `notify-prefs set --coordinator` refuses, and so does every local-secret daemon
  boot, which calls the same validator (`cmd/manifest/notify_daemon.go:125`).
  A repository-policy event ID never equals a retention-policy event ID.
- In a repository without a retention policy, there is **no freshness check at
  all**. A writer can seal to the coordinator named by any historical policy
  revision it supplies via `--policy-event-id`.

The remote-decrypter path uses `PinnedNotificationPrefsCoordinator`
(`:236-285`) instead. That function skips this check and also skips
`VerifyRepositoryOwnerEvent` and the coordinate check that the local path
performs (`:177-187`), so the two boot paths verify the pin to different
standards.

### S4. The newest-wins tie-break is the inverse of NIP-01

On equal `created_at`, NIP-01 retains the **lowest** event ID.
`replaceableEntityWins` returns true when the candidate's ID is *greater*
(`team_policy_owner.go:570`), and `PolicyLoader` sorts ascending and takes the
last candidate (`policy_loader.go:217-223`). Both pick the **highest** ID. A
same-second double edit therefore resolves differently in Manifest than on a
NIP-01 relay. This is low severity, but correction 1 leans on "the native
referent, latest wins", so the definition of "latest" has to be written down.
Either align with NIP-01 or document the divergence; changing it is a projection
digest change for every entity owner, so it needs its own bead.

### S5. The NIP-46 decrypter already exists; the HTTP protocol has no authentication

- `internal/nostr/signer.go:188-193`: `NIP46Signer.Decrypt(ctx, ciphertext, sender)`
  calls `client.NIP44Decrypt`, which sends the `nip44_decrypt` RPC over kind
  24133 (`third_party/fiatjaf.com/nostr/nip46/client.go:266-272`, `:290-362`).
  The signature matches `Decrypter.Decrypt` exactly
  (`notification_preferences_seal.go:44-50`). `cliapp.ResolveSigner` already
  connects bunkers with a stable client key and refuses inline `secret=`
  (`internal/cliapp/signer.go:57-66`, `:200-220`). The receive side
  (`NotificationDeliveryReceiver`) already takes a decryptor interface
  (`notification_delivery.go:37-40`). Correction 2 is an adapter of about 60
  lines, not a new client.
- `RemoteCoordinatorDecrypter` (`notification_preferences_decrypter.go:103-152`)
  sends an **unauthenticated** `POST /decrypt` with no client identity,
  signature, or token. The §S1b wire protocol requires the service to hold the
  coordination root key and answer any caller that can reach it, which makes it a
  decryption oracle guarded only by network placement. Moving to NIP-46 fixes this
  as a side effect: every request is signed by the client key, and the bunker
  applies policy per client pubkey.

### S6. Signet, the repo's bunker, enforces per-client method policy but cannot front a threshold key

Verified in `../nostrc/signet` (explore probe, citations spot-checked):

- Per-identity `allow_methods` / `deny_methods` / `allow_clients`, deny-by-default
  (`signet/policies.toml.example:26,47,63`, enforcement in `src/policy_store.c`).
  "This worker's client pubkey may call `nip44_decrypt` and `get_public_key` and
  nothing else" is expressible today.
- Signet **ignores** the optional third `perms` parameter of `connect`, so
  permissions are operator-side only. The vendored Go client doesn't send `perms`
  either.
- Signet's NIP-44 enforces the standard 65,535-byte plaintext cap. It has no
  extended-length branch.
- Signet has per-request JSONL audit (method, client, decision), per-capability
  token-bucket rate limiting, and per-client revocation.
- Keys live in SQLCipher or an nsec file. There is **no keyer abstraction, no
  HSM, no FROST**. Signet cannot be the front end for a Frostr-sharded key.

### S7. NIP-46 nesting caps sealed interests at 40,960 bytes, and the protocol limits already exceed 64 KiB

The seal refuses padded plaintext above 65,535 bytes
(`notification_preferences_seal.go:112`). Through NIP-46, though, the ciphertext
travels **inside** a NIP-44-encrypted request, and that request also has to fit
in 65,535 bytes for Signet and any standard bunker.

Working through NIP-44 padding (8,192-byte chunks above 32 KiB) and base64:

- Padded sealed plaintext of 40,960 B produces a ~54.7 KB request. That fits.
- The next Padme bucket (49,152 B) produces a ~65.6 KB request. That doesn't.

The vendored Go `nip44.Encrypt` would silently switch to its non-standard
extended-length branch for the larger request (see `nip44-extended-length-branch.md`),
and Signet would reject it.

The protocol caps already overshoot NIP-44: 512 subscriptions × up to 256-byte
identifiers (`validIdentifier`, `validate.go:923`), plus 256 follows and 128 mutes,
far exceeds 65,535. Today this surfaces as a seal-time refusal. Under NIP-46 the
effective ceiling drops to 40,960. Correction 3 makes this moot in practice
(egress-scoped seals are small), but the seal must refuse at the transport-safe
ceiling rather than at 65,535.

### S8. mv8c's read-time rejection silences a recipient for every rule, not only interest rules

When `ValidateNotificationInterests` fails at open time (`facts.go:603-605`),
`recipientFacts` soft-fails: `skippedSealed++`, `OpenedPreferences = nil`
(`:556-566`). `effectivePreferences` then returns an **empty** document for a
sealed-but-unopened payload (`rules.go:263-271`). An empty document has
`Enabled == false`, so the evaluator emits `OmissionPreferencesDisabled`
(`evaluate.go:95-98`) for every match, including `task-assigned` and
`grant-changed`.

Grants drift after write time, so a user who loses access to one team loses
**all** notifications, silently, even though oie3's write-time guard passed.
The validation also reads the **active** generation (`notification_subscriptions.go:47`),
while the fact pass is pinned to `request.Generation`, which is a small
mid-pass-swap inconsistency. Both survive into the egress-only scope unless
fixed.

### S9. hpxl's web half is partly landed, and it coalesces on the wrong key

- The web worker already runs a live, durable `{kinds:[1059], #p:[me]}`
  subscription (`web/src/domain/relay/filter-plan.ts:241-246`, stream
  `private_notifications`, consumed in `domain/ingest/pipeline.ts:433`).
- `receiveGiftWrap` stores the wrap **sealed and unopened**
  (`web/src/domain/store/repository.ts:351-386`). The only caller of
  `unwrapGiftWrap` is the ContextVM mutation-response path
  (`domain/mutation/transport.ts:89`). Notification wraps are never opened.
- The web coalescing key is `sha256("nip59:"+recipient+":"+wrap.id)`
  (`repository.ts:347-349`). `nip59.GiftWrap` uses a fresh ephemeral key and a
  randomized `created_at` on every call (`third_party/.../nip59/nip59.go:31,52`),
  so an outbox re-publish or a worker re-derivation produces a **new wrap ID** and
  a second inbox row. The Go side coalesces on the delivery's `IdempotencyKey`
  after unwrapping, which is correct. The comment's own promise ("when local
  derivation lands it computes the same key from the source facts") can't hold,
  because local derivation can't compute a wrap ID.
- `giftWrapSince` (`transport.ts:52`) already handles NIP-59 backdating on the
  web. Reuse it.

### S10. Relay-direct self-derivation already exists

`manifest inbox derive` (`cmd/manifest/notify_cli.go:298-414`) runs the pure
evaluator over the local index with `OwnPrincipalReadAuthority`, keeps only
`candidate.Recipient == owner`, and records deliveries under the **same
idempotency key** a worker delivery would carry. The package doc of
`notificationworker` states the principle: the worker exists "for somebody who
was not online to derive it themselves" (`facts.go:1-13`).

The review's in-protocol proposal (worker fan-out plus client filtering) skips
the option the codebase already built: the client derives for itself, with no
wraps. See Correction 3.

Adjacent defect: `inbox derive` opens the owner's own sealed interests only with
a **raw** key (`cliapp.ResolvePrivateKey("")`, `notify_cli.go:351-358`). A
NIP-46 user cannot open their own seals locally.

### S11. Preferences generate recipients; they don't just filter

For `task-comment-created` and `project-health-update`, the recipient set **is**
`TaskSubscriptions` / `ProjectFollows` (`rules.go:91-121`). No other fact names
those recipients. `task-assigned`, `grant-changed`, and the SLA timers name their
recipient from the source (`:78-86`, `:131-139`, `:141-196`) and consult
preferences only for enabled, mutes, and routes. "Preference-blind" therefore
means two very different things for the two rule families. The split in
Correction 3 follows that line.

### S12. View-intent subscriptions are an unsealed interest record nobody has mentioned

`ViewUserIntentV1.Subscription` (`internal/protocol/view_user_intent.go:138`) is
plaintext on a kind-30910 entity whose `d` value contains
`sha256(view_coordinate)` (`:141-148`). View coordinates are enumerable, so the
hash can be dictionary-reversed. The worker reads these intents to route
view-transition rules (`facts.go:318-338`, `rules.go:209-261`). cejx sealed
subscriptions, follows, and mutes, but left this fourth interest channel in the
clear, and it is also "coordinator-routed". It belongs in the same split.

### S13. Threshold custody protects the root key, not the conversation keys it computes

NIP-44 conversation keys are **static per (owner, coordinator) pair**. A Frostr
`nip44_decrypt` runs collaborative ECDH (bifrost `node.req.ecdh`), and whichever
node combines the shares ends up holding that owner's conversation key. A
compromised combining node keeps decryption capability for that owner's past and
future seals to this coordinator until the key rotates. Thresholding turns
"root key stolen" into "conversation keys of owners opened during the compromise
stolen". That is a large improvement, but not a total one, and it is one more
argument for Correction 3 shrinking the set of owners whose seals are ever
opened.

---

## Correction 1 — Seal rebinding (dissolves jlo8)

### 1.1 What the binding is for

The inner binding exists because NIP-44 v2 has no associated data
(`notification_preferences_seal.go:24-26`). Walking through the splicing
threats against the actual primitives:

| Threat | Stopped by |
| --- | --- |
| Owner B copies owner A's ciphertext into B's document | The NIP-44 conversation key is `ECDH(owner, coordinator)`, so the coordinator cannot open A's ciphertext as B. (The inner `owner` binding also catches it.) |
| Owner A moves their own ciphertext from repository R1 to R2 | Only the inner `repository` binding. The same conversation key opens it. |
| A ciphertext meant for coordinator C1 is presented to C2 | NIP-44 decryption fails. The inner `recipient` binding makes it explicit. |
| Non-owner republishes a stale sealed document | Impossible. The outer event must carry the owner's signature (`PrepareNotificationPreferences` owner check, indexer root-author check `notification.go:224-231`). |
| Owner replays their own older ciphertext into a new revision | Not a threat. It is the owner's own state. |

The event-ID pin protects nothing in this table. The policy **coordinate**
adds nothing either: `validatePolicyCoordinate` (`validate.go:946-957`) forces
it to `30910:<pubkey>:policy:<repository>:current`, and the loaders accept only
the repository owner as author (`policy_loader.go:239`). The coordinate is a
pure function of the repository.

**Rebinding.** The binding becomes **`(owner, repository, recipient)`**. The
review's "(policy coordinate, coordinator pubkey)" reduces to this.

### 1.2 Schema v2

```text
NotificationPreferencesSealedV2 (public frame)
  schema:     manifest.notification-preferences.sealed.v2
  recipient:  <coordinator pubkey hex>
  ciphertext: <NIP-44 v2>
  // no policy_event_id

NotificationPreferencesInterestsV2 (plaintext)
  schema, owner, repository, recipient, mutes, task_subscriptions, project_follows
```

The outer document keeps `policy` and `policy_event_id`. They are a
repository-wide convention ("which policy did the author write under") and they
feed the preference digest. The seal just stops depending on them.
`ValidateNotificationPreferencesSealed` drops the equality check for v2 frames
and keeps it for v1.

**Read-side acceptance becomes an explicit check** instead of relying on a MAC
failure. The worker holds an accepted-coordinator set, derived from its
pinned-or-newer policy (see §1.3):

```
accept(frame) :=
    frame.recipient ∈ AcceptedCoordinators
  ∧ frame.recipient == decrypter.CoordinatorPubkey()
  ∧ inner.{owner,repository,recipient} == outer.{owner,repository} ∧ frame.recipient
```

`AcceptedCoordinators = {current epoch authority} ∪ {previous, until grace expiry}`.
This is qgoh §Rotation steps 1, 2, 4, and 5 unchanged. Step 3's "sharp edge" is
gone because nothing is pinned to an event ID.

### 1.3 Where rollback resistance lives

The threat that remains after rebinding: a writer (or a booting daemon)
resolves a **stale** policy revision that names a coordinator key the owner has
since rotated away from, perhaps because it was compromised. The owner then
seals fresh interests to the compromised key.

Today nothing prevents this (S2, S3). The design:

1. **Add an `EntityPolicy` projection** in the indexer, modeled on
   `processRetentionPolicy` (`retention_policy.go:28-90`). It folds all
   authorized revisions with `replaceableEntityWins` and gives one winner per
   generation.
2. **Add a persisted revision floor.** Store `max(created_at, event_id)` seen per
   policy coordinate **outside** the generation, in an index table that survives
   `rebuild` and generation swap, keyed by repository coordinate. The projection
   refuses to report a winner older than the floor. It surfaces
   `ReasonPolicyBelowFloor` with `CompletenessBoundedIncomplete` rather than
   silently regressing. `PolicyLoader.ResolveCurrent` consults and advances the
   same floor when given an index.
3. **Writers seal only to the floor-current policy.** Replace the retention-policy
   comparison in `ValidateNotificationPrefsCoordinator` with a comparison against
   the projected repository policy. Refuse when the index has no policy projection
   (`coordinator_unverifiable`) rather than skipping the check.
4. **The daemon warns, then refuses.** At boot and on each source tick, if the
   projected current policy names a different epoch authority than the daemon's
   pin, log `policy-pin-stale`. Refuse at the next boot.

**Residual window (named, not closed).** A **fresh** index, or a new device,
that has never seen the newer policy has no floor, and a withholding relay set
can serve it the old revision. That is inherent to any first contact.
Mitigations, in order of cost:

- (a) `PolicyLoader`'s existing rule "fail closed unless every configured relay
  answered" applies to first-contact resolution too. It narrows the attack to
  "all configured relays withhold".
- (b) The workspace file may carry `policy_floor: {created_at, event_id}`. A
  workspace cloned from a trusted source then inherits the floor. It is optional
  and operator-set, the same pattern as `notification_policy_pin`.
- (c) Owners who rotate the coordinator for compromise reasons should also bump
  the grace expiry to zero, so a stale-policy writer's seal to the old key is
  never accepted by an up-to-date worker. A stale writer can leak to a
  compromised key; it cannot make an up-to-date worker act on that seal.

The same floor fixes the `PolicyLoader` TTL regression (S2) for every other
consumer of `ResolveCurrent`, which is a side benefit worth its own test.

### 1.4 Migration

The read side never enforced pin equality (S1), so **no flag day is needed**:

1. Readers accept v1 **and** v2 frames. For v1, the existing self-consistency
   checks are kept, plus the new explicit `recipient ∈ AcceptedCoordinators`
   check.
2. Writers emit v2 from the release that lands this. Existing v1 seals are
   **re-sealed on the owner's next write**. Nobody but the owner can re-seal
   (qgoh §Rotation's hard constraint still holds).
3. The daemon reports `sealed_v1_remaining` per pass, the same shape as qgoh's
   old-key count.
4. Correction 3 changes *what* is sealed to the coordinator. In practice the
   v1→v2 transition merges with the egress re-split (§3.6), so owners write once.

No explicit cutover is needed. v1 support can be removed once the count reaches
zero and entity-revision compaction (qusu, still deferred) has removed
historical v1 revisions from the retained set.

---

## Correction 2 — NIP-46 transport, Frostr custody, kk4q fallback

### 2.1 Primary: NIP-46 as the decrypt transport

**The `Decrypter` abstraction survives unchanged.** Its shape is
`Decrypt(ctx, ciphertext, sender PubKey)` + `CoordinatorPubkey()`
(`notification_preferences_seal.go:44-50`). Every consumer goes through it:
`OpenNotificationInterestsWithDecrypter`, `IndexFactRepository.Decrypter`, and the
daemon boot. The swap is a new implementation plus a new scheme in the capability
reference. No caller changes.

```go
// internal/nostr/notification_preferences_decrypter.go (new type)
type BunkerCoordinatorDecrypter struct {
    client *NIP46Signer        // narrow use: Decrypt + GetPublicKey only
    pinned gonostr.PubKey      // policy-resolved coordinator
}
func (d *BunkerCoordinatorDecrypter) Decrypt(ctx, ct, sender) (string, error) // → client.Decrypt
func (d *BunkerCoordinatorDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) // → d.pinned
```

**Capability reference.** `notification_coordinator_capability_ref` gains a
third form alongside `env:MANIFEST_*` (raw, dev-only) and `https://`
(deprecated):

```
notification_coordinator_capability_ref: "env:MANIFEST_COORDINATOR_BUNKER_URL"
  → resolves to bunker://<remote-signer-pubkey>?relay=wss://...   (no secret=)
notification_coordinator_client_key_ref: "file:/run/secrets/notify-coord-client.key"
```

Keep the `env:` indirection, so the `bunker://` value comes from the
environment. `refuseInlineBunkerSecret` (`cliapp/signer.go:209`) applies. The
client key must be **stable**, because Signet binds policy to the client pubkey.
Resolve it with the existing `ResolveClientSecretKey` file path
(`signer.go:140-198`), not a fresh `gonostr.Generate()` per boot. That fallback in
`ConnectNIP46Signer` (`internal/nostr/signer.go:145-147`) must be refused for
this capability. `isRemoteCoordinatorCapabilityURL` (`notify_daemon.go:136-143`)
grows a `bunker` branch.

**Boot sequence** (additions to qgoh's fail-closed list):

1. Resolve the pinned coordinator through the §1.3 projection. This also closes
   S3's asymmetric verification.
2. Connect the bunker. Call `get_public_key` and **require it to equal the
   pin**. Today the remote decrypter's `CoordinatorPubkey()` just echoes config.
   Over NIP-46 the split-key check becomes a real question put to the key holder.
3. *(production-required, opt-out in dev)* **Negative-capability canary.** Ask
   the bunker to `sign_event` a canary of a kind no Manifest verifier accepts,
   never published. Refuse to boot if it signs. This checks that the operator
   configured the method policy, instead of trusting that they did. The canary
   content is fixed and non-authorizing, so a successful signature leaks nothing
   useful. It is discarded in-process.
4. Record the bunker's advertised relays and the client pubkey in the boot log.
   Log no key material.

**Operational shape.**

- *Latency.* Each decrypt is one relay round trip. Today the facts builder opens
  every sealed principal **for every source event** (`facts.go:510-570`). Add a
  per-process memo keyed by preference `EventID` (a revision's ciphertext is
  immutable), an LRU bounded by principal count, holding plaintext only in
  memory. This matters over HTTP too and becomes mandatory over NIP-46.
- *Size.* Seals addressed to a coordinator must refuse above **40,960 bytes of
  padded plaintext** (S7). Add a `MaxCoordinatorSealedInterestsBytes` constant
  with a tripwire test, matching the `MaxSealedContentBytes` precedent.
- *Failure.* A NIP-46 timeout counts as a decrypt failure. Under the egress-only
  scope (§3) this delays external egress for one owner. It does not stall
  in-protocol delivery.
- *Relay.* The bunker's relays are separate from `NotificationRelayPublishURLs`.
  The request traffic (kind 24133, `p`-tagged to the bunker) reveals "this worker
  talks to that signer", which is acceptable.

**Operator policy (Signet, today).** A `policies.toml` identity for the
coordination authority:

- Worker client pubkey: `allow_methods = "nip44_decrypt,get_public_key"`,
  everything else denied, rate limit set, audit on.
- Admin client(s): `sign_event` for grant, revocation, and rotation kinds.

This per-client method policy **is** the scoped authority kk4q wanted, with no
policy-schema change and no ceremony. Signet ignores `connect` `perms` (S6), so
the vendored client should still send `perms=nip44_decrypt,get_public_key` for
bunkers that honor it. That means a small vendored patch to `ConnectBunker`
following the existing `third_party` fork-patch convention. Optional.

**What the worker still cannot prevent:** a compromised worker can use the
bunker as an oracle for any owner's seal to this coordinator while the
compromise lasts. Signet's audit and rate limits make that observable and slow.
Correction 3 makes the set of such seals small.

**Deprecating `POST /decrypt`.** It is unauthenticated (S5). Once the bunker
scheme lands, boot with an `https://` reference warns under
`MANIFEST_ENV=production`, then refuses one release later. Delete
`RemoteCoordinatorDecrypter` and §S1b once no deployment uses it. Anyone who
wants an HTTP front end can put one in front of their own bunker; that is outside
our wire protocol.

### 2.2 Custody hardening: Frostr behind the bunker

**The layering claim, verified.**

- *Protocol level: holds.* A FROST group key is an ordinary x-only secp256k1
  public key. `EpochAuthority()` with `epoch_policy: single` and one authority
  (`repository_policy.go:65-85`) accepts it. **Don't** use the reserved
  `EpochPolicyThreshold`; that is a multi-*authority* concept and would be
  refused. `nip44_decrypt` needs ECDH, not a signature, and bifrost provides
  collaborative threshold ECDH (`node.req.ecdh` / `ecdh_batch`). Our code speaks
  `bunker://`, checks `get_public_key == pin`, and sends `nip44_decrypt`. Whether
  the key behind it is whole or t-of-n is invisible to us. **Zero code change on
  our side.**
- *Deployment level: conditional.* The front end must itself be Frostr-aware.
  Signet has no key abstraction (S6), so "Signet in front of Frostr" is not a
  topology. The candidate is `igloo-server`, which the FROSTR org lists as
  NIP-46-capable. Its README, as fetched, doesn't document `nip44_decrypt`
  support or **per-client method policy**. Without per-client method policy,
  §2.1's scoped-authority property is lost. That is the check that has to pass
  before recommending a Frostr deployment.
- *Security level: partial* (S13). Thresholding protects the root; the combining
  node still learns the per-owner conversation keys it computes.

**Maturity (as of 2026-09-10, web-sourced).**

- The FROSTR GitHub org banner says: "FROSTR is still alpha software. You should
  not be using it yet for real keys or production workflows. V2 is coming soon."
- `bifrost-rs` describes itself as "Beta".
- Ecosystem components are igloo-desktop, igloo-server, igloo-cli, igloo-web, and
  frost2x (browser extension).
- No audits are referenced.
- Every threshold operation needs t shares online. For the coordination root,
  that means **every grant, revocation, and rotation** also needs t signers
  online. That is an operational cost beyond notifications.

**Recommendation.** Deploy a **conventional single-key Signet bunker now** with
the §2.1 policy. Swap in a Frostr-backed bunker when both of these hold:

1. FROSTR v2 ships without the alpha warning.
2. igloo-server, or any Frostr-aware bunker, demonstrably enforces per-client
   `nip44_decrypt`-only policy.

The swap is a change of `bunker://` URL plus a key migration ceremony on the
operator side (or a rotation to a fresh group key via the §1.2 grace set). Zero
code change for us. Nothing in this design depends on Frostr's timing.

### 2.3 Fallback: a distinct notification-coordinator key (original kk4q)

**What it buys over 2.1 + 2.2:** key separation. A bunker compromise, or a
combining-node compromise under Frostr, yields a low-value key that opens
preference seals, instead of the coordination root. A compromised worker is
contained equally well by 2.1.

**What it costs:**

- A protocol vocabulary change: `Coordination.NotificationCoordinator` (or
  similar) in `RepositoryPolicy`, plus validator and projection changes.
- A key ceremony per repository.
- Dual resolution in `ValidateNotificationPrefsCoordinator` (prefer the new
  field, fall back to `EpochAuthority()`).
- A migration of every existing seal, which §1.2's grace set makes routine but
  not free.
- TS parity in `web/src/domain/protocol`.

**Verdict: defer.** Correction 3 shrinks the coordinator-readable set to owners
with external-egress routes, which lowers the value of key separation. Reopen
kk4q if **any** of these holds:

- (i) Egress adoption is broad (e.g., a majority of active owners have a Slack
  or webhook route that covers interest rules).
- (ii) The deployment cannot run a bunker with per-client method policy.
- (iii) Operators want the root on Frostr, but t-of-n availability for routine
  notification decrypts is unacceptable. A separate single-key notification
  coordinator lets the root go threshold without paying that cost on every
  decrypt.

(iii) is the most likely trigger, and it is a good one. kk4q's bead text should
be narrowed to "separate the notification coordinator so the root can go
threshold", with these triggers attached.

---

## Correction 3 — Coordinator re-scoping and hpxl promotion

### 3.1 The rule families (S11)

| Family | Rules | Recipient named by | Needs readable interests? |
| --- | --- | --- | --- |
| **Addressed** | `task-assigned`, `grant-changed` | The source event (`rules.go:78-86`, `:131-139`) | No. Only enabled, mutes, and routes. |
| **Interest** | `task-comment-created`, `project-health-update`, view `entered`/`left` | Subscriptions, follows, view intents (`rules.go:91-121`, `:209-261`) | Yes. The interests *are* the recipient set. |
| **Timer** | intake and customer SLA | The repository owner (`rules.go:141-196`) | No. Enabled, mutes, and routes, and an always-on clock. |

### 3.2 In-protocol path: three options

| | (A) Today: pre-filtered wraps | (B) Review: preference-blind fan-out | (C) **Recommended: recipient-side derivation** |
| --- | --- | --- | --- |
| Interest rules | Worker opens every owner's seal, wraps to subscribers | Worker wraps to every grant holder of the source team; client filters | **No wrap.** The client runs `inbox derive` over events it already syncs, with local prefs |
| Addressed rules | Worker, prefs-filtered | Worker, prefs-blind | **Worker, prefs-blind, 1 wrap** (recipient is fixed); client applies mutes locally |
| Coordinator-readable interests | All owners | None | None |
| Wraps per interest event | s (mean subscribers) | M−1 (team size minus actor) | 0 |
| Works for repository-scoped (`Team == ""`) sources | Yes | **No.** Readers of a public repo can't be enumerated | Yes |
| Needs the client to sync the repository | No | No | **Yes** |

**Quantifying (B)'s cost.** These are estimates. Wrap size is derived from the
`NotificationDeliveryV1` + `DerivationEvidence` shape: a ~2–2.5 KB rumor, two
NIP-44 layers each with base64 ×4/3 inflation, plus event envelopes, gives
**~5–6 KB per wrap**. Assume C = 200 new comments/day and s = 3.

| Team size M | (A) wraps/day | (B) wraps/day | (B)/(A) | (B) storage/day | (B) bunker RPCs per comment |
| --- | --- | --- | --- | --- | --- |
| 10 | 600 | 1,800 | 3× | ~11 MB | 18 |
| 50 | 600 | 9,800 | 16× | ~59 MB | 98 |
| 200 | 600 | 39,800 | 66× | ~240 MB (~87 GB/yr) | 398 |

Two costs the review didn't count:

- **Bunker RPCs.** In production the worker's signer is a bunker, and every seal
  layer needs `nip44_encrypt` + `sign_event` (`notification_delivery.go:107-110`).
  That is 2 RPCs per wrap. At Signet's typical 1,000 rpm cap, one comment in a
  200-person team takes ~24 s of signer time.
- **Metadata leak.** `nip59.GiftWrap` backdates `created_at` by up to 6 h
  (`nip59.go:31,52`), which hides timing from *later* readers. It doesn't hide it
  from the relay operator or live subscribers, who see M−1 wraps arrive in one
  burst from one outbox connection. Burst correlation recovers the **team
  roster** and a per-comment activity timeline. (A) leaks "these s people are
  grouped". (B) leaks the private team's membership. The wrap tag discipline
  (`requireRecipientOnlyWrapTags`, `notification_delivery.go:129`) can't help;
  the p-tags are the roster. Jitter and batching reduce this but can't remove it
  at the relay.

**Why (C).** It is the "each client filters for itself" model taken to its
conclusion: the client *derives* for itself, and the machinery already exists
(S10). It costs zero wraps, leaks no roster, and works for public repositories.
Its cost is that the client must sync the repository events it can read, which
the CLI (`manifest sync`) and the web worker (`IngestSession`) already do.

(B) remains available as an **opt-in, per-team "thin-client assist" mode**,
default off, for small private teams with non-syncing clients such as push-only
mobile. See bead B14.

**Coalescing (evaluator V4).** Idempotency keys commit to the rule revision,
which pins `PreferenceEventID` and `PreferenceDigest` (`evaluate.go:180-200`).
A preference-blind worker wrap and a local derivation with local prefs would
therefore get **different keys** and produce duplicate inbox rows.

Fix with an evaluator revision bump, in Go and in TS parity under
`web/src/domain/notification/evaluate.ts`:

- For `channel == inbox`, the rule revision **omits preference pins**.
  Preferences become a recipient-side display filter, not part of notification
  identity.
- Egress candidates keep preference pins as evidence for server-side action.

The worker gets a preference-blind evaluation mode for addressed rules that
skips the enabled, mute, and route steps and emits `inbox` only.

### 3.3 External-egress path: the only coordinator-readable preferences

Egress means Slack, webhook, email, push, digests, and SLA timers: anything
needing always-on server action. The worker already stages adapter jobs only for
non-inbox channels (`worker.go:284-303`). The egress scope is:

- Owners with at least one enabled route whose channel ≠ `inbox`.
- For addressed and timer rules: enabled, routes, and mutes (the worker needs
  mutes to suppress egress).
- For interest rules: the subscriptions, follows, and mutes that feed those
  routes, **sealed to the coordinator (v2), opened via NIP-46**.

**mv8c survives, narrowed.** Decrypt-on-ingest membership validation
(`facts.go:602-606`) runs on egress-scoped seals only. Two fixes ride along
(S8):

- (a) **Per-reference drop at read time.** Drop and count unauthorized
  references instead of treating the whole document as disabled. Write-time
  stays whole-document (oie3). Read-time is about grant drift, not
  malicious writers.
- (b) Validate against the **pinned** generation.

(a) is a behavior change from mv8c's closure. **The owner must confirm it.**

**oie3 survives, narrowed.** The write-time guard (`validateNotificationPreferenceWrite`,
`notification_preferences_cli.go:262-282`) applies to coordinator-sealed egress
interests and to legacy plaintext. For self-sealed in-protocol interests it has
no privacy function: no third party reads them, and a subscription to a task the
owner can't read produces nothing under local derivation. Drop it there. That
also removes the index requirement from the common inbox-only write.

**Egress still produces a gift wrap.** Each egress candidate still gets a
canonical wrap to the recipient, as today (`worker.go:274-283`), so the inbox
remains the complete record.

### 3.4 What happens to the sealed interest fields

**Recommendation: two frames in the same kind-30910 document.**

```text
NotificationPreferencesV1 (outer, owner-signed, addressable; unchanged envelope)
  enabled, routes                       plaintext (cejx decision stands)
  owner_interests   → NIP-44 to SELF    full in-protocol interests (multi-device sync)
  sealed_interests  → NIP-44 to coordinator (v2), ONLY if an egress route covers an
                      interest rule; contains only the interests that route needs
```

- **Why not fully local.** Multi-device is a stated requirement. The succession
  lineage (`notification.go:224-251`) already exists *because* one principal
  writes from several delegated keys. Local-only is still available as a client
  choice (don't publish `owner_interests`).
- **Why not NIP-78 (kind 30078).** A second document would give up succession,
  CAS (`notificationSuccessionCAS`), projection, retention-family coverage (qusu),
  and the digest pinning. The existing coordinate already reveals "P has
  preferences in R", so a second one would hide nothing.
- **Why self-sealed was rejected before and is right now.** cejx rejected (a1)
  self-encryption because it "breaks reader (2)", the worker. Under (C), reader (2)
  no longer needs in-protocol interests. The reason for rejecting it is exactly
  what this correction removes.
- **Result for inbox-only users (the default):** zero coordinator-readable
  interests.
- **Owner-side open.** `inbox derive` must open `owner_interests` through the
  signer's `Decrypt` so it works over NIP-46, not the raw key (S10 adjacent
  defect).
- **View intents (S12).** The same treatment applies: self-seal the
  `subscription` for principal targets. Seal to the coordinator only for
  `channel_ref` (external) targets. This needs a design memo of its own because
  `IntentID` is in the `d` value. Bead B13.
- **Canonicalizer.** `owner_interests` and `sealed_interests` may coexist (they
  serve different readers), and both are exclusive with plaintext interests. The
  digest stays over the sealed wire form (cejx cost list).

### 3.5 hpxl: the recipient-side consumer (product recommendations for owner confirmation)

**CLI.**

1. **`manifest inbox sync`** (poll, ships first):
   - REQ `{kinds:[1059], #p:[me]}` on the **workspace inbox relays**: new
     `notification_inbox_relays`, defaulting to `NotificationRelayPublishURLs ∪
     Relays`. Kind 10050 discovery comes later; nothing consumes it today.
   - Feed the results through `notificationworker.Receiver` →
     `Indexer.IngestUnwrappedDelivery` (`indexer/notification.go:529`), with
     `NIP46Signer` as the decryptor. `NotificationDeliveryReceiver` already
     accepts it.
   - Then run local derivation over newly synced sources for interest rules.
   - **Cursor.** Reuse `manifest sync`'s per-relay coverage records with filter
     identity `private_notifications`. Query `since = high_water − 6 h − skew`,
     because NIP-59 backdating (`nip59.go:31,52`) makes a naive `since` miss
     wraps. Use ≥ 2 days if senders other than our worker are expected, since
     NIP-59 permits up to 2 days. Rely on the index's idempotency-key coalescing
     for dedup; the receiver is stateless by design
     (`notification_delivery.go:149-155`).
2. **`manifest inbox watch`** = `sync` in a loop with an interval. It is
   restart-safe because all state is in coverage plus the index. A live
   subscription is a later optimization.

**Web.** The subscription is done (S9). Remaining work:

- (a) Open wraps on the main thread through `Signer.nip44Decrypt`, since the
  worker never holds keys.
- (b) **Re-key** inbox rows by the delivery's `idempotency_key` instead of the
  wrap ID.
- (c) Apply local preferences as a filter.
- (d) Local derivation for interest rules using the existing TS evaluator.

**Relays.** Subscribe to workspace-configured relays. The wrap filter names no
repository, topic, or rule (`filter-plan.ts:234-240`). Keep it that way.

**No ack to writers (reaffirmed).** qgoh's reasoning holds and gets stronger
under (C). With local derivation, the *worker doesn't know* who was notified of
interest rules. An ack would require clients to announce "I derived X", which
publishes the recipient set the whole design exists to hide, and would restore
a coordinator-readable (or public) interest signal through the back door.
Operators get fleet health from `RunResult` counters as before.

### 3.6 Migration and deprecation of the landed coordinator-readable flow

1. **Transitional reading.** The worker keeps opening existing v1 coordinator
   seals, but after evaluator V4 lands it uses them **only for egress
   candidates**. For in-protocol interest rules it goes preference-blind
   immediately (addressed rules) and leaves interest rules to recipient
   derivation. This is the moment inbox delivery for interest rules moves to the
   client, so hpxl (B11/B12) is a **prerequisite** for flipping it.
2. **Writers re-split on next write.** `notify-prefs set` produces
   `owner_interests` (always, if any interests exist) plus a v2 `sealed_interests`
   only when an egress route covers an interest rule.
   `NOTIFY_PREFS_REQUIRE_COORDINATOR` changes meaning: require `--coordinator` only
   when the document has egress-covering routes. Plaintext refusal
   (`notification_prefs_plaintext_refused`) stays the default direction.
3. **Report.** Per-pass counters: `legacy_full_coordinator_seals` and
   `sealed_v1_remaining`.
4. **History.** Historical revisions sealed to the coordinator stay on relays
   until entity-revision compaction ships (qusu defers the sweep). If the
   coordinator key is later compromised, that history is readable. Rotate the
   coordinator key after the re-split completes so the old ciphertexts are bound
   to a key that is then retired. This is the one argument for eventually doing
   kk4q even without its triggers.
5. **Daemon without egress.** `RequireDecrypterForSealed` refusal
   (`notify_daemon.go:97-105`) applies only when **egress-scoped** seals are
   indexed. An inbox-only deployment runs with no decrypter at all.

### 3.7 Components that survive unchanged

So implementation beads don't re-litigate these:

| Component | File | Status |
| --- | --- | --- |
| Daemon three-lane host, backoff, shutdown | `internal/notificationworker/daemon.go` | Unchanged |
| Two-watermark CAS cursor | `worker.go:108-197` | Unchanged |
| Adapter contract, registry, bounded retry, drain | `adapter.go`, `webhook.go`, `slack.go` | Unchanged. Egress is now its sole reason for readable prefs. |
| `WrapPublisher` / `OutboxWrapPublisher` | `submit.go:23`, `wrap_publisher.go` | Unchanged |
| NIP-59 wrapper and recipient-only tag discipline | `internal/nostr/notification_delivery.go` | Unchanged |
| `Receiver` / `NotificationDeliveryReceiver` / `IngestUnwrappedDelivery` | `submit.go:117-155`, `indexer/notification.go:529` | Unchanged; hpxl wires them |
| Grant-backed `ReadAuthority` + `RootResolver` | `internal/notificationauthority/authority.go` | Unchanged. Also used for addressed and egress. |
| `SigningSubmitter` | `submit.go:36-110` | Unchanged |
| `Decrypter` interface | `notification_preferences_seal.go:44-50` | Unchanged; new implementation only |
| Timer lanes, SLA facts | `timer_*.go`, `customer_timer_facts.go` | Unchanged (egress family) |
| Pure evaluator structure and precedence | `internal/notification/evaluate.go` | Unchanged except the V4 rule-revision pin set and the preference-blind mode |
| Worker grant check, fail-closed boot | `notify_daemon.go:190-213` | Unchanged |
| `inbox derive` | `notify_cli.go:298` | Unchanged except signer-based owner open |

**Changes:** the seal schema (v2 + `owner_interests`), `facts.go`'s
preference-open branch (egress scoping, per-reference drop, memo),
`ValidateNotificationPrefsCoordinator` / `PinnedNotificationPrefsCoordinator`
(policy projection), the daemon capability dispatch (bunker scheme), and the
evaluator pin set.

---

## Open questions for the owner

1. **Default in-protocol mode = (C) recipient-side derivation**, with (B) fan-out
   as opt-in per team. Confirm.
2. **mv8c read-time behavior:** per-reference drop instead of whole-document
   disable (S8). Confirm. This reverses part of mv8c's closure.
3. **NIP-01 tie-break** (S4): align with NIP-01 (lowest ID) or document the
   divergence?
4. **hpxl CLI naming:** `inbox sync` / `inbox watch`, with `watch` = sync-in-loop.
   Confirm before B11.
5. **Canary `sign_event` probe at boot:** production-required, or opt-in?

---

## Recommended bead decomposition

Ordered by dependency. "Closes" names the parked bead each resolves.

| # | Title | Type | Depends on | Notes |
| --- | --- | --- | --- | --- |
| B1 | Fix `ValidateNotificationPrefsCoordinator` comparing against the retention-policy projection (S3); unify local/remote pin verification | bug | — (interim: verify via `PolicyLoader`); final form after B2 | P1-ish: breaks `--coordinator` in any repo with a retention policy |
| B2 | `EntityPolicy` index projection + persisted revision floor; `PolicyLoader` consults the floor | feature | — | §1.3 |
| B3 | NIP-01 tie-break decision for `replaceableEntityWins` / `PolicyLoader` (S4) | task | owner Q3 | Projection-digest change if flipped |
| B4 | Seal v2: bind `(owner, repository, recipient)`; accepted-coordinator set with grace; v1 read compat; `sealed_v1_remaining` counter | feature | B2 | **Closes jlo8** (premise invalid per S1) |
| B5 | `BunkerCoordinatorDecrypter`: `bunker://` capability scheme, stable client key, `get_public_key == pin`, canary, per-process decrypt memo, 40,960 B seal ceiling + tripwire | feature | — | **Resolves kk4q's primary ask** |
| B6 | Deprecate and remove unauthenticated `POST /decrypt` (S5) | task | B5 | Warn → refuse → delete + amend §S1b |
| B7 | Operator runbook: Signet `policies.toml` for the coordination identity; Frostr readiness checklist (igloo-server per-client policy, FROSTR v2) | docs | B5 | §2.2 gates |
| B8 | Evaluator V4 (Go + TS): inbox rule revisions omit preference pins; preference-blind addressed mode | feature | owner Q1 | §3.2 coalescing |
| B9 | Preferences schema: `owner_interests` self-seal + egress-scoped `sealed_interests`; writer re-split; oie3 guard scoped to egress; `inbox derive` opens via signer | feature | B4 | §3.4 |
| B10 | mv8c follow-up: per-reference drop at read time; pinned generation (S8) | bug | owner Q2 | |
| B11 | **hpxl (Go):** `manifest inbox sync` + `inbox watch`; inbox relays config; coverage cursor with NIP-59 lookback | feature | B8 | **Closes hpxl** (with B12) |
| B12 | **hpxl (web):** open notification wraps via signer, re-key by delivery idempotency key (S9), local filter, local derivation | feature | B8 | |
| B13 | View-intent subscription privacy design (S12) | design | B9 | |
| B14 | Optional per-team preference-blind fan-out ("thin-client assist"), default off | feature | B8, B11 | Deferred; build only on demand |
| B15 | Worker cut-over: interest rules egress-only; `RequireDecrypterForSealed` scoped to egress seals; legacy counters | feature | B8, B9, B11, B12 | §3.6 step 1 |
| B16 | kk4q re-scoped: "separate notification coordinator so the root can go threshold". **Deferred with triggers** (§2.3) | feature | — | Keep kk4q open with narrowed text, or supersede |
| B17 | Post-re-split coordinator key rotation to retire historical coordinator ciphertexts | task | B15, B4 | §3.6 step 4 |

**Critical path to hpxl:** B8 → B11/B12 → B15. **Critical path to production
sealed egress:** B5 (independent) → B1/B2 → B4 → B9.

---

## Sources

- FROSTR org and maturity banner: https://github.com/FROSTR-ORG
- bifrost (threshold ECDH `node.req.ecdh`): https://github.com/frostr-org/bifrost
- bifrost-rs ("Beta"): https://github.com/FROSTR-ORG/bifrost-rs
- igloo-server (FROSTR server signer): https://github.com/FROSTR-ORG/igloo-server
- NIP-46: https://github.com/nostr-protocol/nips/blob/master/46.md
- NIP-44: https://nips.nostr.com/44
- Signet (local): `../nostrc/signet/policies.toml.example`, `src/policy_store.c`
