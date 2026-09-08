# Blob forward-secrecy policy (nostrig-t0ph)

Status: **recommendation, no code.** Decides the open question item 5 of
[attachment encryption](attachment-encryption.md) named as "the single most
important thing for the follow-up to decide". Extends
[content encryption boundary](content-encryption-boundary.md),
[task content encryption](task-content-encryption.md) and
[epoch key custody](epoch-key-custody.md).

## Scope

The finding under review, verbatim from the `nostrig-f25a` brief:

> a blob is NEVER re-sealed unlike memories or task fields. A member removed at
> epoch N+1 keeps the epoch-N key and can still read every attachment uploaded
> before their removal for as long as the blob exists. Forward secrecy is
> genuinely weaker for immutable bytes than for prose.

Four candidates were offered: (a) accept and document, (b) re-encrypt on
rotation, (c) delete blobs on removal, (d) attachment expiry policy.

**The conclusion is (a), hardened — and it arrives by a different route than the
brief expected, because two of the brief's premises do not survive contact with
the code.** Read the Surprises section first; it changes what the question is.

## 1. Surprises — where the code contradicts the brief

### Surprise 1: there is no blob path to trace

There is no upload, no download, no storage, and no `internal/blob`. A grep for
`Attachment|Blob` across `internal`, `cmd` and `sdk` returns nine files, all of
them import/interchange vendor mappers (`internal/importinterchange/asana.go`,
`vendor.go`, `forge.go`, `shortcut.go`, `interchange.go`, plus tests and
`cmd/manifest/import_file_cli.go`). None of them move bytes.

What exists is the **reference** layer only: `protocol.TaskArtifact` (kind, url,
sha256, media_type, size_bytes, name), validated at
`internal/materializer/sets.go:112` (`validateArtifact`) and
`internal/materializer/sets.go:129` (`validateArtifactReference`), with a
parallel Beads-shaped check at `internal/taskmodel/model.go:648`
(`validateArtifacts`, which requires the URL to end in its own sha256).

`attachment-encryption.md` states this outright: attachment **references**
exist, attachment **bytes** are greenfield; the vendored
`fiatjaf.com/nostr/nipb0/blossom` client has no first-party importer. Today
attachments are entirely plaintext, and the acceptance suite asserts that
(`privacy_test.go`, "an attachment is a plaintext reference, and the reference
leaks").

So the finding is not a defect in shipped code. It is a **design constraint on
work that has not started**, and it should be recorded as a decision rather than
filed as a vulnerability.

### Surprise 2: memories and task fields are not re-sealed either

The brief's comparative claim — "NEVER re-sealed *unlike* memories or task
fields" — is false, and the code says so in a comment written for exactly this
question. `internal/memory/reducer.go:271-277`:

```go
// Sealed content is copied verbatim and never re-encrypted. Re-sealing
// would draw a fresh nonce, which would change the state digest of an
// unchanged memory and make projection non-deterministic.
if payload.Sealed != nil {
    sealed := *payload.Sealed
    snapshot.Sealed = &sealed
}
```

The reducer copies `payload.Sealed` by value into the snapshot and then computes
`snapshot.StateDigest` over it (`reducer.go:290`,
`protocol.MemorySnapshotStateDigest`). Re-sealing on rotation would draw a fresh
NIP-44 nonce, changing the ciphertext, changing the state digest, and making two
honest nodes reducing the same history disagree. Determinism of the projection
is load-bearing; re-sealing is incompatible with it.

There is no re-seal path anywhere: a repo-wide search for
`reseal|re-seal|rotate.*seal` finds only this comment and a backup test helper
(`internal/backup/compaction_test.go:603`). Rotation touches team *policy*
(`internal/teampolicy/reducer.go:232`, `EpochRotationEventID`) and key
distribution/custody (`internal/epochcustody/custody.go`), never content.

**A blob sealed under epoch N is in exactly the same position as a memory
sealed under epoch N.** Blobs are not a weaker case. They are the same case,
and the same decision already governs them.

### Surprise 3: the "immutable record" that (c) would break isn't the blob

The brief frames (c) as breaking "the immutable-record property Manifest
promises". The property Manifest actually holds is over **signed events and
their projections**, not over bytes on a third-party Blossom server. And
Manifest has already decided, in `relay-history-gc.md` (status: complete), that
retained history may be *deleted* under a signed retention policy, made safe by
checkpoints that carry the deleted contribution forward. Deletion under policy
is an established Manifest pattern, not a taboo.

`attachment-encryption.md` §"What a future implementation needs" item 2 already
reserves this: "a blob outlives the operation that references it; deciding when
an encrypted blob may be deleted is **policy, not plumbing**."

So (c) and (d) are not blocked by an immutability commitment. They are blocked,
if at all, by something weaker: `TaskArtifact.SHA256` and the URL binding
guarantee that *if* the blob is fetchable it is the right blob — they do not
guarantee it stays fetchable. A dead attachment link is already representable.

## 2. What Manifest actually promises

The promise is written down, twice, and it is narrower than the brief assumes.

`content-encryption-boundary.md:177`:

> **Forward secrecy against removal.** Content sealed under epoch N+1 is
> unreadable to a member removed at epoch N+1.

`task-content-encryption.md:173` repeats it and says it is proved end to end
against a real rotation with the removed member trying the key it legitimately
kept.

And `docs/investigations/team-epoch-three-client-prototype.md:19` states the
complement as a design position, not a gap:

> It does not prove forward secrecy for **past** epochs. Revocation is
> **forward-only by design**: a removed member keeps whatever it already
> decrypted.

That is the whole answer to the policy question. **Manifest promises
forward-only revocation. It has never promised that removal retracts access to
content the member could already read.** A removed member who cached a sealed
memory body under epoch N can read it forever; the same member reading an
epoch-N blob is not a new exposure class, it is the documented one.

The brief's phrase "forward secrecy is genuinely weaker for immutable bytes" is
therefore imprecise. The *guarantee* is identical. What differs is the
**practical window**: a cached memory requires the member to have fetched and
retained it before removal, while a blob left on a public Blossom server can be
fetched *after* removal, on demand, for as long as it is hosted. That is the
real delta, and it is an availability delta rather than a cryptographic one.

## 3. Which options survive the existing commitments

| Option | Verdict | Reason grounded in this repo |
|---|---|---|
| (a) accept and document | **Survives, and is already the shipped semantics** | Identical to the memory/task-prose decision at `memory/reducer.go:271`; matches the forward-only commitment in the three docs above. |
| (b) re-encrypt on rotation | **Contradicts an existing commitment** | Not the cost — the determinism rule. Re-sealing draws a fresh nonce and changes the state digest. It also cannot recover the past: the old ciphertext was public and the removed member may have already fetched it. It buys nothing against the stated threat model. |
| (c) delete on removal | **Permitted, but wrong shape** | Not blocked by immutability (see Surprise 3), but it makes removal of one member destroy an artifact for the whole team, and it is unenforceable — a public Blossom blob may already be mirrored. |
| (d) expiry policy | **Survives, with precedent** | `MemoryAppendPayload.ExpiresAt` / `MemorySnapshotV1.ExpiresAt` already exist (`internal/protocol/memory.go:118,161`) and are enforced at read time (`internal/memory/query.go:110,327`). Bounded exposure is an established Manifest idea for sealed content. |

(b) is the only one ruled out on principle. (c) is ruled out on judgement.

## 4. Cost of (b), for the record

Cheap to state, because rotation currently iterates **nothing**. Rotation is a
team-policy event (`internal/teampolicy/reducer.go:232`) plus key redelivery
(`epochcustody`); it does not walk memories or task fields, because it does not
need to — they are never re-sealed. There is no existing loop to extrapolate
from.

Implementing (b) would mean introducing that loop for the first time, for the
largest content family, and it would require: a key-holding client (relays and
the indexer are keyless by design), download-decrypt-reencrypt-reupload of every
attachment ever, per rotation, at full blob size with no streaming path
(`nip44.Encrypt` takes a `string` and builds padded + ciphertext + base64 copies,
so peak memory is several times file size); a new Blossom address per re-seal,
because a fresh nonce changes the ciphertext digest, so every `TaskArtifact.url`
and `sha256` in history becomes stale; and therefore a rewrite of signed,
immutable operations — which really is impossible. **(b) is not expensive. It is
architecturally unavailable.** That finding is stronger than a cost estimate.

## 5. Adjacent defects noticed, not fixed

Listed for the orchestrator to file; none are touched here.

1. **`size_bytes` is exact, not bucketed** (`protocol.TaskArtifact`). NIP-44
   pads sealed prose to power-of-two buckets specifically to blunt length
   fingerprinting; the artifact reference then publishes the exact byte count
   beside it. Sealing the bytes without bucketing `size_bytes` gives back most
   of what padding bought.
2. **`name` is plaintext in the operation.** `northgate-term-sheet.pdf` leaks
   its subject exactly as a memory key does.
   `attachment-encryption.md` already says `name` should move inside the sealed
   descriptor; nothing enforces that yet.
3. **No plaintext-digest binding exists.** `TaskArtifact.SHA256` must hold the
   *ciphertext* digest for keyless validation, so any member can seal arbitrary
   bytes under the shared key and the reference still validates. The
   `AttachmentContentV1` sketch's `plaintext_sha256` is the fix and is unbuilt.
4. **NIP-44 length-extension branch is unvectored above 64 KiB.** Named in
   `attachment-encryption.md`; attachments are the first family that would
   exceed the conformance-vector range, and they would exceed it by default.
5. **No retention owner for blobs.** `relay-history-gc.md` gives events a
   retention policy and a signed compaction record. Blobs have neither, so today
   nothing would ever collect an orphaned attachment even in the plaintext case.

## 6. Recommendation — (a) hardened with (d), stated as option (e)

**Adopt (a) as the normative decision, and pair it with a bounded-exposure
mechanism from (d) offered as a per-attachment opt-in rather than a global
policy.**

Rationale, against what Manifest actually promises:

- (a) is not a concession, it is **consistency**. The identical decision is
  already made for memories and task prose, for a determinism reason that
  applies unchanged to blobs. Choosing anything else for attachments would make
  attachments the inconsistent family.
- Revocation is forward-only by written commitment. (a) is what that commitment
  *means* when applied to bytes; documenting it is the whole of the work.
- (d) addresses the one genuine delta — post-removal *fetchability* of a
  still-hosted blob — without touching the crypto or the CRDT. Per-attachment
  and opt-in, because a global expiry would silently break long-lived evidence
  links, and because the memory precedent (`ExpiresAt`) is already per-record
  rather than per-team.
- (b) is unavailable (§4). (c) is over-broad and unenforceable (§3).

### Implementation shape, for the follow-up bead

This is a **documentation-first** change; almost none of it is code, and none of
it should land before the Blossom transport (`attachment-encryption.md` item 1).

- `docs/designs/attachment-encryption.md` — replace item 5 of "What a future
  implementation needs" with the decision: blobs are sealed once under the epoch
  current at upload and never re-sealed, for the determinism reason at
  `memory/reducer.go:271`; forward-only revocation applies, per
  `content-encryption-boundary.md:177`.
- `docs/designs/content-encryption-boundary.md` — add to the "Not defended,
  deliberately" list: an epoch-N blob remains readable to a member removed at
  epoch N+1 for as long as it is hosted, and unlike cached prose it is fetchable
  on demand after removal.
- `protocol` (`AttachmentContentV1`, when it is written) — carry `epoch` in the
  sealed descriptor as the sketch already does, and add an optional
  `expires_at` mirroring `MemoryAppendPayload.ExpiresAt`
  (`internal/protocol/memory.go:118`).
- Blob retention/GC — extend the `relay-history-gc.md` retention engine to
  cover blob deletion at expiry, reusing its signed-record pattern. Largest
  piece, and it belongs to the transport bead, not this one.
- Acceptance — extend the existing `privacy_test.go` attachment assertion so it
  states the retained-access property rather than only the plaintext one, so the
  day someone implements re-sealing the test tells them why not to.

Nothing here should block the transport work. The decision is that there is
nothing extra to build for forward secrecy — only something to write down.
