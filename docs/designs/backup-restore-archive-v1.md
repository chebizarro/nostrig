# Backup and restore: `manifest-backup-archive.v1`

Status: landed (nostrig-qwd8, Phase 3 operational hardening workstream nostrig-3j4).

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
chunk[section=authority] ...     (zero or more)
chunk[section=history]   ...     (zero or more)
trailer
```

Authority chunks always precede history chunks, so a restore can resolve the
policy that authorizes the history before replaying any of it.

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
for writing: an event admitted in the interval necessarily has a higher input
sequence, and retained events are never deleted. Create refuses if the two passes
disagree on the event count.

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
7. Drive the ordinary `RebuildRepository`, which produces every projection.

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

## 8. Limits, honestly stated

- The corpus digest is order-dependent by construction — it is a running hash
  over event ids in canonical `(created_at, event_id)` order. That is what makes
  it computable while streaming any size of corpus, and what makes a dropped,
  added, or reordered event impossible to hide.
- `Create` reads the corpus twice. Each pass is bounded by page size; neither
  holds the corpus.
- Base64 payload framing costs ~33% archive size in exchange for a stream where
  the chained bytes are unambiguous and each frame is one inspectable line.
- `--refresh` takes the index maintainer lock because it writes. A plain archive
  deliberately does not: taking a write lock to copy history would stop a running
  daemon from doing its job during a backup.
- Private notification deliveries (NIP-59 gift wraps) are recipient-scoped state
  and are not part of a repository archive. Reconstructing a principal's inbox
  from their own wraps is a separate concern from reconstructing the repository.
