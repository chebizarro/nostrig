# Blob retention: an owner for the Blossom lifecycle (nostrig-lexg)

Status: **design, no code.** P3.

Closes the gap named in [blob forward-secrecy policy](blob-forward-secrecy-policy.md)
(`t0ph`) and reserved as "policy, not plumbing" by
[Blossom transport](blossom-transport.md) (`33me`) §4.3: Blossom stores are
pinned by upload, and nothing in the tree sweeps orphaned references, expired
attachments, or the artifacts of purged tasks.

Builds on landed work: `ec3n` (`internal/blossom`), `bc4z`
(`protocol.AttachmentEnvelopeV1`, plaintext-digest binding), `d8yt`
(`protocol.PadmeBucket`), `nlxe` (`protocol.StripBlossomExtension`).

Imitates, and deliberately does **not** inherit the proof of, `v4zf`/`2xpy`
(`internal/indexer/compaction.go`, `internal/indexer/compaction_record.go`,
`internal/protocol/compaction_record.go`).

**Read §1 first.** Four things in the brief do not survive contact with the
code, and two of them change what this bead can be built on.

---

## 1. Surprises

### Surprise 1: there are no blob references yet, because the transport is unwired

`grep -rn "internal/blossom" --include='*.go' .` (excluding `third_party/`)
returns **nothing**. `ec3n` landed `blossom.Client.Upload`/`Download` and its
tests, and no caller. There is no attach command, no path that converts a
`blossom.Reference` into a `protocol.TaskArtifact`, and therefore **no blob in
any repository today**.

Two consequences, both load-bearing:

- `blossom.Reference` (`internal/blossom/blossom.go:38`) is *not*
  `protocol.TaskArtifact` (`internal/protocol/schemas.go:183`). It carries
  `URL`/`SHA256`/`SizeBytes` plus an embedded `AttachmentEnvelopeV1`;
  `TaskArtifact` has `Kind`/`URL`/`SHA256`/`MediaType`/`SizeBytes`/`Name`/`Reference`
  and **no envelope field at all**. Nothing today writes the envelope into the
  operation stream. The sweeper's whole plan is supposed to be buildable "from
  projection + envelope metadata" (brief §6) — and the projection cannot carry
  envelope metadata until somebody adds a field. §7.1 makes that a prerequisite
  and names it.
- Because nothing has ever attached, this bead can specify the reference wire
  format it needs (`expires_at`, `envelope`) as an *addition to an unused
  shape*, not as a migration. That window closes the moment the attach command
  lands. **This design should be implemented before or with the attach path,
  not after it.**

### Surprise 2: purge already deletes the references, in the projection only

`materializer.redactPurgedTask` (`internal/materializer/lifecycle.go:426`)
rebuilds a purged task from six fields — `ID`, `Title: "[purged]"`,
`Repository`, `Status`, `ClosedAt`, `CloseReason`, `DeletedAt`, `RecoverUntil`.
`Patches`, `Evidence` and `Transcript` are simply **not copied**.

So a sweeper that computed "orphaned" by scanning the *projection* would find a
purged task's blobs already unreferenced, and would report them as **orphaned**
when the true signal is **purged**. The two are different facts with different
audit meaning, and one of them (purge) is the strongest argument for this bead
existing (`33me` §4.3: purged blobs are "the one piece of a purged task that
survives redaction today, sitting in the clear on a third-party server").

Worse, the conflation is not merely cosmetic: it means the projection is a
*lossy* citation index. A blob cited only by a purged task is invisible in the
projection while its citing operation is still fully retained on disk. If the
purge is later found to be an error and the operator restores from an archive,
the events come back and the blob does not.

**Therefore: the unreferenced criterion is computed over the retained corpus of
operations, not over the projection.** The projection is used only for
*completeness gating* (§4.4). This is the single most important structural
decision in this document and it is forced by one uncopied struct field.

### Surprise 3: `expires_at` does not exist on the wire

`33me` §3.3 and §8.9 specify `expires_at` duplicated on the reference and inside
the seal. Neither landed. `grep ExpiresAt internal/protocol/*.go` finds it on
app-install challenges and nowhere near attachments;
`AttachmentEnvelopeV1` (`internal/protocol/sealed_attachment.go:20`) has exactly
six fields — `Schema`, `Repository`, `ID`, `Team`, `Epoch`, `PlaintextDigest`.

The **expired** retirement signal therefore has no input today. §7.1 lands it.

One implementation note that saves a debugging session: `blossom.Download`
compares envelopes with `frame.Envelope != reference.Envelope`
(`blossom.go:~228`), a struct equality that works only because every field is
comparable. Adding `ExpiresAt int64` keeps it working. Adding a slice or map
would silently fail to compile, which is the good outcome; adding an
`*int64` would compile and compare **pointers**, which is the bad one. Use a
value `int64`, zero meaning absent, and mirror the `omitempty` convention.

### Surprise 4: the sweeper has no delete authority in first-party code

`internal/blossom` exposes `NewClient`, `Upload`, `Download`. That is all
(`grep -n "func " internal/blossom/blossom.go`). The vendored client has
`Delete` (`third_party/fiatjaf.com/nostr/nipb0/blossom/delete.go:11`) and `List`
(`list.go:11`), neither wrapped, and both inherit the vendored defects `33me`
§5.2 catalogued — notably `httpCall` discarding context and
`authorizationHeader` returning `""` on a signing failure, which would turn "my
signer is locked" into an opaque server 401 *in the middle of a deletion run*.

`33me` §4.1 already established why the uploader's workspace signer must be the
signing key: khatru gates `handleDelete` on the stored descriptor's uploader
(`third_party/.../khatru/blossom/handlers.go:337`, `:145`). That decision is
what makes this bead implementable at all, and this design depends on it
absolutely: **a blob uploaded under a key the sweeping workspace does not hold
is not sweepable by that workspace.** §6.3.

### Surprise 5: chunking does not exist, so the sweep arithmetic is 1:1

`33me` §3.5 recommended chunking at 64 KiB with a sealed chunk manifest, and
§4.3 accordingly required the orphan check to "treat a chunk as referenced while
its manifest is referenced". `bc4z` landed the *other* branch by omission:
`blossom.Client.Upload` seals the whole plaintext in one `nip44.Encrypt` call
and uploads one blob.

Today, therefore: **one attachment, one blob, one digest.** No transitive
reachability, no manifest indirection, no partial sweep. The sweeper is a set
difference, not a graph traversal.

This is a simplification the design should *consume* but not *bake in*. §5.3
keeps the citation extractor pluggable so that if chunking arrives the criterion
gains a closure step rather than a rewrite. It also means the unvectored
`nip44.Encrypt` ≥ 2^16 branch (`attachment-encryption.md`) is live today for
every attachment over 64 KiB — out of scope here, but it is a defect this bead
noticed and §8 records it.

---

## 2. What this bead owes, restated

| Source | Requirement | Where it lands |
|---|---|---|
| `t0ph` | some code owns the blob lifecycle | §6 the sweeper |
| `t0ph` §6 | per-attachment retention opt-in with TTL | §7.1 `expires_at`, §4.2 |
| `33me` §4.3 | orphaned / expired / purged, never member removal | §4.2, §4.3 |
| `33me` §5 (Surprise 2) | supply an own safety criterion; the shadow fold is vacuous | §4 |
| `33me` §4.5 | swept blobs degrade to a sentinel, not a 404 retry storm | §6.5 |
| `33me` §6 | availability never enters a projection, digest, or fold | §5.4 |
| `v4zf`/`2xpy` | signed policy → plan → prove → signed record → apply | §5, §6 |

---

## 3. Why the inherited proof is vacuous, precisely

`indexer.verifyCompaction` (`compaction.go:~262`) folds the corpus without the
candidates into a shadow generation and compares
`tx.RepositoryProjectionSnapshot` byte for byte. Its doc comment says the
comparison "is the criterion itself rather than a proxy for it".

For events, that is true. For blobs it is a tautology, and it is worth being
exact about why rather than repeating `33me`'s one-line version:

> The shadow fold varies the **corpus of events**. A blob is not in the corpus.
> Deleting a blob changes no input to any fold, so the shadow snapshot is
> *identical to the active snapshot by construction*, for any candidate set,
> including "every blob in the repository". The criterion has no false and
> therefore carries no information.

Note the corollary, which is the design constraint the rest of this document
obeys: **the projection is invariant under blob deletion, and it must stay
that way** (§5.4). We are not looking for a criterion that makes deletion
visible to the fold. We are looking for a criterion that is *checkable against*
the fold's inputs without being *observable in* its outputs.

---

## 4. The safety criterion

A digest `d` is **sweepable** iff all five hold. The first three are the
retirement signals; the last two are the safety argument proper.

### 4.1 (S1) Provenance — `d` is explained

There exists at least one operation **this workspace has ingested and validated**
that cited `d` in a `TaskArtifact`. The sweeper deletes only blobs whose story it
knows.

This rules out the "unknown orphan" case — bytes sitting in a Blossom store with
no reference anywhere. Those are the *store operator's* garbage, not this
repository's history, and sweeping them would mean a workspace deleting blobs it
never uploaded on the strength of not having heard of them. That is exactly the
inference a partitioned or freshly-restored workspace must never make. Unknown
orphans are §9's open question, not this bead's job.

Provenance also defeats the only re-creation hazard: NIP-44 v2 uses a random
nonce, so two seals of identical plaintext produce different ciphertexts and
different digests. **A swept digest can never be regenerated by an honest
client.** A digest that vanishes and reappears is a replay, not a coincidence.

### 4.2 (S2) A retirement signal fired

Exactly one of, recorded per digest so the record says *why*:

- **`orphaned`** — every citing operation is in the union of accepted compaction
  records' `pruned_events` (`indexer.compactionPrunedEvents`,
  `compaction_record.go:~140`). The reference is gone from history because the
  owner signed it away. This is the natural coupling to `v4zf`: blob sweep runs
  **after** event compaction and consumes its output.
- **`expired`** — the citing operation's `TaskArtifact.ExpiresAt` (§7.1) is in
  the past, for **every** citing operation. Author-declared, opt-in, per
  attachment; `t0ph` §6's option (d).
- **`purged`** — every citing task is purged
  (`materializer.isPurgedTask`, `lifecycle.go:421`). Determined from the task's
  *status in the projection*, but the citation itself from the corpus
  (Surprise 2).

A digest cited by three operations where only two are expired is **not**
sweepable, and the plan must say so rather than silently dropping it — the
`SkippedUncheckpointed` counter in `CompactionPlan` (`compaction.go:~70`) is the
precedent for reporting the near-miss.

**Not** retirement signals, and the planner must contain no code path that could
become one: member removal, team dissolution, epoch rotation. `t0ph` settled
this — revocation is forward-only
(`content-encryption-boundary.md:177`, `internal/memory/reducer.go:271`). A
removed member kept the epoch key and can re-fetch from any mirror; deleting the
team's artifact because one member left is over-broad, unenforceable, and
security theatre with a real cost. The `epoch` field of
`AttachmentEnvelopeV1` is therefore **read by the sweeper for the record's audit
trail and never for a decision**. Say so in a comment at the field's read site,
because it is the obvious wrong thing to do and it is one line away.

### 4.3 (S3) Out of window

Older than the `blob` retention window in the signed `RetentionPolicyV1`
(`internal/protocol/retention_policy.go:110`), measured from the **citing
operation's `created_at`**, not from the Blossom descriptor's `uploaded`
timestamp, which a BUD-04 mirror resets.

Absent `blob` family in the table ⇒ **keep forever**, per the policy's own
stated default ("a family absent from the table is kept FOREVER … Nothing
inherits a default"). Absent policy ⇒ `ErrNoRetentionPolicy`, loudly, imitating
`planCompaction`'s refusal for the same reason: an operator told "0 blobs" would
conclude the store is tidy when the truth is nobody authorized anything.

### 4.4 (P1) No live citation, at a known-complete frontier

**The criterion.** After excluding the accepted-compaction pruned set, no
retained operation in the corpus carries a `TaskArtifact` whose `SHA256` is `d`.

Three qualifications make it a proof rather than a scan:

1. **Every citation site, derived not enumerated.** `TaskArtifact` appears at
   `schemas.go:136` (`Patches`), `:138` (`Evidence`), `:200`, `:216`, `:228`,
   `:230`, `:240` (`Transcript`, a **pointer to one**, not a slice) and
   `comments.go:63`. Eight sites, one of them singular, and `33me` §4.3 already
   warned: "Miss one and the sweeper deletes live evidence." §5.3 derives the
   extractor from the type by reflection with a compile-time-ish guard test, so
   a ninth site added by a future bead cannot be missed silently.
2. **Completeness gating.** The repository projection's `Completeness` must be
   `CompletenessComplete` (`internal/indexstore/coverage.go`), the same gate
   `retention policy-show` applies before printing windows
   (`cmd/manifest/retention_cli.go:~150`). "I have not heard of an operation
   citing `d`" is only evidence of absence when the workspace knows it has heard
   everything. A partitioned or mid-backfill workspace must refuse to sweep.
   This is where the positive criterion could go vacuous in the mirror-image of
   §3, and this is what stops it.
3. **Frontier pinning.** The plan records the generation ID and the corpus
   input-set digest it computed against (`GenerationRecord.InputSetDigest`,
   `compaction.go:~300`). At apply time the sweeper recomputes the criterion; if
   the corpus has moved, it recomputes rather than trusting, and refuses any
   digest that has become cited again.

### 4.5 (P2) Grace period

A digest is deleted no earlier than `retired_at + BlobSweepGraceSeconds`
(default 7 days; floor 24 hours, enforced in the validator, not the CLI).
`retired_at` is per digest in the signed record: the instant the signal in §4.2
fired.

The grace period is not decoration. `v4zf` gets its appeal window for free —
plan, sign, and apply are three operator actions and the shadow fold re-runs at
each — but a blob deletion has **no proof that re-runs meaningfully**, so the
window has to be bought explicitly. Between the signed record and the deletion,
a repository owner who disagrees can publish an operation that re-cites the
digest, and §4.4's recomputation at apply time will drop it from the set. That
is the appeal mechanism, and it is why apply recomputes rather than executing
the record verbatim.

### 4.6 What the criterion is, in one sentence

> Delete `d` only if this workspace knows where `d` came from, has a signed
> policy admitting its family, sees a named retirement signal on every operation
> that ever cited it, can see the whole corpus, finds no live citation there
> now, and found none a grace period ago either.

Its negation is observable — a single live citation falsifies it — which is
exactly the property §3 shows the inherited criterion lacks.

---

## 5. Wire format

### 5.1 Retention family

`internal/protocol/retention_policy.go`:

```go
// RetentionFamilyBlob is the attachment blob stream. Its window measures the
// citing operation's created_at, not the blob's upload time: a BUD-04 mirror
// resets the latter and would silently extend or shorten every window.
RetentionFamilyBlob RetentionFamily = "blob"
```

Added to `RetentionFamilies()` in canonical (sorted) order — `blob` sorts before
`comment-operation`, so it goes first, and `MaxRetentionWindows = 16` is
untouched.

`RetentionFamilyForDomain` is **not** extended. It maps an operation domain onto
a family for the event compactor; blobs are not an operation domain and forcing
them through that function would make `retention/blob-sweep` operations
themselves prunable by the event compactor. Leave the mapping alone and select
blob candidates by a separate path (§6.1).

### 5.2 The operation and the record

There is **no new event kind.** The brief asks for "kind numbers for the signed
plan + signed record"; the tree does not work that way. Every manifest operation
rides `protocol.KindOperation` and is distinguished by
`(domain, op)` (`internal/protocol/kinds.go`). Imitating `v4zf` means adding an
operation name, not a kind:

```go
// kinds.go
OpRetentionBlobSweep OperationName = "retention/blob-sweep"   // → DomainRetention, FamilyRetention
```

And there is **no signed plan.** `v4zf` has none either: `--plan` prints a
`CompactionPlan` and signs nothing, because a signed plan would be a second
authority a reader could mistake for permission. The plan is a local artifact;
the record is the only signed thing. Keep that.

```go
// internal/protocol/blob_sweep_record.go
const (
    SchemaBlobSweepRecordV1 = "manifest.blob-sweep-record.v1"
    MaxSweptBlobs           = 512   // mirrors MaxCompactionPrunedEvents
    MinBlobSweepGraceSeconds = 24 * 60 * 60
)

type SweptBlobV1 struct {
    Digest    string `json:"digest"`     // ciphertext sha256, lowercase hex
    Signal    string `json:"signal"`     // orphaned | expired | purged
    RetiredAt int64  `json:"retired_at"` // when the signal fired
}

type BlobSweepRecordV1 struct {
    Schema                 string        `json:"schema"`
    Repository             string        `json:"repository"`
    RetentionPolicyEventID string        `json:"retention_policy_event_id"`
    // UnreferencedAsOfGeneration and CorpusInputSetDigest are what replace
    // CompactionRecordV1.ProjectionDigest and BasisCheckpoints. A projection
    // digest would assert nothing here (§3); what a later auditor needs is the
    // corpus the unreferenced-ness was computed against, so the decision can be
    // re-derived rather than believed.
    UnreferencedAsOfGeneration string    `json:"unreferenced_as_of_generation"`
    CorpusInputSetDigest       string    `json:"corpus_input_set_digest"`
    SweptBlobs             []SweptBlobV1 `json:"swept_blobs"`   // sorted unique by digest
    GraceSeconds           int64         `json:"grace_seconds"`
    SweptAt                int64         `json:"swept_at"`
}
```

`CanonicalBlobSweepRecordV1` / `ValidateBlobSweepRecordV1` /
`DecodeBlobSweepRecord` / `BuildBlobSweepRecordOperation`, imitating
`compaction_record.go` function for function, including:

- refuse an empty `swept_blobs` (an empty record asserts a corpus digest nobody
  proved anything about — `compaction_record.go:~105`'s reasoning, verbatim);
- refuse `> MaxSweptBlobs`;
- require sorted-unique digests on the wire, not sorted here, so two encodings
  are the same bytes (`compaction_record.go:~85`);
- refuse `GraceSeconds < MinBlobSweepGraceSeconds`;
- **refuse an operation that names a task** — `compaction_record.go:170`'s guard
  applies unchanged and for the same reason: this is repository-wide state and a
  task-scoped envelope would be authorized against the wrong document;
- name the policy pin `retention_policy_event_id`, never `policy_event_id`, for
  the two-documents-one-name reason argued at `compaction_record.go:54`.

The existing `TestRetentionDomainIsInTheClosedVocabulary`
(`internal/protocol/compaction_record_test.go:126`) asserts
`len(DomainOperations(DomainRetention)) == 1`. It will fail. **That is the test
doing its job**; update it to assert both operations in canonical order.

### 5.3 The citation extractor

`internal/blobretention/citations.go`:

```go
// CitedDigests walks any decoded operation payload and returns every
// TaskArtifact.SHA256 it carries, at any depth.
func CitedDigests(payload any) []string
```

Reflective walk over struct fields, slices and pointers, collecting
`protocol.TaskArtifact` values wherever they appear. Reflection is the right
tool here despite the usual objections, because the failure mode of the
alternative is *silent deletion of live evidence* when a future bead adds a
ninth artifact-bearing field. Guard it with a test that reflects over every type
in `protocol` reachable from an operation payload, counts the `TaskArtifact`
sites, and fails when the count changes — so adding a site is a deliberate
green-to-red-to-green, not a silent widening.

Pluggability for chunking (Surprise 5): the extractor returns *direct* citations;
a separate `Closure(direct []string, resolve func(string) []string) []string`
composes with it and is the identity function today.

### 5.4 What must not change

`33me` §6's rule, restated because this bead is where it would be violated:

> Blob availability never enters a projection, a state digest, or a fold.

Concretely, four prohibitions on this implementation:

1. `materializer.validateArtifact` (`internal/materializer/sets.go:112`) stays
   purely structural. No reachability check, no sweep-record lookup.
2. A `retention/blob-sweep` operation is folded like any other operation — its
   record becomes history — but folding it **must not** alter any task's
   artifacts, status, or digest. It is repository-scoped state read by
   `AcceptedBlobSweepRecords` (§6.4), exactly as
   `AcceptedCompactionRecords` reads its own.
3. `TestJourney1ReconstructionAfterTotalHostedServiceLoss`
   (`test/acceptance/opshardening/journey1_reconstruction_test.go`) must pass
   with every blob deleted and no Blossom server reachable. Add the variant
   `33me` §6 asks for.
4. Backup/restore digests stay event-only.

---

## 6. The sweeper

### 6.1 Package layout

```
internal/blobretention/
    citations.go     CitedDigests, Closure                     (§5.3)
    plan.go          Plan, Candidate, PlanSweep                 (§6.2)
    apply.go         ApplySweepRecords                          (§6.3)
    records.go       AcceptedBlobSweepRecords, SweptDigests     (§6.4)
internal/blossom/
    delete.go        (*Client).Delete, (*Client).List           (§6.3)
internal/protocol/
    blob_sweep_record.go                                        (§5.2)
    retention_policy.go   +RetentionFamilyBlob                  (§5.1)
    schemas.go            +TaskArtifact.ExpiresAt, .Envelope    (§7.1)
cmd/manifest/
    retention_cli.go      +newRetentionBlobSweepCmd             (§6.6)
```

**A separate package, not `internal/indexer`.** `indexer` is already 574 lines
of compaction alone and its compaction code is entangled with generation
management for a reason that does not apply here — the shadow fold. The sweeper
needs `indexstore` reads and nothing else from the indexer. Depend on
`indexstore` and `protocol`; take the indexer's accepted-record readers through
a small interface so the sweeper is testable against a fake corpus.

**Not a daemon.** The brief offers "daemon? cron?"; the answer is neither, for
now. `v4zf` made every node that could compact its own deletion authority and
`2xpy` took that away deliberately (`compaction.go:~350`: "two operators
compacting the same repository would each remove history on their own say-so").
A background sweeper would reintroduce exactly that, with a destructive
side-effect on a third-party server and no undo. Ship it as an operator command;
revisit automation once there is an operator who has run it by hand and wants it
scheduled.

### 6.2 Plan

```go
type Candidate struct {
    Digest      string   // ciphertext sha256
    CitedBy     []string // operation event IDs, sorted — provenance (S1)
    Signal      string   // orphaned | expired | purged
    RetiredAt   int64
    Attachment  protocol.AttachmentEnvelopeV1 // audit only, never a decision (§4.2)
}

type Plan struct {
    Repository, PolicyEventID              string
    RepositoryPolicy, RepositoryPolicyEventID string  // carried forward, as CompactionPlan does
    Generation, CorpusInputSetDigest       string
    Candidates                             []Candidate
    EvaluatedAt                            time.Time
    SkippedPartiallyRetired                int  // some citations retired, some live (§4.2)
    SkippedInGrace                         int
    SkippedIncompleteProjection            bool
    Truncated                              int
}
```

Algorithm, one pass over the retained corpus plus one projection read:

1. Open a repository round (`beginRepositoryRound`) and hold the generation
   across plan and apply, for `compaction.go`'s stated reason: reading one
   generation and deleting against another proves the wrong thing safe.
2. Refuse unless projection `Completeness == CompletenessComplete` (§4.4.2).
3. Load the signed retention policy; refuse if absent; return an empty plan if
   the `blob` family is absent (keep forever).
4. Load `compactionPrunedEvents` — the exclusion set.
5. Stream replay inputs. For each retained operation, `CitedDigests(payload)`.
   Build `cited[digest] → []citation{eventID, createdAt, taskID, expiresAt}`,
   including citations from **pruned** operations (they are provenance, and
   their prunedness *is* the `orphaned` signal).
6. For each digest: live citations = citations from non-pruned operations whose
   task is not purged and whose `expires_at` has not passed. Non-empty ⇒ drop.
   Empty ⇒ classify the signal by precedence `purged > expired > orphaned`
   (most specific wins, because `purged` and `orphaned` co-occur once the purged
   task's operations are later compacted, and the audit trail should say the
   sharper thing).
7. Apply the window (§4.3) and the grace (§4.5), counting the skips.
8. Sort by digest; truncate to `MaxSweptBlobs` **oldest-`retired_at` first** with
   a digest tiebreak, so two nodes planning against the same corpus at the same
   instant select the same set — `planCompaction`'s determinism argument,
   unchanged.

### 6.3 Sign, then apply

`--sign` re-runs the plan (never trusts a printed one), builds the record,
signs it with the workspace signer through `signTeamPolicyEvent`, and submits it
via `runTeamPolicyCommand` with operation `retention-blob-sweep` — the same
shape as `runCompactionSign` (`retention_cli.go:~250`). Publishing deletes
nothing.

`--apply` is where bytes die:

1. Read accepted sweep records (§6.4); refuse if none, imitating
   `ErrNoCompactionRecord`.
2. **Recompute §4.4 against this corpus now.** Any digest that has become cited
   again is dropped from the set with a loud line, not an error — that is the
   appeal mechanism working (§4.5).
3. Refuse any digest still inside its grace window.
4. Refuse if the local corpus input-set digest differs from the record's *and*
   any dropped digest resulted — an operator applying a record built against a
   different corpus should be told, once, in a sentence.
5. For each surviving digest, in sorted order: `blossom.Client.Delete`.

The delete wrapper, `internal/blossom/delete.go`:

```go
// Delete removes a ciphertext blob from one Blossom server under a
// kind-24242 authorization event with t=delete and x=<digest>.
//
// The signer must be the uploader's: khatru gates handleDelete on the stored
// descriptor's uploader (third_party/.../khatru/blossom/handlers.go:337).
// A blob uploaded under a key this workspace does not hold is not deletable
// here, and Delete says so with a typed error rather than surfacing a 403.
func (c *Client) Delete(ctx context.Context, digest string) error
```

It must fix, locally, the two vendored defects that matter *specifically to a
deletion run* and would otherwise turn a partial failure into a mystery
(`33me` §5.2 items 2, 8): a signing failure must surface as
`blob_signer_unavailable`, not an opaque 401; and the context must be honoured
so a cancelled sweep stops rather than running to completion.

**Per-server outcomes, not a boolean.** A digest may be deleted from the primary
and refused by a mirror. The apply path reports per `(digest, server)` and
treats "deleted from at least the server named in the reference URL" as success
while listing the rest. It must not retry indefinitely and must not fail the
whole run for one unreachable mirror — `33me` §4.2 already conceded a hostile
or absent server can only refuse.

**Honesty requirement.** Print, and put in `--json`, the sentence that a signed
sweep record is an *authorization and an audit trail*, not an eraser: mirrors
outside the configured set, and anyone who downloaded the ciphertext, keep it.
This is the same class of claim `t0ph` refused to make about member removal, and
the CLI must not imply otherwise.

### 6.4 Reading records

`AcceptedBlobSweepRecords(ctx, repository)` mirrors
`AcceptedCompactionRecords` (`compaction_record.go:~65`) exactly: narrow the
scan by operation selector, skip records this workspace did not authorize
(`effectiveAllow`), decode, sort by `(created_at, event_id)`. The doc comment's
central claim transfers verbatim — the signed records *are* the state; there is
nothing to derive from them not already in them.

`SweptDigests(ctx, repository) map[string]SweepAttribution` is the union, and it
is what §6.5 renders from.

### 6.5 Recovery: a retired reference is discoverable, not dangling

The brief's §5 asks whether a reference to a deleted blob is discoverable. With
§6.4 it is, and the answer costs nothing at the fold layer:

- **The projection is unchanged.** The reference stays. It must
  (§5.4), and it should: the history is that this task had this evidence.
- **The view layer joins.** A reference whose digest appears in `SweptDigests`
  renders `[swept]` with the sweep record's event ID and signal, mirroring
  `[purged]` (`lifecycle.go:427`) — a *sentinel*, which is the tree's
  established idiom for "deliberately gone", not an error.
- **The fetcher refuses with typed codes**, extending `33me` §4.5:
  `blob_swept` (a signed record explains it — **never retry**),
  `blob_unavailable` (no explanation; the server may be down — retry is
  reasonable), `blob_digest_mismatch`, `blob_seal_invalid`,
  `blob_plaintext_mismatch`, `blob_signer_unavailable`.

The distinction between the first two is the whole point of §5: "we deleted this
on purpose, here is the signature" and "the server is down" are different
messages, and only one of them should produce a retry loop.

**Ordering hazard.** A client can hold a sweep record and a live reference at
once — that is the normal state after `--sign` and before `--apply`. The view
must render `[swept]` on the *record*, not on a fetch failure, so the message is
correct even while the bytes are still there. Correspondingly, a fetch that
*succeeds* for a digest with a sweep record is not an error; it is a mirror that
has not caught up, and it should be served with the sentinel alongside.

### 6.6 CLI

```
manifest retention blob-sweep --plan       # classify and print; delete nothing
manifest retention blob-sweep --sign       # publish the owner-signed record
manifest retention blob-sweep --apply      # recompute, then delete bytes
```

Under `retention`, not under a new `blossom` noun. It is authorized by the same
signed policy, submitted through the same team-policy command path, and shares
`--repo-addr` / `--index-db` / `--relay` / `--expected-frontier-digest` with
`retention compact`. A second top-level noun would put two halves of one
authority in two places. The brief's `manifest blossom sweep --dry-run` maps to
`--plan`; register `blossom sweep` as a hidden alias if the ergonomics are
wanted, but keep one implementation.

`--confirm` is deliberately **not** added. `--apply` is already the third
distinct operator action after `--plan` and `--sign`, `--plan` is the only
subcommand that runs without an explicit flag choice being made, and `v4zf`
ships no `--confirm` either. Adding one here would suggest the other two paths
are dangerous, which they are not.

Text output rows follow the tab-separated house style:
`blob-sweep\t<repo>\t<digest>\t<signal>\t<retired_at>`, plus a summary line
carrying the skip counters — `SkippedPartiallyRetired` especially, because "some
of this blob's citations are still live" is the most likely reason an operator's
expectation is not met.

---

## 7. Prerequisites this bead must land itself

### 7.1 `TaskArtifact` gains two fields

```go
type TaskArtifact struct {
    ...
    // ExpiresAt is the author's retention opt-in, in the CLEAR, because the
    // sweeper is keyless by design (33me Surprise 3). Duplicated inside
    // AttachmentEnvelopeV1 so a key-holder can detect a reference-side
    // downgrade. Zero means no expiry.
    ExpiresAt int64 `json:"expires_at,omitempty"`
    // Envelope is the public attachment binding (bc4z). Present only for
    // Blossom-transported attachments.
    Envelope *AttachmentEnvelopeV1 `json:"envelope,omitempty"`
}
```

and `AttachmentEnvelopeV1` gains `ExpiresAt int64` (Surprise 3 — a value, not a
pointer, so `blossom.Download`'s struct equality keeps working), validated as
`envelope.ExpiresAt == reference.ExpiresAt` when either is set.

The three-validator hazard is live: `internal/materializer/sets.go:112,129`,
`internal/taskmodel/model.go:648`, `web/src/domain/taskmodel/model.ts:353`. All
three must accept the new fields identically, and `33me` §5.1's shared JSON
fixture is the mechanism. Note `validateArtifactReference` (`sets.go:129`)
refuses `size_bytes != 0` on reference artifacts — `PadmeBucket(0) == 0` already
preserves that (`internal/protocol/padme.go:20`), and `expires_at` must not
acquire a similar implicit floor.

### 7.2 The attach path

This design assumes an operation that writes a `blossom.Reference` into a
`TaskArtifact`. It does not exist (Surprise 1). If it lands after this bead,
whoever writes it must be pointed at §7.1 or the sweeper will have no inputs and
no way to say so.

---

## 8. Adjacent defects — noted, not fixed

In the existing retention machinery (`v4zf`/`2xpy`), and whether each carries
over.

1. **`ApplyCompactionRecords` never checks the record's policy pin against the
   local policy.** `applyCompactionRecords` (`compaction.go:~470`) reads
   `accepted.Record.RetentionPolicyEventID` into `plan.PolicyEventID` and never
   compares it to `tx.RetentionPolicy`. For events this is survivable — the
   shadow fold is an independent backstop. **For blobs there is no backstop**,
   so §6.3 step 4 makes the pin check explicit. *Carries over, mitigated.*
2. **That same loop overwrites `plan.PolicyEventID` on every iteration**, so a
   multi-record apply reports the last record's pin as if it were the run's.
   Cosmetic for events; would be misleading in a sweep audit trail. §6 records
   the pin per record. *Carries over, avoided.*
3. **Window age is measured from `created_at`, which the signer chooses.** A
   backdated operation is prunable early. Same exposure for
   `TaskArtifact.ExpiresAt`, which is *also* author-chosen — an author can mark
   an attachment expired the moment it is created. Arguably that is the feature
   (opt-in TTL), but combined with §4.2's "every citing operation" rule it means
   **one** citing operation with a hostile `expires_at` cannot retire a blob,
   while a single-citation blob can be retired by its own author at will. That
   is the correct blast radius, and it is worth an explicit test.
4. **`normalizeSnapshotGeneration` (`compaction.go:~330`) is a whole-document
   `strings.ReplaceAll` of the generation ID.** A generation ID appearing
   incidentally inside projected content would be rewritten in both snapshots —
   currently harmless because IDs are `compact-<digest12>-<nanos>`, but it is a
   textual normalization standing in for a structural one. *Does not carry
   over*: the blob record has no projection digest at all (§5.2).
5. **`DeleteRetainedEvents` is local-index-only.** Nothing deletes events from
   relays; a compaction record is authority plus audit, and the bytes may live
   on. This is precisely the blob situation with mirrors (§6.3), so the existing
   machinery already sets the honesty precedent — the CLI should state it in
   both places, and today states it in neither. *Carries over.*
6. **`nip44.Encrypt`'s ≥ 2^16 branch has no conformance-vector coverage**
   (`attachment-encryption.md`), and `bc4z` landed single-blob sealing
   (Surprise 5), so every attachment over 64 KiB uses it today. Not a retention
   defect, but this bead's reading made it current rather than theoretical.
7. **The vendored Blossom defects `33me` §5.2 catalogued are still unfixed** in
   `third_party/`; `ec3n` fixed only the `NewClient` panic (defect 1, cited at
   `internal/blossom/blossom.go:~55`). Items 2 and 8 are on the deletion path
   and §6.3 wraps them; 3 and 4 (upload auth not bound to the blob; no replay
   cache) are server-side and remain open.

---

## 9. Open questions

1. **Unknown orphans.** Blobs in a store with no reference anywhere are excluded
   by §4.1 on purpose. A store operator sweeping its own garbage — by uploader
   pubkey, with a much longer TTL, and with no repository semantics — is a
   different bead with a different authority model.
2. **Multi-repository blobs.** Nothing prevents two repositories citing one
   digest, and §4.4 is scoped to one repository. Today it cannot happen
   (a random NIP-44 nonce per seal makes digests unique per upload), but a
   future dedup or mirror-import feature would break the assumption. The
   invariant should be written down as a test, not just relied on.
3. **Scheduling.** §6.1 declines a daemon. Revisit with an operator who has run
   `--apply` by hand.
