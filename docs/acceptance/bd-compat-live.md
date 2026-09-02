# bd compatibility live relay tier

The live tier runs the built `bd` binary against real relay infrastructure. It
is the only tier where a `bd` command crosses a network boundary, reaches a
real coordinator, and reads back state that a relay actually stored.

It exists because the hermetic and process tiers cannot see a whole class of
defect. Both run against a seeded local index, and every mutation they exercise
is a dry run, so a request that is well-formed locally but refused by a real
coordinator passes them both. Every gap listed under *Known blockers* below was
found by standing this tier up, not by reasoning about the code.

No result here claims byte or wire compatibility with upstream bd 1.0.3. No
upstream binary is executed.

## Running it

```sh
make compat-live
```

That is the whole contract. The target builds the binaries, starts three
disposable relay containers, runs the tagged corpus, and removes the containers
and their volumes on exit — including when it fails.

It is outside `check`, `test-full`, `compat`, and every release prerequisite. It
needs Docker and takes minutes, so it runs on demand and nightly rather than on
every change.

### Prerequisites

| Requirement | Checked by |
|---|---|
| `docker` on `PATH` and a reachable daemon | `scripts/run-bd-compat-live.sh` |
| `docker compose` v2 | `scripts/run-bd-compat-live.sh` |
| A built, executable `bin/bd` | `make compat-live` depends on `test-binaries` |
| Three loopback relays on ports 17001–17003 | the script waits, then fails |
| At least one committed `TierLive` scenario | `TestBDCompatibilityLiveCorpus` |

**It fails rather than skips.** Every one of those is a hard failure. A live
tier that skipped when its prerequisites were missing would report success for
a run that certified nothing, which is the specific outcome this tier exists to
prevent. There is no `t.Skip` anywhere in the tagged adapter.

## What one run does

1. Generates ephemeral `coordinator` and `operator` actors. Keys are generated
   per run and never reused.
2. Publishes an owner-signed kind-30617 repository announcement for the source
   and destination repositories. Without it every mutation is refused
   `repo_unresolved`, which reads as a `bd` failure rather than as missing
   infrastructure.
3. Publishes an owner-signed kind-30910 policy naming the coordinator as the
   single coordination epoch authority.
4. Writes the strict dependency policy of each repository and creates the
   coordinator's indexed projection database. A coordinator with no policy
   refuses every dependency mutation as `dependency_policy_unresolved`, and one
   with no index has no graph to validate against; `manifest serve` takes both
   as `--dependency-policy` and `--hierarchy-index-db`.
5. Starts one `taskfabric.Serve` authorized for both repositories, with
   dual-write enabled. Dual-write is not optional here: without it the
   coordinator publishes only the legacy compatibility projection and never the
   V3 operations `bd`'s local index materializes, so every read would come back
   empty and a scenario would certify a mutation nobody could observe.
6. Runs each `TierLive` scenario through the ordinary `Runner` and
   `ProcessExecutor`. Scenario semantics, normalization, and comparison are the
   same code that compares a hermetic scenario.
7. Writes redacted diagnostics for every scenario, passing or failing.

## Runtime values in a manifest

A live run's coordinator public key, policy coordinate, policy event ID, and
both repository addresses are generated per run, and `bd` accepts the first
three only as flags. A committed manifest cannot hold any of them, so it
references them from a closed vocabulary:

| Placeholder | Expands to |
|---|---|
| `{{recipient}}` | the coordinator public key |
| `{{operator}}` | the public key commands are signed by |
| `{{policy}}` | the source repository's policy coordinate |
| `{{policy_event_id}}` | the source repository's immutable policy revision identifier |
| `{{policy.destination}}` | the destination repository's policy coordinate |
| `{{policy_event_id.destination}}` | the destination repository's policy revision identifier |
| `{{repo.source}}` | the source repository address |
| `{{repo.destination}}` | the destination repository address |
| `{{task.<name>}}` | a canonical task ID an earlier step bound |

Every entry but the last names infrastructure the harness built. The last is the
one value a manifest can neither hold nor the harness invent: a canonical task
ID is minted by the product during the run, from the repository, the title, and
the invocation instant. A step that creates a task binds it:

```json
"binds": [{ "name": "task.a", "pointer": "/data/result/task_id" }]
```

and later steps pass `{{task.a}}` to `bd` and erase it from their goldens with a
`runtime-value` normalization. A reference to a name no earlier step bound, a
rebinding, or any use outside the live tier is refused at load. Without this a
live manifest can create tasks and read them in bulk but can never name one, so
no dependency edge, no cycle refusal, and no single-task read is certifiable.

The set is closed and contains no secret-bearing value. A signing key reaches a
command through the process environment and never through a manifest, so no
placeholder can expand to one. A reference outside the live tier is rejected at
load: there would be nothing to resolve it against, and the literal text would
otherwise reach `bd` as a flag value.

## Normalizing a live run

A live stream carries values no committed golden can predict, and the rules that
erase them stay narrow: each names the exact field, or the exact runtime value,
it removes, and fails when that field is absent rather than passing silently.

| Kind | Erases |
|---|---|
| `runtime-value` | every occurrence of one named runtime value, in text or JSON |
| `json-pointer`, `rfc3339-field`, `event-id-field` | one declared field of a JSON document |
| `jsonl-pointer` | one declared field of each JSONL record that carries it |
| `jsonl-order` | the order of a JSONL stream's records, and nothing else |

`jsonl-order` is the only rule that changes a stream's shape. It exists because
an interchange stream is ordered by per-run identifiers, so its record order is
unpredictable while its content is not; a changed, added, or dropped record
still fails. It must never settle a stream whose order is part of the contract,
such as a listing — a listing pins its order with `--sort` instead.

The round trip's re-export is compared semantically as well as by golden. Two
declarations keep that comparison honest about what a relocation legitimately
changes: `ignore_fields` entries may be scoped to one record family
(`manifest.dependency:/created_at`), and `ignore_record_types` names families
that describe the transfer rather than the data transferred — the import batch
the destination records, which the source never had.

## Backend control steps

A live workflow needs state that no `bd` invocation establishes. A scenario
expresses that with a control step rather than a shell command:

- `workspace-create` initializes one named workspace — a strict
  `.manifest/workspace.json` and a migrated index — through the product's own
  workspace initialization.
- `sync` runs the existing verified refresh until coverage is complete and
  gap-free, using exactly the production completeness test. `require_tasks`
  additionally waits until the projection holds that many tasks: complete
  coverage does not by itself mean a just-published mutation has arrived, and a
  step about to read state an earlier step wrote states how much of it it
  expects, so the wait is bounded by evidence rather than by a sleep.
- `coordinator-sync` runs the same refresh against the coordinator's own indexed
  projection. A coordinator validates a dependency mutation against an indexed
  generation of the repository — it must hold the graph an edge is being added
  to before it can say whether the edge closes a cycle — and a deployment keeps
  that index current with the read-side maintainer (`manifest daemon`). A
  scenario says when, so a refusal is proved against a stated generation rather
  than a race.

A control step declares no catalog coverage: it runs no command, so it can
certify none. The schema refuses one that tries.

**Completeness is not a propagation proof.** A refresh now fails closed when it
cannot reach a relay (`nostrig-no7`), so complete coverage does mean a relay
answered. It still does not mean the event this scenario just published has
arrived, so this tier proves readiness separately and more strongly: every relay
must accept a signed publication before anything syncs, because a relay can
accept a connection seconds before it will accept an event.

## Evidence

Everything is retained under `build/compat-live/`, uploaded by CI with
`if: always()`:

| Artifact | Contents |
|---|---|
| `test.log` | the full Go test output |
| `compose-logs.txt` | relay container logs |
| `<scenario>-diagnostics.json` | service state, relay set, actor public keys, journal and outbox counts |
| `<scenario>/NN-<step>.{json,stdout,stderr}` | per-step captures, on failure |
| `commands.json`, `outbox.json`, `materializer.json` | durable coordinator evidence |

### Redaction

The working directory is created with `umask 077` and every artifact is written
`0600`. Redaction is applied when the snapshot is written, not left to the
caller, because the caller is a failing test:

- any environment value whose name contains `SECRET`, `NSEC`, `PRIVATE`,
  `PRIVKEY`, `PASSWORD`, `TOKEN`, `KEY`, or `BUNKER` becomes `[redacted]`;
- any value that *looks* like key material is redacted whatever its name;
- non-loopback relay URLs are reduced to their scheme;
- the encoded snapshot is re-scanned, and the write is **refused** if key
  material survives. A partially redacted artifact would be worse than none,
  because it would look reviewed.

Diagnostics record state, counts, and identifiers only — never request bodies,
event content, or signed payloads.

## Refreshing goldens

```sh
go test -tags=manifest_compat_live -run='^TestBDCompatibilityLiveCorpus$' \
  ./test/compat/beads -update-live
```

Local only. It is guarded by the same `EnsureUpdateAllowed` check as the
hermetic corpus and refuses to run when `CI` is set. `make compat-live` never
passes it: a job that could rewrite the expectations it verifies would prove
nothing.

Live output carries genuinely per-run values. Pin only what is stable, and
prefer dropping a step to mass-normalizing it — `bd --json list` embeds a full
coverage record per relay and stream, and normalizing all of it away would
leave an assertion that no longer says anything. No normalization may remove
diagnostics, task content, or dependency relationships.

## Triage

Classify a failure before changing anything:

| Symptom | Likely class |
|---|---|
| A relay container never accepts a connection | infrastructure; re-run |
| `repo_unresolved` | the announcement was not published or did not propagate |
| A read returns nothing after a complete sync | propagation, or dual-write is off |
| A step's stdout drifts by one field | reviewed contract drift; refresh the golden deliberately |
| A `bd` command is refused by the coordinator | product gap; file a bead |

A product gap is filed as its own bead and is never absorbed into the live
tier's own work item. Goldens change only for reviewed intent.

## Response timestamps

A wrapped response is not stamped after the command it answers. NIP-59 requires
a sender to randomize the seal and gift-wrap `created_at` into the past to
defeat timing correlation, and the implementation this service uses randomizes
by up to ten hours. A relay applies `since` to that outer timestamp, so any
`since` derived from the command's own time hides the answer to it.

Nothing may reintroduce such a filter: a caller that observes no response
cannot distinguish a refusal from a lost request, so it reports the one outcome
that helps least -- an ambiguous timeout whose documented remediation is to
retry something the coordinator will refuse identically. Correlation is proved
by the decrypted rumor's `e`/`correlation` tags, and `since` only bounds how
much history is scanned.

## What the tier proves

Three scenarios are committed.

`live-relay-readback` proves the foundation: workspace initialization against
live infrastructure, a verified refresh reaching complete gap-free coverage
against three real relays, and the built binary reading that qualified index
authoritatively across a real process boundary.

`live-relay-roundtrip` proves the full workflow the plan called for, in one run
against real relays:

1. two `bd create` mutations accepted by a real coordinator under dual-write
   with strict V2 shadow equivalence, materialized by the verified refresh and
   listed back through the built binary;
2. `bd dep add` accepted against the coordinator's own indexed generation;
3. `bd dep add` refused before publication for the edge that would close a
   cycle — `dependency conflict: dependency_cycle`, exit 3 — with the
   repository listing unchanged afterwards;
4. `bd comment add` accepted against a task the coordinator has already
   mutated, and read back by `bd comment list` from the refreshed index;
5. `bd export --full`, a second previously empty repository, `bd import` of the
   exact exported stream, and a re-export that is semantically equivalent to the
   original, ignoring only the repository it was relocated into, the edge
   provenance the importing coordinator restamps, and the import batch the
   destination records. The comment survives that round trip as itself: nothing
   about it is ignored, including its identity.

`live-relay-restart` proves the recovery path a deployment depends on, against
its own repository so no other scenario reads what it leaves behind:

1. `bd create` accepted by the running coordinator;
2. the coordinator stopped, and a second `bd create` published while it is down
   -- the caller is told exactly that, with the timeout exit code 5 and an
   `acknowledged: false` envelope naming the event it did publish;
3. the coordinator started again over the same journal, outbox, materializer
   state, and index;
4. the command that arrived during the outage recovered from relay history and
   executed, its task read back through `bd list`, and the repository holding
   exactly the two tasks the two commands describe.

Every gap below was found by standing this tier up. All of them are now fixed:

| Bead | Gap |
|---|---|
| ~~`nostrig-br5`~~ | **Fixed** in `8c16925`: `bd create` omitted `repo_addr` and `task_id`, so a real coordinator refused every create as `repo_unresolved`. |
| ~~`nostrig-n5h`~~ | **Fixed** in `b00ccc4`: `bd import` waited out its timeout and reported an ambiguous outcome for a request the coordinator had definitively rejected. The coordinator does publish the refusal; the caller could not see it, because NIP-59 requires the gift wrap's `created_at` to be randomized into the past (up to ten hours here) and the response waiter asked relays for wraps `since` its own command. See *Response timestamps* above. |
| ~~`nostrig-qcb`~~ | **Fixed** in `86a87a2`: with dual-write enabled — the only configuration that emits the V3 operations `bd` reads — a plain `task/create` failed strict V2 shadow equivalence. V3 declared `created_by` and `updated_at` but carried neither, so the projection dropped them, and the legacy document was stamped with sub-second precision the protocol cannot represent. |
| ~~coordinator dependency validation~~ | **Fixed here**: nothing wired a dependency policy or an indexed projection into `serve`, so every dependency mutation was refused `dependency_policy_unresolved` in every deployable configuration. `manifest serve` now takes `--dependency-policy`. |
| ~~mutation revision vocabulary~~ | **Fixed here**: `bd` cited its index's own projection-revision digest as the base of a mutation, which a coordinator cannot recompute, so every revision-asserting mutation was refused `stale_revision`. A mutation now cites the compatibility revision the checkpoint publishes, which both sides derive from the same state. |
| ~~cross-repository import~~ | **Fixed here**: an imported record's repository was rebound in one of the two places that carry it, so every record failed normalization with `repository disagrees with nip34.repo_addr` and no interchange file could be imported into a different repository. |
| ~~import timestamps~~ | **Fixed here**: an import stamped its mutations with an instant derived from the file's digest, landing anywhere in a thirty-year window, so imported state was routinely published before a reader's relay cursor and never seen. An import is stamped with the invocation time. |
| ~~dependency compatibility drift~~ | **Fixed here**: the legacy document's dependency count and edge provenance disagreed with the V3 projection of the same edge, so a dependency mutation failed strict shadow equivalence. |
| ~~`nostrig-kjq`~~ | **Fixed here**: under dual-write, no comment could be added to a task that had ever been mutated. The interchange reader restates a canonical-state annotation (`nostr.id`/`nostr.pubkey`/`nostr.kind`/`nostrig.source`) on every document it returns; the coordinator read it as task state, carried it into V3, and republished it as a stale self-reference. A comment compiles no scalars, so the annotation V3 could not reproduce was a permanent shadow mismatch on `metadata`. The coordinator now reads the document the canonical event carries, which also stops a NIP-34 root reference being destroyed by the first mutation after it is set. |
| ~~imported comment count~~ | **Fixed here**: an imported task states the exporting repository's comment stream, and a task mutation compiles no comment operation, so every task imported with a comment was refused for a `comment_count` its own projection could not yet reach — and the comment record that would have created it was never reached either. The comment surface is restated from V3, exactly as the dependency count already was. |
| ~~imported comment identity~~ | **Fixed here**: an imported comment is exported under its import source ID, but the planner wrote a namespaced command key there, so every imported comment re-exported under a manufactured `comment/<issue>/<id>` identity. |
| ~~`nostrig-m3x`~~ | **Fixed here**: a restarted coordinator resumed stored commands from the newest NIP-59 gift-wrap `created_at` it had seen, as both a relay `since` and a skip predicate. That value is randomized into the past, so a command published later is routinely stamped earlier: roughly half of all pending commands were silently never processed, and each caller waited out its timeout. The scan is backed off by the randomization bound and what has been handled is decided by the journal's identity of record. See *Recovering commands after a restart* in the dual-write contract. |
| ~~catalog understated the timeout outcome~~ | **Found here**: `bd create` against a coordinator that is not running exits 5, and its catalog row admitted only success. The omission was systematic -- twenty-two of the twenty-four rows that name a service operation denied an outcome every one of them can produce -- so the rule is now enforced when the catalog is built rather than kept as a list. |

Two properties of the tier itself were repaired alongside them, because both
would have let a future run certify less than it claimed. A scenario that leaves
the coordinator stopped -- deliberately or by failing inside an outage -- no
longer leaks that state into the next scenario, which is restored to a running
coordinator first. And a scenario now fails if the coordinator exited during it:
a service that died mid-run could previously still be reported as a pass, because
every step it had already answered still checked out.

`nostrig-no7` (a verified refresh against an unreachable relay reported complete
coverage over zero events) is fixed. A query is answered only by an
end-of-stored-events acknowledgement from a relay, so an outage now records
incomplete coverage with an open gap instead of an empty history. This tier is
unchanged by it: every readback here already waited for stated evidence — a
repository with the expected number of projected tasks — so a refresh that
reported complete coverage over nothing would have failed the run rather than
passed it. It now also fails earlier, and says why.
