# Content encryption boundary (nostrig-4tlr)

Status: partial — memory content lands here; task, attachment and search content
are deferred to named follow-up beads and remain plaintext.

## The sentence this exists to make true

Phase 2 promised "removed members cannot decrypt future private events". What it
proved (`test/acceptance/team.TestRemovedMemberIsExcludedFromTheNextEpoch`) is
that a removed member is absent from the next epoch's recipient set and cannot
open the next epoch key. Since no consumer encrypted anything under that key,
"future private events" meant *the epoch key itself*. The key was a lock with
nothing behind it.

This document decides what goes behind the lock, and in what order.

## The boundary

Every native V3 write is a `protocol.Operation` whose `Content` is the JSON of
that struct. The struct splits cleanly in two, and the split is the boundary:

**Stays plaintext — structural.** `schema`, `domain`, `op`, `repository`,
`policy`, `policy_event_id`, `targets`, `task_id`, `parents`,
`base_checkpoint`, `grant`, `workflow`, `field`, `element_id`,
`observed_adds`, `edge_id`. Every one of these is read by a party that does not
and must not hold the epoch key: relays route on tags derived from them,
the authorization layer decides on `policy`/`grant`/`repository`, and the CRDT
merge orders events by `parents` and resolves per `field`/`element_id`. Encrypt
any of them and the system stops working for the members who are still in it.

**Becomes ciphertext — content.** The human-authored payload carried in
`value`, and only the sub-fields of it that are genuinely prose. Not `value`
wholesale: `value` also carries identity and typing that the keyless validator
must check (see below).

So the unit of encryption is a **sealed sub-object inside the typed payload**,
not the operation envelope and not the whole `value`.

## Wire form

`protocol.SealedContentV1` (`manifest.sealed-content.v1`):

```json
{ "schema": "manifest.sealed-content.v1",
  "team": "<team entity coordinate>",
  "epoch": 7,
  "ciphertext": "<base64 NIP-44 v2 payload>" }
```

`ciphertext` is produced by `nip44.Encrypt(plaintext, epochKey)` — the epoch key
is used directly as the NIP-44 *conversation key*, which is what that parameter
already is: 32 bytes of symmetric key material. No ECDH is performed, because
there is no pair; the group key is the shared secret, and it was distributed
under NIP-59 by the machinery jfn already proved.

`team` and `epoch` are plaintext on purpose. A member needs to know *which* key
to try before trying it, and a member who has been removed learns nothing from
them that the public rotation event did not already say.

### Keyless validation

Relays, indexers and every node that lacks the key still validate the event.
They validate the *frame*: schema string, well-formed team coordinate, epoch
>= 1, and `ciphertext` structurally a NIP-44 v2 payload (base64, version byte 2,
long enough to carry nonce + length prefix + MAC). That is exactly the guard
`validNIP44Payload` already applies to epoch-key distribution, and it is what
stops a client from writing plaintext into a field the schema calls ciphertext.

### Binding — the AAD substitute

NIP-44 v2 has no associated data. Two memories in the same team and epoch are
sealed under the same key, so a *member* could lift the ciphertext out of one
signed operation and splice it into another they sign themselves, re-attributing
someone else's content to a different memory key or owner. The outer signature
does not prevent this; it only proves who did it.

So the binding is carried **inside** the plaintext:

```json
{ "schema": "manifest.memory-content.v1",
  "repository": "...", "memory_id": "mem-...", "team": "...", "epoch": 7,
  "title": "...", "body": "...", "tags": [...] }
```

`Open` verifies all five binding fields against the envelope it was found in and
fails if any disagree. A splice decrypts and is then rejected. This is AAD
implemented in the plaintext rather than in the cipher, and it is the reason the
sealed plaintext is a typed object and not a bare string.

## Search — the decision

Two options were on the table: (a) a separate encrypted search index shared with
the epoch, so removed members lose search too; or (b) search stays local and
plaintext, derived from content the member already decrypted.

**(b) is chosen.** It is also what the frozen inventory already declared
("Private search is client-side after decryption; no server-side encrypted
search is offered"), so this makes the code agree with the row rather than the
other way round.

The consequence is concrete and is not hidden: `memory_projections` holds the
sealed snapshot, so `normalized_search_text` for a sealed memory is derived from
its **key alone**. Sealed memories are not findable by title or body through the
index. A local decrypted search surface is deferred (follow-up bead). The
alternative — indexing decrypted text into the shared projection — would put the
plaintext straight back on disk and forfeit the whole exercise.

## What lands now, and why memory first

Memory. Not because it is the largest surface but because the extension point
was already cut for it: `MemorySensitivity` is a frozen five-value vocabulary in
which `private`, `secret` and `encrypted-required` are *reserved and rejected*,
and `PackPrime` already fails closed on them. Landing encryption is therefore a
matter of making the reserved values mean something, not of inventing a
mechanism. Nothing that currently works changes shape.

Rules for a sealed memory (`sensitivity` not in {public, internal}):

- `sealed` is required; `title`, `body` and `tags` must be **absent** from the
  wire — absent, not empty, so `"title": ""` is a rejection rather than a
  loophole.
- `scope` must be `team`, and `sealed.team` must equal `scope_ref`. There is no
  epoch key for a personal, agent or repository memory, so sealing one would be
  sealing under a key nobody agreed on.
- the key must be explicit. Auto keys are `"auto-" + sha256(title||body||...)`,
  which is a plaintext-derived digest published in the clear: an attacker with a
  guess could confirm it. Sealed memories may not use one.
- a `forget` tombstone forbids `sealed`, as it already forbids `title`/`body`.

Backward compatibility is total: `public` and `internal` memories keep the exact
wire they have today and are still rejected if they carry `sealed`.

## Deferred, with names

- ~~**Task content**~~ — landed partially (`nostrig-bs6q`,
  [design](task-content-encryption.md)). Five prose fields seal. The premise
  recorded here was wrong in a way worth keeping visible: `element_id` is not
  the label string, it is `sha256("set" ‖ 0 ‖ field ‖ 0 ‖ value ‖ 0)` — a
  *public digest of* the label, which makes it a confirmation oracle for a
  guessable vocabulary rather than merely an identity problem. Set-valued fields
  are refused on four proved grounds. `title` is refused too, and for a reason
  nobody predicted: the frozen Beads-compatible projection requires a plaintext
  title and holds no epoch key.
- **Attachments** — needs encrypted Blossom objects, a different mechanism.
  Investigated and still deferred (`nostrig-f25a`,
  [design](attachment-encryption.md)): the byte pipeline is greenfield — the
  vendored Blossom client has no first-party importer, and nothing in the tree
  uploads, downloads or stores a blob. The CRDT layer, by contrast, is already
  correct, because the evidence OR-set is keyed by the attach event's ID rather
  than by a content digest. That design names two amendments to the mechanism
  this line assumed (encrypted blobs defeat content-addressed dedup; the
  plaintext digest must move inside the binding) and one question the memory
  precedent does not answer: a blob is never re-sealed, so a removed member
  keeps access to every attachment from before their removal.
- **Search over sealed content** — the local decrypted index described above.
- **`PackPrime` over sealed memories** — prime runs over the projection, which
  holds ciphertext; wiring key custody into prime is its own change. Until then
  prime continues to fail closed, which is the pre-existing behaviour.

Landed since:

- **Epoch-key custody in the CLI** (`nostrig-d7ar`, [design](epoch-key-custody.md)).
  `--sensitivity private` was refused for want of a key, because
  `TeamKeyReceiver` had no production caller at all. It has one now:
  `manifest grant sync-keys` unwraps the deliveries addressed to this workspace
  and seals each epoch key to the workspace's own signer in
  `.manifest/epoch-keys.json`. That document names two things this raised — the
  one-hour delivery expiry set by `grant rotate-key`, and sealing under the
  newest epoch *held* rather than the team's current one.

## How this could still leak — enumerated

Defended:

- **Content at rest on relays.** Title, body and tags of a sealed memory are
  ciphertext everywhere outside a holder of the epoch key.
- **Forward secrecy against removal.** Content sealed under epoch N+1 is
  unreadable to a member removed at epoch N+1, by exactly the argument jfn
  already proved for the key — now with something behind it.
- **Cross-record splicing.** Defeated by the in-plaintext binding above.
- **Nonce reuse across a shared key.** NIP-44 v2 draws a fresh 32-byte random
  nonce per message and derives message keys from (conversation key, nonce), so
  many senders under one group key is safe; there is no counter to collide.
- **Length disclosure, coarse.** NIP-44 v2 pads to power-of-two-derived buckets,
  so ciphertext length reveals a size bucket rather than a byte count.
- **Accidental serialization of the key.** `TeamEpochKey` still implements no
  `String`, `Format` or JSON method; the sealing API takes it by value and never
  stores it.

Not defended, deliberately, and named rather than discovered later:

- **The memory key is plaintext.** `key` is the lookup handle and `memory_id`
  is derived from it, so it cannot be sealed without losing addressability.
  A key like `incident/northgate-breach` leaks its own subject. Callers who care
  must choose an opaque key. This is the single largest residual leak.
- **Owner, scope, scope_ref, expiry and sensitivity are plaintext.** Who holds a
  memory, in which team, and how sensitive they think it is, are all visible.
  Sensitivity in particular is a self-declared label on a public field: a relay
  can enumerate exactly which records are the interesting ones.
- **Existence, count and timing.** Every write is a signed public event. The
  rate and shape of a team's memory activity is observable.
- **Length within a bucket, across many records.** Padding buckets are coarse,
  but a corpus of sealed records still yields a size distribution.
- **`source_task_ids` / `source_event_ids` stay plaintext.** They are provenance
  edges used for correlation queries; sealing them would break those queries and
  they are left in the clear knowingly. They correlate a sealed memory to the
  public tasks it came from, which is a real inference channel.
- **No decryption oracle is introduced.** `Open` returns one error value for
  every failure mode — wrong epoch, MAC failure, malformed frame, binding
  mismatch — so a caller cannot distinguish "not for you" from "tampered".
  Validation that runs *before* decryption is purely structural and identical
  for every sealed record, so it cannot be used to classify ciphertext.
