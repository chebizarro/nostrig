# NIP-44 plaintext above the vectored range (nostrig-jy0r)

**Status:** design / recommendation. No code change proposed in this document
beyond one guard and one comment; see "Recommendation".

**Scope:** what `nip44.Encrypt`'s `plaintext >= 2^16` branch actually does,
whether Manifest needs it, and which of chunking / upstream vectors / our own
conformance suite is the right answer. Raised by
`docs/designs/attachment-encryption.md` (nostrig-f25a), "A vendored-library risk
worth naming".

---

## 1. What the branch actually does

`third_party/fiatjaf.com/nostr/nip44/nip44.go`, `Encrypt`:

```go
padding := calcPadding(size)
var padded []byte

if size < (1 << 16) {
    padded = make([]byte, 2+padding)
    binary.BigEndian.PutUint16(padded[0:2], uint16(size))
    copy(padded[2:], plain)
} else {
    padded = make([]byte, 6+padding)
    binary.BigEndian.PutUint32(padded[2:6], uint32(size))
    copy(padded[6:], plain)
}
```

f25a's description is correct in substance and worth stating precisely. The
extended path does **not** write a bare 32-bit prefix; it writes a **six-byte
header**:

| offset | bytes | value on the extended path |
| --- | --- | --- |
| 0..2 | 2 | left as zero — this is the *sentinel*, never written explicitly |
| 2..6 | 4 | big-endian `uint32` plaintext length |
| 6.. | | plaintext, then padding |

`Decrypt` is the mirror:

```go
unpaddedLen := int(binary.BigEndian.Uint16(padded[0:2]))
offset := 2
if unpaddedLen == 0 {
    unpaddedLen = int(binary.BigEndian.Uint32(padded[2:6]))
    offset = 6
}
```

The discriminator is therefore "the spec's 16-bit length field reads as zero".
That is only unambiguous because `Encrypt` refuses `size == 0` outright
(`"plaintext can't be empty"`), so a zero 16-bit length can never legitimately
occur on the standard path. It is a self-consistent encoding. It is also
entirely invented.

### Is it in the spec?

**No.** NIP-44 v2 specifies a 2-byte big-endian `plaintext_length` and a valid
plaintext range of **1 to 65535 bytes**. There is no 32-bit form, no zero
sentinel, and no defined behaviour for a longer plaintext. The reference
implementation agrees and is *strict about it* — `nostr-tools`, which this
repository vendors under `web/node_modules/.../nostr-tools/lib/esm/nip44.js`:

```js
var maxPlaintextSize = 65535;
...
throw new Error("invalid plaintext size: must be between 1 and 65535 bytes");
```

This upgrades f25a's finding materially. The extended branch is not merely
*untested against cross-implementation vectors*; it is **provably unreadable by
the reference implementation that ships inside this same repository's web
client**. There is no vector gap to close, because there is no conformant
counterpart to be conformant with. A payload from this branch fails
`nostr-tools` at the length check before any MAC or key work.

### Is it ours?

**No — it is upstream's.** `third_party/README.md` states the fork carries
exactly one local change, the `Subscription.dispatchEvent` locking patch in
`gonostr-subscription-race.patch`, and that this is verified mechanically by
`make nostr-fork-verify`, which re-downloads the pinned release, re-applies the
patch, and diffs. `nip44.go` is untouched by us. Consequences:

* We cannot "just fix it" in tree. Editing `nip44.go` directly is explicitly
  forbidden by `third_party/README.md` and would fail fork verification.
* Any change to that file must become a second patch file, and the bar
  `third_party/README.md` sets for a patch is that it "stays submittable
  upstream". A patch that deletes a working upstream feature is a harder sell
  than a patch that fixes a race.
* We therefore should not plan around modifying it. We should plan around **not
  calling it**.

---

## 2. Where the 65535 ceiling appears in this tree

Three places, and only the third is authoritative:

1. **Test vectors.** `nip44_test.go` `TestCryptLong001` and `TestCryptLong002`
   use `65535`; `TestCryptLong003` uses `16383`. These are the official NIP-44
   conformance vectors transcribed into Go table tests. The largest is exactly
   65535. Nothing above it is covered — the extended branch has **zero** test
   coverage in the vendored package, official or otherwise.
2. **Code.** The `1 << 16` comparison in `Encrypt`, and the implicit sentinel in
   `Decrypt`. No comment explains either.
3. **Spec / reference implementation.** 1..65535 is the *spec* bound, not merely
   the largest vectored size. The vectors stop at 65535 because 65535 is the
   maximum legal input, not because the vector authors got tired.

That distinction is the whole answer to this bead. If 65535 were merely the
largest *tested* size, "get more vectors" would be a coherent plan. It is the
largest *legal* size, so it is not.

---

## 3. Does Manifest need ciphertexts above 64 KiB?

Walking every call site that reaches NIP-44 encryption:

### 3.1 Sealed content — already bounded, structurally

`internal/nostr/sealed_content.go` `SealContent` is the single entry point for
memory content, task-field content, and sealed titles. Every one of them
marshals a small typed JSON struct and calls it. After encrypting, it calls
`protocol.ValidateSealedContent`, which enforces:

```go
MaxSealedContentBytes = 48 << 10   // internal/protocol/sealed_content.go
...
if value == "" || len(value) > MaxSealedContentBytes { return false }
```

48 KiB is a bound on the **base64** payload. Working backwards: 48 KiB of base64
decodes to ~36,864 raw bytes, of which 65 are version + nonce + MAC, leaving
~36.8 KiB of ciphertext, which is `2 + calcPadding(size)`. So the largest
plaintext that can survive validation is roughly **36 KiB** — barely half the
vectored ceiling and nowhere near the 64 KiB branch point.

The bound is not even the tightest one in play: `MaxOperationBytes = 64 << 10`
(`internal/protocol/validate.go`) caps the whole operation, and the comment on
`MaxSealedContentBytes` says 48 KiB was chosen "deliberately well under
`MaxOperationBytes` so a sealed record cannot be the reason an otherwise valid
operation is rejected for size".

**So: task descriptions, task titles, memory bodies, and comments cannot reach
the branch.** Not by policy — by validation that already runs on the write path
and is enforced keylessly by every node. The largest sealable prose in this tree
is capped at ~36 KiB of plaintext, and an operation carrying more is rejected
before it is ever published.

One asymmetry worth noting: the size check runs *after* `nip44.Encrypt`, so a
caller passing 5 MiB pays the full encrypt cost and several multi-megabyte
allocations before being told "no". That is a robustness wart, not a
correctness one, and §7 proposes fixing it.

### 3.2 Key distribution and epoch custody — 32 bytes

`internal/nostr/team_key_distribution.go:158` encrypts
`request.Key.encoded()`; `internal/epochcustody/custody.go:528` encrypts
`base64(material[:])` for a `[32]byte`. Both are a base64'd 32-byte key — under
50 bytes of plaintext. Not close.

### 3.3 Notification delivery — small by construction

`internal/nostr/notification_delivery.go:108` seals a notification envelope
through the signer. These are routing/summary records, and they travel as
operations subject to `MaxOperationBytes`. Confirmed small; nothing here
approaches 64 KiB.

### 3.4 Attachments — the *only* candidate, and f25a already split it

This is the case f25a raised, and reading its design settles it in the opposite
direction from the way the bead framing assumes.

`docs/designs/attachment-encryption.md` already forces the split: the sealing
envelope is a small descriptor carrying `attachment_id`, `plaintext_sha256`,
`media_type`, `name` and the epoch binding, and it goes **in the operation**;
the encrypted **bytes go on Blossom**. The doc states the reason explicitly — "a
1 MiB attachment encrypts to a 1,398,196-byte base64 payload against
`MaxOperationBytes = 65536`. The event can only ever carry the reference."

So the *envelope* is unambiguously small and jy0r is moot for it. The exposure
is narrower and more specific than "attachments": it is exactly **the encryption
of the blob bytes destined for Blossom**, a call that does not exist yet, that
would bypass `SealContent` and `ValidateSealedContent` entirely because those
enforce an operation-size bound that a Blossom object is not subject to, and
that is gated behind unbuilt work (Blossom transport, kind-24242 upload
authorization) that f25a lists as deferred.

**Summary: the `>= 2^16` branch is unreachable from every code path that exists
today, and the one path that would reach it is unbuilt.** The bead is
prophylactic, not remedial. That should drive the choice of option.

---

## 4. Adjacent defects in and around the branch

Read for anything else non-conformant, per the bead's step 6.

**a. Padding is computed from the wrong base on the extended path.**
`calcPadding(size)` is called once, before the branch, and describes the space
needed for the *plaintext*. On the standard path the buffer is `2+padding`; on
the extended path it is `6+padding`. NIP-44's padding scheme is defined over
`plaintext_length` and the total padded length is `2 + calc_padded_len(len)`.
The extended path's total is `6 + calcPadding(len)` — a different total length
for the same input. `Decrypt` checks `len(padded) != offset+calcPadding(...)`
with the matching offset, so it round-trips against itself, but the padded
length no longer follows the spec's power-of-two-derived bucket sizes. The
length-hiding property padding exists to provide is *weakened* by 4 bytes
relative to a clean scheme, and the on-wire length is a 4-byte-shifted variant
of the standard bucket. Minor, but it is a second, independent divergence from
the spec in the same six lines.

**b. `Decrypt` has no upper bound at all.** It reads a `uint32` length —
up to ~4 GiB — and validates only `unpaddedLen >= 1` and that the buffer length
matches `offset + calcPadding(unpaddedLen)`. A conformant decryptor rejects
anything above 65535 outright. Because the length check is only reached after
HMAC verification, this is not remotely exploitable by an unauthenticated
attacker — the MAC gates it — but it means a *key-holding* peer can hand us an
arbitrarily large allocation, and it means we will happily accept and open
payloads that no other implementation would have produced. Decrypt is
permissive in exactly the direction that lets the non-conformance spread.

**c. The sentinel is load-bearing and undocumented.** `Decrypt`'s
`if unpaddedLen == 0` fallback is safe *only* because `Encrypt` rejects empty
plaintext. Neither line references the other. A future upstream change relaxing
the empty-plaintext refusal silently turns every zero-length message into a
misparsed 32-bit read at `padded[2:6]`.

**d. Nonce and HKDF handling are fine.** Fresh 32-byte random nonce per message
(`rand.Read`), `hkdf.Extract(sha256, shared, "nip44-v2")` for the conversation
key, `hkdf.Expand(sha256, ck, nonce)` for the three message keys, HMAC over
`nonce || ciphertext`. All spec-conformant and identical on both branches. The
branch does not touch key derivation, so `SealContent`'s many-senders-one-group-key
argument (fresh nonce per message, no counter to collide) holds regardless.

**e. No streaming path.** `Encrypt` takes a `string`, builds `padded`, then
`ciphertext`, then a `concat`, then base64 — four copies. Peak memory is roughly
5x plaintext. f25a names this. It is an independent reason not to push
multi-megabyte blobs through this function even if the encoding were conformant.

---

## 5. The three candidate options, evaluated

### (a) Chunk plaintext below 64 KiB before encryption

Every chunk lands in the vectored — and legal — range, so every chunk is
readable by any conformant implementation. It is the only option that produces
interoperable bytes.

The cost is that it is a real cryptographic construction, not a loop:

* **Framing.** A chunk stream needs an outer format: chunk count, chunk index,
  total plaintext length, and a per-stream identifier. That format is ours
  alone; no other Nostr client would read it either, so the interoperability win
  is partly illusory — we would have traded "non-conformant NIP-44" for
  "conformant NIP-44 inside a bespoke envelope".
* **Chunk-order authentication.** NIP-44 v2 offers no AAD. Each chunk's MAC
  covers only that chunk. Nothing binds chunk 3 to chunk 4, so reordering,
  truncation, and cross-stream splicing are all unauthenticated unless the index
  and stream id are carried *inside* each chunk's plaintext — the exact
  workaround this tree already uses for sealed content, where
  `MemoryContentBinding` and `TaskContentBinding` are described as "the
  associated data NIP-44 v2 does not offer, carried inside the plaintext
  instead of alongside it". So the pattern is established here and the design
  would follow it: each chunk plaintext carries `{stream_id, index, count,
  total_len, bytes}`. Truncation still needs the count checked against a value
  bound elsewhere — the descriptor's `plaintext_sha256`, which f25a already
  specifies, covers this: a truncated stream fails the digest.
* **Reassembly and memory.** Read-side must buffer or stream-verify. Since the
  plaintext digest is only checkable over the whole reassembled blob, a
  streaming reader cannot release bytes to a consumer before the last chunk
  verifies without weakening the binding. Random access is lost unless chunks
  are individually addressed.
* **Expansion.** Per-chunk overhead is 65 bytes plus padding plus the inner
  binding JSON plus base64's 4/3. At 64 KiB chunks this is a low single-digit
  percentage — acceptable.

Verdict: **correct, and the right answer *if and when* we need to encrypt large
blobs.** It is also a meaningful chunk of design and test work to build
speculatively for a code path that does not exist.

### (b) File upstream for extended vectors

This one is not merely slow, it is **incoherent**, and §1 is why. There is
nothing to ask for. The vectors stop at 65535 because 65535 is the spec's
maximum legal plaintext; requesting vectors above it is requesting that NIP-44
v2 be changed to define a >64 KiB plaintext encoding. That is a protocol change
to a shipped, widely-implemented, security-critical NIP with an existing
strict-rejecting reference implementation — a `nips` repo PR requiring
implementer consensus, measured in quarters if it happens at all, and it would
have to be NIP-44 **v3** with a new version byte, not an extension to v2.

Separately, we would be advocating upstream for an encoding this document
identifies (§4a) as having a padding divergence. **Reject.**

### (c) Our own external conformance tests

The bead asks what "external" would mean. Three readings, none of which work:

* *A parallel suite run by another Nostr implementation* — requires another
  implementation to agree to implement a non-spec extension. Since the reference
  implementation actively rejects it, this is asking someone to write
  deliberately non-conformant code to match us.
* *A published fixture other clients cite* — publishing fixtures for a
  construction no spec defines invites others to implement it, spreading a
  non-conformance we ourselves do not want. Actively harmful.
* *A published spec addendum* — that is option (b) wearing a different hat, with
  the added disadvantage of forking the spec rather than amending it.

What (c) *would* genuinely buy is regression safety: tests that pin the branch's
behaviour so an upstream re-sync cannot change it under us. That is worth
something, but it is a *fork-hygiene* concern, not a conformance one, and it
pins a behaviour we intend never to invoke. **Reject as stated; keep the
regression-test idea in a smaller form.**

---

## 6. Option (d): make the branch unreachable, and say so

The bead offers (d) as a hypothesis. The grounding in §3 turns it into the
obvious answer, with one correction to its framing: **the branch is already
unreachable from every path that exists.** `MaxSealedContentBytes = 48 KiB` on
the base64 payload — a bound chosen for operation-size reasons, entirely
independently of NIP-44 — puts the largest sealable plaintext at ~36 KiB, and
`MaxOperationBytes = 64 KiB` sits behind it. Every current caller is bounded by
one of these or is a 32-byte key.

So (d) is not "narrow the envelope"; the envelope is already narrow. (d) is
**write down the invariant that the envelope enforces, add the one guard that
makes the invariant local rather than emergent, and record the boundary the
unbuilt attachment path must not cross.** That is a much smaller and much more
honest piece of work than (a), (b) or (c).

The insurance premium is low and the alternative is high, because the failure
mode of *not* doing this is silent: someone builds the Blossom upload path,
calls `nip44.Encrypt` on a 2 MiB file, sees it round-trip in Go tests, ships it,
and the non-interoperability surfaces only when a non-Go client tries to read an
attachment — at which point the ciphertexts are already published and immutable.

---

## 7. Recommendation

**Adopt (d) now; commit to (a) as the construction if and when large-blob
encryption is actually built. Reject (b) and (c).**

Concretely, in priority order:

1. **Add an explicit plaintext guard at Manifest's boundary, not upstream's.**
   In `internal/nostr/sealed_content.go`, before calling `nip44.Encrypt`, refuse
   plaintext at or above 65536 bytes with a stated error. This does not change
   any accepted input — `ValidateSealedContent` already rejects everything that
   would trip it — but it converts an emergent invariant into a local, stated
   one, and it moves the refusal *before* the encrypt so a large input no longer
   pays a multi-megabyte encrypt-then-reject. It lives in our code, so it does
   not touch the fork or `make nostr-fork-verify`. Cost: about ten lines.

2. **Add a test that pins the invariant.** Assert that `SealContent` refuses
   65536 bytes, and — the load-bearing one — assert that
   `MaxSealedContentBytes` is small enough that no validated sealed record can
   correspond to a plaintext above 65535. That second test is a tripwire: if
   someone later raises `MaxSealedContentBytes` or `MaxOperationBytes`, it goes
   red and forces this document to be re-read. It is the analogue of the
   subscription-race canary test that `third_party/README.md` describes.

3. **Document the branch where it will be read.** A short note in
   `docs/designs/content-encryption-boundary.md` (or a pointer to this file)
   stating: the vendored `nip44.Encrypt` has a non-spec extended-length branch;
   NIP-44 v2 permits 1..65535 bytes; the reference implementation vendored in
   `web/` rejects anything longer; Manifest never invokes the branch and must
   not start.

4. **Amend `docs/designs/attachment-encryption.md`'s "future implementation
   needs" list.** Add, alongside Blossom transport: blob-byte encryption must
   use a chunked construction with per-chunk plaintext bindings
   (`{stream_id, index, count, total_len}`), each chunk at most 65535 bytes,
   with whole-blob integrity carried by the descriptor's existing
   `plaintext_sha256`. Sketching this now costs a paragraph and prevents the
   silent-failure path in §6.

5. **Do not patch the fork.** No second patch file, no upstream PR. The branch
   is upstream's to keep; our answer is not to call it. This keeps
   `make nostr-fork-verify` green and keeps our single patch focused and
   submittable, as `third_party/README.md` requires.

### Why not (a) now

(a) is the right construction and this document endorses it — for the moment
there is a caller. Building it today means designing a chunk framing, an
ordering-authentication scheme, and a reassembly path for a consumer that does
not exist, against a Blossom transport that does not exist, with the real
requirements (streaming? random access? resumable upload?) unknown because the
transport that would impose them is unbuilt. The chunk size, the framing, and
the memory model should be decided *with* the Blossom work, not two beads ahead
of it. Item 4 above preserves the decision without prematurely making it.

### What would change this recommendation

* `MaxSealedContentBytes` or `MaxOperationBytes` being raised past ~87 KiB of
  base64 (~64 KiB plaintext) — tripwire 2 catches this.
* Blossom transport landing, at which point (a) becomes required work, not
  deferred work.
* An upstream re-sync altering `nip44.go`'s length handling —
  `make nostr-fork-verify` catches drift, but it verifies our patch applies, not
  that unrelated upstream code is unchanged. Worth a glance at `nip44.go` on any
  re-sync.

---

## Appendix: files read

* `third_party/fiatjaf.com/nostr/nip44/nip44.go` — `Encrypt`, `Decrypt`,
  `calcPadding`, `messageKeys`, `GenerateConversationKey`
* `third_party/fiatjaf.com/nostr/nip44/nip44_test.go` — `TestCryptLong001/002/003`
* `third_party/README.md` — fork scope, patch rules, `make nostr-fork-verify`
* `internal/nostr/sealed_content.go` — `SealContent`, `SealMemoryContent`,
  `SealTaskFieldContent`, the binding structs
* `internal/protocol/sealed_content.go` — `MaxSealedContentBytes`,
  `ValidateSealedContent`, `validSealedCiphertext`
* `internal/protocol/validate.go` — `MaxOperationBytes`
* `internal/nostr/team_key_distribution.go`, `internal/epochcustody/custody.go`,
  `internal/nostr/notification_delivery.go` — the non-`SealContent` encrypt sites
* `docs/designs/attachment-encryption.md` — the descriptor/blob split and the
  original risk note
* `web/node_modules/.pnpm/nostr-tools@2.16.2/.../lib/esm/nip44.js` —
  `maxPlaintextSize = 65535` and the strict rejection

---

## Vectors (nostrig-b9xu)

The NIP-44 >= 2^16 (≥ 64 KiB) extended-length branch has **no**
cross-implementation vector coverage. The official `nip44_test.go`
vectors (`TestCryptLong001`, `TestCryptLong002`, `TestCryptLong003`) all
stay within the 2-byte length path; no test vector in any known NIP-44
implementation exercises the 6-byte extended-length path.

**This is moot for nostrig.** The `c6t5` tripwire (`MaxSealedContentBytes =
48 KiB`) constrains every sealed record's ciphertext to a base64 payload
well under 65536 bytes, which means plaintext never exceeds ~36 KiB.
Additionally, `SealContent` in `internal/nostr/sealed_content.go` refuses
plaintext ≥ 65536 bytes before the call to `nip44.Encrypt`, and
`TestMaxSealedContentBytesTripwire` in `internal/protocol/protocol_test.go`
fires if `MaxSealedContentBytes` is ever raised past the threshold that
would produce sealed records above the 65535-byte plaintext ceiling.

Cross-implementation vectors for the extended-length branch are deferred
until an architectural need re-emerges — specifically, any of:

* `MaxSealedContentBytes` or `MaxOperationBytes` being raised past ~87 KiB
  of base64 (~64 KiB plaintext)
* Blossom transport landing, which would make chunked encryption required
  work and could motivate a vectored conformance suite
* An upstream re-sync altering `nip44.go`'s length handling in a way that
  makes the extended branch conformance-relevant

If any of these triggers fire, the work is: draft 5–10 concrete
plaintexts ≥ 65536 bytes with expected ciphertexts produced by the vendored
library, run a round-trip test, and file the vectors as a spec proposal /
upstream advocacy issue against the NIP-44 reference. Until then, adding
vectors for an unreachable code path is documentation of a non-problem.
