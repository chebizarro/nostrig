# Backup and restore: `manifest-backup-archive.v1`

Status: landed (nostrig-qwd8, Phase 3 operational hardening workstream nostrig-3j4).
Extended by `nostrig-2xpy` to carry the effects of a signed compaction
(`nostrig-v4zf`); see section 3b and section 9.

This document is the archive contract. It states what an archive contains, what
it deliberately does not contain, which source is authoritative, how integrity
is enforced, and what a restore is and is not allowed to conclude.

The Phase 3 criterion this owns is:

> Hosted service loss does not prevent reconstruction from team-selected relays
> and backups.

It is proved by
`internal/backup.TestReconstructionFromArchiveProducesByteIdenticalProjections`,
which archives a signed repository, **deletes the source index directory**, and
rebuilds the workspace from the archive alone with no relay and no policy
service, asserting the reconstructed repository projection snapshot is
byte-for-byte the snapshot the destroyed index held.

## 1. What an archive is

An archive holds **retained signed events** and the **relay provenance recorded
for them**, plus the repository policy revisions those events were authorized
under.

It holds **no projections**. Projections are disposable by standing rule: a
rebuild re-derives every one of them from the same signed inputs. Shipping them
would ship a second, unverifiable source of truth a restore could silently
prefer to the events.

It holds **no local judgments** — no authorization decisions, no quarantine
records, no dispositions, no generation rows. Those are this machine's opinions
about signed bytes, not history. A restore re-derives them from policy, so a
decision that was wrong when the backup was taken becomes correctable rather
than fossilised.

It holds **exactly one piece of derived state**, and only when a compaction made
that state impossible to derive: the exact replay basis of a checkpoint whose
operations an owner-signed compaction record removed. The rule above is not
weakened, because the rule's justification is "a rebuild re-derives every one of
them from the same signed inputs" — and after a compaction that is false for this
one thing and only this one thing. Section 3b states the exception, its bound,
and what refuses it.

An archive is **never Manifest authority**. Restore replays every event through
the ordinary `indexer.Ingest` path, which re-hashes the raw bytes, re-checks the
NIP-01 ID and signature, re-validates the closed protocol schema, and obtains a
fresh fail-closed authorization decision. An archive is a faster way to obtain
events a relay could also have served; it can never introduce an event no
principal signed, and it cannot grant itself authority.

No new Nostr kind was added. The archive is a local file format; every event
inside it is an existing kind, unmodified, byte-for-byte as retained.

## 2. Which source is authoritative — and why

**The verified local index is the archive's source.** This is a deliberate
choice between two imperfect options.

A **relay** serves what it still retains. It cannot tell a caller what it has
pruned, and it holds no record of which *other* relay served an event. A
relay-sourced archive therefore silently loses both history and the coverage
evidence that would have made the loss visible.

The **verified local index** holds the exact retained bytes, the encoding they
arrived in (`exact_relay_wire` or `canonical_nostr_json`, so a restore never has
to guess which bytes an event ID was computed over), and one
`ValidEventObservation` per relay that served each event — provenance recorded at
verification time that no later relay query can reconstruct.

The cost is that an index can be stale, so staleness is **stated rather than
hidden**: the header carries the index's own coverage rows verbatim, and
`manifest backup create --refresh` scans the team's relays into the index first
so the archive is taken from an index that is current. A relay unreachable during
that refresh leaves its incompleteness in the coverage evidence, which the
archive then declares and the restore surfaces.

Two `indexstore.ReadTx` reads were added to make this possible, and both exist
because the previous reads answered a different question:

- `ListValidEvents` — `ListReplayInputs` inner-joins effective authorization, so
  an event this workspace verified but could not settle (waiting on unreachable
  policy) is silently absent from it. Correct for a fold, which may not apply what
  it cannot authorize; wrong for an archive, because the signed bytes are
  canonical history whatever this machine decided about them.
- `ListValidEventObservations` — per-event relay provenance was write-only. A
  workspace recorded which relay served which event and had no way to read it
  back, so it could not state its own coverage evidence at event granularity.

Both page on a `(created_at, event_id)` cursor — the canonical order retained
history is read in — with a separate `ThroughInputSequence` arrival watermark.

## 3. Stream format

Newline-delimited JSON frames, in strict order:

```
header
chunk[section=authority]  ...    (zero or more)
chunk[section=history]    ...    (zero or more)
chunk[section=seed_basis] ...    (zero or more; only after a compaction)
trailer
```

Authority chunks always precede history chunks, so a restore can resolve the
policy that authorizes the history before replaying any of it. Seed-basis chunks
always follow them, because each one is about a checkpoint event the history
section carried and about a compaction record the history section authorized —
neither of which exists until the history section has been read (section 3b).

### Header

Pins the repository coordinate (address, owner, repo id), the index schema
version, the fold identity (protocol and materializer versions), the creation
instant, and:

- `evidence_frontier` — `event_count`, `observation_count`, `input_watermark`,
  `max_created_at`, `corpus_digest`, and the source's `active_generation` and
  `projection_digest`. The projection digest is recorded as the source's own
  *answer* so a restore can compare; it is never an input to a fold.
- `relay_contributions` — per relay: events contributed, **exclusive** events
  (history that exists in this archive only because that relay answered),
  observation count, streams, and first/last observation instants.
- `coverage` and `cursors` — the source index's rows, verbatim.
- `declared_gaps` — every stated incompleteness (§5).
- `authority` — which policy revisions were captured and, crucially, which were
  not.
- `completeness` / `completeness_reasons` — the archive's own qualification.
- `header_digest` — SHA-256 over the header with this field emptied.

The header is computed by a **first pass** over the corpus, because an evidence
frontier and a contribution manifest cannot be stated before the corpus has been
seen. A **second pass** emits the bodies, bounded by the watermark the first pass
captured, so both passes observe one input set even though the index stays open
for writing.

The argument that makes those two passes agree has two halves, and only one of
them is unconditional:

1. **Nothing is added under the watermark.** An event admitted in the interval
   necessarily has a higher input sequence than any the first pass saw, and the
   second pass is bounded by that watermark. This half is a property of the
   monotonic input sequence and holds always.
2. **Retained events are never deleted — except by an owner-signed compaction
   record folded into the corpus.** Before `nostrig-v4zf` this half was
   unconditional and the argument needed nothing further. It is not
   unconditional now: `ApplyCompactionRecords` removes retained signed events,
   and it can run against the same index between the two passes.

The residual dependency is therefore exactly this: **a valid owner-signed
retention policy, plus a valid owner-signed compaction record naming it, is the
only thing in the system that can remove a retained event, and it removes only
events that record names.** Everything else about deletion is refused —
`CompactRepository` refuses without a signed retention policy
(`ErrNoRetentionPolicy`), `ApplyCompactionRecords` refuses without an accepted
record (`ErrNoCompactionRecord`), and it re-proves byte-identity against the
local corpus before removing anything (`ErrCompactionUnsafe`). There is no other
delete path.

**A concurrent compaction is therefore not silently absorbed; it is detected.**
Create counts events in the first pass and again in the second, and refuses if
they disagree — that check predates this analysis and it is what makes the
residual dependency survivable rather than merely stated. A compaction that lands
between the passes takes events away, the second pass carries fewer than the
header declared, and the archive is refused with the two counts named rather than
written with a frontier its bodies do not support. Section 9 states what an
operator does about it.

What the two-pass argument does **not** have to worry about is a compaction
erasing its own evidence. A compaction record is itself unprunable — the
retention family vocabulary refuses the `retention` domain, pinned by
`indexer.TestCompactionRecordsAreNeverThemselvesPrunable` — so the transitive
closure of "retained events that can remove other retained events" is exactly one
level deep and can never grow: records remove ordinary history, nothing removes
records. Were that not true, a second compaction could delete the first's record,
a restore would re-admit everything the first removed, and no reader could
discover that it had happened.

### Chunk chain

```
link[0] = SHA-256(header line bytes)
link[i] = SHA-256(link[i-1] || payload_bytes[i])
```

Each chunk records its `index`, `section`, `record_count`, `payload_bytes`,
`payload_digest`, `chain`, and a base64 `payload` of newline-delimited records.
The trailer pins `chunk_count`, the record counts, the terminal `chain`, and its
own `trailer_digest`.

Consequences, each covered by a test in `internal/backup/integrity_test.go`:

| Damage | Refusal |
| --- | --- |
| flipped bit in a chunk payload | `ChainBreak` naming that chunk |
| substituted chunk payload | payload-digest break, before the chain is consulted |
| altered header | header-digest break, before any chunk is read |
| dropped chunk | integrity refusal at the next chunk |
| truncated file | `ErrArchiveTruncated` — no trailer |

Chunks are bounded by both a byte budget and an event count
(`--chunk-bytes`, `--chunk-events`), and the writer holds at most one chunk
payload plus one store page, so a repository of any size streams. One decoded
frame is bounded at 16 MiB, so a hostile archive cannot make a reader allocate
without limit before it has verified anything.

### Records

History records carry `event_id`, `kind`, `created_at`, `encoding`, `raw_digest`,
the raw bytes, and the event's `observations`. Authority records carry the policy
event id, its coordinate, its usage (`current` or `pinned`), and the signed event.
Seed-basis records carry the checkpoint event id they are paired to, its task, the
checkpoint and replay-basis digests, the basis itself, and `pruned_nodes` — the
basis events this archive does not carry, which is the record's own justification
for existing (§3b).

The header additionally carries a `compaction` summary: how many
`retention/compact` records the corpus holds, **which event ids they are**, how
many events they pruned between them, and how many replay bases travelled as a
result. The record ids are listed rather than counted because a compaction record
is an ordinary signed event travelling in the history section — nothing about the
section makes it findable, and "which events authorized this pruning" has to be
answerable without decoding every kind-1900 body in the archive.

## 3b. What a compaction destroys, and the one thing the archive carries for it

`nostrig-v4zf` gave the repository owner a way to DELETE retained signed events:
a signed `retention/compact` record naming a set of events, applied only after
the local corpus re-proves that removing them changes no projection. That is a
sound operation on its own terms. It also broke a premise this archive was built
on, and the break is not visible from anything a compaction itself checks.

### The premise that broke

Section 1 says the archive holds no projections and no derived state, and
justifies it in one clause: *a rebuild re-derives every one of them from the same
signed inputs*. A retained checkpoint candidate carries an **exact replay basis**
— the operations the checkpoint folded, with their contexts — and it is derived
state exactly like everything else: any reader holding the same corpus recomputes
it at ingest.

A compaction deletes precisely those operations. Afterwards:

- the compacting index still holds the basis it derived while the events existed,
  so it keeps folding the task at `exact_basis` seed quality;
- **no reader of the resulting corpus can ever derive that basis again**, because
  the events it names are gone from every relay this workspace will ever ask.

An archive of signed events alone therefore restores a strictly weaker workspace
than its source: the checkpoint seeds `checkpoint_only`, the task materializes
`bounded_incomplete` with `missing_seed_provenance`, the projection is **not**
byte-identical, and `rebuild --mode=exact_checkpoint_basis` fails outright with
`task <id> has no exact checkpoint basis`. Nothing in the compaction path reports
this, and it could not: `verifyCompaction` folds the corpus without the candidate
events *while still holding the basis row*, so it is asking whether the deletion
is safe for THIS index, not whether it is safe for a reader who only ever had the
corpus it leaves behind. Those are different questions and only the first one was
ever being answered.

### The exception

The archive carries a `seed_basis` section: for each checkpoint whose basis names
an event this archive does not carry, the basis, the row digest the rebuild folds
into its `InputSetDigest`, and the list of absent nodes as the record's own stated
justification.

It is the only thing in an archive that is not a signed event, and it is bounded
to exactly the damage a compaction did. A repository nobody compacted produces an
archive with no `seed_basis` chunks at all — byte-for-byte the signed-events-only
artifact section 1 describes. The test is not "was this repository compacted" but
the narrower, directly observable "can a reader of the bytes this archive carries
derive this basis again", evaluated against the same input-sequence watermark that
bounds the body pass, so a basis node that is on disk but above the watermark
counts as absent rather than as present-and-uncarried.

### Why this is not the archive asserting anything

Section 4 says of policy: *an archive can transport policy; it can never assert
it.* The same sentence is true here, and it is true for a mechanism, not by
assurance. `materializer.RestoreTask` admits a replay basis only after
`validateReplayBasis` matches its coordinate, `checkpoint_frontier`,
`checkpoint_digest` and `compatibility_revision` against the **signed** checkpoint
event, `restoreExactBasis` replays every node and requires the reconstructed
frontier to equal the checkpoint's, and the re-derived snapshot is finally
compared **byte-for-byte** against the signed checkpoint. A forged basis that
changes any projected value is refused there; a forged basis that changes none is,
by that comparison, the state the owner signed.

`internal/backup.TestAForgedReplayBasisCannotAssertATaskStateNobodySigned`
re-seals a mutated basis so every check the *file* can do passes — the row digest,
the basis's own self-digest, the payload digest, and the chunk chain — and the
restore still refuses with `replay basis does not reconstruct its paired
checkpoint`.

Restore adds three refusals of its own, so the section cannot be used as a general
smuggling channel for derived state:

| The archive offers | Restore |
| --- | --- |
| a basis with no accepted compaction record anywhere in the archive | `ErrSeedBasisUnauthorized` before any basis is examined |
| a basis for a checkpoint the archive did not carry | `ErrSeedBasisUnauthorized` — nothing signed exists to validate it against |
| a basis naming an absent event no accepted record pruned | `ErrSeedBasisUnauthorized`, naming the event |
| a basis whose stated `pruned_nodes` are not the events actually missing | `ErrSeedBasisUnauthorized` — the record's justification must be the true one |
| a basis for a task the restored corpus can derive itself | ignored; the locally derived basis always wins |

That last row is the one that keeps an archive from changing a projection it has
no business changing: a candidate that reached `exact_basis` by folding signed
events did so on strictly better evidence than a file, and the archive's copy is
never preferred to it.

### Where it folds

`Restore` replays the retention domain **after** the whole history section and
**before** `RebuildRepository`. Both halves are load-bearing. It cannot be
earlier: a seed basis resolves against the compaction records the history replay
authorized and against the checkpoint candidate the checkpoint event's own ingest
created. It cannot be later: the rebuild is where a checkpoint becomes a seed, and
a basis installed after the generation was activated would be a basis the active
projections were not folded from.

The *exclusion* a record implies needs nothing from restore at all —
`indexer.loadRebuildCorpusExcluding` subtracts every accepted record's pruned set
from every rebuild, so a restored workspace that later meets a relay still serving
pruned events folds the corpus its source folded. That is asserted end to end by
`test/acceptance/opshardening.TestJourney1ReconstructionOfACompactedRepository`,
which re-admits the deleted events from a chatty relay and requires the projection
not to move.

## 4. Repository policy in the archive

Operations pin the exact policy revision they were authorized under
(`policy_event_id`); collaboration entities authorize against *current* policy.
The index does not retain repository-policy entities — nothing queries them — so
a restored index would have no way to authorize the history it just replayed.

Create therefore resolves, through a caller-supplied
`coordination.RepositoryPolicyResolver`:

- every distinct `policy_event_id` pinned by an archived operation, and
- the current policy.

and archives those **signed** events. `backup.ArchivePolicyFetcher` then answers
a restore's policy lookups from the archive, which is what lets a restore run
with no network at all. It is a *fetcher*, not a resolver: the ordinary
`PolicyLoader` still verifies owner authorship, coordinate, and signature on
whatever it is handed. An archive can transport policy; it can never assert it.

When no resolver is available, the archive declares an `authority_unresolved`
gap instead of pretending it captured one, and a restore from it is
`bounded_incomplete` with events retained and left unresolved — fail-closed, not
fail-open.

## 5. Declared gaps and completeness

Gap kinds, each a different operator question, never collapsed:

| Kind | Meaning |
| --- | --- |
| `relay_coverage` | a source coverage row that was not complete |
| `relay_open_gap` | a gap the source index had open at backup time |
| `relay_expected_not_observed` | a relay named with `--relay` that contributed nothing |
| `authority_unresolved` | a policy revision that could not be captured |
| `event_unattributed_to_relay` | retained history with no relay observation |

An archive's completeness starts from `indexstore.AggregateCoverage` over the
source's own rows — an archive can never be more complete than the index it was
read from — and is downgraded to `bounded_incomplete` by any declared gap.

A restore inherits that qualification and downgrades further on its own evidence
(coverage state, unresolved events, frontier mismatch, projection mismatch).
Both `manifest backup create` and `manifest restore` exit **7**
(`exitIncomplete`) on anything but `complete` unless `--allow-incomplete`, so an
automated backup job cannot record a gapped archive as a clean success. The
archive is still written either way: an operator who needs the bytes gets them,
and is told what is missing.

### Coverage is transferred, not re-asserted

A restore writes the archive's coverage rows and cursors into the reconstructed
index **verbatim** — same relay, filter digest, scan generation, and observation
instant. Nothing claims the restoring machine performed a scan; a reader sees
exactly how old the evidence is and can refresh it.

The alternative was considered and is worse: an index with no coverage rows
aggregates to `stale`, so every read of a faithfully reconstructed workspace
would be non-authoritative for want of evidence the archive was carrying all
along. Declared gaps are re-opened for the symmetric reason — an inherited
incompleteness the restore forgot would let the reconstruction claim coverage the
backup never had.

## 6. Restore

```
manifest restore --archive <path> --to <fresh-dir> [--relay <url> ...]
```

1. Verify the header digest; refuse an unknown schema.
2. Refuse a target that is non-empty, and refuse an index that already holds
   history or an active generation for the repository. A restore is a
   reconstruction, not a merge: two coverage stories under one generation cannot
   be told apart afterwards.
3. Collect the authority chunks, build the authorizer from them (`--relay` adds a
   fallback only for revisions the archive did not capture).
4. Replay each event through `indexer.Ingest`, **once per recorded observation**.
   Ingest is idempotent on the event and records the observation regardless, so
   an event two relays served arrives attributed to both. An event with no
   observation is replayed once with no relay — in the corpus, honestly
   attributed to nobody.
5. Verify the trailer: chain, chunk count, record counts, and the replayed corpus
   digest against the header's frontier.
6. Inherit coverage, cursors, and gaps (§5).
7. Replay the retention domain (§3b): fold the accepted compaction records, then
   install the replay bases whose events those records pruned. Nothing is deleted
   and nothing is re-admitted here.
8. Drive the ordinary `RebuildRepository`, which produces every projection.

## 7. What the proof asserts

`Fingerprint` renders the **whole** `RepositoryProjectionSnapshot` — tasks,
memories, formulas, molecule runs, gates, dependencies, organizations, teams,
grants, team security, projects, project health, cycles, saved views, view
intents, dashboards, app registrations — as canonical JSON with only three
volatile keys stripped: `projection_generation`, `generation_id`, and
`row_revision`. None of the three is derived from the signed corpus; including
them would make the comparison always fail and prove nothing. Everything else is
compared byte for byte. Numbers survive as `json.Number` so an exact integer is
never rewritten through a float detour.

The reconstruction test additionally asserts that the restored rebuild's
`InputSetDigest` equals the source's. That digest is derived from event
identities, raw digests, and authorization decisions, and from nothing local, so
two indexes agreeing on it is the statement that the restored workspace
**re-decided the same corpus the same way** rather than merely landing on the
same rows.

Finally, a fresh relay session is run over the reconstructed workspace: the relay
re-serves history the archive already carried, a rebuild follows, and the
projection must not move. Archive and relays converge rather than compete.

For a compacted repository the same three assertions are made about a harder
case, in `internal/backup.TestReconstructionFromACompactedArchiveIsByteIdentical`
and `test/acceptance/opshardening.TestJourney1ReconstructionOfACompactedRepository`:
the reconstruction must be byte-identical to the **compacted** source rather than
to the history it held before, and the closing relay session is deliberately
CHATTY — it re-serves every event the owner pruned, the restored index really does
take them back into its corpus, and the projection still must not move.

## 8. Limits, honestly stated

- The corpus digest is order-dependent by construction — it is a running hash
  over event ids in canonical `(created_at, event_id)` order. That is what makes
  it computable while streaming any size of corpus, and what makes a dropped,
  added, or reordered event impossible to hide.
- `Create` reads the corpus twice. Each pass is bounded by page size; neither
  holds the corpus. The seed-basis decision (§3b) adds a bounded third read: the
  header pass accumulates one `(task, checkpoint event id)` pair per archived
  checkpoint — the same per-entity bound a rebuild already carries — and the
  bases themselves are re-read and emitted one at a time, so no pass holds more
  than one replay basis.
- Base64 payload framing costs ~33% archive size in exchange for a stream where
  the chained bytes are unambiguous and each frame is one inspectable line.
- `--refresh` takes the index maintainer lock because it writes. A plain archive
  deliberately does not: taking a write lock to copy history would stop a running
  daemon from doing its job during a backup.
- Private notification deliveries (NIP-59 gift wraps) are recipient-scoped state
  and are not part of a repository archive. Reconstructing a principal's inbox
  from their own wraps is a separate concern from reconstructing the repository.

## 9. The compaction residuals, stated

These are the corners of §3b that are handled but not *solved*, written down
because an unstated corner is how a reader comes to believe a stronger claim than
the one that was proved.

- **A compaction that lands between Create's two passes refuses the archive; it
  does not survive it.** The second pass carries fewer events than the header
  declared and Create refuses with both counts named. That is correct — the
  alternative is an archive whose header states a frontier its bodies cannot
  support — but the operator's remedy is to take the backup again, not to get one
  out of the interleaved run. Backups and compactions are not safe to run
  concurrently against one index, and nothing prevents an operator from trying.
- **Two compactions of one repository by two operators are not ordered by
  anything.** Both records are append-only and every reader folds the union of
  their pruned sets, so the projections converge — this is why the record is an
  operation and not a replaceable entity. What does not converge is reclamation:
  each operator's `ApplyCompactionRecords` re-proves safety against its own
  corpus, so one may delete bytes the other still holds. Both archive correctly
  and both restore byte-identically to themselves; they are not byte-identical to
  each other, and no part of this contract claims they are.
- **A restore cannot verify a replay basis it does not need.** A basis is admitted
  only where the corpus cannot derive it, and it is verified there — against the
  signed checkpoint. A basis for a task whose events all survived is ignored
  rather than checked, because the locally derived one wins. Nothing is lost by
  this, but it means the seed-basis section is not exhaustively validated; only
  the part of it that can affect a projection is.
- **The archive states that a compaction happened; it cannot state what was in the
  events it removed.** `compaction.record_event_ids` names the authorizing
  records, `pruned_event_count` names how much went, and the records themselves
  name which ids. The bodies are gone from the source and therefore from the
  archive. An operator who wants them must take a backup BEFORE applying a
  compaction record — folding a record deletes nothing, so there is a real window
  between authority and reclamation in which both artifacts exist.
- **`missing_seed_provenance` remains the honest outcome for an archive taken from
  an index that never had the basis.** If a workspace ingested a checkpoint
  without ever holding the operations under it, its candidate is
  `checkpoint_only`, the archive carries no basis for it, and the restore is a
  faithful reproduction of a workspace that was itself bounded. That is not the
  compaction case and it is not repaired here.
