# Can a task title be sealed? (nostrig-i6ya)

Status: **recommendation — option (c), a synthesized sentinel, with one
correction to the premise that produced the question.** Extends
[task content encryption](task-content-encryption.md) and
[content encryption boundary](content-encryption-boundary.md).

## Scope

`nostrig-bs6q` refused `title` and recorded the refusal in code
(`protocol.taskFieldSealRefusals["title"]`), in the design, and in the privacy
suite's criterion (h) commentary. The refusal names one blocker as decisive:

> `internal/taskmodel` exists **to be read by tooling that knows nothing about
> Manifest**, and therefore holds no epoch key and never will. […] every way out
> is a change to a frozen compatibility contract rather than to encryption:
> a placeholder […] invents content and changes what `make compat` guards.

This document asks what `internal/taskmodel` actually promises, traces title and
description through every consumer, and decides among (a) a versioned
projection, (b) a permanently public title, and (c) a synthesized placeholder.

The finding that decides it is that **the tree already does (c)**, on the same
field, through the same projection, into the same signed artifacts and the same
checked-in fixtures.

## 1. What `internal/taskmodel` actually promises

### It is not the `bd` compatibility contract

The most load-bearing correction. `cmd/bd` and `internal/bdcompat` **do not
import `internal/taskmodel` at all**. The frozen contract in
[bd-compatibility-contract.md](bd-compatibility-contract.md) explicitly disowns
the projection:

> **Not byte-compatible.** Output is Manifest's own `manifest.bd.*.v1` schemas.
> […] **`.beads/issues.jsonl` is never authority.** It is a sync-maintained
> compatibility projection. `bd` will read a `.beads` directory only as a hint
> to locate a workspace root, and **never parses the projection**.

`make compat` runs `./cmd/bd` and `./test/compat/beads`. Neither package is in
`taskmodel`'s import graph. So the sentence "a placeholder changes what
`make compat` guards" is, as written, false: `make compat` does not guard the
`taskmodel` projection at all. Whatever a sealed title breaks, it is not the
frozen `bd` contract.

### What it actually is: three surfaces, only one of them external

`internal/taskmodel` is imported by 34 files. Grouped by what they promise:

1. **A signed, published, public Nostr event.** `EncodeCanonical` produces the
   `cascadia.task-state.v2` content of the V2 compatibility event that
   `nostr.BuildTaskStateEvent` builds and `taskfabric/mutation_bundle.go:350`
   signs and publishes on the dual-write path. This is the real external
   surface, and it is a *wire* format, not an on-disk one.
2. **A revision hash on the mandatory native path.** `materializer.Snapshot`
   calls `V2CompatibilityRevision` → `projectV3Document` → `taskmodel.Normalize`
   **unconditionally**, for every checkpoint, whether or not dual-write is
   enabled. The projection is not an optional compatibility side-car; it is a
   required input to native V3 checkpointing.
3. **Interchange and import.** `internal/beads` (export/import/renderer),
   `internal/importinterchange`, `internal/converter`, `internal/reconcile`.

Only (1) faces tooling that holds no epoch key. (2) faces Manifest's own
materializer, and it is (2) — not (1) — that makes the refusal *hard*, because
it means a sealed title fails every snapshot rather than only degrading an
export.

**Contract shape:** in-memory struct → JSON wire, with an unusually strict
decoder. `DecodeCanonical` carries an explicit 40-key allowlist, calls
`DisallowUnknownFields`, rejects trailing JSON, and requires
`schema_version == "cascadia.task-state.v2"` **exactly**. This is a closed-world
format. It cannot be extended in place.

## 2. How title differs from description, technically

| | `Title` | `Description` |
|---|---|---|
| JSON tag | `json:"title"` — always emitted | `json:"description,omitempty"` — absent when empty |
| `Normalize` | `if d.Title == "" { return nil, fmt.Errorf("task title is required") }` (model.go:443) | no check at all |
| `Snapshot` | required (`snapshot.go:44`) | not required |
| `ValidateTaskCheckpointEvent` | required, keyless | not required |
| Beads import | `import.go:204` rejects an empty title | tolerated |
| Interchange | `interchange.go:324` rejects an empty title | tolerated |
| Semantic use | title dedup (`normalizedTitle`, `bd find-duplicates`), Gitea drift reconciliation (`reconcile.go:161`) | none |

So the asymmetry is precisely three hard non-empty checks plus two semantic
consumers, against zero for description.

**Description-empty is already visible in the wild, on the public wire.** This
is the precedent bs6q's own tests establish: `sealed_task_content_test.go:193`
asserts that sealing leaves `Task.Description == ""`, and `v2_projection.go:61`
copies `state.Description` verbatim with no sealed-content awareness whatsoever.
A sealed task therefore already publishes a signed, public
`cascadia.task-state.v2` event with **no `description` key at all**. bs6q named
this honestly ("projections of a sealed description are empty, not redacted").
Absence is already shipping; only the *representation* of absence is open.

## 3. What Beads tooling does with title

Nothing hashes it for a URL, and nothing derives an identifier from it. The
frozen contract is explicit: display aliases are resolved "canonical ID, then
permanent display alias, then imported or provisional alias. **No prefix, fuzzy,
or title matching.**" Title is used for exactly three things:

1. **Display** — `bd list`, `bd ready`, `bd show`. All render through
   `internal/bdcompat`, which does not read `taskmodel`; it reads the index
   projection. A sentinel would surface here, as human-visible text.
2. **Lexical dedup** — `bd find-duplicates`, and `manifest import beads
   --deduplicate-by-title`, which normalizes with
   `strings.ToLower(strings.Join(strings.Fields(title), " "))`.
3. **Forge drift** — `reconcile.go:161` compares a Manifest title to a Gitea
   issue title and writes drift when they differ.

(2) and (3) are the real hazards for a fixed sentinel, and they are discussed
under option (c) below.

## 4. The three options, concretely

### (a) Versioned projection — large, and it buys nothing

`taskmodel` already has version precedent (`BuildTaskStateEventV1` survives "for
migration tests and old peers"), so coexistence is structurally possible. But
the cost is disproportionate:

- The decoder is closed-world. Adding `sealed_content` to the canonical
  projection means a new `cascadia.task-state.v3` schema string, a second
  allowlist, a second encoder/decoder pair, and a dual-publish path — old
  readers do not ignore the new field, they **hard-error** on it.
- `CurrentSchema` is compared for exact equality, so every existing reader
  rejects a v3 document outright. There is no soft-landing.
- `MaterialRevision` / `V2CompatibilityRevision` change shape, which moves the
  `CompatibilityRevision` on every checkpoint. bs6q was careful that "a task
  that seals nothing serialises byte-identically to before this field existed,
  so no stored digest moves." A v3 projection forfeits that.
- And after all of it, the keyless reader still cannot read the title. It gets a
  ciphertext blob it must be taught to skip — which is the same outcome as a
  sentinel, reached through a schema migration.

**Rejected.** It is the largest change on the list and its end state is
strictly worse than (c)'s for the reader it exists to serve.

### (b) Title is public forever — a hole, not a boundary

This is the status quo, and the question is whether it is consistent with the
Manifest privacy commitments already written down.

It is not. The commitment in `content-encryption-boundary.md` is that removal is
forward-only: "Content sealed under epoch N+1 is unreadable to a member removed
at epoch N+1." A permanently plaintext title does not merely leave that
guarantee incomplete — it **empties it for the field most likely to carry the
sensitive thing**. The privacy suite's own fixture makes the point better than
prose can: the secret it uses to prove sealing works is
`"Acquire Northgate Holdings before the announcement"`, and the test has to seal
it into the **description** field, with a comment explaining that it "is a
description rather than a title because title turned out NOT to be sealable."
The suite is demonstrating confidentiality using a string that is, in shape and
content, a title.

Two aggravating facts:

- The exposure is not local. On the dual-write path the plaintext title is
  **signed and published to public relays** inside the V2 compatibility event.
  It is not merely "readable by tooling"; it is broadcast.
- 4tlr's ranked residual-leak list calls the plaintext memory `key` "the single
  largest residual leak" and mitigates it by advising opaque keys. The task
  title has no such escape: there is no advice a caller can follow, because a
  task must have a title and it must be plaintext.

**Rejected as a permanent answer.** It is defensible only as the current state,
which is what it already is.

### (c) A synthesized sentinel — already implemented, on this exact field

The decisive finding. `materializer.redactPurgedTask` (`lifecycle.go:425`):

```go
return protocol.TaskStateV3{
    ID: task.ID, Title: "[purged]", Repository: task.Repository,
    Status: purgedStatus, StatusCategory: protocol.StatusCanceled,
    ...
}
```

A purged task's title is **replaced with an invented sentinel**, and
`projectV3Document` applies the redaction itself before building the
`IssueDocument`. That sentinel therefore already travels:

- through `taskmodel.Normalize`, satisfying the non-empty check;
- into `MaterialRevision`, so a purged task's compatibility revision hashes
  `"[purged]"` deterministically;
- into the signed, published V2 compatibility event;
- into `bd export` JSONL (`beads/export.go:95`);
- into a **checked-in golden fixture**,
  `internal/materializer/testdata/v1/delete-completed-purge.json:319`, which
  asserts `"title": "[purged]"`;
- past three assertions in the materializer suite.

So the mechanism bs6q described as "invents content and changes what `make
compat` guards" is a mechanism the tree already runs, on the same field, through
the same function, with the same class of sentinel, and the compatibility
expectations were updated to expect it rather than broken by it. Purge and
sealing are the same shape of problem — *this task exists, and its content is
not available to you* — and only one of them has an answer.

Choosing the value, against the three consumers in §3:

- **Empty string** — refused outright. It fails `Normalize`, `Snapshot`, and
  `ValidateTaskCheckpointEvent`. It is also the loophole 4tlr already closed for
  memory: `"title": ""` must be a rejection, not a representation.
- **Task ID** — refused. It is a correlation channel dressed as a title: it
  duplicates a field already present in the same document, it defeats
  `--deduplicate-by-title` in the opposite direction (every sealed task becomes
  unique), and it invites a reader to mistake the ID for a name.
- **A fixed sentinel, `"[sealed]"`** — accepted, matching `"[purged]"` in form.
  It changes displayed length, which is a real and acceptable cost: it discloses
  strictly *less* than the title, not more, and it discloses the same thing the
  presence of `sealed_content` already discloses.

The two hazards a fixed sentinel introduces, and their answers:

- **Title dedup collapses.** Every sealed task normalizes to `sealed`, so
  `--deduplicate-by-title` would treat all of them as duplicates of each other,
  and `bd find-duplicates` would report a false cluster. This must be handled
  explicitly: dedup and lexical duplicate detection must **skip** tasks whose
  title is sealed, exactly as they should already skip `[purged]` (see §5 —
  they do not).
- **Gitea drift oscillates.** `reconcile.go:161` compares titles and writes
  `update_nostrig_task` on a mismatch, so a sealed title would drift against
  every forge issue forever. Reconciliation must treat a sealed title as
  not-comparable rather than as drift.

## 5. Adjacent defects observed

1. **`[purged]` poisons title dedup today.** `normalizedTitle` and
   `DeduplicateByTitle` (`beads/import.go:471–515`) have no exemption for the
   purge sentinel. Two purged tasks in one import both normalize to `purged` and
   are reported as duplicate titles — a preflight error on a pair of tasks that
   have no titles at all. This is the §4(c) hazard, already latent, independent
   of sealing.
2. **`reconcile.go` will drift a purged task against its Gitea issue.** Same
   root cause: the sentinel is compared as if it were a name. A purged task with
   a live Gitea link produces perpetual `title` drift with
   `Action: "update_nostrig_task"`.
3. **`v2_projection.go` has no sealed-content awareness at all.** It copies
   `state.Description` verbatim. Correct today only because the materializer
   empties the plaintext when sealing. If that invariant ever weakens, the
   projection publishes the plaintext bs6q sealed. A direct assertion belongs in
   `v2_projection`, not only in the materializer.
4. **The privacy criterion (h) commentary and
   `taskFieldSealRefusals["title"]` both assert `taskmodel` is what `make
   compat` guards.** It is not (§1). Both comments should be corrected whichever
   option is taken.
5. **`sortArtifacts` marshals inside a comparator** (`model.go:643`), doing
   O(n log n) JSON encodes per collection and silently ignoring the error. Not a
   correctness bug at current sizes; noted because it sits on the mandatory
   snapshot path.

## 6. Recommendation

**Option (c): seal `title`, and project a fixed `"[sealed]"` sentinel** —
adopting the mechanism `redactPurgedTask` already established, rather than
inventing one.

Justified against what `internal/taskmodel` actually promises, which is
narrower than the refusal assumed:

- It does **not** promise byte compatibility with Beads; the frozen contract
  disclaims it.
- It does **not** feed `cmd/bd`, and `make compat` does not exercise it.
- It **does** promise that every task has a non-empty title in the projection —
  a promise a sentinel keeps, and one the tree already keeps this way for purged
  tasks.
- It **does** promise that a sealed field's plaintext does not appear — a
  promise that today is kept by *omission* for description and can be kept by
  *substitution* for title, which is strictly more honest: a reader sees a task
  whose title is withheld rather than a task with no description.

bs6q's own framing supports this. It wrote that the invariant "was always meant
to be 'this task **has** a title', not 'this title is readable by everyone'",
taught two of three consumers exactly that, and reverted only because the third
looked frozen. It is frozen in a different place than assumed.

### What implementation would touch

1. `internal/protocol/task_content.go` — move `"title"` from
   `taskFieldSealRefusals` into `sealableTaskFields`. The rule test forces the
   decision either way.
2. `internal/materializer` — a `redactSealedTitle` beside `redactPurgedTask`,
   applied in `projectV3Document` and in `Snapshot` before the non-empty check,
   so the sentinel satisfies `Snapshot`, `V2CompatibilityRevision` and
   `ValidateTaskCheckpointEvent` uniformly. Precedence must be defined:
   `[purged]` wins over `[sealed]`.
3. `internal/protocol.ValidateTaskCheckpointEvent` — the relaxation bs6q already
   wrote and reverted ("that relaxation was written, and it worked").
4. `internal/beads/import.go` — exempt sealed **and purged** titles from
   `normalizedTitle` dedup (fixes §5.1 in the same change).
5. `internal/reconcile/reconcile.go` — treat a sentinel title as
   not-comparable, never as drift (fixes §5.2).
6. Tests: a mutation for "title silently re-added to the sealable set" already
   exists and is caught; it inverts. New: a sealed title never appears in the
   published V2 event; the sentinel is stable across writers so the
   compatibility revision does not churn; dedup and reconcile skip it.
7. Docs: `task-content-encryption.md` §`title`, `content-encryption-boundary.md`
   deferred list, `privacy_test.go` criterion (h), and the §5.4 comment
   corrections.

**Not recommended:** (a), which is a schema migration whose end state is worse
for the keyless reader than a sentinel; (b), which contradicts the forward-only
revocation guarantee on the one field most likely to carry the secret.

## 7. Surprises

- **`make compat` does not guard `internal/taskmodel`.** `cmd/bd` and
  `internal/bdcompat` do not import it. The refusal's central claim about what
  would break is about a target the test does not cover.
- **The tree already synthesizes a placeholder title.** `redactPurgedTask` sets
  `Title: "[purged]"`, and it flows through the projection, the published V2
  event, `bd export`, and a checked-in golden. The option bs6q described as
  inventing content is an option already in production on the same field.
- **The projection is not optional compatibility — it is mandatory native
  machinery.** `Snapshot` calls `V2CompatibilityRevision` for *every* checkpoint,
  regardless of `DualWrite.Enabled`. That, not the Beads reader, is why a sealed
  title fails hard. The refusal attributed the blockage to the external consumer
  when the binding constraint is internal.
- **The plaintext title is published to public relays**, not merely readable by
  local tooling, whenever dual-write is on. The leak is broader than "tooling
  can read it."
- **The privacy suite proves sealing works using a string that is a title**,
  sealed into the description field, with a comment explaining why. The residual
  leak is illustrated by the test that exists to disprove leaks.
- **The `[purged]` sentinel is already a latent defect** in title dedup and
  Gitea reconciliation (§5.1, §5.2). Sealing does not introduce that hazard; it
  raises its frequency and forces the fix.
