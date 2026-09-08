# Blossom transport for attachments (nostrig-33me)

Status: **design, no code.** This is item 1 of
[attachment encryption](attachment-encryption.md)'s "what a future
implementation needs" — the scope expansion `nostrig-f25a` deferred and
`nostrig-t0ph` explicitly declined to block on. It is the thing four beads
(`bc4z`, `n74e`, `ywj6`, `lexg`) are waiting on.

Extends [attachment encryption](attachment-encryption.md),
[blob forward-secrecy policy](blob-forward-secrecy-policy.md),
[content encryption boundary](content-encryption-boundary.md),
[epoch key custody](epoch-key-custody.md) and
[relay-history GC](relay-history-gc.md).

**Read §1 first.** Two of the brief's framings do not survive contact with the
code, and one of them changes what the retention bead is allowed to reuse.

---

## 1. Surprises — where the code contradicts the brief

### Surprise 1: the greenfield is confirmed, but it is not empty

The grep is clean. Every importer of `fiatjaf.com/nostr/nipb0/blossom` and
`fiatjaf.com/nostr/khatru/blossom` is inside `third_party/`. There is no
first-party upload, download, storage, server config, kind-24242 signing, or
retention owner. `f25a` and `t0ph` were right.

But Manifest already ships a **Blossom policy** with no Blossom **client**:

- `internal/taskmodel/model.go:648` — `validateArtifacts(refs, requireBlossom)`,
  which under `requireBlossom` refuses large artifacts that are not
  content-addressed and, at `model.go:669`, requires the artifact URL to **end
  in its own sha256**.
- `web/src/domain/taskmodel/model.ts:353` — the TypeScript twin of the same
  rule, same error strings (`'large artifacts must use content-addressed
  Blossom references'`).
- `internal/materializer/sets.go:112` (`validateArtifact`) and `:129`
  (`validateArtifactReference`) — the protocol-side structural rule.
- `test/acceptance/team/privacy_test.go:140` — the acceptance suite already
  asserts the shape with a literal `https://blossom.example/<64 hex>`.

So the transport is not designing into a vacuum. It is designing into a
**pre-committed URL grammar it did not choose**, and §5.1 shows that grammar
collides with the Blossom server the tree vendors.

### Surprise 2: the compaction safety proof does not transfer to blobs

`relay-history-gc.md` §3 states the criterion that makes deletion safe:

> Fold the corpus **without** the candidates into a throwaway shadow generation,
> and compare the repository projection snapshot, byte for byte, against the one
> being served. Delete only if they are identical.

Applied to blobs this is **vacuous**. No projection reads blob bytes. Deleting
every blob in existence leaves the repository projection snapshot byte-identical,
so the shadow-fold proof passes unconditionally and proves nothing.

This matters for `lexg`. Blob retention may reuse relay-history-gc's *shape* —
signed policy, plan/prove/delete ordering, signed record, `retention/` operation
domain — but it must supply its **own** safety criterion, because the one it
would inherit is a tautology. §4.3 gives it.

### Surprise 3: `expires_at` cannot live only inside the seal

`t0ph` §6 recommends adding an optional `expires_at` to `AttachmentContentV1`,
"mirroring `MemoryAppendPayload.ExpiresAt`". That works for memories because
memory expiry is enforced at read time by a key-holding client
(`internal/memory/query.go:110,327`).

A blob sweeper is not a key-holding client. The indexer and relays are keyless
by design, and the whole point of `lexg` is an owner that reaps blobs nobody is
holding a key for any more. An expiry sealed inside the NIP-44 envelope is
invisible to it.

So `expires_at` must appear **on the reference, in the clear**, and be
*duplicated* inside the seal so a key-holder can detect a downgrade. This is the
same split the design already uses for `sha256` (ciphertext digest outside for
keyless validation, plaintext digest inside for member-side integrity), and it
is the correct precedent to follow rather than the memory one.

### Surprise 4: the vendored client's upload auth is not bound to the blob

`third_party/.../khatru/blossom/handlers.go` computes the body digest itself at
`:130-131` and **never compares it against the authorization event's `x` tag**.
The `x` tag is checked on `get` (`:186`), `delete` (`:337`) and `mirror`
(`:457`) — but not on `upload`. Combined with the client's hardcoded 60-second
`expiration` (`nipb0/blossom/http.go`, `authorizationHeader`) and the absence of
any replay cache in `khatru/blossom/authorization.go`, a captured upload header
is reusable to store **arbitrary different bytes** under the victim's pubkey for
the remainder of its lifetime. §5.2 lists this with the rest.

### Surprise 5: a Blossom allowlist is not the parallel of the relay allowlist

The brief asks whether the `wss://relay.sharegap.net` + `wss://nos.lol` fleet
policy has a Blossom parallel. It should **not**, and the asymmetry is
principled: a relay can lie about *which events exist* — withhold, reorder,
inject — so the set of relays a team trusts is a security parameter. A Blossom
server cannot lie about bytes, because the address **is** the digest and the
fetcher verifies it. A hostile Blossom server can only refuse to serve.

Blossom server choice is therefore an **availability** parameter, not a trust
parameter, and it belongs in local workspace config rather than in signed team
policy. §4.2.

---

## 2. What the four dependent beads require of this transport

| Bead | Requirement | Where it lands here |
|---|---|---|
| `bc4z` | seal binds `sha256(plaintext)` alongside `(repository, attachment_id, team, epoch)` so a member cannot craft a valid envelope over arbitrary bytes | §3.2 `AttachmentContentV1`; §3.4 open-side check |
| `n74e` | exposed `size_bytes` padme-bucketed to preserve NIP-44 length hiding | §3.3; three validators must agree (§5.1) |
| `ywj6` | `name` sealed inside the envelope, absent from the reference | §3.2, §3.3 |
| `lexg` | a retention owner exists and sweeps orphaned / expired / retired-epoch blobs | §4.3, §4.4 |

Plus the standing decision from `t0ph`, which this transport must not
contradict: **a blob is sealed once under the epoch current at upload and never
re-sealed**, for the determinism reason at `internal/memory/reducer.go:271`.
Revocation is forward-only.

And the `i6ya` precedent: the tree already ships `[purged]` sentinels
(`internal/materializer/lifecycle.go:427`,
`web/src/domain/materializer/materializer.ts:2185`,
`internal/taskmodel/model.go:1046`). A swept blob must degrade to a sentinel,
not to a crash or a retry storm. §4.5.

---

## 3. The byte pipeline

### 3.1 Layering

```
attach op (signed, ≤ MaxOperationBytes)      Blossom server(s)
 └─ TaskArtifact{url, sha256, size_bytes,     └─ ciphertext blob, addressed by
    media_type, expires_at}                      sha256(ciphertext)
 └─ sealed AttachmentContentV1 (NIP-44,
    epoch key) — carries name, plaintext
    digest, exact size, media type
```

The split is forced, not chosen: a 1 MiB attachment encrypts to a 1,398,196-byte
base64 payload against `MaxOperationBytes = 65536`
(`attachment-encryption.md` §2). The event can only ever carry the reference.

`TaskArtifact.SHA256` holds the **ciphertext** digest, unchanged, because that is
what the URL's final segment is and what `materializer.validateArtifact` and
`taskmodel.validateArtifacts` check. A keyless relay must keep being able to
verify it fetched the blob it was pointed at.

### 3.2 `AttachmentContentV1` — the sealed descriptor (`bc4z`, `ywj6`)

Lives in `internal/protocol/attachment_content.go`, beside
`internal/protocol/memory.go` and the other sealed-content schemas, with a
`Canonical…` / `Validate…` pair matching the house shape
(`CanonicalCompactionRecordV1`, `CanonicalRetentionPolicyV1`).

```json
{ "schema": "manifest.attachment-content.v1",
  "repository": "30617:<owner>:<repo>",
  "attachment_id": "<attach event id>",
  "team": "<team id>",
  "epoch": 7,
  "plaintext_sha256": "<64 hex>",
  "plaintext_size": 1048576,
  "media_type": "application/pdf",
  "name": "northgate-term-sheet.pdf",
  "expires_at": 1788000000 }
```

Every field is load-bearing:

- `plaintext_sha256` is `bc4z`. Without it the NIP-44 MAC proves only that *a*
  holder of the epoch key produced these bytes — any member can seal any bytes.
  With it the seal names the file the author meant.
- `attachment_id` is the attach event's ID, which is **also the OR-set element
  id** (`materializer.reduceEvidence` keys evidence by
  `node.context.EventID`, not by an artifact digest). The binding names the
  record by the same identity the merge uses, exactly as `memory_id` and
  `task_id` do in the two landed designs.
- `(repository, team, epoch)` are the cross-context binding, unchanged from the
  landed precedent.
- `name`, `media_type`, `plaintext_size` are `ywj6` and `n74e`: the *exact*
  values live here and only here.
- `expires_at` duplicates the plaintext reference value (Surprise 3) so a
  key-holder can detect a reference-side downgrade.

No `field` member. An attachment is one blob; there is no sibling field to
splice it into.

### 3.3 What stays on the reference, and in what form (`n74e`)

`protocol.TaskArtifact` (`internal/protocol/schemas.go:183`) gains one field and
one rule:

| Field | Sealed form | Reference form |
|---|---|---|
| `url` | — | ciphertext address, **bare digest, no extension** (§5.1) |
| `sha256` | — | ciphertext digest, unchanged |
| `size_bytes` | exact, in `plaintext_size` | **padme bucket of the ciphertext length** |
| `media_type` | exact | omitted, or a coarse class (`application/octet-stream`) |
| `name` | exact | **omitted** |
| `expires_at` | duplicated | new plaintext field, keyless sweeper reads it |

`n74e` is not a one-line change, because **padme does not exist in this tree**.
A repo-wide grep for `padme|calcPad` outside `third_party/` returns nothing. It
must be written: a `PadmeBucket(n uint64) uint64` in `internal/protocol` beside
the artifact type, plus a TypeScript twin, plus a shared test vector table so
the two cannot drift (§5.1).

Two traps for the implementer:

1. Bucket the **ciphertext** length, not the plaintext length. The plaintext
   length is inside the seal; publishing a bucket of it beside a ciphertext of
   known-ish size gives an attacker two measurements instead of one.
2. `validateArtifactReference` (`sets.go:129`) refuses `size_bytes != 0` on a
   *reference* artifact ("a size claims a body, and a reference artifact has
   none here"). Bucketing must not round 0 up to a nonzero floor for reference
   artifacts, or every reference artifact in the tree becomes invalid.

### 3.4 Seal and open

`internal/attachment` (new package), two functions mirroring the landed
seal/open pairs:

- `Seal(ctx, key TeamEpochKey, plaintext io.Reader, meta) (ciphertext []byte, ref TaskArtifact, sealed []byte, err error)`
- `Open(ctx, keys epochcustody.Store, ref TaskArtifact, sealed []byte, ciphertext []byte) (plaintext []byte, meta AttachmentContentV1, err error)`

`Open` must check, in this order, and refuse with a typed error at each step:

1. `sha256(ciphertext) == ref.SHA256` — keyless, cheap, catches a wrong fetch.
2. NIP-44 decrypt with the epoch named in the sealed descriptor — catches
   tampering and wrong-key.
3. `sha256(plaintext) == meta.PlaintextSHA256` — **this is `bc4z`**, and it is
   the only check that catches a member who sealed bytes the author did not
   choose.
4. `meta.Repository / AttachmentID / Team` match the operation context — catches
   a valid envelope lifted from another task or another repository.
5. `meta.ExpiresAt == ref.ExpiresAt` when both are present — catches the
   reference-side downgrade Surprise 3 creates.

Failing (3) is a **different** condition from failing (2) and must be reported
differently: (2) is corruption, (3) is a dishonest member.

### 3.5 Chunking, and the 64 KiB cliff

`attachment-encryption.md` §"A vendored-library risk worth naming" measured it:
`nip44.Encrypt`'s plaintext ≥ 2^16 branch has **no conformance-vector coverage**
(`TestCryptLong001/002` stop at exactly 65535 bytes). Attachments are the first
content family that would leave the vectored range, and they leave it by
default.

The transport must not rely on that branch. Two options; recommend the first:

- **Chunk at 64 KiB.** Seal each chunk independently, upload each chunk as its
  own blob, and make the reference point at a small sealed **chunk manifest**
  (itself under 64 KiB for anything up to ~2 GiB at 32 bytes per digest). Every
  chunk is then encrypted by a path the official vectors exercise. Costs one
  indirection; buys cross-implementation readability, resumable upload, ranged
  download, and a streaming path the current `Encrypt(string)` API cannot give
  (peak memory is several times file size today).
- **Bound attachments to 64 KiB.** Honest, trivial, and useless for the evidence
  bundles and transcripts the artifact type exists to carry.

Chunking also changes retention arithmetic: a swept attachment is *n+1* blob
deletions, and an orphan check must treat a chunk as referenced while its
manifest is referenced. §4.3 accounts for this.

---

## 4. The four design axes

### 4.1 Kind-24242 authorization

**Which key signs the upload: the caller's workspace signer.** Not an ephemeral
throwaway, not an epoch delegate. Three reasons, in decreasing order of force:

1. **`list` and `delete` are keyed by uploader pubkey.** The vendored client's
   `List` hits `list/<own pubkey>` (`nipb0/blossom/list.go`), and khatru's
   `handleDelete` gates on the `x`/`server` tags of an event the server checks
   against the stored descriptor's uploader (`handlers.go:337`,
   `Store.Keep(ctx, bd, auth.PubKey)` at `:145`). An ephemeral key makes a blob
   **unenumerable and undeletable** by anyone, which does not merely inconvenience
   `lexg` — it makes the retention bead unimplementable.
2. **An ephemeral key buys nothing.** The attach event is signed by the caller
   and public. `attachment-encryption.md` §Leaks already concedes "existence,
   count, timing and attribution of attachments" as permanently public. An
   ephemeral upload key hides the uploader from the Blossom server while the
   relay publishes the same fact.
3. **An epoch delegate key is shared among members.** Handing it to the Blossom
   server as an upload identity would let any member delete any member's blob and
   would push epoch key material into a third party's authorization path.

**Format.** The vendored `authorizationHeader` (`nipb0/blossom/http.go`) is the
right shape and the wrong content. Manifest's wrapper must set:

- `expiration` — keep short, but make it configurable rather than a hardcoded
  `+60`; clock skew across a fleet is real.
- `t` — `upload` / `get` / `list` / `delete`, as now.
- `x` — the blob digest, as now. **Also verify server-side on upload** (Surprise
  4); if Manifest hosts its own store (§4.2), patch the vendored handler.
- `size` — BUD-02 recommends it and some servers require it; the vendored client
  omits it entirely.
- `content` — a human-readable description per BUD-01, not the literal string
  `"blossom stuff"`.

**Replay protection.** The header is a bearer token for its full expiration
window. Server side, keep a bounded LRU of seen event IDs with the same horizon
as the maximum accepted `expiration` and refuse a repeat; this is the standard
NIP-98 shape and Manifest already implements NIP-98 auth for the coordinator's
install-target endpoint (commit `33b385c`) — **imitate that verifier rather than
writing a second one**. Client side, never reuse a header across requests.

**Rate limits.** Per-pubkey token bucket in `RejectUpload`
(`khatru/blossom/server.go` exposes exactly this hook, with `(size, ext)` in
scope) — bytes/hour and blobs/hour, not just request count, because the abuse
here is volumetric. `docs/designs/metrics-and-abuse-budgets.md` already owns the
budget vocabulary; extend it rather than inventing a second one.

### 4.2 Server selection

**Recommendation: local config for upload, content addressing for download, no
signed team policy.**

`internal/workspace/config.go:30` already has the exact precedent —
`Relays []string` with `maxRelays = 16`, canonicalized and validated in
`NormalizeConfig`. Add:

```json
{ "schema": "manifest.workspace.v1",
  "relays": ["wss://relay.sharegap.net"],
  "blossom_servers": ["https://blossom.sharegap.net"],
  "index_path": ".manifest/index.db" }
```

Note `DecodeConfig` uses `DisallowUnknownFields`, so adding this field is a
**breaking read** for older binaries against newer configs. Version the schema or
accept the break deliberately; do not add it silently.

**Members do not need to agree on a store.** This is the payoff of Surprise 5:
the digest is the address, so a downloader resolves in order —

1. local cache (§4.4),
2. the host in `TaskArtifact.URL`,
3. each configured `blossom_servers` entry, by digest,
4. give up with a typed `blob_unavailable`.

Any server holding the bytes satisfies any member, and a wrong answer is caught
by step 1 of `Open` (§3.4). Agreement is unnecessary; convergence is automatic.

**Durability.** Upload writes to the first configured server, then mirrors
(BUD-04) to the rest. Treat a single-server upload as degraded and say so.
Publish the attach operation only after the primary upload succeeds — a
reference to bytes that were never stored is worse than a failed attach, because
the operation is immutable and the dangling reference is permanent.

**Self-hosting is available and worth considering.** `khatru/blossom` is vendored
in full (server, handlers, SSRF guard, memory index, eventstore wrapper) and
`docker-compose.yml` already stands up the relay. A Manifest-operated Blossom
store beside the relay gives the retention owner (`lexg`) real delete authority
instead of a request a third party may ignore, and lets §4.1's missing `x`-tag
check actually be fixed. Recommend it as the default deployment, with third-party
servers supported as mirrors.

### 4.3 Retention: what signal retires a blob (`lexg`)

**Extend the retention domain, do not parallel it — but supply a new criterion.**

*Extend*: `RetentionPolicyV1` (`internal/protocol/retention_policy.go:110`) is a
signed, repository-wide table of `RetentionWindowV1{family, retain_days}` where
"a family absent from the table is kept FOREVER, and an absent policy keeps
everything forever. Nothing inherits a default." Add a `blob` family. That
sentence in the doc comment is the whole reason to extend rather than invent:
the safe-by-omission default is already argued for and already tested.

*New criterion*: because the shadow-fold proof is vacuous for blobs (Surprise 2).
A blob digest is a sweep candidate only if **all** hold:

1. **Unreferenced.** No retained operation in the corpus — across every entity
   family, not just tasks — carries a `TaskArtifact` with this digest, and no
   retained sealed chunk manifest lists it. `TaskArtifact` appears in
   `TaskStateV3.Patches`/`Evidence` (`schemas.go:136,138`),
   `TaskCheckpointRecord.Evidence` (`:200`), `:216`, `:228`, `:230`, and
   `CommentAppendPayload.Evidence` (`comments.go:63`), and `Transcript`
   (`:240`) is a single artifact rather than a slice. **Six sites plus a
   singular. Miss one and the sweeper deletes live evidence.** The candidate
   query must be derived from the type, not hand-enumerated.
2. **Out of window.** Older than the `blob` retention window, measured from the
   attach operation's `created_at`, not from the blob's `uploaded` timestamp
   (which a mirror resets).
3. **One of three retirement signals fired:**
   - **orphaned** — the referencing operation was itself compacted away by
     `retention/compact`, so criterion 1 now holds where it did not before. This
     is the natural coupling to `v4zf`: blob sweep runs *after* event compaction
     and consumes its output.
   - **expired** — the reference's plaintext `expires_at` has passed. This is
     `t0ph`'s option (d), per-attachment and opt-in, unchanged.
   - **retired** — the referencing task was purged. `lifecycle.go:427` already
     redacts a purged task to `[purged]` and drops its fields; the blobs it
     referenced are the one piece of a purged task that survives redaction
     today, sitting in the clear on a third-party server. Sweeping them is the
     strongest single argument for this bead existing.

Note what is *not* on the list: **member removal**. `t0ph` settled it —
revocation is forward-only, deleting a team's artifact because one member left
is over-broad and unenforceable against mirrors, and it is ruled out here on the
same grounds.

*Record*: a `retention/blob-sweep` operation carrying
`manifest.blob-sweep-record.v1`, modelled on `CompactionRecordV1`
(`internal/protocol/compaction_record.go:51`) field for field where the fields
mean the same thing — `schema`, `repository`, `retention_policy_event_id`,
`swept_at`, sorted-unique `swept_digests` with a `Max…` bound, and the same
"must not name a task" guard (`:170`). Drop `projection_digest` and
`basis_checkpoints`: they encode the shadow-fold proof, which does not apply.
Add `unreferenced_as_of_generation` — the projection generation the
unreferenced-ness was computed against — because that, not a projection digest,
is what a later auditor needs to re-derive the decision.

*Order*: plan → prove → delete, as `relay-history-gc.md` §3 insists, and for the
same reason: "there is no way back from one."

### 4.4 Download and cache

**Cache ciphertext, never plaintext.** `epochcustody`'s rule 1 is the governing
precedent and it is stated absolutely
(`internal/epochcustody/custody.go`): "What lands on disk is a NIP-44 payload…
A stolen `.manifest/` directory is a directory of ciphertext." A plaintext blob
cache would be the first thing in `.manifest/` to break that sentence, and it
would break it with the largest and most sensitive objects the system handles.

- **CLI**: `.manifest/blobs/<sha256>` — ciphertext, addressed by the same digest
  the reference carries, so the cache is self-verifying and needs no index. Sits
  beside `.manifest/index.db` (`workspace.DefaultIndexPath`),
  `.manifest/task-cache.jsonl` (`taskfabric.DefaultCacheRelPath`) and
  `.manifest/epoch-keys.json`. Size-bounded LRU; eviction is always safe because
  the bytes are re-fetchable by digest.
- **Web**: a new `blobs` object store in `web/src/domain/store/schema.ts`,
  ciphertext-keyed by digest, added to the "rebuilt rather than migrated" set at
  `:147` — a blob cache is pure derived state and must never gate a schema
  migration. Bump `DATABASE_VERSION`.

**On removal from a team: do not scrub, and say why.** Scrubbing would advertise
a guarantee the tree disclaims in three places
(`content-encryption-boundary.md:177`, `task-content-encryption.md:173`,
`docs/investigations/team-epoch-three-client-prototype.md:19`: "Revocation is
**forward-only by design**: a removed member keeps whatever it already
decrypted"). It is also unenforceable — the member controls the disk — and it
would be *security theatre with a real cost*, since the same member can simply
re-fetch the blob from a public server with the epoch key they legitimately kept.
`t0ph` §3 already ruled out delete-on-removal for the server side; the same
judgement applies to the cache.

Do evict, as **hygiene rather than security**, when a workspace drops custody of
an epoch: cached ciphertext for an epoch whose key is gone is undecryptable
garbage occupying disk. Label it that way in code and in the CLI output, so
nobody later mistakes it for a revocation mechanism.

### 4.5 Failure semantics, and the sentinel precedent

A swept, expired, or unreachable blob must degrade the way `i6ya` degrades a
purged task: to a sentinel, deterministically, in every client.

- The projection is **unchanged** — it still carries the reference. Availability
  is a view-layer fact and must never enter a state digest (§6).
- The view renders `[unavailable]` for a blob that cannot be fetched and
  `[swept]` for one a `retention/blob-sweep` record explains, with the record's
  event ID, because "we deleted this on purpose, here is the signature" is a
  materially different message from "the server is down".
- The fetcher refuses with typed codes — `blob_unavailable`, `blob_swept`,
  `blob_digest_mismatch`, `blob_seal_invalid`, `blob_plaintext_mismatch` —
  matching the typed-refusal pattern the coordinator's install-target endpoint
  landed in `33b385c`. No retry loop on `blob_swept`.

---

## 5. Collisions with existing binary-carrying paths

### 5.1 The URL grammar collides with Blossom's own extension form

`internal/taskmodel/model.go:669` requires the artifact URL to **end in its
sha256**. `web/src/domain/taskmodel/model.ts:371` enforces the identical rule.

The vendored Blossom server emits `bs.ServiceURL + "/" + hhash + ext`
(`khatru/blossom/handlers.go:139`) and its router explicitly accepts the
extension form (`server.go`: `len(path) == 65 || strings.Index(path, ".") == 65`).
So a descriptor returned by the tree's own vendored server **fails Manifest's
own validator** whenever the store guesses a MIME type.

Resolution: **require bare-digest URLs and strip any extension** before building
the reference. This is not just compatibility — an extension in the URL
republishes the media type that §3.3 just moved inside the seal, handing back
part of what `ywj6` bought. The stripping must happen in the transport, once,
before any validator sees the URL.

There are **three** implementations of the artifact rules — `materializer/sets.go`,
`taskmodel/model.go`, `web/.../taskmodel/model.ts` — and `n74e`'s padme
bucketing plus this extension rule must land in all three. Ship a shared vector
table (JSON fixture read by both the Go and TS tests) or they will drift; the
duplication is pre-existing and out of scope to fix, but it is a known hazard
for exactly this change.

### 5.2 Defects in the vendored Blossom client

Noticed, not fixed. Each is a file:line claim against
`third_party/fiatjaf.com/nostr/`.

1. **`NewClient` panics on an unparseable server URL.** `client.go` computes
   `"http" + nostr.NormalizeURL(mediaserver)[2:]`, and `NormalizeURL`
   (`normalize.go:20-22`) returns `""` on a parse error. Slicing `""[2:]` panics.
   A typo in `blossom_servers` would crash the CLI rather than refuse.
2. **Signing failures are silently unauthenticated.** `http.go`'s
   `authorizationHeader` returns `""` when `SignEvent` errors, and `httpCall`
   then skips the header entirely. The user sees an opaque server 401 instead of
   "your signer is unavailable".
3. **Upload auth is not bound to the blob, server-side.** Surprise 4:
   `handlers.go:130` hashes the body and never compares it to the `x` tag,
   unlike `get` (`:186`), `delete` (`:337`) and `mirror` (`:457`).
4. **No replay cache.** `khatru/blossom/authorization.go` checks kind, ID,
   signature and `expiration` — nothing else. A captured header is valid for its
   whole window.
5. **`MirrorBlob` sends the wrong JSON key.** `mirror.go` marshals
   `struct{ URL string }`, producing `{"URL":"…"}`; BUD-04 specifies `url`. It
   also derives the expected digest by string-splitting the remote URL rather
   than from the bytes.
6. **Two HTTP stacks in one package.** `download.go` uses `http.DefaultClient` —
   no timeout, and it bypasses the carefully configured `fasthttp` client with
   its dialer, proxy support and DNS cache that `client.go` builds.
7. **`Download` is `io.ReadAll`.** Whole blob in memory, compounding the NIP-44
   memory profile already flagged (peak several times file size, no streaming).
8. **`httpCall` discards context.** Literally `_ = ctx`; only a deadline is
   honoured, so cancellation does not propagate.
9. **`Check` sends no authorization** (`check.go` passes `nil`), so it fails
   against any store requiring auth for reads.
10. **No `size` tag** on upload auth events, and `content` is the placeholder
    string `"blossom stuff"`.

Recommend a thin first-party wrapper (§7) rather than patching the vendored tree
for 1, 2, 5–10; 3 and 4 are server-side and must be patched if Manifest
self-hosts (§4.2).

### 5.3 `protocol.TaskArtifact` and `materializer/sets.go`

- `SizeBytes` is `uint64` (`schemas.go:188`) against a TypeScript `number`.
  Padme buckets are powers-of-two-ish and will exceed `Number.MAX_SAFE_INTEGER`
  only absurdly, but the bucketing function must be defined over the same domain
  in both languages or the shared vectors will disagree at the top end.
- `validateArtifact` (`sets.go:112`) is **purely structural** — no network, no
  clock. It must stay that way (§6).
- `validateArtifactReference` refuses `size_bytes != 0`; see the §3.3 trap.
- Evidence OR-set identity is the attach event ID, not an artifact digest
  (`addSetValue(state.sets, node, "evidence", node.context.EventID, artifactJSON)`).
  `f25a` established this makes the CRDT layer already correct; the transport
  must not introduce any digest-keyed identity that would undo it.

---

## 6. What the property tests demand

`TestJourney1ReconstructionAfterTotalHostedServiceLoss`
(`test/acceptance/opshardening/journey1_reconstruction_test.go`) destroys both
relays and both index directories and asserts the rebuilt workspace's
projections are **byte-identical** to those the destroyed coordinator served, at
the same evidence frontier. The neighbouring journeys cover compaction, failover,
budget and resilience.

The transport passes these only if it obeys one rule, from which everything else
follows:

> **Blob availability never enters a projection, a state digest, or a fold.**

Concretely the transport must:

- **Expose no synchronous fetch to the materializer.** Reconstruction runs with
  no Blossom server reachable at all; if any fold step could block on or fail
  from a blob fetch, Journey 1 fails by construction. Fetching is a view-layer
  and CLI-layer concern, invoked explicitly.
- **Keep `validateArtifact` offline.** A validator that checked reachability
  would make the projection depend on network state, and two honest nodes would
  disagree — the same failure mode `memory/reducer.go:271` avoids by never
  re-sealing.
- **Keep blobs out of the archive digest.** Backup/restore may gain an optional
  `--include-blobs` sidecar, but the contribution manifest and its digest must be
  computed over events only, or an archive taken with blobs and one taken
  without would compare unequal for a reason that has nothing to do with history.
- **Make the blob sweep a separate operation from the fold.** `retention/blob-sweep`
  is a signed operation like any other; it is *reduced* by the materializer
  (so its record is history) but it never causes the materializer to touch a
  blob.
- **Survive partition-merge trivially**, which it does: OR-set identity is the
  attach event ID (§5.3), so two partitions attaching different bytes produce two
  elements that merge, and two partitions attaching the *same* file produce two
  elements with two ciphertexts and two addresses — the dedup loss
  `attachment-encryption.md` §1 already decided to accept, surfacing as merge
  behaviour rather than as a conflict.

New coverage this bead should add: a journey-style test that reconstructs a
workspace **with attachments in scope and no Blossom server running**, and
asserts the projection fingerprint is identical to the one produced with the
server up. That is the single assertion that pins the rule above.

---

## 7. Implementation shape

Not code — the shape a follow-up bead can execute. Ordered so each step is
useful before the next lands.

| # | Package / file | Contract | Pattern to imitate |
|---|---|---|---|
| 1 | `internal/blossom` (new) | thin wrapper over the vendored client: URL validation that cannot panic (§5.2.1), surfaced signing errors, extension stripping (§5.1), context propagation, streaming download, multi-server resolution order (§4.2) | `internal/nostr` publisher's wrapper-over-vendored shape |
| 2 | `internal/workspace/config.go` | `BlossomServers []string`, `maxBlossomServers`, canonicalization in `NormalizeConfig`; decide the `DisallowUnknownFields` break deliberately | `Relays` field, `maxRelays = 16` |
| 3 | `internal/protocol/attachment_content.go` (new) | `AttachmentContentV1` + `CanonicalAttachmentContentV1` / `ValidateAttachmentContentV1` | `compaction_record.go:86`, `retention_policy.go:149` |
| 4 | `internal/protocol/schemas.go` + `padme.go` (new) | `TaskArtifact.ExpiresAt`; `PadmeBucket`; shared JSON vector fixture | `memory.go:118` `ExpiresAt` |
| 5 | `web/src/domain/taskmodel/model.ts`, `web/src/domain/store/schema.ts` | TS padme twin reading the same fixture; bare-digest URL rule; `blobs` object store in the rebuilt set | the existing Go/TS validator pairing |
| 6 | `internal/attachment` (new) | `Seal` / `Open` with the five-step check (§3.4); 64 KiB chunking + sealed chunk manifest (§3.5) | `internal/memory` seal/open pair; `epochcustody` for key access |
| 7 | `internal/blobcache` (new) | ciphertext-only, digest-addressed, size-bounded, under `.manifest/blobs/` | `taskfabric/cache.go`, `epochcustody` durable-document + advisory-lock shape |
| 8 | `internal/coordination/retention_policy.go`, `internal/protocol/blob_sweep_record.go` (new) | `blob` retention family; `manifest.blob-sweep-record.v1`; `retention/blob-sweep`; plan → prove → delete | `RetentionCompactMethod`, `CompactionRecordV1`, `relay-history-gc.md` §3 |
| 9 | kind-24242 signer + server verifier | reuse the NIP-98 verifier from `33b385c`; replay LRU; `RejectUpload` byte budgets | `metrics-and-abuse-budgets.md` |
| 10 | `cmd/manifest` | `manifest attach` / `manifest fetch` / `manifest blob sweep`, typed refusals | the existing CLI refusal-code convention |
| 11 | `test/acceptance` | reconstruction-with-attachments-and-no-store (§6); extend `privacy_test.go` so its "attachments leak" assertion inverts | `journey1_reconstruction_test.go` |

Docs to amend when this lands, per `t0ph` §6:
`attachment-encryption.md` item 5 → the settled no-re-seal decision;
`content-encryption-boundary.md` "Not defended, deliberately" → an epoch-N blob
stays readable to a member removed at epoch N+1, and unlike cached prose it is
fetchable on demand.

---

## 8. Decisions, in one place

1. Uploads are signed by the **caller's workspace signer**. §4.1
2. Blossom servers are **local workspace config**, not signed team policy; there
   is no relay-style allowlist and there should not be. §4.2, Surprise 5
3. The **reference** carries a padme-bucketed ciphertext size, no name, no exact
   media type, and a plaintext `expires_at`. §3.3, Surprise 3
4. The **seal** carries `plaintext_sha256`, exact size, name, media type, and a
   duplicate `expires_at`, bound to `(repository, attachment_id, team, epoch)`. §3.2
5. Plaintext is **chunked at 64 KiB** so no byte leaves the NIP-44 conformance
   vectors' range. §3.5
6. Retention **extends** `RetentionPolicyV1` with a `blob` family but supplies a
   **new safety criterion**, because the shadow-fold proof is vacuous for blobs.
   §4.3, Surprise 2
7. Retirement signals are **orphaned, expired, purged** — never member removal. §4.3
8. Caches hold **ciphertext only** and are **not scrubbed on removal**;
   forward-only revocation is the standing commitment. §4.4
9. Blob availability **never** enters a projection or a state digest. §6
10. Prefer a **self-hosted Blossom store** beside the relay, so the retention
    owner has real delete authority and the missing upload `x`-tag check can be
    fixed. §4.2, Surprise 4
