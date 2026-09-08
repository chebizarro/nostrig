# Intake duplicate suggestions (nostrig-acwa)

A triager reading an incoming request had no way to be told "this looks like
task X you already have". They found out by remembering, or they did not. This
is the surface that answers it, and it is deliberately small: a suggestion, on
one read path, computed by code that already shipped.

## What is new and what is reused

Nothing here scores anything. The score is `search.CompareDuplicateDocuments` --
the frozen `lexical-duplicate-v1` comparison the task-to-task duplicate services
already use -- unchanged, in the package that already owns it. What this item
adds is:

- `internal/intake.DuplicateRequestDocument`, a document adapter: one intake
  request in, one canonical five-field search document out.
- `internal/intake.SuggestDuplicates`, a pure ranking over candidates the caller
  supplies. No index, no clock, no network, so a relay-direct client reaches the
  same hint a server does.
- `internal/indexer.SuggestIntakeDuplicates`, the wired read: one snapshot, the
  same `ScanDuplicateCandidates` corpus, the same per-task `UniqueTerms`
  inverted-index blocking the pair finder uses, applied one-sidedly.
- `manifest intake suggest-duplicates`, an indexed local read in the same family
  as `manifest task find-duplicates`.

A second scorer living on the intake side would be two algorithms answering one
question, and the day they disagreed neither answer would mean anything. The
absence rule test (`TestDuplicateDetectionRemainsLexicalWithoutEmbeddings`) was
widened rather than worked around: it now covers the new files, pins the intake
package's import layer to the protocol contract plus the scorer, and asserts the
adapter still names `CompareDuplicateDocuments`.

## The document adapter, and where it does not fit

`title -> title`, `body -> description`, and design, notes, and comments empty.
Two mismatches are real and are stated rather than papered over:

1. **The intake side is structurally lighter.** The scorer weights five fields
   (8/4/3/2/1) and the comparison's denominator is the sum of both documents'
   total weight. A task that has accumulated design, notes, and a comment thread
   is pushed down against any intake request, whatever the words. Recall falls
   as the task side matures. That is a bias toward silence, which is the
   direction this surface wants, but it means a threshold does not mean the same
   thing here as it does task-to-task.
2. **Structured form answers are excluded.** They are often where the detail
   lives, so leaving them out costs recall. Including them would require
   deciding which answers are prose and which are enumerations, per template,
   from a template revision this package is not given -- and guessing wrong adds
   terms, which raises scores, which is the direction that produces false
   positives. `TestDuplicateRequestDocumentMapsOnlyTitleAndBody` pins the
   exclusion so widening it is a decision rather than a drift.

## Boundaries: false positives are the enemy

The default threshold is `750000` ppm (0.75), stricter than the task-to-task
default of `500000`. The asymmetry is not close. Silence costs a duplicate that
gets filed and found later. A false positive costs a triager the read of an
unrelated task, and it invites a merge that cancels an outside contributor's
request in favour of something that was never the same issue -- against somebody
who, by construction, has no write access and may have no other channel. The
default limit is `5`, capped at `25`: a hint that needs scrolling is not a hint.

Two further silences are built in. A task sharing no term with the request is
never a candidate at any threshold, because the scorer's own eligibility floor
requires two shared terms. And the task a request already became -- its
`linked_task`, or a merge target -- is excluded, because that question has
already been answered by a signed decision.

## Suggestion, never decision

`protocol.IntakeReasonDuplicate` is the reason on a signed `triage/merge`
operation, authored by a person, authorized, and folded by `FoldIntake` like any
other decision. This surface produces something a person reads before writing
one. They are kept apart in three ways: the read stores nothing, no code path
consumes its output, and the payload carries the sentence saying so.

**No new registry vocabulary was invented.** Accepting a suggestion is
`manifest triage merge --reason duplicate` naming the task -- the operation and
the reason both already exist. A `triage/merge-duplicate` or
`intake/decide-duplicate` would give one decision two wire forms, two fold paths,
and two things for a client to get wrong. Rejecting a suggestion writes nothing
at all: "I looked and said no" is not a fact about the repository, and forging it
into the signed stream would be inventing evidence.

## Visibility

The intake read rule (`internal/coordination/intake_visibility.go`) decides who
may read a *request*: owner and triager see everything, a submitter always sees
their own whatever its disposition, everybody else sees admitted intakes only.

A duplicate suggestion is not the request. It is a list of this repository's
*tasks*, by identity and by title. So `IntakeDuplicateSuggestionsVisible` is a
separate rule and the own-submission carve out deliberately does not extend to
it: were it governed by the intake rule, filing a request would buy an outside
contributor a keyword-shaped read of the task corpus, one request at a time.
Only a triager -- which every repository owner is -- is shown hints, because a
triager is the caller who may already list the tasks the hints name. The
withheld answer is shaped as "no hints", never as "no such intake": a submitter
must still be told their request exists.

That is also why **no service registry read method was added**. `intake/list`
and `intake/show` are governed by the intake rule, and hanging task disclosure
off them would put the leak one optional parameter away. The shipped surface is
an indexed local read, where the index is the caller's own file and no authority
is being exercised at all -- the same boundary `manifest task find-duplicates`
already sits on. A future service surface is a separate item, and the rule it
must apply is already written and tested.

## Web: Go-canonical, browser displays

The choice was between a new certified corpus entry (Go/TS byte-identity) and a
worker-side derivation. It is neither, and the reason is concrete: the browser
holds no TypeScript port of the duplicate scorer, the console has no read
channel to a service (it derives everything from relay events in IndexedDB), and
writing a port would be the second algorithm this whole item exists to avoid.

So this follows the customer-report pattern: the derivation is CLI/Go-canonical,
and the console says so plainly. The triage console shows a "Duplicate
suggestions" section -- to triagers only, matching the visibility rule -- that
names `manifest intake suggest-duplicates`, states that the browser derives no
hints, and says that accepting one means signing the ordinary merge action
already on the same screen. A placeholder that never populated would have been
worse than an honest sentence.

## Evidence

Every result carries `indexer.TaskReadEvidence`, exactly as `FindTaskDuplicates`
does, and it is returned even when the intake is absent -- "this workspace holds
no such intake" only means something beside what the workspace actually holds.
The CLI refuses unqualified evidence by default and `--allow-incomplete` marks
the output rather than changing it.

## Ledger

`test/acceptance/replacement/inventory.json`, category `duplicate-detection`:
this item is added to `delivered_by`, its tests to `acceptance_tests`, the
title-and-body limit to `declared_limits`, and the adapter assertion to
`fail_if_improved`. The category stays PARTIAL: semantic detection remains the
declared limit, and nothing here moves it.
