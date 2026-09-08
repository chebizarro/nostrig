# Attachment encryption via encrypted Blossom objects (nostrig-f25a)

Status: **deferred, with the design settled.** The blocker is infrastructure,
not cryptography or CRDT semantics. Extends
[content encryption boundary](content-encryption-boundary.md) and
[task content encryption](task-content-encryption.md).

## The question this had to answer first

The brief was conditional: *"Is there existing infrastructure to extend, or is
this greenfield? If greenfield, defer honestly — infrastructure design is a
scope expansion. If extendable, extend."*

The answer is **mixed, and the split is exactly the one that matters**:

| Layer | State |
|---|---|
| Attachment **references** | Exists. `protocol.TaskArtifact` (kind, url, sha256, media_type, size_bytes, name, reference), validated, content-addressed, carried by `evidence`/`patches` and by comments and checkpoints. |
| Attachment **bytes** | **Greenfield.** Nothing uploads. Nothing downloads. Nothing stores a blob. |

The `fiatjaf.com/nostr/nipb0/blossom` client is vendored, and **no first-party
file imports it** — every importer is inside `third_party/`. It arrived
transitively with the nostr library in `nostrig-uyjt` and has never been used.
There is no Blossom server config, no kind-24242 upload authorization, no
retention or GC policy, no mirroring, and no upload surface in the CLI, the API,
or the web client.

Encrypting attachment *bytes* requires the byte pipeline. The byte pipeline does
not exist. So this defers — but the deferral is worth more than "not done,"
because the analysis below removes the questions a future implementation would
otherwise have to re-litigate, and finds two things that change the design named
in the bead.

## The good news, and it is structural

**The CRDT layer is already correct for this.** `materializer.reduceEvidence`
keys the evidence OR-set by the **attach event's own ID**:

```go
addSetValue(state.sets, node, "evidence", node.context.EventID, artifactJSON)
```

Not by a digest of the artifact. That one line means attachments inherit none of
the defects [`nostrig-bs6q`](task-content-encryption.md) found for labels:

- **No confirmation oracle.** A label's `element_id` is
  `sha256("set" ‖ 0 ‖ field ‖ 0 ‖ value ‖ 0)` — a public digest of the very
  value it would hide. An evidence `element_id` is a signed event ID, which
  commits to nothing an attacker can guess.
- **Nondeterministic ciphertext is harmless to identity.** Sealing a label
  splits one label into two set elements that never converge, because identity
  is derived from the value. An attachment's identity is fixed at signing time,
  before any ciphertext exists.
- **Removal keeps working.** `set/remove` names observed add dots (event IDs),
  and the `isEvidenceAttach` branch in `removeSetDots` already accepts
  `elementID == dot` for evidence. A remover needs no plaintext.

So when the byte pipeline exists, the merge layer needs no change. That is the
opposite of the situation for labels, and it is why this defers to *"build the
transport"* rather than to *"solve the CRDT problem."*

## The bad news: two findings that change the bead's design

The bead proposed: *"encrypt attachment bytes with the epoch key, store on
Blossom, reference via signed op with the decryption binding inside plaintext."*
Two measurements say that needs amending.

### 1. Encrypted blobs defeat content-addressed deduplication

Blossom addresses a blob by the SHA-256 **of the stored bytes**. NIP-44 v2 draws
a fresh random nonce per message — correctly, and it is what makes a shared group
key safe. The consequence is measured, not argued: the same file encrypted three
times under **one** epoch key produced **three distinct Blossom addresses**.

Deduplication is the central economic property of content-addressed blob
storage. Encrypting under a per-message nonce destroys it. Every re-upload,
every mirror, every member who attaches the same file is a fresh full copy, and
storage grows with attach events rather than with distinct files.

This is a real cost, not a bug to fix, and it must be *decided* rather than
discovered when the storage bill arrives. The alternatives each trade something:

- **Accept it.** Simplest, honest, and the safe default. Storage grows with
  attaches.
- **Convergent encryption** (derive the nonce from the plaintext, e.g.
  `HKDF(epoch key, sha256(plaintext))`). Restores dedup exactly, and reintroduces
  the confirmation oracle in a new place: identical ciphertext proves identical
  plaintext to anyone watching, so an attacker with a candidate file can confirm
  it. This is the same defect 4tlr refused for auto memory keys and `bs6q` proved
  for labels, and it should be refused here for the same reason.
- **Per-repository dedup above the cipher**, keyed by plaintext hash held only
  by key-holders. Recovers most of the benefit without the oracle, and is
  meaningfully more machinery.

Recommendation: **accept the loss**, and record it, rather than buy dedup with a
confirmation oracle.

### 2. Nothing on the wire attests the decrypted bytes

`TaskArtifact.SHA256` must hold the **ciphertext** digest, because that is what
the Blossom URL's final path segment is and what
`materializer.validateArtifact` (and `taskmodel.validateArtifacts`, which
requires the URL to end in its sha256) check. A keyless relay can therefore
verify it fetched the blob it was pointed at — which is right and must stay.

But the *plaintext* digest then appears nowhere. A holder who decrypts has the
NIP-44 MAC, which proves the ciphertext was produced by a holder of the epoch
key and was not tampered with — and that is genuinely most of what is needed.
What it does not prove is that this is the file the author meant: any member can
seal any bytes under the shared key.

So the sealed plaintext must carry the plaintext digest alongside the binding:

```json
{ "schema": "manifest.attachment-content.v1",
  "repository": "...", "attachment_id": "<attach event id>",
  "team": "...", "epoch": 7,
  "plaintext_sha256": "...", "media_type": "...", "name": "..." }
```

`attachment_id` is the attach event's ID, which is also the OR-set element id —
so the binding names the record by the same identity the merge uses, exactly as
`memory_id` and `task_id` do in the two landed designs. The `field` member that
`TaskContentV1` needed is unnecessary here: an attachment is one blob, so there
is no sibling field to splice it into.

Note this descriptor is small and goes **in the operation**, while the encrypted
bytes go **on Blossom**. That split is forced: a 1 MiB attachment encrypts to a
1,398,196-byte base64 payload against `MaxOperationBytes = 65536`. The event can
only ever carry the reference.

## A vendored-library risk worth naming

The vendored `nip44.Encrypt` has a branch for plaintext ≥ 2^16 bytes that writes
a 32-bit length at offset 2 and zeroes the 16-bit length at offset 0; `Decrypt`
reads the 16-bit length and falls back to the 32-bit one when it is zero. It
round-trips within this tree — measured at 1 KiB, 64 KiB, 1 MiB and 5 MiB.

The official NIP-44 conformance vectors in the same package stop at exactly
65535 bytes (`TestCryptLong001`, `TestCryptLong002`). **The extended branch has
no vector coverage**, so any blob this tree produces above 64 KiB is encrypted
by a path no cross-implementation test exercises, and may not be readable by a
different NIP-44 library.

For memory and task content this never mattered — `MaxSealedContentBytes` is
48 KiB, comfortably inside the vectored range. Attachments are the first content
family that would leave it, and they would leave it by default. A future
implementation should either bound attachment plaintext to the vectored range
and chunk above it, or adopt an explicit chunked construction rather than
relying on an untested length extension.

There is also a memory profile: `Encrypt` takes a `string` and builds padded,
ciphertext and base64 copies, so peak memory is several times the file size with
no streaming path.

## What a future implementation needs, in order

1. **Blossom transport** — server configuration, kind-24242 upload
   authorization, upload/download/mirror, failure and retry semantics. The
   scope expansion this bead defers.
2. **Retention and GC** — a blob outlives the operation that references it;
   deciding when an encrypted blob may be deleted is policy, not plumbing.
3. **Chunking** — see the vendored-library risk above.
4. **`AttachmentContentV1`** and its seal/open pair, mirroring the two landed
   designs. Small, and the last step rather than the first.
5. **Epoch rotation for blobs** — a blob sealed under epoch N stays sealed under
   epoch N forever. Unlike a memory or a task field, nobody rewrites it. A
   member removed at epoch N+1 keeps the epoch-N key and can therefore still
   read every attachment uploaded before their removal, for as long as the blob
   exists. Content encryption gives forward secrecy for *new* content; for blobs
   that guarantee is weaker than for prose, because the bytes are immutable and
   re-sealing them is a deliberate, separate operation. **This is the single
   most important thing for the follow-up to decide**, and it is the one place
   where the memory precedent does not transfer.

## Leaks — what is defended today, which is nothing

Attachments are entirely plaintext, and the acceptance suite now asserts it
(`privacy_test.go`, "an attachment is a plaintext reference, and the reference
leaks") rather than describing it, so the day this changes the test fails.

Named leaks in the current state:

- **The bytes.** Whatever the URL points at, in the clear, to anyone who can
  fetch it. Blossom servers are typically unauthenticated for reads.
- **The filename.** `TaskArtifact.Name` travels in plaintext operation content.
  `northgate-term-sheet.pdf` leaks its own subject, exactly as a memory key does.
- **Media type and exact size.** `media_type` and `size_bytes` are plaintext, and
  `size_bytes` is exact rather than bucketed — a stronger fingerprint than the
  NIP-44 padding buckets that protect sealed prose.
- **The reference graph.** Which task an attachment belongs to, who attached it,
  and when, are all public.

And when this does land, these will remain, because they are properties of the
reference rather than of the bytes:

- Existence, count, timing and attribution of attachments.
- Approximate size, from the blob's own length on the Blossom server.
- The plaintext filename, unless `name` moves inside the sealed descriptor —
  which it should, and which is why `name` appears in the sketch above.
