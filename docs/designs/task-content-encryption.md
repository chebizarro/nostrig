# Task content encryption (nostrig-bs6q)

Status: partial and deliberately so. Five prose fields seal; `title` and every
set-valued field are refused, each for a reason proved rather than assumed.
Extends [content encryption boundary](content-encryption-boundary.md).

## The premise, corrected

The bead inherited a sentence from `nostrig-4tlr`:

> `element_id` on an OR-set add **is** the label string, so encrypting labels
> changes set identity and therefore merge.

That is wrong as literally stated, and the correction matters because it makes
the problem worse rather than better. `element_id` is
`sha256("set" ‖ 0 ‖ field ‖ 0 ‖ value ‖ 0)`, hex-encoded
(`taskfabric.stableMutationID`). It is not the label; it is a **public digest of
the label**.

The conclusion survives — labels cannot be sealed — but it now survives on four
independent grounds instead of one, and one of them is the same defect 4tlr
already refused elsewhere.

## The proof (scratch, reverted)

Four experiments against the real materializer.

**A — sealing the value destroys set identity.** NIP-44 v2 draws a fresh random
nonce per message, by design and correctly. So two members adding the label
`security` produce two different ciphertexts, therefore two different
`element_id`s, therefore two elements in the OR-set. Measured: *two adds of one
label projected two labels.* Not a conflict the CRDT resolves — a set that holds
the same label twice, forever, and diverges further with every writer.

**B — keeping `element_id` over the plaintext makes it a confirmation oracle.**
Preserve identity by digesting the plaintext and sealing only the value, and the
published `element_id` is a sha256 commitment to the very label it hides.
Measured: the label `security` was **recovered from `element_id` alone, with no
key**, by trying four guesses. Label vocabularies are small, shared and
guessable, which makes this the cheapest attack in this document. It is exactly
the reasoning 4tlr used to forbid auto memory keys — "a plaintext-derived digest
published in the clear: an attacker with a guess could confirm it" — arriving at
a different field.

**C — a typed sealed object is refused outright.** 4tlr's binding discipline
requires a typed plaintext, so the wire value must be an object. `normalizeSetValue`
requires a non-empty string. Measured: `status=rejected`.

**D — removal stops working.** `observedSetAdds` locates the add to mask by
comparing the stored value to the plaintext the caller wants removed. Against a
sealed add, a remover holding the plaintext label matches nothing. Removal would
require decrypting every element first — which means the coordinator would need
the epoch key, which is the thing this whole exercise exists to avoid.

Any one of these is fatal. **Set-valued task content is not encryptable**, and
this is deferred honestly rather than worked around.

## The split

**Sealable — five fields.** `description`, `notes`, `acceptance_criteria`,
`blocker_description`, `design`. Each is human prose; each travels by
`field/set`, whose merge is last-writer-wins on a version reference that never
inspects the value; each is read by nothing that must stay keyless.

**Refused — every OR-set field.** `labels`, `skills`, `spec_ids`, `label_ids`,
`project_ids`, `commits`, `pull_requests`, `customer_request_refs`,
`intake_request_refs`, `aliases`, `evidence`. Per the proof above.

**Refused — `title`.** See below; this one is a finding.

**Refused — structure, routing and identity.** `assignee`, `owner`,
`created_by`, `issue_type`, `team_id`, `parent_id`, `cycle_id`, `duplicate_of`,
`superseded_by`, `template_id`, `recurrence_rule`, `project`, `epic`, `queue`,
`branch`, `priority`, `estimate_points`, every timestamp, `pinned`, `hooked`.
Authorization decides on some, the scheduler orders on others, and the rest are
coordinates other records resolve against. A reference no keyless reader can
follow is a reference to nothing.

The split is an **allowlist**, and each refusal carries its reason in
`taskFieldSealRefusals`. A rule test fails if any known field is in neither
table, so a new field forces the decision in the change that adds it rather than
leaving it to be discovered.

## `title` — the field this expected to seal and could not

`title` was in the sealable set until the tests were written. Three independent
consumers require a task to have a plaintext title:

1. `materializer.Snapshot` — "task title, status, and status_category are required"
2. `protocol.ValidateTaskCheckpointEvent` — the same rule, keyless
3. `internal/taskmodel` — the frozen Beads-compatible projection

The first two could have been taught that a sealed title is still a title. The
invariant was always meant to be "this task **has** a title", not "this title is
readable by everyone", and a sealed title is present, singular, and readable by
the members holding the key. That relaxation was written, and it worked.

The third could not be taught anything. `internal/taskmodel` exists **to be read
by tooling that knows nothing about Manifest**, and therefore holds no epoch key
and never will. A sealed title leaves it with no title to project, and every way
out is a change to a frozen compatibility contract rather than to encryption:

- a placeholder (`"[sealed]"`) invents content and changes what `make compat` guards;
- omitting the task makes sealed work vanish from the compatibility surface,
  which is worse than showing it unreadable;
- failing the projection is what happens today.

So the relaxation was **reverted** and `title` is refused. Sealing the most
obviously sensitive field on a task turns out to be a compatibility question,
not a cryptographic one, and it deserves its own bead and its own argument.

Note the asymmetry this leaves, because it is a real residual leak: a task's
`description` may be sealed while its `title` — which usually says the same
thing in fewer words — is not.

## Binding

`protocol.TaskContentV1`, sealed inside `SealedContentV1` exactly as memory
content is:

```json
{ "schema": "manifest.task-content.v1",
  "repository": "...", "task_id": "...", "team": "...", "epoch": 7,
  "field": "description", "text": "..." }
```

One member more than memory's binding: **`field`**. Two prose fields of the same
task in the same epoch are sealed under the same key, so without naming the
field a member could lift a task's sealed `notes` into its `description` and
re-sign. That splice never leaves the record, so a
`(repository, task_id, team, epoch)` binding would agree in every member and
open it. Only the field name catches it, and an acceptance subtest performs the
splice.

## Projection

`TaskStateV3.SealedContent map[string]*SealedContentV1`, `omitempty`. A field
appears there **xor** in its plaintext member, never both: a stale plaintext
beside a current ciphertext would leave two answers to "what is this
description" with no rule for choosing, and the stale one is the leak. Both
directions are enforced, and so is `field/clear`.

A task that seals nothing serialises byte-identically to before this field
existed, so no stored digest moves.

## Mutation verification

Nine mutations, nine caught — but three only after the tests were fixed, and how
they failed is the useful part.

`T5` (sealing leaves stale plaintext), `T6` (a plaintext winner leaves stale
ciphertext) and `T8` (clear leaves ciphertext) all **survived** at first. The
reason was not a weak assertion but a wrong fixture: a materializer replaying
from empty applies one winning version per field to a zero-valued task, so
neither residue can occur and all three clears are dead code on that path. The
path where residue is real is a **checkpoint base**, where the prior state is
restored wholesale and the next operation lands on top of it. Rewritten against
`RestoreTask`, all three are caught.

That is the same lesson as item 1's mutation run in a different costume: a
mutation that survives is at least as often a statement about the test's setup
as about the test's assertions.

Caught outright: labels marked sealable; the seal API accepting any field; open
ignoring the field binding; the materializer sealing any scalar; the sealed
frame check skipped; `title` silently re-added to the sealable set.

## How this could still leak — enumerated

Defended:

- **Sealed prose at rest.** Ciphertext everywhere outside a holder of the key.
- **Forward secrecy against removal.** Proved end to end against a real rotation
  and revocation, with the removed member trying the key it legitimately kept.
- **Cross-task splicing**, by the task_id binding.
- **Cross-field splicing within one task**, by the field binding — the failure
  mode memory content could not have.
- **Plaintext residue**, in both directions and on clear, over a checkpoint base.
- **Plaintext wearing a sealed schema**, by the keyless NIP-44 frame check.
- **Sealing something the merge needs**, by an allowlist enforced where a keyless
  node enforces it.

Not defended, deliberately, and named:

- **The title is plaintext**, and usually says what the description says. This is
  the largest residual leak in this document, and its cause is a compatibility
  contract rather than a limit of the design.
- **Labels are plaintext and unfixable under this scheme.** A task's labels
  describe it: `project-northgate` leaks its own subject. Even sealed, the
  `element_id` digest would confirm a guess.
- **Every structural field is plaintext**, by design and by necessity: assignee,
  status, priority, timestamps, dependencies, project and cycle membership. The
  *shape* of a team's work is fully observable; only certain prose is not.
- **Existence, count, timing and size bucket**, exactly as 4tlr enumerated.
- **No CLI writes a sealed task field yet.** The capability exists at the
  protocol and materializer layers; the compiler and the CLI do not offer it, so
  today the only way to produce one is programmatically. That is named rather
  than implied by the acceptance tests, and the privacy suite asserts the
  plaintext default so nobody infers confidentiality they did not ask for.
- **`internal/taskmodel` projections of a sealed description are empty**, not
  redacted. A Beads-shaped reader sees a task with no description rather than a
  task with a hidden one. Honest, but it is a fidelity loss that surface does not
  announce.
