# Sealed content and the read-path features it costs

Status: design memo — recommendations, no code changed
Beads: nostrig-6m5v (set-valued content), nostrig-6tef (PackPrime over sealed
memories), nostrig-xen5 (local decrypted search index)
Cross-references: [content-encryption-boundary.md](content-encryption-boundary.md)
(nostrig-4tlr), [task-content-encryption.md](task-content-encryption.md)
(nostrig-bs6q), [sealed-task-title.md](sealed-task-title.md) (nostrig-i6ya),
[epoch-key-custody.md](epoch-key-custody.md) (nostrig-d7ar),
[nip44-extended-length-branch.md](nip44-extended-length-branch.md) (nostrig-jy0r),
[blossom-transport.md](blossom-transport.md) (nostrig-33me)

## Scope

Three beads were filed separately but ask one question: **what does encrypting a
field cost the read-path features Manifest ships with plaintext access?** Each
of the three is a place where sealing something removed a capability, and the
bead asks whether to buy the capability back and at what price.

The short answer, established below against live code: two of the three are much
smaller than their briefs suggest, one is not a design question at all any more,
and the investigation turned up three premise reversals and two real defects
that matter more than any of the three headline decisions.

---

## Part 1 — Ground truth

### 1.1 `element_id` is not a hash. It is the plaintext.

The brief (from nostrig-bs6q's scratch work) says plaintext values in
`element_id` leak, and that `'security'` was recovered from an `element_id`
alone in four guesses — the shape of a *confirmation oracle* against an unsalted
digest. That framing is preserved verbatim in a live test comment:

```go
// internal/materializer/sealed_task_content_test.go:118
// element_id is a public sha256 over the plaintext, which is a confirmation
// oracle for a small vocabulary
```

**This is false on live code.** `ElementID` is a plain `string` on the operation
body (`internal/protocol/schemas.go:31`), validated only for non-emptiness
(`internal/protocol/validate.go:569`), and passed through the materializer
opaquely (`internal/materializer/reducers.go:51`). Every producer sets it to the
raw member value:

```go
// internal/testsupport/bdfixture/index.go:546
Op: protocol.OpSetAdd, Field: "labels", ElementID: label, Value: mustEncode(label)
```

`internal/taskfabric/operation_compiler.go:510` reconstructs the same triple
`{field, element, value}` from replay with no hashing anywhere. There is no call
to `sha256` on an `element_id` path in the repository.

`docs/designs/task-content-encryption.md:11` already records the correction:

> `element_id` on an OR-set add **is** the label string

So the leak is not four guesses against a digest. It is **zero guesses**: the
label is in `element_id` in the clear, and independently in `value` in the
clear, in a signed public event. Recovering it is reading it.

This does not change 6m5v's *conclusion* — labels remain unsealable — but it
changes the cost of every option below, because the options that defeat a
guessing attack (salting, PIR, Bloom filters) defeat an attack that is not the
one being run.

**CORRIGENDUM (nostrig-aad1):** §1.1 above is wrong. The investigation traced
`element_id` through the `bdfixture` test harness
(`internal/testsupport/bdfixture/index.go:546`), which sets `ElementID` to the
raw label string as a fixture shortcut, bypassing the runtime compiler. The
live task-fabric compiler at `internal/taskfabric/operation_compiler.go:238`
computes `op.ElementID = stableMutationID("set", field, value)`; `stableMutationID`
(`:1024`) is a SHA-256 hex digest. The rich-mutation path
(`rich_mutation.go:349`) does the same.

The correct rendering is already in-tree at
`docs/designs/task-content-encryption.md:11-17`: `element_id` is a **public
SHA-256 digest of the label** — a confirmation oracle for a small vocabulary,
exactly the attack the bs6q four-guess experiment demonstrated.
`content-encryption-boundary.md`'s deferred-items section already carries
the same correction. The bdfixture shortcut (`ElementID` = raw label) is not
the wire format; it is a test convenience the real compiler overrides.

§3.1's recommendation (accept the leak) stands unchanged: labels remain
unsealable for the four structural grounds in
`TestEveryORSetFieldRefusesSealing`. The corrigendum only corrects the
attack path — a sha256-confirmation-oracle for small vocabularies, not a
raw-plaintext read — which does not alter the conclusion.

### 1.2 There is no `subscribers` field.

The bead names "labels, subscribers" as the two set-valued members. `labels`
exists (`internal/materializer/sets.go:30`, alongside `skills`, `spec_ids`,
`project_ids`, `label_ids`, `commits`, `pull_requests`,
`customer_request_refs`, `intake_request_refs`, `aliases`). **`subscribers` does
not exist anywhere in the codebase** — no Go identifier, no TypeScript field, no
protocol member.

Subscription is modelled the other way round. A person's watch list lives on
*their own* preferences record as a list of task IDs:

```go
// internal/protocol/notification_preferences.go:213
TaskSubscriptions []string `json:"task_subscriptions,omitempty"`

// internal/notification/rules.go:93
if !containsString(preferences.TaskSubscriptions, comment.TaskID) { continue }
```

This inverts the bead. There is no task-side subscriber set to seal or leak.
See §4.2 — the inversion makes the privacy situation *worse*, not better.

### 1.3 PackPrime does not skip. It aborts.

"Fails closed" is used loosely in `content-encryption-boundary.md:158`. Live
code has **three different behaviours** in one file
(`internal/memory/query.go`):

| Path | Line | Behaviour on a non-plaintext memory |
|---|---|---|
| `PackPrime` | 273 | **returns an error for the whole call** |
| `listAt(strict=true)` (the Prime path) | 122 | **returns an error for the whole call** |
| `listAt(strict=false)` (list/recall) | 125 | silently skips the record |
| `memoryReadableAt` | 330 | silently excludes the record |

So the answer to the bead's "(a) skips silently (b) returns error (c) omits from
the pack" is: **(b) on the prime path, (a) elsewhere.** A single sealed memory
anywhere in the requested scope does not reduce the pack — it destroys it. See
§4.1; this is the sharpest defect in the memo.

Note the predicate is `SupportedPlaintext()`
(`internal/protocol/memory.go:79`), which is true only for `public` and
`internal`. It keys on the **sensitivity label**, not on whether a `sealed`
record is actually present. Validation does force the two to agree at write time
(`memory.go:312`, `RequiresSealing`), so today they coincide — but the refusal
is written against the label, and the coupling is an invariant maintained
elsewhere rather than a property checked here.

### 1.4 Search is already purely local. xen5 is much smaller than it looks.

`internal/search` (`lexical.go`) owns deterministic tokenization and scoring;
its package comment is explicit that SQLite FTS "is only a candidate accelerator
and never defines matching, ranking, snippets, or ordering." `search.Build`
produces a `Document`, and the document is written to the **index store**
(`internal/indexstore/sqlcore/query_projection.go:114,124`) — a local SQLite
projection, or the hosted Postgres variant. **It is never published as a Nostr
event.** There is no relay-side search index.

`web/src/domain/search` does **not exist** — the brief's second path is stale.
The web side carries search structures inside saved views
(`web/src/domain/savedview/canonical.ts:846`) and builds an empty-hash document
in `web/src/domain/store/boards.ts:125`.

Memory search is separate and simpler: a substring match against
`NormalizedSearchText` (`internal/indexstore/sqlcore/memory.go:88,140`), which
for a sealed memory is built from the key alone:

```go
// internal/indexstore/memory.go:177
output.NormalizedSearchText = strings.ToLower(output.Snapshot.Key)
```

versus key + title + body + tags for a plaintext one (line 179). That single
`if` is the entirety of "sealed memories aren't findable by title or body."

The consequence for xen5: the architecture 4tlr describes as future work —
"search stays local and plaintext, derived from content the member already
decrypted" — **is the architecture that already exists for plaintext content.**
xen5 is not "build a local search index." It is "extend the local index that
already exists to cover content the holder can decrypt."

---

## Part 2 — What Manifest currently promises

Assembling the promises, because the bead's §4 hypothesis — that a forward-only
revocation promise plus a findability promise forces the local-index answer —
turns out to be correct, and provable from documents already merged.

**Promise A — forward-only revocation.** `sealed-task-title.md:149`: "Content
sealed under epoch N+1 is unreadable to a member removed before it." Note the
tense. This is *forward*-only: it says nothing about content sealed under epoch
N, which the removed member legitimately holds a key for and keeps forever.
`content-encryption-boundary.md:150` concedes exactly this for blobs — "a blob
is never re-sealed, so a removed member keeps access to every attachment from
before their removal."

**Promise B — no server-side encrypted search.** The frozen inventory, quoted at
`content-encryption-boundary.md:97`: "Private search is client-side after
decryption; no server-side encrypted search is offered."

**Promise C — labels are plaintext, and this is permanent.**
`task-content-encryption.md:188`: "Labels are plaintext and unfixable under this
scheme."

**Promise D — prime fails closed on sealed memories**
(`content-encryption-boundary.md:158`), described as "the pre-existing
behaviour," i.e. inherited, not chosen.

### The reasoning the bead asks for

If Promise A is genuinely *forward*-only, then a member holding epoch key N is
authorized — by the design's own statement — to read everything sealed under N.
A local index built by that member, from content they already decrypted, over
keys they legitimately hold, **discloses nothing Promise A protects.** The
exclusion of removed members is enforced by key rotation at epoch N+1, not by
withholding an index for epoch N.

So the trade the bead frames as "searchability versus removed-member exclusion"
is not a trade. It is only a trade if the promise were retroactive — if removal
were supposed to revoke access to *past* content — and Promise A explicitly is
not that, and the blob concession at line 150 confirms the project has already
accepted the non-retroactive reading.

Meanwhile Promise B forbids the server-side alternative outright.

**Therefore the local decrypted index is the only answer consistent with the
promises already made.** Not a preference — the other two options are closed by
documents already merged. The same reasoning licenses opening sealed memories in
prime for a key-holder (§3.2), because it is the identical act: a holder using a
key they legitimately have.

---

## Part 3 — Recommendations

### 3.1 nostrig-6m5v — accept the leak, and fix the documentation instead

**Recommendation: accept.** Close as wontfix-by-design, with two documentation
corrections (§4.3, §4.4) as the actual deliverable.

The four options assessed against the ground truth in §1.1:

- **Deterministic AEAD (SIV).** Solves nondeterminism, so two adds of one label
  would converge. But a deterministic ciphertext is a stable pseudonym: an
  observer counts how many tasks share label `X`, watches `X` get added and
  removed, and correlates `X` with release cycles. Against a label vocabulary of
  a few dozen team-specific words, frequency analysis recovers the mapping
  quickly. It also abandons NIP-44 — a bespoke cipher on the wire, which is
  precisely the direction `nip44-extended-length-branch.md` argues against, that
  document having chosen to extend the *standard* rather than fork it. Cost:
  high. Benefit: converts a plaintext read into an easy inference. **No.**
- **PIR.** Server-side query privacy. Manifest's server is a *relay*, which
  serves filters over signed public events; PIR is not expressible in that model
  without abandoning Nostr transport. **Out of scope by several orders of
  magnitude.**
- **Bloom filter / PSI set membership.** Would hide membership from a reader who
  does not know the label, but the OR-set needs `element_id` to *converge*
  concurrent adds and to let a remover locate the adds it is tombstoning
  (`operation_compiler.go:496`, matching removes against
  `k.element == op.ElementID`). A probabilistic membership structure cannot
  serve as a CRDT element identity — false positives would merge distinct
  labels. **Structurally incompatible.**
- **Accept.** Labels are, in practice, shared vocabulary: their purpose is
  cross-task filtering by every member and by keyless indexers. The four grounds
  in `TestEveryORSetFieldRefusesSealing` remain sound (only the third,
  the "sha256 oracle," is misdescribed — and its correction makes the leak worse
  in degree, not different in kind).

The honest statement is that **label names are public metadata, and that is a
property of the design, not an oversight.** The thing to fix is any place
claiming otherwise (§4.3).

### 3.2 nostrig-6tef — PackPrime transparently opens sealed memories for a key holder

**Recommendation: open transparently**, and separately fix the abort (§4.1),
which should be fixed regardless of the outcome here.

Reasons:

1. **The blocker named in the design is gone.** Line 157 says "wiring key
   custody into prime is its own change." `epoch-key-custody.md` (nostrig-d7ar)
   landed that change: `manifest grant sync-keys` writes unwrapped epoch keys to
   `.manifest/epoch-keys.json`. The dependency 6tef was waiting on has already
   been discharged; the bead's framing predates it.
2. **Fail-closed here is not a security boundary, it is a missing feature.**
   Line 158 calls it "the pre-existing behaviour" — inherited from when
   `private`/`secret` were *rejected values*, not encryption. Refusing to open
   content for the one party who holds the key protects nobody: that party can
   run `manifest memory show` and read it. Prime is the one surface where the
   holder cannot, which is arbitrary.
3. **The typed sealed plaintext already carries its own binding.** Per
   `content-encryption-boundary.md:85`, `Open` verifies five binding fields
   against the envelope and rejects a splice. Prime opening a sealed record
   inherits that integrity check; it is not weakening a check, it is calling one.

**Boundary to hold:** the opened plaintext goes into the returned `PrimeResult`
in memory and must **never** be written back to `memory_projections`. That would
put plaintext on shared disk and, as line 106 puts it, "forfeit the whole
exercise." Prime opens *for a caller*; it does not open *into the projection*.

### 3.3 nostrig-xen5 — build the local decrypted index

**Recommendation: build it**, at a cost materially lower than the bead assumes.

Per §2, it is the only option the existing promises permit. Per §1.4, the
infrastructure exists: `internal/search` is already local-only and never leaves
the client, and memory search is one `NormalizedSearchText` assignment.

Scoping, in ascending order of cost:

- **Memory search** is nearly free. `internal/indexstore/memory.go:177` needs a
  key-holding variant that builds the normalized text from opened title/body/tags
  — the same `if` with a decrypt in front. Only the store must differ: it has to
  be a **local, key-holder-private** table, not `memory_projections`, which is
  shared and may be hosted Postgres.
- **Task search** over sealed scalar fields (`description`, `design`, `notes`,
  `acceptance_criteria`, `blocker_description`) reuses `search.Build` unchanged;
  the work is feeding it opened text and storing the resulting `Document`
  locally. Note `title` is *not* on that list today — `sealed-task-title.md`
  proposes the `[sealed]` sentinel, and if that lands, title joins this set and
  becomes the highest-weight field (`fieldWeightTitle = 8`), which is exactly
  when a local index stops being a nicety.

**Storage separation is the whole design.** The rule is one line: *anything
derived from opened plaintext lives in a store that never syncs and is never
hosted.* Placing decrypted-derived rows in `memory_projections` or the shared
task projection is the single failure mode, and it is the one to write a test
against.

### 3.4 How the three interact

- **6tef → xen5.** These are the same capability, applied at two surfaces:
  "open sealed content for a caller who holds the key." Deciding 6tef the way
  §3.2 recommends builds the open-on-read plumbing — key lookup, `Open` with
  binding verification, an in-memory-only result — and xen5 then reuses it
  behind an indexer instead of a packer. **Doing 6tef first cuts xen5's cost
  substantially; doing xen5 first would build the same plumbing under a
  different name.** Sequence 6tef → xen5.
- **6m5v → xen5.** Accepting plaintext labels means labels stay in the *shared*
  index and remain searchable by keyless readers. The local index only ever
  needs to cover sealed scalar prose. This keeps xen5 narrow, and is a real
  argument for §3.1's "accept": had labels been sealed, every label query would
  have had to move into the local index too.
- **6m5v → 6tef.** `RankMemory` (`query.go:279`) ranks against the query;
  memories carry `Tags`, the memory analogue of labels, and those are plaintext
  and absent from the wire for a sealed memory
  (`memory.go:307` — `tags` must be absent). So even after §3.2, prime's
  *ranking* over sealed memories works only on opened text. Prime must rank
  after opening, not before — which falls out naturally if opening happens in
  `listAt`, but not if it is bolted onto `PackPrime` after the ranking loop.
- **`sealed-task-title.md` → all three.** If the `[sealed]` sentinel lands,
  sealed titles appear in the shared index as the literal string `[sealed]`,
  which will match a search for "sealed" and rank at weight 8. Whoever
  implements the sentinel should confirm it is excluded from tokenization —
  filed as a follow-up in §4.5.

---

## Part 4 — Adjacent defects and surprises

### 4.1 Defect: one sealed memory destroys the whole prime call

The most serious finding. `internal/memory/query.go:122` and `:273` return an
error for the entire request when *any* candidate is non-plaintext. `Prime` calls
`listAt(..., strict=true)` (`:262`), so a caller who asks for a broad scope
containing a single sealed memory gets no pack at all — not a smaller pack, no
pack. Meanwhile `memoryReadableAt:330` and `listAt(strict=false)` silently skip
the same record for list and recall.

That inconsistency is not defensible under either resolution of 6tef. Even the
strictest reading of "fail closed" means *omit the record*, not *fail the
request*. And it is a self-inflicted availability problem: any member can seal
one memory in a shared scope and break prime for everyone else in that scope.

**Fix independently of 6tef:** make the non-plaintext branch skip and record the
omission in `PrimeResult` (a count, or the memory IDs) so the caller learns the
pack is partial. Prime already has a notion of records that do not fit —
`prime.Used+cost > prime.Budget` (`:311`) silently `continue`s — so partial
results are established behaviour; this makes the sealed case consistent with
it. **Recommend filing as a bug at P2**, above all three P4 beads.

### 4.2 Defect: the subscription leak is real, but on the wrong record

§1.2 found no task-side subscriber set — so 6m5v's stated leak does not exist.
What exists is worse. `TaskSubscriptions` is a plaintext list of task IDs on a
**kind-30910 addressable replaceable event**
(`internal/protocol/notification_preferences.go:193,260`) — a per-person record,
signed by and attributable to that person's pubkey, published to relays,
holding up to 512 task IDs (`MaxNotificationTaskSubscriptions`, `:30`).

A task-side subscriber set would leak "who watches this task" to someone who
already found the task. The preferences record leaks the **inverse and strictly
stronger** fact: given a pubkey, everything that pubkey is watching, in one
fetch, without needing to enumerate tasks. That is an interest profile — who is
watching the security tasks, whose watch list changed the week before an
incident. It survives sealing the task entirely: seal every scalar field on a
task and its ID still appears in the watchers' public preference records.

Worth noting alongside: `ProjectFollows` on the same record has the same shape.

**Recommend filing separately.** It is not 6m5v — 6m5v's subject does not exist —
and it is not fixed by anything in this memo. The plausible direction is sealing
the preferences payload to the owner's own key (it is read by its owner and by
the notification evaluator, a much narrower audience than labels), which makes
it a genuinely different design question from set-valued content.

### 4.3 Defect: a stale claim frozen into a test comment

`internal/materializer/sealed_task_content_test.go:118` states element_id "is a
public sha256 over the plaintext." It is not (§1.1). The file's own preamble
argues that a test should be "the rule, not a description of the rule" — and
here a comment inside that file states a false fact about the wire format, in a
file explicitly designed to be the durable record. The assertion it accompanies
is correct; only the reason is wrong.

`docs/designs/task-content-encryption.md:11` already carries the correction, so
the two disagree in-tree today. Fix the comment to say element_id **is** the
plaintext label, which is a stronger justification for the same refusal.

### 4.4 Audit: does any current claim overstate label privacy?

Applying bs6q's audit to the plaintext path, as the bead asks. The result is
mostly reassuring: `task-content-encryption.md:188` says plainly that labels are
plaintext and unfixable, and `TestEveryORSetFieldRefusesSealing` enforces it. No
document found claims labels are private.

The gap is not a false claim but a **missing** one: the sealable-field
vocabulary is documented, tested and pinned
(`TestSealableVocabularyIsExactlyTheDesignedSet`), while the corresponding
user-facing statement — *label names, project membership, aliases, skills,
commits and PR references are public to anyone who can read the event stream,
permanently, including after your removal from the team* — appears in no
user-facing document. A user who reads "Manifest encrypts task content" will not
infer it. Recommend a "what sealing does not hide" section wherever the
encryption story is told to users.

### 4.5 Surprises

Collected, since every design memo this session found premise reversals.

1. **The four-guess oracle does not exist** (§1.1). The plaintext is in the
   clear in two places; there is no digest to attack. The conclusion survives,
   the reasoning does not, and one option (salting/deterministic AEAD to defeat
   guessing) was aimed at an attack nobody needs to run.
2. **`subscribers` does not exist** (§1.2). Half of 6m5v's subject matter is not
   in the codebase, and the real subscription leak is on a different record with
   a different and worse shape (§4.2).
3. **`web/src/domain/search` does not exist** (§1.4). The brief's path is stale.
4. **"Fails closed" means abort, not skip** (§1.3), and the codebase does it
   three different ways in one file (§4.1).
5. **xen5's architecture already ships.** `internal/search` is already
   local-only, never relayed. The bead reads as "build a new local index"; the
   work is extending an existing one.
6. **6tef's stated blocker was removed by a design that has already landed.**
   `content-encryption-boundary.md:157` defers on key custody; `epoch-key-custody.md`
   delivered it. The bead is stale relative to the tree.
7. **Prime's refusal keys on the sensitivity *label*, not on the presence of
   sealed content** (`SupportedPlaintext`, §1.3). Correct today only because
   write validation forces the two to agree — an invariant held somewhere else.
8. **A hosted index store exists** (`hosted-postgres-index-store.md`), which
   means "local index" is not a property of `internal/search` but of *which
   store* it writes to. `search.HashedTerms` is `sha256` per token
   (`lexical.go:135`), unsalted — for **plaintext** tasks this is fine, since
   the plaintext sits in the same row. But it is precisely the confirmation
   oracle that §1.1 shows does *not* exist on element_id, and it would become
   live the moment anyone routed decrypted-derived terms into a hosted store.
   That is the failure mode §3.3 makes its central rule, and the reason the rule
   deserves a test rather than a paragraph.

---

## Summary of recommendations

| Bead | Recommendation | Cost |
|---|---|---|
| 6m5v | **Accept the leak.** Labels are public metadata by design. Deliverable is documentation (§4.3, §4.4), not code. | Low |
| 6tef | **Open transparently for key holders.** The custody blocker already landed. Never write opened text to the projection. | Medium |
| xen5 | **Build the local index.** Only option the existing promises allow; reuses `internal/search` and 6tef's plumbing. | Medium-low if sequenced after 6tef |

Sequence: fix §4.1 first (P2 bug, independent), then 6tef, then xen5. File §4.2
as its own issue; it is not 6m5v.
